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
	"github.com/cpuchip/ai-chattermax/internal/store"
)

func TestCardSuggestAndAgainstValidationAndRevBump(t *testing.T) {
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

	alice, err := st.UpsertUserBySubject(ctx, "against-a-"+tag, "Alice", "", "")
	if err != nil {
		t.Fatal(err)
	}
	sv, err := st.CreateServer(ctx, "against-sv-"+tag, "Harbor", alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	room, err := st.CreateRoom(ctx, sv.ID, "general-"+tag, "general", "public", "", alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	p, err := st.CreatePersona(ctx, sv.ID, alice.ID, "cora-"+tag, "Cora", "", "host")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.GrantPersonaRoom(ctx, p.ID, room.ID, alice.ID); err != nil {
		t.Fatal(err)
	}
	pKey, err := st.MintPersonaKey(ctx, p.ID, "test")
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
	pHdr := map[string]string{"Authorization": "Bearer " + pKey}
	aHdr := map[string]string{"X-Test-User": "alice", "Origin": "https://chat.example.test"}

	// 1. Suggest without against -> 400
	rec := doJSON(api.PersonaCreateCardHandler, "POST", "https://chat.example.test/api/persona/cards", "", pHdr, map[string]any{
		"roomId":       room.ID,
		"title":        "Ship tonight?",
		"choices":      []string{"Yes", "Wait"},
		"waitingOnIds": []string{alice.ID},
		"suggest":      "Yes",
	})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("suggest without against: got %d (%s), want 400", rec.Code, rec.Body.String())
	}

	// 2. Suggest naming a non-choice -> 400
	rec = doJSON(api.PersonaCreateCardHandler, "POST", "https://chat.example.test/api/persona/cards", "", pHdr, map[string]any{
		"roomId":       room.ID,
		"title":        "Ship tonight?",
		"choices":      []string{"Yes", "Wait"},
		"waitingOnIds": []string{alice.ID},
		"suggest":      "Maybe",
		"against":      "Night deploys have fewer eyes on the log.",
	})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("suggest not in choices: got %d (%s), want 400", rec.Code, rec.Body.String())
	}

	// 3. Against longer than 160 runes -> 400 (never silently truncated)
	tooLong := strings.Repeat("a", 161)
	rec = doJSON(api.PersonaCreateCardHandler, "POST", "https://chat.example.test/api/persona/cards", "", pHdr, map[string]any{
		"roomId":       room.ID,
		"title":        "Ship tonight?",
		"choices":      []string{"Yes", "Wait"},
		"waitingOnIds": []string{alice.ID},
		"against":      tooLong,
	})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("against > 160 chars: got %d (%s), want 400", rec.Code, rec.Body.String())
	}

	// 4. Multi-line against -> 400 (LF, CRLF, and Unicode line/paragraph separators)
	for _, bad := range []string{"Line one\nLine two", "Line one\rLine two", "Line one\u2028Line two", "Line one\u2029Line two", "Line one\u0085Line two"} {
		rec = doJSON(api.PersonaCreateCardHandler, "POST", "https://chat.example.test/api/persona/cards", "", pHdr, map[string]any{
			"roomId":       room.ID,
			"title":        "Ship tonight?",
			"choices":      []string{"Yes", "Wait"},
			"waitingOnIds": []string{alice.ID},
			"against":      bad,
		})
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("multiline against (%q): got %d (%s), want 400", bad, rec.Code, rec.Body.String())
		}
	}

	// 5. Against without suggest -> 201 OK
	rec = doJSON(api.PersonaCreateCardHandler, "POST", "https://chat.example.test/api/persona/cards", "", pHdr, map[string]any{
		"roomId":       room.ID,
		"title":        "Keep lanterns dim?",
		"choices":      []string{"Dim", "Bright"},
		"waitingOnIds": []string{alice.ID},
		"against":      "Dim lanterns make the chart table harder to read.",
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("against without suggest: got %d (%s), want 201", rec.Code, rec.Body.String())
	}
	var c1 store.CardView
	if err := json.Unmarshal(rec.Body.Bytes(), &c1); err != nil {
		t.Fatal(err)
	}
	if c1.Suggest != "" || c1.Against != "Dim lanterns make the chart table harder to read." {
		t.Fatalf("unexpected c1 suggest/against: %+v", c1)
	}

	// 6. Both suggest + against (exactly 160 chars) -> 201 OK
	exact160 := strings.Repeat("x", 160)
	rec = doJSON(api.PersonaCreateCardHandler, "POST", "https://chat.example.test/api/persona/cards", "", pHdr, map[string]any{
		"roomId":       room.ID,
		"title":        "Use the new sail cloth?",
		"choices":      []string{"Use new", "Keep old"},
		"waitingOnIds": []string{alice.ID},
		"suggest":      "Use new",
		"against":      exact160,
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("valid suggest+160 against: got %d (%s), want 201", rec.Code, rec.Body.String())
	}
	var c2 store.CardView
	if err := json.Unmarshal(rec.Body.Bytes(), &c2); err != nil {
		t.Fatal(err)
	}
	if c2.Rev != 1 || c2.Suggest != "Use new" || c2.Against != exact160 {
		t.Fatalf("unexpected c2: %+v", c2)
	}

	// 7. PATCH against bumps rev (1 -> 2), so answering with stale rev 1 returns 409
	updatedAgainst := "The new weave has not been tested in rain yet."
	rec = doJSON(api.PersonaUpdateCardHandler, "PATCH", "https://chat.example.test/api/persona/cards/"+c2.ID, c2.ID, pHdr, map[string]any{
		"against": updatedAgainst,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("patch against: got %d (%s), want 200", rec.Code, rec.Body.String())
	}
	var c2Updated store.CardView
	if err := json.Unmarshal(rec.Body.Bytes(), &c2Updated); err != nil {
		t.Fatal(err)
	}
	if c2Updated.Rev != 2 || c2Updated.Against != updatedAgainst {
		t.Fatalf("expected rev 2 + updated against, got %+v", c2Updated)
	}

	staleAns := doJSON(api.AnswerCardHandler, "POST", "https://chat.example.test/api/cards/"+c2.ID+"/answer", c2.ID, aHdr, map[string]any{
		"rev":    1,
		"choice": "Use new",
	})
	if staleAns.Code != http.StatusConflict {
		t.Fatalf("stale rev after against edit: got %d (%s), want 409", staleAns.Code, staleAns.Body.String())
	}

	// 8. Both GET /api/me/open and GET /api/persona/open carry suggest & against
	aliceTok, err := st.CreateSession(ctx, alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	authSvc := auth.NewService(st, auth.NewAuthenticator("dev", ""), "", false)
	meOpenReq := httptest.NewRequest("GET", "https://chat.example.test/api/me/open?server="+sv.ID, nil)
	meOpenReq.Host = "chat.example.test"
	meOpenReq.AddCookie(&http.Cookie{Name: "chattermax_session", Value: aliceTok})
	meOpenRec := httptest.NewRecorder()
	authSvc.Required(http.HandlerFunc(api.getMeOpen)).ServeHTTP(meOpenRec, meOpenReq)
	if meOpenRec.Code != http.StatusOK {
		t.Fatalf("me/open: got %d (%s), want 200", meOpenRec.Code, meOpenRec.Body.String())
	}
	var meBoard store.OpenBoard
	if err := json.Unmarshal(meOpenRec.Body.Bytes(), &meBoard); err != nil {
		t.Fatal(err)
	}
	var foundMeCard *store.CardView
	for _, it := range meBoard.WaitsForYou {
		if it.Kind == "card" && it.ID == c2.ID && it.Card != nil {
			foundMeCard = it.Card
			break
		}
	}
	if foundMeCard == nil || foundMeCard.Suggest != "Use new" || foundMeCard.Against != updatedAgainst {
		t.Fatalf("me/open missing suggest/against on c2: %+v", foundMeCard)
	}

	pOpenReq := httptest.NewRequest("GET", "https://chat.example.test/api/persona/open?server="+sv.ID, nil)
	pOpenReq.Host = "chat.example.test"
	pOpenReq.Header.Set("Authorization", "Bearer "+pKey)
	pOpenRec := httptest.NewRecorder()
	api.PersonaOpenHandler(pOpenRec, pOpenReq)
	if pOpenRec.Code != http.StatusOK {
		t.Fatalf("persona/open: got %d (%s), want 200", pOpenRec.Code, pOpenRec.Body.String())
	}
	var pBoard store.OpenBoard
	if err := json.Unmarshal(pOpenRec.Body.Bytes(), &pBoard); err != nil {
		t.Fatal(err)
	}
	var foundPCard *store.CardView
	for _, it := range append(pBoard.WaitsForYou, pBoard.Working...) {
		if it.Kind == "card" && it.ID == c2.ID && it.Card != nil {
			foundPCard = it.Card
			break
		}
	}
	if foundPCard == nil || foundPCard.Suggest != "Use new" || foundPCard.Against != updatedAgainst {
		t.Fatalf("persona/open missing suggest/against on c2: %+v", foundPCard)
	}
}
