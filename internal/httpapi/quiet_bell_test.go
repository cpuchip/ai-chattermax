package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cpuchip/ai-chattermax/internal/auth"
	"github.com/cpuchip/ai-chattermax/internal/db"
	"github.com/cpuchip/ai-chattermax/internal/dnd"
	"github.com/cpuchip/ai-chattermax/internal/store"
)

type spyNotifBroadcaster struct {
	mu     sync.Mutex
	notifs []store.CreatedNotification
}

func (s *spyNotifBroadcaster) BroadcastCardChanged(string, store.CardView, *store.CardView, []string) {}
func (s *spyNotifBroadcaster) BroadcastTaskChanged(string, store.TaskView)                 {}
func (s *spyNotifBroadcaster) BroadcastRoomMessage(string, store.Message, []string)        {}
func (s *spyNotifBroadcaster) SendNotification(userID string, n store.Notification) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.notifs = append(s.notifs, store.CreatedNotification{UserID: userID, Notification: n})
}

func (s *spyNotifBroadcaster) snapshot() []store.CreatedNotification {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]store.CreatedNotification, len(s.notifs))
	copy(out, s.notifs)
	return out
}

func TestQuietBellHTTPAndBroadcast(t *testing.T) {
	dsn := os.Getenv("CHATTERMAX_TEST_DSN")
	if dsn == "" {
		t.Skip("set CHATTERMAX_TEST_DSN to run quiet bell httpapi test")
	}
	ctx := context.Background()
	pool, err := db.Open(ctx, dsn)
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer pool.Close()

	files, _ := filepath.Glob("../../migrations/*.sql")
	sort.Strings(files)
	conn, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, `SELECT pg_advisory_lock(7384001)`); err != nil {
		conn.Release()
		t.Fatal(err)
	}
	for _, f := range files {
		sqlBytes, rerr := os.ReadFile(f)
		if rerr != nil {
			_, _ = conn.Exec(ctx, `SELECT pg_advisory_unlock(7384001)`)
			conn.Release()
			t.Fatal(rerr)
		}
		if _, err := conn.Exec(ctx, string(sqlBytes)); err != nil {
			_, _ = conn.Exec(ctx, `SELECT pg_advisory_unlock(7384001)`)
			conn.Release()
			t.Fatalf("migration %s: %v", filepath.Base(f), err)
		}
	}
	_, _ = conn.Exec(ctx, `SELECT pg_advisory_unlock(7384001)`)
	conn.Release()

	st := store.New(pool)
	suf := fmt.Sprintf("%d", time.Now().UnixNano())
	alice, err := st.UpsertUserBySubject(ctx, "qbh-a-"+suf, "Alice", "", "")
	if err != nil {
		t.Fatal(err)
	}
	bob, err := st.UpsertUserBySubject(ctx, "qbh-b-"+suf, "Bob", "", "")
	if err != nil {
		t.Fatal(err)
	}
	sv, err := st.CreateServer(ctx, "qbh-sv-"+suf, "QB HTTP", alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.AddServerMember(ctx, sv.ID, bob.ID, "member"); err != nil {
		t.Fatal(err)
	}
	pubRoom, err := st.CreateRoom(ctx, sv.ID, "qbh-pub-"+suf, "Pub", "public", "", alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	privRoom, err := st.CreateRoom(ctx, sv.ID, "qbh-priv-"+suf, "Priv", "private", "", alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.AddRoomMember(ctx, privRoom.ID, alice.ID, "moderator"); err != nil {
		t.Fatal(err)
	}
	cora, err := st.CreatePersona(ctx, sv.ID, alice.ID, "qbh-c-"+suf, "Cora", "", "host")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.GrantPersonaRoom(ctx, cora.ID, pubRoom.ID, alice.ID); err != nil {
		t.Fatal(err)
	}
	coraKey, err := st.MintPersonaKey(ctx, cora.ID, "qb-test")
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

	spy := &spyNotifBroadcaster{}
	authSvc := auth.NewService(st, auth.NewAuthenticator("dev", ""), "", false)
	api := New(st, "dev", dnd.New("", ""))
	api.SetCardBroadcaster(spy)
	api.SetTaskBroadcaster(spy)

	regMux := http.NewServeMux()
	api.Register(regMux)
	root := http.NewServeMux()
	root.HandleFunc("POST /api/persona/cards", api.PersonaCreateCardHandler)
	root.Handle("/", authSvc.Required(regMux))

	withCookie := func(tok string, r *http.Request) *http.Request {
		r.AddCookie(&http.Cookie{Name: "chattermax_session", Value: tok})
		return r
	}

	// GET default pref on public room.
	rec := httptest.NewRecorder()
	root.ServeHTTP(rec, withCookie(bobTok, httptest.NewRequest("GET", "/api/rooms/"+pubRoom.ID+"/notifications", nil)))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET pref status=%d body=%s", rec.Code, rec.Body.String())
	}
	var pref store.RoomNotificationPref
	if err := json.Unmarshal(rec.Body.Bytes(), &pref); err != nil {
		t.Fatal(err)
	}
	if pref.Mode != "called" || pref.RoomKind != "people" {
		t.Fatalf("unexpected default pref: %+v", pref)
	}

	// Reject "all".
	rec = httptest.NewRecorder()
	req := httptest.NewRequest("PUT", "/api/rooms/"+pubRoom.ID+"/notifications", bytes.NewBufferString(`{"mode":"all"}`))
	root.ServeHTTP(rec, withCookie(bobTok, req))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for mode=all, got %d body=%s", rec.Code, rec.Body.String())
	}

	// Private room denied to non-member Bob on GET and PUT.
	rec = httptest.NewRecorder()
	root.ServeHTTP(rec, withCookie(bobTok, httptest.NewRequest("GET", "/api/rooms/"+privRoom.ID+"/notifications", nil)))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 on private room GET, got %d", rec.Code)
	}
	rec = httptest.NewRecorder()
	req = httptest.NewRequest("PUT", "/api/rooms/"+privRoom.ID+"/notifications", bytes.NewBufferString(`{"mode":"silent"}`))
	root.ServeHTTP(rec, withCookie(bobTok, req))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 on private room PUT, got %d", rec.Code)
	}

	// Set public room silent for Bob.
	rec = httptest.NewRecorder()
	req = httptest.NewRequest("PUT", "/api/rooms/"+pubRoom.ID+"/notifications", bytes.NewBufferString(`{"mode":"silent"}`))
	root.ServeHTTP(rec, withCookie(bobTok, req))
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT silent status=%d body=%s", rec.Code, rec.Body.String())
	}

	// Persona creates decision card waiting on Bob -> live WS push has Quiet=true and zero question text.
	cardBody, _ := json.Marshal(map[string]any{
		"roomId":       pubRoom.ID,
		"title":        "SECRET_HTTP_CARD_TITLE",
		"text":         "Do not leak this question",
		"choices":      []string{"Yes", "No"},
		"waitingOnIds": []string{bob.ID},
	})
	rec = httptest.NewRecorder()
	req = httptest.NewRequest("POST", "/api/persona/cards", bytes.NewReader(cardBody))
	req.Header.Set("Authorization", "Bearer "+coraKey)
	root.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create card status=%d body=%s", rec.Code, rec.Body.String())
	}

	// Alice asks Bob to take a task while Bob is silent -> NO live WS push.
	taskBody, _ := json.Marshal(map[string]any{
		"title": "Silent task",
		"asked": map[string]string{"kind": "user", "id": bob.ID},
	})
	rec = httptest.NewRecorder()
	req = httptest.NewRequest("POST", "/api/rooms/"+pubRoom.ID+"/tasks", bytes.NewReader(taskBody))
	root.ServeHTTP(rec, withCookie(aliceTok, req))
	if rec.Code != http.StatusCreated {
		t.Fatalf("create task (silent) status=%d body=%s", rec.Code, rec.Body.String())
	}

	// Switch Bob back to called and ask him on another task -> live WS push delivered.
	rec = httptest.NewRecorder()
	req = httptest.NewRequest("PUT", "/api/rooms/"+pubRoom.ID+"/notifications", bytes.NewBufferString(`{"mode":"called"}`))
	root.ServeHTTP(rec, withCookie(bobTok, req))
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT called status=%d", rec.Code)
	}
	rec = httptest.NewRecorder()
	req = httptest.NewRequest("POST", "/api/rooms/"+pubRoom.ID+"/tasks", bytes.NewReader(taskBody))
	root.ServeHTTP(rec, withCookie(aliceTok, req))
	if rec.Code != http.StatusCreated {
		t.Fatalf("create task (called) status=%d body=%s", rec.Code, rec.Body.String())
	}

	sent := spy.snapshot()
	if len(sent) != 2 {
		t.Fatalf("expected 2 live notifications (1 quiet decision_card + 1 loud task_asked), got %d: %+v", len(sent), sent)
	}
	if sent[0].Notification.Kind != "decision_card" || !sent[0].Notification.Quiet {
		t.Fatalf("expected first live notif quiet decision_card, got %+v", sent[0])
	}
	if strings.Contains(sent[0].Notification.Snippet, "SECRET") || sent[0].Notification.Snippet != store.DecisionCardNotifBody {
		t.Fatalf("unexpected decision_card snippet: %q", sent[0].Notification.Snippet)
	}
	if sent[1].Notification.Kind != "task_asked" || sent[1].Notification.Quiet {
		t.Fatalf("expected second live notif loud task_asked, got %+v", sent[1])
	}
}
