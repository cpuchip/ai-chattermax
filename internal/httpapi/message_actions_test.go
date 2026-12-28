package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	static "github.com/cpuchip/ai-chattermax"
	"github.com/cpuchip/ai-chattermax/internal/auth"
	"github.com/cpuchip/ai-chattermax/internal/db"
	"github.com/cpuchip/ai-chattermax/internal/dnd"
	"github.com/cpuchip/ai-chattermax/internal/filestore"
	"github.com/cpuchip/ai-chattermax/internal/gateway"
	"github.com/cpuchip/ai-chattermax/internal/store"
	"github.com/gorilla/websocket"
)

func TestMessageActionsHTTPAndGateway(t *testing.T) {
	dsn := os.Getenv("CHATTERMAX_TEST_DSN")
	if dsn == "" {
		t.Skip("CHATTERMAX_TEST_DSN not set")
	}
	ctx := context.Background()
	pool, err := db.Open(ctx, dsn)
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer pool.Close()
	if err := db.Migrate(ctx, pool, static.Migrations); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	st := store.New(pool)
	tag := fmt.Sprintf("%d", time.Now().UnixNano())

	owner, err := st.UpsertUserBySubject(ctx, "ma-own-"+tag, "Owner", "", "")
	if err != nil {
		t.Fatal(err)
	}
	alice, err := st.UpsertUserBySubject(ctx, "ma-ali-"+tag, "Alice", "", "")
	if err != nil {
		t.Fatal(err)
	}
	outsider, err := st.UpsertUserBySubject(ctx, "ma-out-"+tag, "Outsider", "", "")
	if err != nil {
		t.Fatal(err)
	}
	sv, err := st.CreateServer(ctx, "ma-sv-"+tag, "MA Ship", owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.AddServerMember(ctx, sv.ID, alice.ID, "member"); err != nil {
		t.Fatal(err)
	}
	room, err := st.CreateRoom(ctx, sv.ID, "ma-rm-"+tag, "general", "public", "", owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	pWork, err := st.CreatePersona(ctx, sv.ID, owner.ID, "workbot-"+tag, "WorkBot", "", "host")
	if err != nil {
		t.Fatal(err)
	}
	pIdle, err := st.CreatePersona(ctx, sv.ID, owner.ID, "idlebot-"+tag, "IdleBot", "", "host")
	if err != nil {
		t.Fatal(err)
	}
	_ = st.GrantPersonaRoom(ctx, pWork.ID, room.ID, owner.ID)
	_ = st.GrantPersonaRoom(ctx, pIdle.ID, room.ID, owner.ID)
	workKey, err := st.MintPersonaKey(ctx, pWork.ID, "k")
	if err != nil {
		t.Fatal(err)
	}
	idleKey, err := st.MintPersonaKey(ctx, pIdle.ID, "k")
	if err != nil {
		t.Fatal(err)
	}

	ownerSess, err := st.CreateSession(ctx, owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	aliceSess, err := st.CreateSession(ctx, alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	outsiderSess, err := st.CreateSession(ctx, outsider.ID)
	if err != nil {
		t.Fatal(err)
	}

	tmpDir := t.TempDir()
	fstore, err := filestore.NewDisk(tmpDir, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := fstore.Put(ctx, "test-obj1.png", bytes.NewReader([]byte("secret-bytes")), 12, "image/png"); err != nil {
		t.Fatal(err)
	}

	authSvc := auth.NewService(st, auth.NewAuthenticator("dev", ""), "", false)
	hub := gateway.NewHub()
	api := New(st, "google", dnd.New("", ""))
	api.SetMessageActionBroadcaster(hub)
	api.SetFileStore(fstore)

	gw := gateway.NewHandler(hub, st, authSvc.UserFromRequest, dnd.New("", ""))

	protected := http.NewServeMux()
	api.Register(protected)
	root := http.NewServeMux()
	root.HandleFunc("GET /api/persona/messages/{num}", api.PersonaMessageByNumHandler)
	root.HandleFunc("PATCH /api/persona/messages/{messageId}", api.PersonaEditMessageHandler)
	root.HandleFunc("DELETE /api/persona/messages/{messageId}", api.PersonaDeleteMessageHandler)
	root.HandleFunc("GET /api/persona/rooms/{id}/pins", api.PersonaListRoomPinsHandler)
	root.Handle("GET /gateway", gw)
	root.Handle("/api/", authSvc.Required(protected))

	ts := httptest.NewServer(root)
	defer ts.Close()

	doReq := func(method, path, sess, bearer, origin string, body any) *http.Response {
		t.Helper()
		var rd *bytes.Reader
		if body != nil {
			b, _ := json.Marshal(body)
			rd = bytes.NewReader(b)
		} else {
			rd = bytes.NewReader(nil)
		}
		req, err := http.NewRequest(method, ts.URL+path, rd)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		if sess != "" {
			req.AddCookie(&http.Cookie{Name: "chattermax_session", Value: sess})
		}
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}

	// 1. Seed a message addressing WorkBot AND connect both WorkBot (working) and IdleBot (free).
	mWake, err := st.InsertRoomUserMessage(ctx, room.ID, alice.ID, "@"+pWork.Slug+" check the engine")
	if err != nil {
		t.Fatal(err)
	}

	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") + "/gateway"
	dialPersona := func(key string) *websocket.Conn {
		c, _, err := websocket.DefaultDialer.Dial(wsURL+"?key="+key, nil)
		if err != nil {
			t.Fatalf("dial persona: %v", err)
		}
		t.Cleanup(func() { _ = c.Close() })
		// read ready
		var f map[string]any
		_ = c.SetReadDeadline(time.Now().Add(3 * time.Second))
		if err := c.ReadJSON(&f); err != nil {
			t.Fatalf("read ready: %v", err)
		}
		// subscribe to room
		if err := c.WriteJSON(map[string]any{"type": "subscribe", "channel": room.ID}); err != nil {
			t.Fatal(err)
		}
		// drain history + presence
		for i := 0; i < 2; i++ {
			_ = c.SetReadDeadline(time.Now().Add(3 * time.Second))
			_ = c.ReadJSON(&f)
		}
		return c
	}

	cWork := dialPersona(workKey)
	cIdle := dialPersona(idleKey)
	// WorkBot sets status=working; IdleBot sets status=free.
	if err := cWork.WriteJSON(map[string]any{"type": "status", "state": "working"}); err != nil {
		t.Fatal(err)
	}
	if err := cIdle.WriteJSON(map[string]any{"type": "status", "state": "free"}); err != nil {
		t.Fatal(err)
	}
	// Wait briefly for status frames to apply on hub.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && !hub.IsPersonaWorking(pWork.ID) {
		time.Sleep(15 * time.Millisecond)
	}
	if !hub.IsPersonaWorking(pWork.ID) {
		t.Fatal("WorkBot did not become working on hub")
	}

	// Cross-origin edit must be refused (403).
	badOrigin := doReq("PATCH", "/api/rooms/"+room.ID+"/messages/"+mWake.ID, aliceSess, "", "https://evil.example", map[string]string{"body": "bad"})
	badOrigin.Body.Close()
	if badOrigin.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 cross-origin edit, got %d", badOrigin.StatusCode)
	}

	// Edit by Alice adding @IdleBot AND @Owner:
	// - Must NOT create any mention notification for Owner.
	// - WorkBot (already addressed before edit + working) gets workingUpdate=true.
	// - IdleBot (newly added in edit + free) gets workingUpdate=false!
	resp := doReq("PATCH", "/api/rooms/"+room.ID+"/messages/"+mWake.ID, aliceSess, "", ts.URL, map[string]string{
		"body": "@" + pWork.Slug + " @" + pIdle.Slug + " @Owner revised engine plan",
	})
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("alice edit status = %d", resp.StatusCode)
	}

	readType := func(c *websocket.Conn, want string) map[string]any {
		t.Helper()
		_ = c.SetReadDeadline(time.Now().Add(3 * time.Second))
		for {
			var f map[string]any
			if err := c.ReadJSON(&f); err != nil {
				t.Fatalf("waiting for %s: %v", want, err)
			}
			if f["type"] == want {
				return f
			}
		}
	}

	workEditFrame := readType(cWork, "message.edited")
	if workEditFrame["workingUpdate"] != true {
		t.Fatalf("WorkBot should get workingUpdate=true, got %+v", workEditFrame)
	}
	idleEditFrame := readType(cIdle, "message.edited")
	if idleEditFrame["workingUpdate"] == true {
		t.Fatalf("IdleBot must NOT get workingUpdate=true (added in edit + free), got %+v", idleEditFrame)
	}
	// Verify zero mention notifications created for Owner from the edit.
	notifs, err := st.ListNotifications(ctx, owner.ID, 20)
	if err != nil {
		t.Fatal(err)
	}
	if len(notifs) != 0 {
		t.Fatalf("edit must wake/notify nobody, got %d notification(s)", len(notifs))
	}

	// 2. Pins: persona key cannot pin (401/403), human can pin/unpin.
	pPin := doReq("POST", "/api/rooms/"+room.ID+"/pins", "", workKey, ts.URL, map[string]string{"messageId": mWake.ID})
	pPin.Body.Close()
	if pPin.StatusCode != http.StatusUnauthorized && pPin.StatusCode != http.StatusForbidden {
		t.Fatalf("persona pin must be rejected, got %d", pPin.StatusCode)
	}
	hPin := doReq("POST", "/api/rooms/"+room.ID+"/pins", aliceSess, "", ts.URL, map[string]string{"messageId": mWake.ID})
	hPin.Body.Close()
	if hPin.StatusCode != http.StatusCreated {
		t.Fatalf("human pin status = %d", hPin.StatusCode)
	}

	// 3. Delete message with backing file -> deletes backing file from filestore!
	att, err := st.CreatePendingAttachment(ctx, store.PendingAttachmentInput{
		RoomID:         room.ID,
		UploaderUserID: &alice.ID,
		Kind:           "image",
		Name:           "shot.png",
		MIME:           "image/png",
		SizeBytes:      12,
		StorageKey:     "test-obj1.png",
		SHA256:         "abc",
	})
	if err != nil {
		t.Fatal(err)
	}
	mWithFile, err := st.InsertRoomMessageWithAttachments(ctx, room.ID, &alice.ID, nil, nil, "attached secret", []string{att.ID}, nil)
	if err != nil {
		t.Fatal(err)
	}
	delResp := doReq("DELETE", "/api/rooms/"+room.ID+"/messages/"+mWithFile.ID, ownerSess, "", ts.URL, nil)
	delResp.Body.Close()
	if delResp.StatusCode != http.StatusOK {
		t.Fatalf("owner delete status = %d", delResp.StatusCode)
	}
	if _, err := fstore.Get(ctx, "test-obj1.png"); err == nil {
		t.Fatal("expected backing file test-obj1.png to be deleted from filestore")
	}

	// 4. Permalink /around/{messageId}: identical 404 for outsider, missing room, wrong room, bad uuid.
	for _, tc := range []struct {
		name string
		path string
		sess string
	}{
		{"outsider", "/api/rooms/" + room.ID + "/messages/around/" + mWake.ID, outsiderSess},
		{"missing-msg", "/api/rooms/" + room.ID + "/messages/around/00000000-0000-0000-0000-000000000099", aliceSess},
		{"missing-room", "/api/rooms/00000000-0000-0000-0000-000000000099/messages/around/" + mWake.ID, aliceSess},
		{"bad-uuid", "/api/rooms/not-a-uuid/messages/around/bad", aliceSess},
	} {
		r := doReq("GET", tc.path, tc.sess, "", "", nil)
		var body map[string]string
		_ = json.NewDecoder(r.Body).Decode(&body)
		r.Body.Close()
		if r.StatusCode != http.StatusNotFound || body["error"] != "message not found" {
			t.Fatalf("%s: expected 404 'message not found', got %d %+v", tc.name, r.StatusCode, body)
		}
	}

	// 5. Reconnect delta sync: history with afterChangeSeq=0 returns edited & deleted older messages in `updated`.
	if err := cIdle.WriteJSON(map[string]any{"type": "history", "channel": room.ID, "afterNum": mWithFile.Num, "afterChangeSeq": 0, "limit": 50}); err != nil {
		t.Fatal(err)
	}
	histFrame := readType(cIdle, "history")
	updatedRaw, ok := histFrame["updated"].([]any)
	if !ok || len(updatedRaw) < 2 {
		t.Fatalf("expected >=2 updated messages on reconnect delta sync, got %+v", histFrame["updated"])
	}

	// 6. Persona edit/delete own message via /api/persona/messages/{messageId}.
	pMsg, err := st.InsertRoomPersonaMessage(ctx, room.ID, pWork.ID, nil, "bot v1")
	if err != nil {
		t.Fatal(err)
	}
	pe := doReq("PATCH", fmt.Sprintf("/api/persona/messages/%d", pMsg.Num), "", workKey, "", map[string]string{"body": "bot v2"})
	pe.Body.Close()
	if pe.StatusCode != http.StatusOK {
		t.Fatalf("persona edit by num status = %d", pe.StatusCode)
	}
	pd := doReq("DELETE", "/api/persona/messages/"+pMsg.ID, "", workKey, "", nil)
	pd.Body.Close()
	if pd.StatusCode != http.StatusOK {
		t.Fatalf("persona delete status = %d", pd.StatusCode)
	}
	// Persona reading deleted message via /api/persona/messages/{num} sees empty body.
	pg := doReq("GET", fmt.Sprintf("/api/persona/messages/%d", pMsg.Num), "", workKey, "", nil)
	var gotPM store.Message
	_ = json.NewDecoder(pg.Body).Decode(&gotPM)
	pg.Body.Close()
	if gotPM.Body != "" || gotPM.DeletedAt == nil {
		t.Fatalf("persona get deleted msg leaked: %+v", gotPM)
	}
}
