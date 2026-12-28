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
	"github.com/cpuchip/ai-chattermax/internal/db"
	"github.com/cpuchip/ai-chattermax/internal/store"
)

func TestCardR12HTTP409IncludesCardAndUndoRev(t *testing.T) {
	dsn := os.Getenv("CHATTERMAX_TEST_DSN")
	if dsn == "" {
		t.Skip("CHATTERMAX_TEST_DSN not set")
	}
	ctx := context.Background()
	pool, err := db.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if err := db.Migrate(ctx, pool, static.Migrations); err != nil {
		t.Fatal(err)
	}
	st := store.New(pool)
	tag := fmt.Sprintf("%d", time.Now().UnixNano())
	alice, err := st.UpsertUserBySubject(ctx, "r12h-a-"+tag, "Alice", "", "")
	if err != nil {
		t.Fatal(err)
	}
	sv, err := st.CreateServer(ctx, "r12h-sv-"+tag, "R12 HTTP", alice.ID)
	if err != nil {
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
		if r.Header.Get("X-Test-User") == "alice" {
			return alice, true
		}
		return store.User{}, false
	})

	do := func(h http.HandlerFunc, method, target, id string, hdr map[string]string, body any) *httptest.ResponseRecorder {
		var buf *bytes.Reader
		if body != nil {
			raw, _ := json.Marshal(body)
			buf = bytes.NewReader(raw)
		} else {
			buf = bytes.NewReader(nil)
		}
		req := httptest.NewRequest(method, target, buf)
		req.Host = "chat.example.test"
		req.Header.Set("Content-Type", "application/json")
		if id != "" {
			req.SetPathValue("id", id)
		}
		for k, v := range hdr {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		h(rec, req)
		return rec
	}

	assertHasCard409 := func(label string, rec *httptest.ResponseRecorder) {
		t.Helper()
		if rec.Code != http.StatusConflict {
			t.Fatalf("%s: got %d want 409 (%s)", label, rec.Code, rec.Body.String())
		}
		var body struct {
			Error string          `json:"error"`
			Card  *store.CardView `json:"card"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || body.Card == nil || body.Card.ID == "" {
			t.Fatalf("%s: 409 body missing card: %s", label, rec.Body.String())
		}
	}

	cRec := do(api.PersonaCreateCardHandler, "POST", "https://chat.example.test/api/persona/cards", "",
		map[string]string{"Authorization": "Bearer " + pKey},
		map[string]any{"roomId": room.ID, "title": "R12 Q", "choices": []string{"Yes"}, "waitingOn": []string{"Alice"}})
	var card store.CardView
	_ = json.Unmarshal(cRec.Body.Bytes(), &card)

	// No answer yet -> undo 409 includes card.
	assertHasCard409("undo no-answer", do(api.UndoCardAnswerHandler, "DELETE", "https://chat.example.test/api/cards/"+card.ID+"/answer", card.ID,
		map[string]string{"X-Test-User": "alice", "Origin": "https://chat.example.test"}, map[string]any{"version": 1}))

	// Own words answer without choice -> 200.
	ansRec := do(api.AnswerCardHandler, "POST", "https://chat.example.test/api/cards/"+card.ID+"/answer", card.ID,
		map[string]string{"X-Test-User": "alice", "Origin": "https://chat.example.test"},
		map[string]any{"rev": 1, "choice": "", "note": "wait until tomorrow"})
	if ansRec.Code != http.StatusOK {
		t.Fatalf("own words answer: %d %s", ansRec.Code, ansRec.Body.String())
	}

	// Undo with stale version -> 409 includes card.
	assertHasCard409("undo stale version", do(api.UndoCardAnswerHandler, "DELETE", "https://chat.example.test/api/cards/"+card.ID+"/answer?version=9", card.ID,
		map[string]string{"X-Test-User": "alice", "Origin": "https://chat.example.test"}, nil))

	// Withdraw another card -> undo 409 includes card; answer 409 includes card.
	c2Rec := do(api.PersonaCreateCardHandler, "POST", "https://chat.example.test/api/persona/cards", "",
		map[string]string{"Authorization": "Bearer " + pKey},
		map[string]any{"roomId": room.ID, "title": "R12 W", "choices": []string{"Yes"}, "waitingOn": []string{"Alice"}})
	var c2 store.CardView
	_ = json.Unmarshal(c2Rec.Body.Bytes(), &c2)
	_ = do(api.PersonaUpdateCardHandler, "PATCH", "https://chat.example.test/api/persona/cards/"+c2.ID, c2.ID,
		map[string]string{"Authorization": "Bearer " + pKey}, map[string]any{"withdraw": true})
	assertHasCard409("undo withdrawn", do(api.UndoCardAnswerHandler, "DELETE", "https://chat.example.test/api/cards/"+c2.ID+"/answer", c2.ID,
		map[string]string{"X-Test-User": "alice", "Origin": "https://chat.example.test"}, map[string]any{"rev": 2}))
	assertHasCard409("answer withdrawn", do(api.AnswerCardHandler, "POST", "https://chat.example.test/api/cards/"+c2.ID+"/answer", c2.ID,
		map[string]string{"X-Test-User": "alice", "Origin": "https://chat.example.test"}, map[string]any{"rev": 2, "choice": "Yes"}))
}
