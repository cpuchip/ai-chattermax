package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	static "github.com/cpuchip/ai-chattermax"
	"github.com/cpuchip/ai-chattermax/internal/auth"
	"github.com/cpuchip/ai-chattermax/internal/db"
	"github.com/cpuchip/ai-chattermax/internal/store"
)

func TestEditConflictRoomAndDM(t *testing.T) {
	dsn := os.Getenv("CHATTERMAX_TEST_DSN")
	if dsn == "" {
		t.Skip("CHATTERMAX_TEST_DSN not set")
	}
	ctx := context.Background()
	pool, err := db.Open(ctx, dsn)
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer pool.Close()
	if err := db.Migrate(ctx, pool, static.Migrations); err != nil {
		t.Fatalf("db.Migrate: %v", err)
	}
	st := store.New(pool)
	tag := fmt.Sprintf("%d", time.Now().UnixNano())

	alice, err := st.UpsertUserBySubject(ctx, "f5-a-"+tag, "Alice", "", "")
	if err != nil {
		t.Fatal(err)
	}
	bob, err := st.UpsertUserBySubject(ctx, "f5-b-"+tag, "Bob", "", "")
	if err != nil {
		t.Fatal(err)
	}
	sv, err := st.CreateServer(ctx, "f5-sv-"+tag, "F5 Ship", alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.AddServerMember(ctx, sv.ID, bob.ID, "member"); err != nil {
		t.Fatal(err)
	}
	room, err := st.CreateRoom(ctx, sv.ID, "f5-room-"+tag, "general", "public", "", alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	dm, err := st.OpenDMWithUser(ctx, sv.ID, alice.ID, bob.ID)
	if err != nil {
		t.Fatal(err)
	}
	roomMsg, err := st.InsertRoomUserMessage(ctx, room.ID, alice.ID, "original room line")
	if err != nil {
		t.Fatal(err)
	}
	dmMsg, err := st.InsertDMUserMessage(ctx, dm.ID, alice.ID, "original dm line")
	if err != nil {
		t.Fatal(err)
	}

	aliceTok, err := st.CreateSession(ctx, alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	bobTok, err := st.CreateSession(ctx, bob.ID)
	if err != nil {
		t.Fatal(err)
	}
	authSvc := auth.NewService(st, auth.NewAuthenticator("dev", ""), "", false)
	api := New(st, "dev", nil)
	protected := http.NewServeMux()
	api.Register(protected)
	handler := authSvc.Required(protected)

	doPatch := func(tok, path string, payload map[string]any) *httptest.ResponseRecorder {
		raw, _ := json.Marshal(payload)
		req := httptest.NewRequest(http.MethodPatch, path, bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		req.AddCookie(&http.Cookie{Name: "chattermax_session", Value: tok})
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}

	// 1. Phone edits room message expecting unedited ("") -> 200 OK.
	r1 := doPatch(aliceTok, "/api/rooms/"+room.ID+"/messages/"+roomMsg.ID, map[string]any{
		"body":             "phone room edit",
		"expectedEditedAt": "",
	})
	if r1.Code != http.StatusOK {
		t.Fatalf("phone room edit status=%d body=%s", r1.Code, r1.Body.String())
	}
	var phoneEdited store.Message
	if err := json.Unmarshal(r1.Body.Bytes(), &phoneEdited); err != nil {
		t.Fatal(err)
	}
	if phoneEdited.EditedAt == nil {
		t.Fatalf("expected non-nil editedAt after phone edit")
	}

	// 2. PC sends stale room edit with expectedEditedAt="" -> MUST get 409 edit_conflict with Phone's text!
	r2 := doPatch(aliceTok, "/api/rooms/"+room.ID+"/messages/"+roomMsg.ID, map[string]any{
		"body":             "pc stale edit",
		"expectedEditedAt": "",
	})
	if r2.Code != http.StatusConflict {
		t.Fatalf("stale PC room edit status=%d, want 409; body=%s", r2.Code, r2.Body.String())
	}
	var conflict struct {
		Error   string        `json:"error"`
		Code    string        `json:"code"`
		Message store.Message `json:"message"`
	}
	if err := json.Unmarshal(r2.Body.Bytes(), &conflict); err != nil {
		t.Fatalf("decode conflict: %v", err)
	}
	if conflict.Code != "edit_conflict" {
		t.Fatalf("conflict code=%q, want edit_conflict", conflict.Code)
	}
	if conflict.Message.Body != "phone room edit" {
		t.Fatalf("conflict latest body=%q, want 'phone room edit'", conflict.Message.Body)
	}
	if conflict.Message.EditedAt == nil || !conflict.Message.EditedAt.Equal(*phoneEdited.EditedAt) {
		t.Fatalf("conflict editedAt=%v, want %v", conflict.Message.EditedAt, phoneEdited.EditedAt)
	}

	// 3. Non-author Bob sending stale expectedEditedAt MUST get 403 Forbidden (not 409).
	rBob := doPatch(bobTok, "/api/rooms/"+room.ID+"/messages/"+roomMsg.ID, map[string]any{
		"body":             "bob hijack",
		"expectedEditedAt": "",
	})
	if rBob.Code != http.StatusForbidden {
		t.Fatalf("non-author edit status=%d, want 403; body=%s", rBob.Code, rBob.Body.String())
	}

	// 4. PC retries with Phone's editedAt ("Save mine anyway") -> 200 OK.
	r3 := doPatch(aliceTok, "/api/rooms/"+room.ID+"/messages/"+roomMsg.ID, map[string]any{
		"body":             "pc merged edit",
		"expectedEditedAt": conflict.Message.EditedAt.UTC().Format(time.RFC3339Nano),
	})
	if r3.Code != http.StatusOK {
		t.Fatalf("PC retry with newest editedAt status=%d body=%s", r3.Code, r3.Body.String())
	}

	// 5. Legacy caller omitting expectedEditedAt still succeeds.
	rLegacy := doPatch(aliceTok, "/api/rooms/"+room.ID+"/messages/"+roomMsg.ID, map[string]any{
		"body": "legacy client edit",
	})
	if rLegacy.Code != http.StatusOK {
		t.Fatalf("legacy edit status=%d body=%s", rLegacy.Code, rLegacy.Body.String())
	}

	// 6. Same 409 conflict flow in DMs.
	d1 := doPatch(aliceTok, "/api/dms/"+dm.ID+"/messages/"+dmMsg.ID, map[string]any{
		"body":             "phone dm edit",
		"expectedEditedAt": "",
	})
	if d1.Code != http.StatusOK {
		t.Fatalf("phone dm edit status=%d body=%s", d1.Code, d1.Body.String())
	}
	d2 := doPatch(aliceTok, "/api/dms/"+dm.ID+"/messages/"+dmMsg.ID, map[string]any{
		"body":             "pc stale dm edit",
		"expectedEditedAt": "",
	})
	if d2.Code != http.StatusConflict {
		t.Fatalf("stale PC dm edit status=%d, want 409; body=%s", d2.Code, d2.Body.String())
	}
	var dmConflict struct {
		Code    string        `json:"code"`
		Message store.Message `json:"message"`
	}
	if err := json.Unmarshal(d2.Body.Bytes(), &dmConflict); err != nil {
		t.Fatal(err)
	}
	if dmConflict.Code != "edit_conflict" || dmConflict.Message.Body != "phone dm edit" || dmConflict.Message.EditedAt == nil {
		t.Fatalf("unexpected DM conflict payload: %+v", dmConflict)
	}
	d3 := doPatch(aliceTok, "/api/dms/"+dm.ID+"/messages/"+dmMsg.ID, map[string]any{
		"body":             "pc resolved dm edit",
		"expectedEditedAt": dmConflict.Message.EditedAt.UTC().Format(time.RFC3339Nano),
	})
	if d3.Code != http.StatusOK {
		t.Fatalf("DM retry with newest editedAt status=%d body=%s", d3.Code, d3.Body.String())
	}
}
