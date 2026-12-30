package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cpuchip/ai-chattermax/internal/store"
	"github.com/gorilla/websocket"
)

func boolPtr(v bool) *bool { return &v }

func setupSceneWithTables(t *testing.T, env *sceneEnv) {
	t.Helper()
	scene := store.SceneDefinition{
		Version: 1, Width: 1600, Height: 900,
		Layers: []store.SceneLayer{{Name: "room-base", File: "", Z: 1}},
		Places: []store.ScenePlace{
			{Name: "chair-1", Kind: "chair", X: 353, Y: 588, W: 235, H: 245, Z: 20, Label: "Chair 1"},
			{Name: "table-ideas", Kind: "table", X: 218, Y: 195, W: 228, H: 310, Z: 10, Label: "Ideas", Open: boolPtr(true)},
			{Name: "table-building", Kind: "table", X: 1050, Y: 312, W: 250, H: 222, Z: 10, Label: "Building", Open: boolPtr(true)},
			{Name: "table-pictures", Kind: "table", X: 10, Y: 268, W: 172, H: 372, Z: 10, Label: "Pictures", Open: boolPtr(false)},
		},
	}
	resp := doSceneHTTP(t, env.srv, "PUT", "/api/rooms/"+env.room.ID+"/scene", env.tokens["alice"], "", env.srv.URL, scene)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PUT scene setup: status=%d", resp.StatusCode)
	}
}

func TestSceneTablesAccessMatrixItemsAndHistory(t *testing.T) {
	env, cleanup := setupSceneEnv(t)
	defer cleanup()
	setupSceneWithTables(t, env)
	ctx := context.Background()
	st, srv, tokens, room := env.st, env.srv, env.tokens, env.room
	alice, bob, helper, helperKey := env.alice, env.bob, env.helper, env.helperKey

	// Seed a second private room to test cross-channel reference rejection.
	otherRoom, err := st.CreateRoom(ctx, env.sv.ID, fmt.Sprintf("other-%d", time.Now().UnixNano()), "Other", "private", "", alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.AddRoomMember(ctx, otherRoom.ID, alice.ID, "moderator"); err != nil {
		t.Fatal(err)
	}

	// Seed a sent picture, an unsent upload, a question card, and a task in this room,
	// plus a task in otherRoom.
	picMsg, err := st.InsertRoomMessageWithAttachmentsThread(ctx, room.ID, &alice.ID, nil, nil, nil, nil, "Here is the sketch", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	var sentPicID, unsentPicID, otherTaskID, roomTaskID, cardID string
	if err := env.pool.QueryRow(ctx, `
		INSERT INTO message_attachments (room_id, message_id, uploader_user_id, kind, name, mime, size_bytes, storage_key)
		VALUES ($1::uuid, $2::uuid, $3::uuid, 'image', 'sketch.png', 'image/png', 100, 'k-sent')
		RETURNING id::text`, room.ID, picMsg.ID, alice.ID,
	).Scan(&sentPicID); err != nil {
		t.Fatal(err)
	}
	if err := env.pool.QueryRow(ctx, `
		INSERT INTO message_attachments (room_id, message_id, uploader_user_id, kind, name, mime, size_bytes, storage_key)
		VALUES ($1::uuid, NULL, $2::uuid, 'image', 'pending.png', 'image/png', 100, 'k-pending')
		RETURNING id::text`, room.ID, alice.ID,
	).Scan(&unsentPicID); err != nil {
		t.Fatal(err)
	}
	if err := env.pool.QueryRow(ctx, `
		INSERT INTO cards (server_id, room_id, title, choices, owner_persona_id, owner_persona_name, waiting_on_ids, created_by_kind, created_by_id)
		VALUES ($1::uuid, $2::uuid, 'Pick the sail?', ARRAY['Big','Small'], $3::uuid, 'Helper', ARRAY[$4::uuid], 'persona', $3::uuid)
		RETURNING id::text`, env.sv.ID, room.ID, helper.ID, alice.ID,
	).Scan(&cardID); err != nil {
		t.Fatal(err)
	}
	if err := env.pool.QueryRow(ctx, `
		INSERT INTO tasks (server_id, room_id, title, state, created_by_kind, created_by_id, created_by_name)
		VALUES ($1::uuid, $2::uuid, 'Build the hull', 'in_progress', 'user', $3::uuid, 'Alice')
		RETURNING id::text`, env.sv.ID, room.ID, alice.ID,
	).Scan(&roomTaskID); err != nil {
		t.Fatal(err)
	}
	if err := env.pool.QueryRow(ctx, `
		INSERT INTO tasks (server_id, room_id, title, state, created_by_kind, created_by_id, created_by_name)
		VALUES ($1::uuid, $2::uuid, 'Secret other task', 'waiting', 'user', $3::uuid, 'Alice')
		RETURNING id::text`, env.sv.ID, otherRoom.ID, alice.ID,
	).Scan(&otherTaskID); err != nil {
		t.Fatal(err)
	}

	// Row-by-row access checks:
	// 1) Unauthenticated -> 401
	r := doSceneHTTP(t, srv, "GET", "/api/rooms/"+room.ID+"/scene/tables", "", "", "", nil)
	r.Body.Close()
	if r.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauth GET tables: got %d want 401", r.StatusCode)
	}
	// 2) ?key= query param rejected -> 401
	r = doSceneHTTP(t, srv, "GET", "/api/rooms/"+room.ID+"/scene/tables?key="+helperKey, "", "", "", nil)
	r.Body.Close()
	if r.StatusCode != http.StatusUnauthorized {
		t.Fatalf("?key= GET tables: got %d want 401", r.StatusCode)
	}
	// 3) Stranger (Cora) -> 404 everywhere
	for _, tc := range []struct {
		method, path string
		body         any
	}{
		{"GET", "/api/rooms/" + room.ID + "/scene/tables", nil},
		{"GET", "/api/rooms/" + room.ID + "/scene/tables/table-ideas", nil},
		{"POST", "/api/rooms/" + room.ID + "/scene/tables/table-ideas/items", map[string]any{"refKind": "task", "refId": roomTaskID}},
		{"POST", "/api/rooms/" + room.ID + "/scene/tables/table-ideas/notes", map[string]any{"text": "hi"}},
	} {
		resp := doSceneHTTP(t, srv, tc.method, tc.path, tokens["cora"], "", srv.URL, tc.body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound {
			t.Fatalf("stranger %s %s: got %d want 404", tc.method, tc.path, resp.StatusCode)
		}
	}

	// 4) Dark table (table-pictures, open=false) rejects writes with 400
	r = doSceneHTTP(t, srv, "POST", "/api/rooms/"+room.ID+"/scene/tables/table-pictures/items", tokens["alice"], "", srv.URL, map[string]any{
		"refKind": "picture", "refId": sentPicID,
	})
	r.Body.Close()
	if r.StatusCode != http.StatusBadRequest {
		t.Fatalf("dark table POST item: got %d want 400", r.StatusCode)
	}
	r = doSceneHTTP(t, srv, "POST", "/api/rooms/"+room.ID+"/scene/tables/table-pictures/notes", tokens["alice"], "", srv.URL, map[string]any{
		"text": "nope",
	})
	r.Body.Close()
	if r.StatusCode != http.StatusBadRequest {
		t.Fatalf("dark table POST note: got %d want 400", r.StatusCode)
	}

	// 5) Invalid references rejected with 400 (unsent upload, cross-room task)
	r = doSceneHTTP(t, srv, "POST", "/api/rooms/"+room.ID+"/scene/tables/table-ideas/items", tokens["alice"], "", srv.URL, map[string]any{
		"refKind": "picture", "refId": unsentPicID,
	})
	r.Body.Close()
	if r.StatusCode != http.StatusBadRequest {
		t.Fatalf("unsent picture POST item: got %d want 400", r.StatusCode)
	}
	r = doSceneHTTP(t, srv, "POST", "/api/rooms/"+room.ID+"/scene/tables/table-ideas/items", tokens["alice"], "", srv.URL, map[string]any{
		"refKind": "task", "refId": otherTaskID,
	})
	r.Body.Close()
	if r.StatusCode != http.StatusBadRequest {
		t.Fatalf("other-room task POST item: got %d want 400", r.StatusCode)
	}

	// 6) Alice lays down picture + task; Helper lays down question card.
	var alicePicRes struct{ Item store.SceneTableItem }
	r = doSceneHTTP(t, srv, "POST", "/api/rooms/"+room.ID+"/scene/tables/table-ideas/items", tokens["alice"], "", srv.URL, map[string]any{
		"refKind": "picture", "refId": sentPicID,
	})
	if r.StatusCode != http.StatusCreated {
		t.Fatalf("alice add picture: got %d want 201", r.StatusCode)
	}
	_ = json.NewDecoder(r.Body).Decode(&alicePicRes)
	r.Body.Close()
	if alicePicRes.Item.FileURL != "/api/files/"+sentPicID || alicePicRes.Item.Title != "sketch.png" {
		t.Fatalf("unexpected picture item: %+v", alicePicRes.Item)
	}

	// Duplicate active reference on same table -> 409
	r = doSceneHTTP(t, srv, "POST", "/api/rooms/"+room.ID+"/scene/tables/table-ideas/items", tokens["bob"], "", srv.URL, map[string]any{
		"refKind": "picture", "refId": sentPicID,
	})
	r.Body.Close()
	if r.StatusCode != http.StatusConflict {
		t.Fatalf("duplicate item: got %d want 409", r.StatusCode)
	}

	var aliceTaskRes struct{ Item store.SceneTableItem }
	r = doSceneHTTP(t, srv, "POST", "/api/rooms/"+room.ID+"/scene/tables/table-ideas/items", tokens["alice"], "", srv.URL, map[string]any{
		"refKind": "task", "refId": roomTaskID,
	})
	if r.StatusCode != http.StatusCreated {
		t.Fatalf("alice add task: got %d want 201", r.StatusCode)
	}
	_ = json.NewDecoder(r.Body).Decode(&aliceTaskRes)
	r.Body.Close()

	var agentCardRes struct{ Item store.SceneTableItem }
	r = doSceneHTTP(t, srv, "POST", "/api/rooms/"+room.ID+"/scene/tables/table-ideas/items", "", helperKey, "", map[string]any{
		"refKind": "question", "refId": cardID,
	})
	if r.StatusCode != http.StatusCreated {
		t.Fatalf("agent add question: got %d want 201", r.StatusCode)
	}
	_ = json.NewDecoder(r.Body).Decode(&agentCardRes)
	r.Body.Close()

	// 7) Agent tries to take off Alice's picture -> 403!
	r = doSceneHTTP(t, srv, "DELETE", "/api/rooms/"+room.ID+"/scene/tables/table-ideas/items/"+alicePicRes.Item.ID, "", helperKey, "", nil)
	r.Body.Close()
	if r.StatusCode != http.StatusForbidden {
		t.Fatalf("agent delete human item: got %d want 403", r.StatusCode)
	}

	// Agent takes off its OWN question item -> 200 and recorded in history!
	r = doSceneHTTP(t, srv, "DELETE", "/api/rooms/"+room.ID+"/scene/tables/table-ideas/items/"+agentCardRes.Item.ID, "", helperKey, "", nil)
	r.Body.Close()
	if r.StatusCode != http.StatusOK {
		t.Fatalf("agent delete own item: got %d want 200", r.StatusCode)
	}

	// Bob (member person) takes off Alice's picture -> 200 and recorded in history!
	r = doSceneHTTP(t, srv, "DELETE", "/api/rooms/"+room.ID+"/scene/tables/table-ideas/items/"+alicePicRes.Item.ID, tokens["bob"], "", srv.URL, nil)
	r.Body.Close()
	if r.StatusCode != http.StatusOK {
		t.Fatalf("person delete any item: got %d want 200", r.StatusCode)
	}

	// 8) Delete underlying task -> table item stays visible with Missing=true ("No longer there")
	if _, err := env.pool.Exec(ctx, `UPDATE tasks SET deleted_at = now() WHERE id = $1::uuid`, roomTaskID); err != nil {
		t.Fatal(err)
	}
	var detail store.SceneTableDetail
	r = doSceneHTTP(t, srv, "GET", "/api/rooms/"+room.ID+"/scene/tables/table-ideas", tokens["bob"], "", "", nil)
	if r.StatusCode != http.StatusOK {
		t.Fatalf("GET table detail: got %d", r.StatusCode)
	}
	_ = json.NewDecoder(r.Body).Decode(&detail)
	r.Body.Close()
	if len(detail.Items) != 1 || !detail.Items[0].Missing || detail.Items[0].MissingText != "No longer there" {
		t.Fatalf("expected missing task placeholder, got %+v", detail.Items)
	}
	if len(detail.History.Items) != 2 {
		t.Fatalf("expected 2 removed items in history, got %d", len(detail.History.Items))
	}

	// 9) Remove Bob from room -> 404 immediately!
	if _, err := env.pool.Exec(ctx, `DELETE FROM room_members WHERE room_id = $1::uuid AND user_id = $2::uuid`, room.ID, bob.ID); err != nil {
		t.Fatal(err)
	}
	r = doSceneHTTP(t, srv, "GET", "/api/rooms/"+room.ID+"/scene/tables/table-ideas", tokens["bob"], "", "", nil)
	r.Body.Close()
	if r.StatusCode != http.StatusNotFound {
		t.Fatalf("removed member GET table: got %d want 404", r.StatusCode)
	}
}

func TestSceneStickyNotesRulesVersionConflictAttributionAndGuards(t *testing.T) {
	env, cleanup := setupSceneEnv(t)
	defer cleanup()
	setupSceneWithTables(t, env)
	ctx := context.Background()
	st, srv, tokens, room := env.st, env.srv, env.tokens, env.room
	alice, bob, helper, helperKey := env.alice, env.bob, env.helper, env.helperKey

	// Second agent in same room to verify cross-agent ownership protection.
	scout, err := st.CreatePersona(ctx, env.sv.ID, alice.ID, fmt.Sprintf("scout-%d", time.Now().UnixNano()), "Scout", "", "host")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.GrantPersonaRoom(ctx, scout.ID, room.ID, alice.ID); err != nil {
		t.Fatal(err)
	}
	scoutKey, err := st.MintPersonaKey(ctx, scout.ID, "k1")
	if err != nil {
		t.Fatal(err)
	}

	// Messages in room for attribution tests.
	aliceMsg, err := st.InsertRoomMessageWithAttachmentsThread(ctx, room.ID, &alice.ID, nil, nil, nil, nil, "We should keep the bridge simple.", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	bobMsg, err := st.InsertRoomMessageWithAttachmentsThread(ctx, room.ID, &bob.ID, nil, nil, nil, nil, "Agreed, simple wins.", nil, nil)
	if err != nil {
		t.Fatal(err)
	}

	// 1) Person's own note is firm at once (and wakes nobody — 0 notifications even with @Helper/@Alice).
	var personNoteRes struct{ Note store.SceneStickyNote }
	r := doSceneHTTP(t, srv, "POST", "/api/rooms/"+room.ID+"/scene/tables/table-ideas/notes", tokens["bob"], "", srv.URL, map[string]any{
		"text": "Check @Alice and @Helper tomorrow",
	})
	if r.StatusCode != http.StatusCreated {
		t.Fatalf("bob own note: got %d want 201", r.StatusCode)
	}
	_ = json.NewDecoder(r.Body).Decode(&personNoteRes)
	r.Body.Close()
	if personNoteRes.Note.State != "firm" || personNoteRes.Note.TappedByName != "Bob" || personNoteRes.Note.Version != 1 {
		t.Fatalf("expected immediate firm note, got %+v", personNoteRes.Note)
	}
	var notifCount int
	if err := env.pool.QueryRow(ctx, `SELECT COUNT(*) FROM notifications WHERE room_id = $1::uuid`, room.ID).Scan(&notifCount); err != nil {
		t.Fatal(err)
	}
	if notifCount != 0 {
		t.Fatalf("sticky note must wake nobody, got %d notifications", notifCount)
	}

	// 2) Attribution rule: said_by somebody else requires source_message from BOTH agents AND people.
	// Agent without source -> 400
	r = doSceneHTTP(t, srv, "POST", "/api/rooms/"+room.ID+"/scene/tables/table-ideas/notes", "", helperKey, "", map[string]any{
		"text": "Keep it simple", "saidByKind": "human", "saidById": alice.ID,
	})
	r.Body.Close()
	if r.StatusCode != http.StatusBadRequest {
		t.Fatalf("agent said_by without source: got %d want 400", r.StatusCode)
	}
	// Person (Bob) naming Alice without source -> 400!
	r = doSceneHTTP(t, srv, "POST", "/api/rooms/"+room.ID+"/scene/tables/table-ideas/notes", tokens["bob"], "", srv.URL, map[string]any{
		"text": "Keep it simple", "saidByKind": "human", "saidById": alice.ID,
	})
	r.Body.Close()
	if r.StatusCode != http.StatusBadRequest {
		t.Fatalf("person said_by someone else without source: got %d want 400", r.StatusCode)
	}
	// Wrong author on source message (Bob's message attributed to Alice) -> 400!
	r = doSceneHTTP(t, srv, "POST", "/api/rooms/"+room.ID+"/scene/tables/table-ideas/notes", "", helperKey, "", map[string]any{
		"text": "Keep it simple", "saidByKind": "human", "saidById": alice.ID, "sourceMessage": bobMsg.ID,
	})
	r.Body.Close()
	if r.StatusCode != http.StatusBadRequest {
		t.Fatalf("wrong source author: got %d want 400", r.StatusCode)
	}
	// Self-attributed note carrying someone else's message as sourceMessage -> 400!
	r = doSceneHTTP(t, srv, "POST", "/api/rooms/"+room.ID+"/scene/tables/table-ideas/notes", tokens["bob"], "", srv.URL, map[string]any{
		"text": "Claiming Alice's line", "sourceMessage": aliceMsg.ID,
	})
	r.Body.Close()
	if r.StatusCode != http.StatusBadRequest {
		t.Fatalf("self-attributed note with someone else's sourceMessage: got %d want 400", r.StatusCode)
	}

	// Valid attributed agent note -> 201, state = "faint", sourceStatus = "ok"!
	var agentNoteRes struct{ Note store.SceneStickyNote }
	r = doSceneHTTP(t, srv, "POST", "/api/rooms/"+room.ID+"/scene/tables/table-ideas/notes", "", helperKey, "", map[string]any{
		"text": "Keep the bridge simple", "saidByKind": "human", "saidById": alice.ID, "sourceMessage": aliceMsg.ID,
	})
	if r.StatusCode != http.StatusCreated {
		t.Fatalf("valid attributed agent note: got %d want 201", r.StatusCode)
	}
	_ = json.NewDecoder(r.Body).Decode(&agentNoteRes)
	r.Body.Close()
	if agentNoteRes.Note.State != "faint" || agentNoteRes.Note.SaidByName != "Alice" || agentNoteRes.Note.SourceStatus != "ok" {
		t.Fatalf("unexpected agent note: %+v", agentNoteRes.Note)
	}

	// 3) Agent NEVER confirms a note (403, no detour).
	r = doSceneHTTP(t, srv, "POST", "/api/rooms/"+room.ID+"/scene/tables/table-ideas/notes/"+agentNoteRes.Note.ID+"/confirm", "", helperKey, "", map[string]any{
		"version": 1,
	})
	r.Body.Close()
	if r.StatusCode != http.StatusForbidden {
		t.Fatalf("agent confirm note: got %d want 403", r.StatusCode)
	}

	// Another agent (Scout) cannot edit or delete Helper's faint note -> 403!
	r = doSceneHTTP(t, srv, "PATCH", "/api/rooms/"+room.ID+"/scene/tables/table-ideas/notes/"+agentNoteRes.Note.ID, "", scoutKey, "", map[string]any{
		"text": "Hijacked", "version": 1,
	})
	r.Body.Close()
	if r.StatusCode != http.StatusForbidden {
		t.Fatalf("other agent edit faint note: got %d want 403", r.StatusCode)
	}
	r = doSceneHTTP(t, srv, "DELETE", "/api/rooms/"+room.ID+"/scene/tables/table-ideas/notes/"+agentNoteRes.Note.ID, "", scoutKey, "", nil)
	r.Body.Close()
	if r.StatusCode != http.StatusForbidden {
		t.Fatalf("other agent delete faint note: got %d want 403", r.StatusCode)
	}

	// 4) Optimistic version conflict on confirm:
	// Helper updates its faint note (v1 -> v2); Bob tries to confirm with stale v1 -> 409 + fresh note!
	r = doSceneHTTP(t, srv, "PATCH", "/api/rooms/"+room.ID+"/scene/tables/table-ideas/notes/"+agentNoteRes.Note.ID, "", helperKey, "", map[string]any{
		"text": "Keep the bridge very simple", "version": 1,
	})
	r.Body.Close()
	if r.StatusCode != http.StatusOK {
		t.Fatalf("helper edit own faint note: got %d want 200", r.StatusCode)
	}

	var conflictRes struct {
		Error string                `json:"error"`
		Note  store.SceneStickyNote `json:"note"`
	}
	r = doSceneHTTP(t, srv, "POST", "/api/rooms/"+room.ID+"/scene/tables/table-ideas/notes/"+agentNoteRes.Note.ID+"/confirm", tokens["bob"], "", srv.URL, map[string]any{
		"version": 1,
	})
	_ = json.NewDecoder(r.Body).Decode(&conflictRes)
	r.Body.Close()
	if r.StatusCode != http.StatusConflict || conflictRes.Note.Version != 2 || conflictRes.Note.Text != "Keep the bridge very simple" {
		t.Fatalf("stale confirm expected 409 with fresh v2 note, got status=%d body=%+v", r.StatusCode, conflictRes)
	}

	// Bob confirms with current version 2 -> 200 firm!
	var confirmedRes struct{ Note store.SceneStickyNote }
	r = doSceneHTTP(t, srv, "POST", "/api/rooms/"+room.ID+"/scene/tables/table-ideas/notes/"+agentNoteRes.Note.ID+"/confirm", tokens["bob"], "", srv.URL, map[string]any{
		"version": 2,
	})
	if r.StatusCode != http.StatusOK {
		t.Fatalf("confirm with fresh v2: got %d want 200", r.StatusCode)
	}
	_ = json.NewDecoder(r.Body).Decode(&confirmedRes)
	r.Body.Close()
	if confirmedRes.Note.State != "firm" || confirmedRes.Note.TappedByName != "Bob" || confirmedRes.Note.Version != 3 {
		t.Fatalf("unexpected confirmed note: %+v", confirmedRes.Note)
	}

	// 5) Once firm: agent can NEITHER edit NOR take off (even though Helper wrote it!) -> 403!
	r = doSceneHTTP(t, srv, "PATCH", "/api/rooms/"+room.ID+"/scene/tables/table-ideas/notes/"+agentNoteRes.Note.ID, "", helperKey, "", map[string]any{
		"text": "Agent tries editing firm note", "version": 3,
	})
	r.Body.Close()
	if r.StatusCode != http.StatusForbidden {
		t.Fatalf("agent edit firm note: got %d want 403", r.StatusCode)
	}
	r = doSceneHTTP(t, srv, "DELETE", "/api/rooms/"+room.ID+"/scene/tables/table-ideas/notes/"+agentNoteRes.Note.ID, "", helperKey, "", nil)
	r.Body.Close()
	if r.StatusCode != http.StatusForbidden {
		t.Fatalf("agent delete firm note: got %d want 403", r.StatusCode)
	}

	// Person edits firm note -> 200 with editedAt set ("changed").
	var editedRes struct{ Note store.SceneStickyNote }
	r = doSceneHTTP(t, srv, "PATCH", "/api/rooms/"+room.ID+"/scene/tables/table-ideas/notes/"+agentNoteRes.Note.ID, tokens["alice"], "", srv.URL, map[string]any{
		"text": "Keep the bridge simple and fast", "version": 3,
	})
	if r.StatusCode != http.StatusOK {
		t.Fatalf("person edit firm note: got %d want 200", r.StatusCode)
	}
	_ = json.NewDecoder(r.Body).Decode(&editedRes)
	r.Body.Close()
	if editedRes.Note.EditedAt == nil || editedRes.Note.EditedByName != "Alice" {
		t.Fatalf("expected edited metadata on firm note, got %+v", editedRes.Note)
	}

	// 6) Source message edited -> sourceStatus = "edited"; deleted -> sourceStatus = "deleted".
	if _, err := env.pool.Exec(ctx, `UPDATE messages SET body = 'Edited body', edited_at = now() WHERE id = $1::uuid`, aliceMsg.ID); err != nil {
		t.Fatal(err)
	}
	var detail store.SceneTableDetail
	r = doSceneHTTP(t, srv, "GET", "/api/rooms/"+room.ID+"/scene/tables/table-ideas", tokens["alice"], "", "", nil)
	_ = json.NewDecoder(r.Body).Decode(&detail)
	r.Body.Close()
	var foundEdited string
	for _, n := range detail.Notes {
		if n.ID == agentNoteRes.Note.ID {
			foundEdited = n.SourceStatus
		}
	}
	if foundEdited != "edited" {
		t.Fatalf("expected sourceStatus=edited after source edit, got %q", foundEdited)
	}

	if _, err := env.pool.Exec(ctx, `UPDATE messages SET deleted_at = now() WHERE id = $1::uuid`, aliceMsg.ID); err != nil {
		t.Fatal(err)
	}
	r = doSceneHTTP(t, srv, "GET", "/api/rooms/"+room.ID+"/scene/tables/table-ideas", tokens["alice"], "", "", nil)
	detail = store.SceneTableDetail{}
	_ = json.NewDecoder(r.Body).Decode(&detail)
	r.Body.Close()
	var foundDeleted string
	for _, n := range detail.Notes {
		if n.ID == agentNoteRes.Note.ID {
			foundDeleted = n.SourceStatus
		}
	}
	if foundDeleted != "deleted" {
		t.Fatalf("expected sourceStatus=deleted after source delete, got %q", foundDeleted)
	}

	// 7) Agent takes off its own faint note -> 200 and kept in history.
	var faintOwn struct{ Note store.SceneStickyNote }
	r = doSceneHTTP(t, srv, "POST", "/api/rooms/"+room.ID+"/scene/tables/table-ideas/notes", "", helperKey, "", map[string]any{"text": "Draft idea"})
	_ = json.NewDecoder(r.Body).Decode(&faintOwn)
	r.Body.Close()
	r = doSceneHTTP(t, srv, "DELETE", "/api/rooms/"+room.ID+"/scene/tables/table-ideas/notes/"+faintOwn.Note.ID, "", helperKey, "", nil)
	r.Body.Close()
	if r.StatusCode != http.StatusOK {
		t.Fatalf("agent delete own faint note: got %d want 200", r.StatusCode)
	}

	// 8) Agent write guards: paused, stopped, resting, people-only, read-only, rate-limited.
	// 8a) Paused persona -> 403
	if _, err := env.pool.Exec(ctx, `UPDATE personas SET paused = true WHERE id = $1::uuid`, helper.ID); err != nil {
		t.Fatal(err)
	}
	r = doSceneHTTP(t, srv, "POST", "/api/rooms/"+room.ID+"/scene/tables/table-ideas/notes", "", helperKey, "", map[string]any{"text": "while paused"})
	r.Body.Close()
	if r.StatusCode != http.StatusForbidden {
		t.Fatalf("paused agent note: got %d want 403", r.StatusCode)
	}
	_, _ = env.pool.Exec(ctx, `UPDATE personas SET paused = false WHERE id = $1::uuid`, helper.ID)

	// 8b) Stopped room (working_paused=true) -> 403
	if _, err := env.pool.Exec(ctx, `UPDATE rooms SET working_paused = true WHERE id = $1::uuid`, room.ID); err != nil {
		t.Fatal(err)
	}
	r = doSceneHTTP(t, srv, "POST", "/api/rooms/"+room.ID+"/scene/tables/table-ideas/notes", "", helperKey, "", map[string]any{"text": "while stopped"})
	r.Body.Close()
	if r.StatusCode != http.StatusForbidden {
		t.Fatalf("stopped room agent note: got %d want 403", r.StatusCode)
	}
	_, _ = env.pool.Exec(ctx, `UPDATE rooms SET working_paused = false WHERE id = $1::uuid`, room.ID)

	// 8c) Resting room (working_resting_at IS NOT NULL) -> 403
	if _, err := env.pool.Exec(ctx, `UPDATE rooms SET working_resting_at = now() WHERE id = $1::uuid`, room.ID); err != nil {
		t.Fatal(err)
	}
	r = doSceneHTTP(t, srv, "POST", "/api/rooms/"+room.ID+"/scene/tables/table-ideas/notes", "", helperKey, "", map[string]any{"text": "while resting"})
	r.Body.Close()
	if r.StatusCode != http.StatusForbidden {
		t.Fatalf("resting room agent note: got %d want 403", r.StatusCode)
	}
	_, _ = env.pool.Exec(ctx, `UPDATE rooms SET working_resting_at = NULL WHERE id = $1::uuid`, room.ID)

	// 8d) People-only room -> 403
	if _, err := env.pool.Exec(ctx, `UPDATE rooms SET people_only = true WHERE id = $1::uuid`, room.ID); err != nil {
		t.Fatal(err)
	}
	r = doSceneHTTP(t, srv, "POST", "/api/rooms/"+room.ID+"/scene/tables/table-ideas/notes", "", helperKey, "", map[string]any{"text": "in people-only"})
	r.Body.Close()
	if r.StatusCode != http.StatusForbidden {
		t.Fatalf("people-only room agent note: got %d want 403", r.StatusCode)
	}
	_, _ = env.pool.Exec(ctx, `UPDATE rooms SET people_only = false WHERE id = $1::uuid`, room.ID)

	// 8e) Read-only grant -> 403
	if _, err := env.pool.Exec(ctx, `UPDATE persona_room_grants SET write_mode = 'read' WHERE persona_id = $1::uuid AND room_id = $2::uuid`, helper.ID, room.ID); err != nil {
		t.Fatal(err)
	}
	r = doSceneHTTP(t, srv, "POST", "/api/rooms/"+room.ID+"/scene/tables/table-ideas/notes", "", helperKey, "", map[string]any{"text": "read-only agent"})
	r.Body.Close()
	if r.StatusCode != http.StatusForbidden {
		t.Fatalf("read-only agent note: got %d want 403", r.StatusCode)
	}
	_, _ = env.pool.Exec(ctx, `UPDATE persona_room_grants SET write_mode = 'write' WHERE persona_id = $1::uuid AND room_id = $2::uuid`, helper.ID, room.ID)

	// 8f) Over agent faint limit -> 429
	for i := 0; i < store.SceneTableMaxFaintPerPersona; i++ {
		r = doSceneHTTP(t, srv, "POST", "/api/rooms/"+room.ID+"/scene/tables/table-building/notes", "", scoutKey, "", map[string]any{
			"text": fmt.Sprintf("Scout note %d", i),
		})
		r.Body.Close()
		if r.StatusCode != http.StatusCreated {
			t.Fatalf("scout note %d: got %d want 201", i, r.StatusCode)
		}
	}
	r = doSceneHTTP(t, srv, "POST", "/api/rooms/"+room.ID+"/scene/tables/table-building/notes", "", scoutKey, "", map[string]any{
		"text": "One too many",
	})
	r.Body.Close()
	if r.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("over agent faint cap: got %d want 429", r.StatusCode)
	}

	// 8g) Agent cannot loop-PATCH its own faint note past SceneStickyMaxAgentEdits -> 429!
	var loopNote struct{ Note store.SceneStickyNote }
	r = doSceneHTTP(t, srv, "POST", "/api/rooms/"+room.ID+"/scene/tables/table-ideas/notes", "", helperKey, "", map[string]any{
		"text": "Edit cap test",
	})
	_ = json.NewDecoder(r.Body).Decode(&loopNote)
	r.Body.Close()
	for i := 0; i < store.SceneStickyMaxAgentEdits; i++ {
		r = doSceneHTTP(t, srv, "PATCH", "/api/rooms/"+room.ID+"/scene/tables/table-ideas/notes/"+loopNote.Note.ID, "", helperKey, "", map[string]any{
			"text": fmt.Sprintf("Edit %d", i+1), "version": i + 1,
		})
		r.Body.Close()
		if r.StatusCode != http.StatusOK {
			t.Fatalf("agent faint edit %d: got %d want 200", i+1, r.StatusCode)
		}
	}
	r = doSceneHTTP(t, srv, "PATCH", "/api/rooms/"+room.ID+"/scene/tables/table-ideas/notes/"+loopNote.Note.ID, "", helperKey, "", map[string]any{
		"text": "Too many edits", "version": store.SceneStickyMaxAgentEdits + 1,
	})
	r.Body.Close()
	if r.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("agent faint edit past cap: got %d want 429", r.StatusCode)
	}

	// 9) Removing the room scene deletes its table items/notes so recreating the scene starts clean
	// and mutations on deleted-scene notes return 404.
	r = doSceneHTTP(t, srv, "DELETE", "/api/rooms/"+room.ID+"/scene", tokens["alice"], "", srv.URL, nil)
	r.Body.Close()
	if r.StatusCode != http.StatusOK {
		t.Fatalf("DELETE scene: got %d want 200", r.StatusCode)
	}
	r = doSceneHTTP(t, srv, "POST", "/api/rooms/"+room.ID+"/scene/tables/table-ideas/notes/"+loopNote.Note.ID+"/confirm", tokens["alice"], "", srv.URL, map[string]any{
		"version": 1,
	})
	r.Body.Close()
	if r.StatusCode != http.StatusNotFound {
		t.Fatalf("confirm note after scene deleted: got %d want 404", r.StatusCode)
	}
	setupSceneWithTables(t, env)
	var afterRecreate store.SceneTableDetail
	r = doSceneHTTP(t, srv, "GET", "/api/rooms/"+room.ID+"/scene/tables/table-ideas", tokens["alice"], "", "", nil)
	_ = json.NewDecoder(r.Body).Decode(&afterRecreate)
	r.Body.Close()
	if len(afterRecreate.Items) != 0 || len(afterRecreate.Notes) != 0 || len(afterRecreate.History.Notes) != 0 {
		t.Fatalf("recreated scene must not resurrect deleted table items/notes, got %+v", afterRecreate)
	}
}

func TestSceneTableBroadcastAccessAndRowLockConcurrency(t *testing.T) {
	env, cleanup := setupSceneEnv(t)
	defer cleanup()
	setupSceneWithTables(t, env)
	ctx := context.Background()
	srv, tokens, room, bob, helperKey := env.srv, env.tokens, env.room, env.bob, env.helperKey

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/gateway"
	dialCookie := func(tok string) *websocket.Conn {
		hdr := http.Header{}
		hdr.Add("Cookie", "chattermax_session="+tok)
		hdr.Set("Origin", srv.URL)
		conn, _, err := websocket.DefaultDialer.Dial(wsURL, hdr)
		if err != nil {
			t.Fatalf("dial ws: %v", err)
		}
		_ = conn.WriteJSON(map[string]any{"type": "subscribe", "channel": room.ID})
		return conn
	}

	aliceWS := dialCookie(tokens["alice"])
	defer aliceWS.Close()
	bobWS := dialCookie(tokens["bob"])
	defer bobWS.Close()

	// Wait briefly for subscriptions to register.
	time.Sleep(100 * time.Millisecond)

	// Remove Bob from the private channel before broadcasting a table change.
	if _, err := env.pool.Exec(ctx, `DELETE FROM room_members WHERE room_id = $1::uuid AND user_id = $2::uuid`, room.ID, bob.ID); err != nil {
		t.Fatal(err)
	}

	// Helper creates a faint note on table-ideas -> Alice gets scene.table.updated, removed Bob never does.
	var created struct{ Note store.SceneStickyNote }
	r := doSceneHTTP(t, srv, "POST", "/api/rooms/"+room.ID+"/scene/tables/table-ideas/notes", "", helperKey, "", map[string]any{
		"text": "Broadcast test note",
	})
	if r.StatusCode != http.StatusCreated {
		t.Fatalf("create note: got %d", r.StatusCode)
	}
	_ = json.NewDecoder(r.Body).Decode(&created)
	r.Body.Close()

	readTableUpdated := func(conn *websocket.Conn, wait time.Duration) bool {
		_ = conn.SetReadDeadline(time.Now().Add(wait))
		for {
			_, data, err := conn.ReadMessage()
			if err != nil {
				return false
			}
			var f map[string]any
			if json.Unmarshal(data, &f) == nil && f["type"] == "scene.table.updated" && f["table"] == "table-ideas" {
				return true
			}
		}
	}
	if !readTableUpdated(aliceWS, 1500*time.Millisecond) {
		t.Fatalf("subscribed member Alice did not receive scene.table.updated")
	}
	if readTableUpdated(bobWS, 350*time.Millisecond) {
		t.Fatalf("removed member Bob must NOT receive scene.table.updated")
	}

	// Concurrent confirm vs agent edit on the same faint note row (version 1):
	// Row lock ensures serializability: either confirm wins (agent edit then gets 403 firm)
	// or agent edit wins (confirm then gets 409 stale version with the new text).
	var wg sync.WaitGroup
	var confirmStatus, editStatus int
	wg.Add(2)
	go func() {
		defer wg.Done()
		resp := doSceneHTTP(t, srv, "POST", "/api/rooms/"+room.ID+"/scene/tables/table-ideas/notes/"+created.Note.ID+"/confirm", tokens["alice"], "", srv.URL, map[string]any{
			"version": 1,
		})
		confirmStatus = resp.StatusCode
		resp.Body.Close()
	}()
	go func() {
		defer wg.Done()
		resp := doSceneHTTP(t, srv, "PATCH", "/api/rooms/"+room.ID+"/scene/tables/table-ideas/notes/"+created.Note.ID, "", helperKey, "", map[string]any{
			"text": "Race edited text", "version": 1,
		})
		editStatus = resp.StatusCode
		resp.Body.Close()
	}()
	wg.Wait()

	validOutcome := (confirmStatus == http.StatusOK && editStatus == http.StatusForbidden) ||
		(editStatus == http.StatusOK && confirmStatus == http.StatusConflict)
	if !validOutcome {
		t.Fatalf("row-lock race produced invalid pair: confirm=%d edit=%d (want 200+403 or 409+200)", confirmStatus, editStatus)
	}
}

func TestSceneTableReviewMends(t *testing.T) {
	env, cleanup := setupSceneEnv(t)
	defer cleanup()
	setupSceneWithTables(t, env)
	ctx := context.Background()
	st, srv, tokens, room := env.st, env.srv, env.tokens, env.room
	alice, bob, helper, helperKey := env.alice, env.bob, env.helper, env.helperKey
	tablePath := "/api/rooms/" + room.ID + "/scene/tables/table-ideas"

	t.Run("pending_card_hidden_from_agent", func(t *testing.T) {
		var cardID string
		if err := env.pool.QueryRow(ctx, `
			INSERT INTO cards (server_id, room_id, title, choices, owner_persona_id, owner_persona_name, waiting_on_ids, created_by_kind, created_by_id)
			VALUES ($1::uuid, $2::uuid, 'Pick the sail?', ARRAY['Big','Small'], $3::uuid, 'Helper', ARRAY[$4::uuid], 'persona', $3::uuid)
			RETURNING id::text`, env.sv.ID, room.ID, helper.ID, alice.ID,
		).Scan(&cardID); err != nil {
			t.Fatal(err)
		}
		r := doSceneHTTP(t, srv, "POST", tablePath+"/items", tokens["alice"], "", srv.URL, map[string]any{"refKind": "question", "refId": cardID})
		r.Body.Close()
		if r.StatusCode != http.StatusCreated {
			t.Fatalf("add question to table: got %d", r.StatusCode)
		}
		if _, err := env.pool.Exec(ctx, `UPDATE cards SET state='answered', pending_until=now()+interval '60 seconds' WHERE id=$1::uuid`, cardID); err != nil {
			t.Fatal(err)
		}
		getCardState := func(tok, key string) string {
			resp := doSceneHTTP(t, srv, "GET", tablePath, tok, key, "", nil)
			defer resp.Body.Close()
			var d store.SceneTableDetail
			_ = json.NewDecoder(resp.Body).Decode(&d)
			for _, it := range d.Items {
				if it.RefID == cardID {
					return it.CardState
				}
			}
			return ""
		}
		if got := getCardState("", helperKey); got != "open" {
			t.Fatalf("agent during 60s undo window saw cardState=%q want open", got)
		}
		if got := getCardState(tokens["bob"], ""); got != "answered" {
			t.Fatalf("human during 60s undo window saw cardState=%q want answered", got)
		}
		if _, err := env.pool.Exec(ctx, `UPDATE cards SET pending_until = now() - interval '1 second' WHERE id = $1::uuid`, cardID); err != nil {
			t.Fatal(err)
		}
		if got := getCardState("", helperKey); got != "answered" {
			t.Fatalf("agent after 60s undo window saw cardState=%q want answered", got)
		}
	})

	aliceMsg, err := st.InsertRoomUserMessage(ctx, room.ID, alice.ID, "I like blue")
	if err != nil {
		t.Fatal(err)
	}
	var created struct{ Note store.SceneStickyNote }
	r := doSceneHTTP(t, srv, "POST", tablePath+"/notes", "", helperKey, "", map[string]any{
		"text": "Alice likes blue", "saidByKind": "human", "saidById": alice.ID, "sourceMessage": aliceMsg.ID,
	})
	_ = json.NewDecoder(r.Body).Decode(&created)
	r.Body.Close()

	t.Run("patch_requires_version", func(t *testing.T) {
		r := doSceneHTTP(t, srv, "PATCH", tablePath+"/notes/"+created.Note.ID, "", helperKey, "", map[string]any{"text": "no ver agent"})
		r.Body.Close()
		if r.StatusCode != http.StatusBadRequest {
			t.Fatalf("agent PATCH without version: got %d want 400", r.StatusCode)
		}
		r = doSceneHTTP(t, srv, "PATCH", tablePath+"/notes/"+created.Note.ID, tokens["alice"], "", srv.URL, map[string]any{"text": "no ver human"})
		r.Body.Close()
		if r.StatusCode != http.StatusBadRequest {
			t.Fatalf("human PATCH without version: got %d want 400", r.StatusCode)
		}
	})

	t.Run("edited_note_moves_confirm_to_editor", func(t *testing.T) {
		// Re-fetch current version so this subtest runs independently of prior failures.
		resp := doSceneHTTP(t, srv, "GET", tablePath, tokens["alice"], "", "", nil)
		var detail store.SceneTableDetail
		_ = json.NewDecoder(resp.Body).Decode(&detail)
		resp.Body.Close()
		var cur store.SceneStickyNote
		for _, n := range detail.Notes {
			if n.ID == created.Note.ID {
				cur = n
			}
		}
		r := doSceneHTTP(t, srv, "POST", tablePath+"/notes/"+cur.ID+"/confirm", tokens["alice"], "", srv.URL, map[string]any{"version": cur.Version})
		var confirmed struct{ Note store.SceneStickyNote }
		_ = json.NewDecoder(r.Body).Decode(&confirmed)
		r.Body.Close()
		if r.StatusCode != http.StatusOK {
			t.Fatalf("alice confirm: got %d", r.StatusCode)
		}
		r = doSceneHTTP(t, srv, "PATCH", tablePath+"/notes/"+cur.ID, tokens["bob"], "", srv.URL, map[string]any{
			"text": "Alice hates blue", "version": confirmed.Note.Version,
		})
		var edited struct{ Note store.SceneStickyNote }
		_ = json.NewDecoder(r.Body).Decode(&edited)
		r.Body.Close()
		if r.StatusCode != http.StatusOK {
			t.Fatalf("bob PATCH with version: got %d want 200", r.StatusCode)
		}
		if edited.Note.SaidByName != "Alice" || edited.Note.EditedByName != "Bob" || edited.Note.TappedByName != "Bob" || edited.Note.TappedByID != bob.ID {
			t.Fatalf("expected saidBy=Alice, editedBy=Bob, tappedBy=Bob; got %+v", edited.Note)
		}
	})

	t.Run("scene_totals_include_history", func(t *testing.T) {
		r := doSceneHTTP(t, srv, "DELETE", tablePath+"/notes/"+created.Note.ID, tokens["bob"], "", srv.URL, nil)
		r.Body.Close()
		r = doSceneHTTP(t, srv, "GET", "/api/rooms/"+room.ID+"/scene", tokens["alice"], "", "", nil)
		var sceneResp struct {
			TableTotals struct {
				TotalNotes int `json:"totalNotes"`
				TotalItems int `json:"totalItems"`
			} `json:"tableTotals"`
		}
		_ = json.NewDecoder(r.Body).Decode(&sceneResp)
		r.Body.Close()
		if sceneResp.TableTotals.TotalNotes != 1 || sceneResp.TableTotals.TotalItems != 1 {
			t.Fatalf("expected tableTotals {totalNotes:1, totalItems:1} including history, got %+v", sceneResp.TableTotals)
		}
	})

	t.Run("concurrent_agent_faint_cap", func(t *testing.T) {
		var wg sync.WaitGroup
		var mu sync.Mutex
		counts := map[int]int{}
		for i := 0; i < 80; i++ {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				resp := doSceneHTTP(t, srv, "POST", tablePath+"/notes", "", helperKey, "", map[string]any{
					"text": fmt.Sprintf("flood %d", idx),
				})
				resp.Body.Close()
				mu.Lock()
				counts[resp.StatusCode]++
				mu.Unlock()
			}(i)
		}
		wg.Wait()
		var faint int
		if err := env.pool.QueryRow(ctx, `SELECT count(*) FROM scene_sticky_notes WHERE room_id=$1::uuid AND state='faint' AND removed_at IS NULL`, room.ID).Scan(&faint); err != nil {
			t.Fatal(err)
		}
		if faint > store.SceneTableMaxFaintPerPersona || counts[http.StatusCreated] > store.SceneTableMaxFaintPerPersona {
			t.Fatalf("80 concurrent agent notes exceeded cap %d: faint=%d statuses=%v", store.SceneTableMaxFaintPerPersona, faint, counts)
		}
	})
}

func TestSceneStickyNoteIdempotencyKey(t *testing.T) {
	env, cleanup := setupSceneEnv(t)
	defer cleanup()
	setupSceneWithTables(t, env)
	ctx := context.Background()
	srv, tokens, room, helperKey := env.srv, env.tokens, env.room, env.helperKey
	tablePath := "/api/rooms/" + room.ID + "/scene/tables/table-ideas/notes"

	postWithKey := func(tok, bearer, idemKey string, body any) (*http.Response, []byte) {
		var buf strings.Builder
		_ = json.NewEncoder(&buf).Encode(body)
		req, err := http.NewRequest("POST", srv.URL+tablePath, strings.NewReader(buf.String()))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		if tok != "" {
			req.AddCookie(&http.Cookie{Name: "chattermax_session", Value: tok})
			req.Header.Set("Origin", srv.URL)
		}
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		if idemKey != "" {
			req.Header.Set("Idempotency-Key", idemKey)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var raw []byte
		raw, _ = json.Marshal(nil)
		var out map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&out)
		raw, _ = json.Marshal(out)
		return resp, raw
	}

	// 1) Invalid Idempotency-Key -> 400
	r, _ := postWithKey(tokens["alice"], "", "short", map[string]any{"text": "First thought"})
	if r.StatusCode != http.StatusBadRequest {
		t.Fatalf("invalid Idempotency-Key: got %d want 400", r.StatusCode)
	}

	// 2) Human retry with same Idempotency-Key + same text -> replays exact same note, 1 row in DB!
	r1, b1 := postWithKey(tokens["alice"], "", "idem-sticky-human-0001", map[string]any{"text": "First thought"})
	if r1.StatusCode != http.StatusCreated {
		t.Fatalf("first POST: got %d body=%s", r1.StatusCode, string(b1))
	}
	var n1 struct{ Note store.SceneStickyNote }
	_ = json.Unmarshal(b1, &n1)

	r2, b2 := postWithKey(tokens["alice"], "", "idem-sticky-human-0001", map[string]any{"text": "First thought"})
	if r2.StatusCode != http.StatusCreated {
		t.Fatalf("retry POST: got %d body=%s", r2.StatusCode, string(b2))
	}
	var n2 struct{ Note store.SceneStickyNote }
	_ = json.Unmarshal(b2, &n2)
	if n1.Note.ID == "" || n2.Note.ID != n1.Note.ID {
		t.Fatalf("retry created a second note: first=%q retry=%q", n1.Note.ID, n2.Note.ID)
	}
	var cnt int
	if err := env.pool.QueryRow(ctx, `SELECT count(*) FROM scene_sticky_notes WHERE room_id=$1::uuid`, room.ID).Scan(&cnt); err != nil {
		t.Fatal(err)
	}
	if cnt != 1 {
		t.Fatalf("expected 1 sticky note after idempotent retry, got %d", cnt)
	}

	// 3) Same Idempotency-Key with different text -> 409 Conflict
	r3, _ := postWithKey(tokens["alice"], "", "idem-sticky-human-0001", map[string]any{"text": "Different thought"})
	if r3.StatusCode != http.StatusConflict {
		t.Fatalf("same Idempotency-Key different text: got %d want 409", r3.StatusCode)
	}

	// 4) Agent retry with same Idempotency-Key -> replays exact same faint note, 2 rows total!
	ra1, ba1 := postWithKey("", helperKey, "idem-sticky-agent-0001", map[string]any{"text": "Agent thought"})
	var na1 struct{ Note store.SceneStickyNote }
	_ = json.Unmarshal(ba1, &na1)
	ra2, ba2 := postWithKey("", helperKey, "idem-sticky-agent-0001", map[string]any{"text": "Agent thought"})
	var na2 struct{ Note store.SceneStickyNote }
	_ = json.Unmarshal(ba2, &na2)
	if ra1.StatusCode != http.StatusCreated || ra2.StatusCode != http.StatusCreated || na1.Note.ID != na2.Note.ID {
		t.Fatalf("agent idempotent retry failed: s1=%d id1=%q s2=%d id2=%q", ra1.StatusCode, na1.Note.ID, ra2.StatusCode, na2.Note.ID)
	}
	if err := env.pool.QueryRow(ctx, `SELECT count(*) FROM scene_sticky_notes WHERE room_id=$1::uuid`, room.ID).Scan(&cnt); err != nil {
		t.Fatal(err)
	}
	if cnt != 2 {
		t.Fatalf("expected 2 sticky notes total after agent retry, got %d", cnt)
	}
}
