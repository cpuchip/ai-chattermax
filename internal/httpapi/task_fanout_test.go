package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"testing"
	"time"

	static "github.com/cpuchip/ai-chattermax"
	"github.com/cpuchip/ai-chattermax/internal/auth"
	"github.com/cpuchip/ai-chattermax/internal/db"
	"github.com/cpuchip/ai-chattermax/internal/store"
)

type spyTaskFanoutBroadcaster struct {
	calls []struct {
		roomID string
		task   store.TaskView
		extras []string
	}
}

func (s *spyTaskFanoutBroadcaster) BroadcastTaskChanged(roomID string, task store.TaskView, extraHumanUserIDs []string) {
	cp := append([]string(nil), extraHumanUserIDs...)
	s.calls = append(s.calls, struct {
		roomID string
		task   store.TaskView
		extras []string
	}{roomID: roomID, task: task, extras: cp})
}
func (s *spyTaskFanoutBroadcaster) BroadcastRoomMessage(string, store.Message, []string) {}
func (s *spyTaskFanoutBroadcaster) SendNotification(string, store.Notification)          {}

func TestTaskBroadcastFanoutEnforcesRoomAccess(t *testing.T) {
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

	alice, err := st.UpsertUserBySubject(ctx, "f4-a-"+tag, "Alice", "", "")
	if err != nil {
		t.Fatalf("alice: %v", err)
	}
	bob, err := st.UpsertUserBySubject(ctx, "f4-b-"+tag, "Bob", "", "")
	if err != nil {
		t.Fatalf("bob: %v", err)
	}
	cora, err := st.UpsertUserBySubject(ctx, "f4-c-"+tag, "Cora", "", "")
	if err != nil {
		t.Fatalf("cora: %v", err)
	}
	sv, err := st.CreateServer(ctx, "f4-srv-"+tag, "F4 Ship", alice.ID)
	if err != nil {
		t.Fatalf("server: %v", err)
	}
	if err := st.AddServerMember(ctx, sv.ID, bob.ID, "member"); err != nil {
		t.Fatalf("add bob: %v", err)
	}
	if err := st.AddServerMember(ctx, sv.ID, cora.ID, "member"); err != nil {
		t.Fatalf("add cora: %v", err)
	}
	pubRoom, err := st.CreateRoom(ctx, sv.ID, "ops-"+tag, "ops", "public", "", alice.ID)
	if err != nil {
		t.Fatalf("pub room: %v", err)
	}
	privRoom, err := st.CreateRoom(ctx, sv.ID, "secret-"+tag, "secret", "private", "", alice.ID)
	if err != nil {
		t.Fatalf("priv room: %v", err)
	}
	if err := st.AddRoomMember(ctx, privRoom.ID, alice.ID, "member"); err != nil {
		t.Fatalf("add alice priv: %v", err)
	}
	if err := st.AddRoomMember(ctx, privRoom.ID, bob.ID, "member"); err != nil {
		t.Fatalf("add bob priv: %v", err)
	}

	aliceTok, err := st.CreateSession(ctx, alice.ID)
	if err != nil {
		t.Fatalf("alice session: %v", err)
	}
	authSvc := auth.NewService(st, auth.NewAuthenticator("dev", ""), "", false)
	api := New(st, "dev", nil)
	api.SetCardUserResolver(authSvc.UserFromRequest)
	spy := &spyTaskFanoutBroadcaster{}
	api.SetTaskBroadcaster(spy)
	protected := http.NewServeMux()
	api.Register(protected)
	handler := authSvc.Required(protected)

	aliceCookie := &http.Cookie{Name: "chattermax_session", Value: aliceTok}

	postTask := func(roomID, title string) store.TaskView {
		body, _ := json.Marshal(map[string]any{"title": title})
		req := httptest.NewRequest(http.MethodPost, "/api/rooms/"+roomID+"/tasks", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.AddCookie(aliceCookie)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusCreated {
			t.Fatalf("POST task %s status=%d body=%s", title, rec.Code, rec.Body.String())
		}
		var tv store.TaskView
		if err := json.Unmarshal(rec.Body.Bytes(), &tv); err != nil {
			t.Fatalf("decode task: %v", err)
		}
		return tv
	}

	// 1. Public room: all three server members (Alice, Bob, Cora) receive fanout.
	pubTask := postTask(pubRoom.ID, "Public hull check")
	if len(spy.calls) != 1 {
		t.Fatalf("expected 1 broadcast, got %d", len(spy.calls))
	}
	for _, uid := range []string{alice.ID, bob.ID, cora.ID} {
		if !slices.Contains(spy.calls[0].extras, uid) {
			t.Fatalf("public room fanout missing user %s: got %v", uid, spy.calls[0].extras)
		}
	}

	// 2. Delete public task: also fans out to Alice, Bob, Cora.
	delReq := httptest.NewRequest(http.MethodDelete, "/api/tasks/"+pubTask.ID, nil)
	delReq.AddCookie(aliceCookie)
	delRec := httptest.NewRecorder()
	handler.ServeHTTP(delRec, delReq)
	if delRec.Code != http.StatusOK {
		t.Fatalf("DELETE task status=%d body=%s", delRec.Code, delRec.Body.String())
	}
	if len(spy.calls) != 2 || !slices.Contains(spy.calls[1].extras, alice.ID) {
		t.Fatalf("delete task broadcast missing alice fanout: %+v", spy.calls)
	}

	// 3. Private room: ONLY Alice and Bob receive fanout; Cora (not a member) is EXCLUDED!
	privTask := postTask(privRoom.ID, "Private engine repair")
	if len(spy.calls) != 3 {
		t.Fatalf("expected 3 broadcasts, got %d", len(spy.calls))
	}
	privExtras := spy.calls[2].extras
	if !slices.Contains(privExtras, alice.ID) || !slices.Contains(privExtras, bob.ID) {
		t.Fatalf("private room fanout missing alice or bob: %v", privExtras)
	}
	if slices.Contains(privExtras, cora.ID) {
		t.Fatalf("SECURITY: private room task fanout leaked to non-member Cora: %v", privExtras)
	}

	// 4. After removing Bob from private room, subsequent task update MUST NOT include Bob!
	if _, err := st.RemovePrivateRoomMember(ctx, privRoom.ID, alice.ID, bob.ID); err != nil {
		t.Fatalf("remove bob: %v", err)
	}
	delPrivReq := httptest.NewRequest(http.MethodDelete, "/api/tasks/"+privTask.ID, nil)
	delPrivReq.AddCookie(aliceCookie)
	delPrivRec := httptest.NewRecorder()
	handler.ServeHTTP(delPrivRec, delPrivReq)
	if delPrivRec.Code != http.StatusOK {
		t.Fatalf("DELETE priv task status=%d body=%s", delPrivRec.Code, delPrivRec.Body.String())
	}
	afterRemovalExtras := spy.calls[3].extras
	if !slices.Contains(afterRemovalExtras, alice.ID) {
		t.Fatalf("private room fanout after bob removal missing alice: %v", afterRemovalExtras)
	}
	if slices.Contains(afterRemovalExtras, bob.ID) || slices.Contains(afterRemovalExtras, cora.ID) {
		t.Fatalf("SECURITY: private room task fanout leaked to removed/non-member: %v", afterRemovalExtras)
	}
}
