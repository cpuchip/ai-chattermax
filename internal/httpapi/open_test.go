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
	"testing"
	"time"

	"github.com/cpuchip/ai-chattermax/internal/auth"
	"github.com/cpuchip/ai-chattermax/internal/db"
	"github.com/cpuchip/ai-chattermax/internal/dnd"
	"github.com/cpuchip/ai-chattermax/internal/store"
)

func TestOpenHTTPUserAndPersona(t *testing.T) {
	dsn := os.Getenv("CHATTERMAX_TEST_DSN")
	if dsn == "" {
		t.Skip("set CHATTERMAX_TEST_DSN to run open httpapi test")
	}
	ctx := context.Background()
	pool, err := db.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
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
	alice, _ := st.UpsertUserBySubject(ctx, "oh-a-"+suf, "Alice", "", "")
	bob, _ := st.UpsertUserBySubject(ctx, "oh-b-"+suf, "Bob", "", "")
	sv, _ := st.CreateServer(ctx, "oh-sv-"+suf, "Open HTTP", alice.ID)
	_ = st.AddServerMember(ctx, sv.ID, bob.ID, "member")
	priv, _ := st.CreateRoom(ctx, sv.ID, "oh-priv-"+suf, "Priv", "private", "", alice.ID)
	_ = st.AddRoomMember(ctx, priv.ID, alice.ID, "moderator")
	pub, _ := st.CreateRoom(ctx, sv.ID, "oh-pub-"+suf, "Pub", "public", "", alice.ID)
	cora, _ := st.CreatePersona(ctx, sv.ID, alice.ID, "oh-c-"+suf, "Cora", "", "host")
	_ = st.GrantPersonaRoom(ctx, cora.ID, pub.ID, alice.ID)
	coraKey, _ := st.MintPersonaKey(ctx, cora.ID, "oh-key")

	card, _, err := st.CreateCard(ctx, cora, store.CreateCardInput{
		RoomID:       pub.ID,
		Title:        "Ship it?",
		Choices:      []string{"Yes", "Wait"},
		WaitingOnIDs: []string{alice.ID},
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = st.CreateTask(ctx, store.UserTaskActor(alice), store.CreateTaskInput{
		RoomID: priv.ID,
		Title:  "Private task",
	})
	if err != nil {
		t.Fatal(err)
	}

	aliceTok, _ := st.CreateSession(ctx, alice.ID)
	bobTok, _ := st.CreateSession(ctx, bob.ID)

	authSvc := auth.NewService(st, auth.NewAuthenticator("dev", ""), "", false)
	api := New(st, "dev", dnd.New("", ""))
	api.SetCardUserResolver(authSvc.UserFromRequest)

	regMux := http.NewServeMux()
	api.Register(regMux)
	root := http.NewServeMux()
	root.HandleFunc("GET /api/persona/open", api.PersonaOpenHandler)
	root.HandleFunc("POST /api/cards/{id}/answer", api.AnswerCardHandler)
	root.HandleFunc("DELETE /api/cards/{id}/answer", api.UndoCardAnswerHandler)
	root.Handle("/", authSvc.Required(regMux))

	withCookie := func(tok string, r *http.Request) *http.Request {
		r.AddCookie(&http.Cookie{Name: "chattermax_session", Value: tok})
		return r
	}

	// Signed-out GET /api/me/open -> 401.
	rec := httptest.NewRecorder()
	root.ServeHTTP(rec, httptest.NewRequest("GET", "/api/me/open", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 signed out, got %d", rec.Code)
	}

	// Alice sees the card waiting AND the goal-less private task under WaitsForYou;
	// Bob sees card under working and zero private task.
	rec = httptest.NewRecorder()
	root.ServeHTTP(rec, withCookie(aliceTok, httptest.NewRequest("GET", "/api/me/open?server="+sv.ID, nil)))
	if rec.Code != http.StatusOK {
		t.Fatalf("alice open status=%d body=%s", rec.Code, rec.Body.String())
	}
	var aliceBoard store.OpenBoard
	if err := json.Unmarshal(rec.Body.Bytes(), &aliceBoard); err != nil {
		t.Fatal(err)
	}
	if aliceBoard.WaitingCount != 2 || len(aliceBoard.WaitsForYou) != 2 || len(aliceBoard.Working) != 0 {
		t.Fatalf("unexpected alice board: %+v", aliceBoard)
	}

	rec = httptest.NewRecorder()
	root.ServeHTTP(rec, withCookie(bobTok, httptest.NewRequest("GET", "/api/me/open?server="+sv.ID, nil)))
	if rec.Code != http.StatusOK {
		t.Fatalf("bob open status=%d", rec.Code)
	}
	var bobBoard store.OpenBoard
	_ = json.Unmarshal(rec.Body.Bytes(), &bobBoard)
	if bobBoard.WaitingCount != 0 || len(bobBoard.WaitsForYou) != 0 || len(bobBoard.Working) != 1 {
		t.Fatalf("unexpected bob board (must not see priv task): %+v", bobBoard)
	}

	// Alice answers card via existing POST /api/cards/{id}/answer -> card becomes pendingUndo (0 badge),
	// while goal-less Private task still waits for Alice's goal (waitingCount=1).
	ansBody, _ := json.Marshal(map[string]any{"rev": card.Rev, "choice": "Yes", "note": "go"})
	rec = httptest.NewRecorder()
	root.ServeHTTP(rec, withCookie(aliceTok, httptest.NewRequest("POST", "/api/cards/"+card.ID+"/answer", bytes.NewReader(ansBody))))
	if rec.Code != http.StatusOK {
		t.Fatalf("answer status=%d body=%s", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	root.ServeHTTP(rec, withCookie(aliceTok, httptest.NewRequest("GET", "/api/me/open?server="+sv.ID, nil)))
	_ = json.Unmarshal(rec.Body.Bytes(), &aliceBoard)
	if aliceBoard.WaitingCount != 1 || !aliceBoard.WaitsForYou[0].PendingUndo {
		t.Fatalf("expected pendingUndo and waitingCount=1 (goal-less task still waits), got %+v", aliceBoard)
	}

	// Persona read-only GET /api/persona/open: rejects missing key, hides pending answer & ungranted privRoom.
	rec = httptest.NewRecorder()
	root.ServeHTTP(rec, httptest.NewRequest("GET", "/api/persona/open", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for persona open without key, got %d", rec.Code)
	}
	rec = httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/api/persona/open?server="+sv.ID, nil)
	req.Header.Set("Authorization", "Bearer "+coraKey)
	root.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("persona open status=%d body=%s", rec.Code, rec.Body.String())
	}
	var pBoard store.OpenBoard
	_ = json.Unmarshal(rec.Body.Bytes(), &pBoard)
	if len(pBoard.Working) != 1 || pBoard.Working[0].Card == nil || len(pBoard.Working[0].Card.Answers) != 0 {
		t.Fatalf("persona must only see pub card with hidden pending answer, got %+v", pBoard)
	}
}
