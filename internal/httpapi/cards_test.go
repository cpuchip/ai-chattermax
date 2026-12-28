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
	"github.com/cpuchip/ai-chattermax/internal/db"
	"github.com/cpuchip/ai-chattermax/internal/store"
)

func TestCardHTTPAuthCSRFAndPendingLock(t *testing.T) {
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

	alice, err := st.UpsertUserBySubject(ctx, "hcard-a-"+tag, "Alice", "", "")
	if err != nil {
		t.Fatal(err)
	}
	bob, err := st.UpsertUserBySubject(ctx, "hcard-b-"+tag, "Bob", "", "")
	if err != nil {
		t.Fatal(err)
	}
	sv, err := st.CreateServer(ctx, "hcard-sv-"+tag, "HTTP Cards", alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.AddServerMember(ctx, sv.ID, bob.ID, "member"); err != nil {
		t.Fatal(err)
	}
	room, err := st.CreateRoom(ctx, sv.ID, "ops-"+tag, "ops", "public", "", alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	p, err := st.CreatePersona(ctx, sv.ID, alice.ID, "bot-"+tag, "Bot", "", "host")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.GrantPersonaRoom(ctx, p.ID, room.ID, alice.ID); err != nil {
		t.Fatal(err)
	}
	pKey, err := st.MintPersonaKey(ctx, p.ID, "k")
	if err != nil {
		t.Fatal(err)
	}

	api := New(st, "google", nil)
	api.SetCardUserResolver(func(r *http.Request) (store.User, bool) {
		switch r.Header.Get("X-Test-User") {
		case "alice":
			return alice, true
		case "bob":
			return bob, true
		}
		return store.User{}, false
	})

	doJSON := func(h http.HandlerFunc, method, target, pathVal string, headers map[string]string, body any) *httptest.ResponseRecorder {
		raw, _ := json.Marshal(body)
		req := httptest.NewRequest(method, target, bytes.NewReader(raw))
		req.Host = "chat.example.test"
		req.Header.Set("Content-Type", "application/json")
		if pathVal != "" {
			req.SetPathValue("id", pathVal)
		}
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		h(rec, req)
		return rec
	}

	// 1. Persona creates card via POST /api/persona/cards.
	createRec := doJSON(api.PersonaCreateCardHandler, "POST", "https://chat.example.test/api/persona/cards", "",
		map[string]string{"Authorization": "Bearer " + pKey},
		map[string]any{
			"roomId":       room.ID,
			"title":        "Go live?",
			"text":         "Line 1\nLine 2",
			"choices":      []string{"Yes", "No"},
			"waitingOnIds": []string{alice.ID},
		})
	if createRec.Code != http.StatusCreated {
		t.Fatalf("create card: %d %s", createRec.Code, createRec.Body.String())
	}
	var created store.CardView
	if err := json.Unmarshal(createRec.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}

	// 2. Persona key attempting to answer -> 403.
	pkAns := doJSON(api.AnswerCardHandler, "POST", "https://chat.example.test/api/cards/"+created.ID+"/answer", created.ID,
		map[string]string{"Authorization": "Bearer " + pKey, "Origin": "https://chat.example.test"},
		map[string]any{"rev": 1, "choice": "Yes"})
	if pkAns.Code != http.StatusForbidden {
		t.Fatalf("persona key answer: got %d want 403 (%s)", pkAns.Code, pkAns.Body.String())
	}

	// 3. lepton #7: cross-origin cookie tap in google auth mode -> 403.
	csrfAns := doJSON(api.AnswerCardHandler, "POST", "https://chat.example.test/api/cards/"+created.ID+"/answer", created.ID,
		map[string]string{"X-Test-User": "alice", "Origin": "https://evil.example"},
		map[string]any{"rev": 1, "choice": "Yes"})
	if csrfAns.Code != http.StatusForbidden {
		t.Fatalf("cross-origin tap: got %d want 403 (%s)", csrfAns.Code, csrfAns.Body.String())
	}

	// 4. Non-waiter Bob -> 403.
	bobAns := doJSON(api.AnswerCardHandler, "POST", "https://chat.example.test/api/cards/"+created.ID+"/answer", created.ID,
		map[string]string{"X-Test-User": "bob", "Origin": "https://chat.example.test"},
		map[string]any{"rev": 1, "choice": "Yes"})
	if bobAns.Code != http.StatusForbidden {
		t.Fatalf("non-waiter tap: got %d want 403 (%s)", bobAns.Code, bobAns.Body.String())
	}

	// 5. Same-origin Alice taps -> 200; agent PATCH during minute -> 409 exact message without answer leak.
	okAns := doJSON(api.AnswerCardHandler, "POST", "https://chat.example.test/api/cards/"+created.ID+"/answer", created.ID,
		map[string]string{"X-Test-User": "alice", "Origin": "https://chat.example.test"},
		map[string]any{"rev": 1, "choice": "Yes", "note": "secret note"})
	if okAns.Code != http.StatusOK {
		t.Fatalf("alice tap: got %d %s", okAns.Code, okAns.Body.String())
	}

	patchRec := doJSON(api.PersonaUpdateCardHandler, "PATCH", "https://chat.example.test/api/persona/cards/"+created.ID, created.ID,
		map[string]string{"Authorization": "Bearer " + pKey},
		map[string]any{"withdraw": true})
	if patchRec.Code != http.StatusConflict || !strings.Contains(patchRec.Body.String(), "somebody is answering right now, try again in a minute") || strings.Contains(patchRec.Body.String(), "secret note") {
		t.Fatalf("patch during minute: got %d %s", patchRec.Code, patchRec.Body.String())
	}

	// 6. Stale rev test on a fresh card -> 409 returning current card.
	c2Rec := doJSON(api.PersonaCreateCardHandler, "POST", "https://chat.example.test/api/persona/cards", "",
		map[string]string{"Authorization": "Bearer " + pKey},
		map[string]any{"roomId": room.ID, "title": "Stale test", "choices": []string{"Ok"}, "waitingOnIds": []string{alice.ID}})
	var c2 store.CardView
	_ = json.Unmarshal(c2Rec.Body.Bytes(), &c2)
	_ = doJSON(api.PersonaUpdateCardHandler, "PATCH", "https://chat.example.test/api/persona/cards/"+c2.ID, c2.ID,
		map[string]string{"Authorization": "Bearer " + pKey},
		map[string]any{"title": "Stale test v2"})
	staleRec := doJSON(api.AnswerCardHandler, "POST", "https://chat.example.test/api/cards/"+c2.ID+"/answer", c2.ID,
		map[string]string{"X-Test-User": "alice", "Origin": "https://chat.example.test"},
		map[string]any{"rev": 1, "choice": "Ok"})
	if staleRec.Code != http.StatusConflict || !strings.Contains(staleRec.Body.String(), "Stale test v2") {
		t.Fatalf("stale rev response: got %d %s", staleRec.Code, staleRec.Body.String())
	}

	// 7. lepton T646 #4: ?key= in query string MUST be refused (401) on new agent routes.
	qReq := httptest.NewRequest("GET", "https://chat.example.test/api/persona/cards?key="+pKey, nil)
	qRec := httptest.NewRecorder()
	api.PersonaListCardsHandler(qRec, qReq)
	if qRec.Code != http.StatusUnauthorized {
		t.Fatalf("query ?key= on /api/persona/cards: got %d want 401", qRec.Code)
	}

	// 8. Invalid card id returns 404 (not 500).
	badReq := httptest.NewRequest("GET", "https://chat.example.test/api/persona/cards/nonsense", nil)
	badReq.SetPathValue("id", "nonsense")
	badReq.Header.Set("Authorization", "Bearer "+pKey)
	badRec := httptest.NewRecorder()
	api.PersonaGetCardHandler(badRec, badReq)
	if badRec.Code != http.StatusNotFound {
		t.Fatalf("invalid card id: got %d want 404 (%s)", badRec.Code, badRec.Body.String())
	}
}
