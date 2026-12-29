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
	"testing"
	"time"

	"github.com/cpuchip/ai-chattermax/internal/auth"
	"github.com/cpuchip/ai-chattermax/internal/db"
	"github.com/cpuchip/ai-chattermax/internal/dnd"
	"github.com/cpuchip/ai-chattermax/internal/gateway"
	"github.com/cpuchip/ai-chattermax/internal/store"
)

func TestCardAnswerLiveSyncAcrossDevices(t *testing.T) {
	dsn := os.Getenv("CHATTERMAX_TEST_DSN")
	if dsn == "" {
		t.Skip("set CHATTERMAX_TEST_DSN to run cross-device card sync test")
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
		t.Fatalf("acquire: %v", err)
	}
	if _, err := conn.Exec(ctx, `SELECT pg_advisory_lock(7384001)`); err != nil {
		conn.Release()
		t.Fatalf("lock: %v", err)
	}
	for _, f := range files {
		sqlBytes, rerr := os.ReadFile(f)
		if rerr != nil {
			_, _ = conn.Exec(ctx, `SELECT pg_advisory_unlock(7384001)`)
			conn.Release()
			t.Fatalf("read %s: %v", f, rerr)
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
	alice, err := st.UpsertUserBySubject(ctx, "cs-alice-"+suf, "Alice", "", "")
	if err != nil {
		t.Fatal(err)
	}
	sv1, err := st.CreateServer(ctx, "cs-sv1-"+suf, "Server One", alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	sv2, err := st.CreateServer(ctx, "cs-sv2-"+suf, "Server Two", alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	rm1, err := st.CreateRoom(ctx, sv1.ID, "cs-r1-"+suf, "room-one", "public", "", alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	rm2, err := st.CreateRoom(ctx, sv2.ID, "cs-r2-"+suf, "room-two", "public", "", alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	helper, err := st.CreatePersona(ctx, sv1.ID, alice.ID, "cs-helper-"+suf, "Helper", "", "host")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.GrantPersonaRoom(ctx, helper.ID, rm1.ID, alice.ID); err != nil {
		t.Fatal(err)
	}
	helperKey, err := st.MintPersonaKey(ctx, helper.ID, "cs-key")
	if err != nil {
		t.Fatal(err)
	}
	aliceTok, err := st.CreateSession(ctx, alice.ID)
	if err != nil {
		t.Fatal(err)
	}

	hub := gateway.NewHub()
	authSvc := auth.NewService(st, auth.NewAuthenticator("dev", ""), "", false)
	api := New(st, "dev", dnd.New("", ""))
	api.SetAccessSyncer(hub)
	api.SetCardBroadcaster(hub)
	api.SetTaskBroadcaster(hub)
	api.SetCardUserResolver(authSvc.UserFromRequest)

	regMux := http.NewServeMux()
	api.Register(regMux)
	root := http.NewServeMux()
	root.Handle("/gateway", gateway.NewHandler(hub, st, authSvc.UserFromRequest, dnd.New("", "")))
	root.HandleFunc("POST /api/persona/cards", api.PersonaCreateCardHandler)
	root.HandleFunc("POST /api/cards/{id}/answer", api.AnswerCardHandler)
	root.HandleFunc("DELETE /api/cards/{id}/answer", api.UndoCardAnswerHandler)
	root.Handle("/", authSvc.Required(regMux))

	ts := httptest.NewServer(root)
	defer ts.Close()
	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") + "/gateway"

	// Computer sits on Server Two (room2) — NOT subscribed to room1.
	wsComputer := dialTestWS(t, wsURL, &http.Cookie{Name: "chattermax_session", Value: aliceTok})
	readFrameMatching(t, wsComputer, 3*time.Second, func(f map[string]any) bool { return f["type"] == "ready" })
	_ = wsComputer.WriteJSON(map[string]any{"type": "subscribe", "channels": []string{rm2.ID}})
	readFrameMatching(t, wsComputer, 3*time.Second, func(f map[string]any) bool { return f["type"] == "history" && f["channel"] == rm2.ID })

	// Helper creates a question card for Alice in Server One / room1.
	cardBody, _ := json.Marshal(map[string]any{
		"roomId":       rm1.ID,
		"kind":         "question",
		"title":        "Pick color",
		"text":         "Which color?",
		"choices":      []string{"Blue", "Green"},
		"waitingOnIds": []string{alice.ID},
	})
	creq, _ := http.NewRequest("POST", ts.URL+"/api/persona/cards", bytes.NewReader(cardBody))
	creq.Header.Set("Content-Type", "application/json")
	creq.Header.Set("Authorization", "Bearer "+helperKey)
	cresp, err := http.DefaultClient.Do(creq)
	if err != nil {
		t.Fatal(err)
	}
	defer cresp.Body.Close()
	if cresp.StatusCode != 201 {
		t.Fatalf("create card status=%d, want 201", cresp.StatusCode)
	}
	var created store.CardView
	if err := json.NewDecoder(cresp.Body).Decode(&created); err != nil {
		t.Fatal(err)
	}

	// Phone answers the card in room1.
	ansBody, _ := json.Marshal(map[string]any{"rev": created.Rev, "choice": "Blue", "note": "from phone"})
	areq, _ := http.NewRequest("POST", ts.URL+"/api/cards/"+created.ID+"/answer", bytes.NewReader(ansBody))
	areq.Header.Set("Content-Type", "application/json")
	areq.AddCookie(&http.Cookie{Name: "chattermax_session", Value: aliceTok})
	aresp, err := http.DefaultClient.Do(areq)
	if err != nil {
		t.Fatal(err)
	}
	aresp.Body.Close()
	if aresp.StatusCode != 200 {
		t.Fatalf("phone answer status=%d, want 200", aresp.StatusCode)
	}

	// Computer (on Server Two / room2) MUST receive live card.changed with Alice's answer.
	frame := readFrameMatching(t, wsComputer, 3*time.Second, func(f map[string]any) bool {
		if f["type"] != "card.changed" {
			return false
		}
		card, _ := f["card"].(map[string]any)
		if card == nil || card["id"] != created.ID {
			return false
		}
		answers, _ := card["answers"].([]any)
		return len(answers) == 1
	})
	cardMap := frame["card"].(map[string]any)
	ans0 := cardMap["answers"].([]any)[0].(map[string]any)
	if ans0["choice"] != "Blue" || ans0["note"] != "from phone" {
		t.Fatalf("unexpected live synced answer: %+v", ans0)
	}

	// Phone undoes the answer (with seenAnswerAt) -> Computer MUST receive live card.changed with empty answers.
	ureq, _ := http.NewRequest("DELETE", ts.URL+"/api/cards/"+created.ID+"/answer?rev="+fmt.Sprint(created.Rev)+"&seenAnswerAt="+fmt.Sprint(ans0["at"]), nil)
	ureq.AddCookie(&http.Cookie{Name: "chattermax_session", Value: aliceTok})
	uresp, err := http.DefaultClient.Do(ureq)
	if err != nil {
		t.Fatal(err)
	}
	uresp.Body.Close()
	if uresp.StatusCode != 200 {
		t.Fatalf("phone undo status=%d, want 200", uresp.StatusCode)
	}
	readFrameMatching(t, wsComputer, 3*time.Second, func(f map[string]any) bool {
		if f["type"] != "card.changed" {
			return false
		}
		card, _ := f["card"].(map[string]any)
		if card == nil || card["id"] != created.ID {
			return false
		}
		answers, _ := card["answers"].([]any)
		return card["state"] == "open" && len(answers) == 0
	})
}

func TestCardStaleAnswerAndUndoRefused409(t *testing.T) {
	dsn := os.Getenv("CHATTERMAX_TEST_DSN")
	if dsn == "" {
		t.Skip("set CHATTERMAX_TEST_DSN to run stale card answer conflict test")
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
		t.Fatalf("acquire: %v", err)
	}
	if _, err := conn.Exec(ctx, `SELECT pg_advisory_lock(7384001)`); err != nil {
		conn.Release()
		t.Fatalf("lock: %v", err)
	}
	for _, f := range files {
		sqlBytes, rerr := os.ReadFile(f)
		if rerr != nil {
			_, _ = conn.Exec(ctx, `SELECT pg_advisory_unlock(7384001)`)
			conn.Release()
			t.Fatalf("read %s: %v", f, rerr)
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
	alice, err := st.UpsertUserBySubject(ctx, "cf-alice-"+suf, "Alice", "", "")
	if err != nil {
		t.Fatal(err)
	}
	sv, err := st.CreateServer(ctx, "cf-sv-"+suf, "Conflict Server", alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	rm, err := st.CreateRoom(ctx, sv.ID, "cf-rm-"+suf, "general", "public", "", alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	helper, err := st.CreatePersona(ctx, sv.ID, alice.ID, "cf-helper-"+suf, "Helper", "", "host")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.GrantPersonaRoom(ctx, helper.ID, rm.ID, alice.ID); err != nil {
		t.Fatal(err)
	}
	helperKey, err := st.MintPersonaKey(ctx, helper.ID, "cf-key")
	if err != nil {
		t.Fatal(err)
	}
	aliceTok, err := st.CreateSession(ctx, alice.ID)
	if err != nil {
		t.Fatal(err)
	}

	authSvc := auth.NewService(st, auth.NewAuthenticator("dev", ""), "", false)
	api := New(st, "dev", dnd.New("", ""))
	api.SetCardUserResolver(authSvc.UserFromRequest)

	regMux := http.NewServeMux()
	api.Register(regMux)
	root := http.NewServeMux()
	root.HandleFunc("POST /api/persona/cards", api.PersonaCreateCardHandler)
	root.HandleFunc("POST /api/cards/{id}/answer", api.AnswerCardHandler)
	root.HandleFunc("DELETE /api/cards/{id}/answer", api.UndoCardAnswerHandler)
	root.Handle("/", authSvc.Required(regMux))

	ts := httptest.NewServer(root)
	defer ts.Close()

	// Create card
	cardBody, _ := json.Marshal(map[string]any{
		"roomId":       rm.ID,
		"kind":         "question",
		"title":        "Deploy window?",
		"text":         "Pick a time",
		"choices":      []string{"Morning", "Evening"},
		"waitingOnIds": []string{alice.ID},
	})
	creq, _ := http.NewRequest("POST", ts.URL+"/api/persona/cards", bytes.NewReader(cardBody))
	creq.Header.Set("Content-Type", "application/json")
	creq.Header.Set("Authorization", "Bearer "+helperKey)
	cresp, err := http.DefaultClient.Do(creq)
	if err != nil {
		t.Fatal(err)
	}
	var created store.CardView
	_ = json.NewDecoder(cresp.Body).Decode(&created)
	cresp.Body.Close()

	postAnswer := func(payload map[string]any) (int, map[string]any) {
		b, _ := json.Marshal(payload)
		req, _ := http.NewRequest("POST", ts.URL+"/api/cards/"+created.ID+"/answer", bytes.NewReader(b))
		req.Header.Set("Content-Type", "application/json")
		req.AddCookie(&http.Cookie{Name: "chattermax_session", Value: aliceTok})
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&out)
		return resp.StatusCode, out
	}

	deleteUndo := func(query string) (int, map[string]any) {
		req, _ := http.NewRequest("DELETE", ts.URL+"/api/cards/"+created.ID+"/answer"+query, nil)
		req.AddCookie(&http.Cookie{Name: "chattermax_session", Value: aliceTok})
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&out)
		return resp.StatusCode, out
	}

	// (a) Old open page WITHOUT seenAnswerAt gives FIRST answer -> 200 OK.
	code, firstBody := postAnswer(map[string]any{"rev": created.Rev, "choice": "Morning", "note": "phone note"})
	if code != 200 {
		t.Fatalf("first answer without seenAnswerAt = %d, want 200 (body=%v)", code, firstBody)
	}
	firstAns := firstBody["answers"].([]any)[0].(map[string]any)
	firstAt := fmt.Sprint(firstAns["at"])
	if firstAt == "" {
		t.Fatalf("expected non-empty answer at timestamp, got %+v", firstAns)
	}

	// (b) Old open page WITHOUT seenAnswerAt tries to replace existing answer -> 409 Conflict!
	code, cBody := postAnswer(map[string]any{"rev": created.Rev, "choice": "Evening", "note": "old page overwrite"})
	if code != 409 || cBody["code"] != "answer_changed" {
		t.Fatalf("old page replacing existing answer = (%d, %v), want (409, code=answer_changed)", code, cBody)
	}

	// (c) New stale page WITH seenAnswerAt="" tries to replace -> 409 Conflict, phone note preserved!
	code, cBody2 := postAnswer(map[string]any{"rev": created.Rev, "choice": "Evening", "note": "stale overwrite", "seenAnswerAt": ""})
	if code != 409 || cBody2["code"] != "answer_changed" {
		t.Fatalf("stale page (seenAnswerAt='') = (%d, %v), want (409, code=answer_changed)", code, cBody2)
	}
	freshFrom409 := cBody2["card"].(map[string]any)["answers"].([]any)[0].(map[string]any)
	if freshFrom409["choice"] != "Morning" || freshFrom409["note"] != "phone note" {
		t.Fatalf("phone answer/note must stay intact after 409, got %+v", freshFrom409)
	}

	// (d) Deliberate Change WITH matching seenAnswerAt -> 200 OK, updates to Evening with distinct newer at!
	code, changedBody := postAnswer(map[string]any{"rev": created.Rev, "choice": "Evening", "note": "deliberate change", "seenAnswerAt": firstAt})
	if code != 200 {
		t.Fatalf("deliberate change with matching seenAnswerAt = %d, want 200 (body=%v)", code, changedBody)
	}
	secondAns := changedBody["answers"].([]any)[0].(map[string]any)
	secondAt := fmt.Sprint(secondAns["at"])
	if secondAns["choice"] != "Evening" || secondAns["note"] != "deliberate change" || secondAt == firstAt {
		t.Fatalf("unexpected changed answer: %+v (firstAt=%s)", secondAns, firstAt)
	}

	// (e) Stale Undo WITH old firstAt -> 409 Conflict, Evening answer preserved!
	code, undoConflict := deleteUndo("?rev=" + fmt.Sprint(created.Rev) + "&seenAnswerAt=" + firstAt)
	if code != 409 || undoConflict["code"] != "answer_changed" {
		t.Fatalf("stale undo with old seenAnswerAt = (%d, %v), want (409, code=answer_changed)", code, undoConflict)
	}
	stillEvening := undoConflict["card"].(map[string]any)["answers"].([]any)[0].(map[string]any)
	if stillEvening["choice"] != "Evening" || stillEvening["note"] != "deliberate change" {
		t.Fatalf("Evening answer must survive stale undo 409, got %+v", stillEvening)
	}

	// (f) Fresh Undo WITH newest secondAt -> 200 OK!
	code, undoOK := deleteUndo("?rev=" + fmt.Sprint(created.Rev) + "&seenAnswerAt=" + secondAt)
	if code != 200 {
		t.Fatalf("fresh undo with matching seenAnswerAt = %d, want 200 (body=%v)", code, undoOK)
	}
	if ansList, _ := undoOK["answers"].([]any); len(ansList) != 0 {
		t.Fatalf("expected empty answers after fresh undo, got %+v", ansList)
	}
}

func TestOldPageUndoWithoutSeenAnswerAtRefused409(t *testing.T) {
	ctx := context.Background()
	st := openCardSyncTestStore(t)
	suf := fmt.Sprintf("%d", time.Now().UnixNano())
	alice, err := st.UpsertUserBySubject(ctx, "old-undo-alice-"+suf, "Alice", "", "")
	if err != nil {
		t.Fatal(err)
	}
	sv, err := st.CreateServer(ctx, "old-undo-sv-"+suf, "Conflict Server", alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	rm, err := st.CreateRoom(ctx, sv.ID, "old-undo-rm-"+suf, "general", "public", "", alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	helper, err := st.CreatePersona(ctx, sv.ID, alice.ID, "old-undo-helper-"+suf, "Helper", "", "host")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.GrantPersonaRoom(ctx, helper.ID, rm.ID, alice.ID); err != nil {
		t.Fatal(err)
	}
	helperKey, err := st.MintPersonaKey(ctx, helper.ID, "old-undo-key")
	if err != nil {
		t.Fatal(err)
	}
	aliceTok, err := st.CreateSession(ctx, alice.ID)
	if err != nil {
		t.Fatal(err)
	}

	authSvc := auth.NewService(st, auth.NewAuthenticator("dev", ""), "", false)
	api := New(st, "dev", dnd.New("", ""))
	api.SetCardUserResolver(authSvc.UserFromRequest)

	regMux := http.NewServeMux()
	api.Register(regMux)
	root := http.NewServeMux()
	root.HandleFunc("POST /api/persona/cards", api.PersonaCreateCardHandler)
	root.HandleFunc("POST /api/cards/{id}/answer", api.AnswerCardHandler)
	root.HandleFunc("DELETE /api/cards/{id}/answer", api.UndoCardAnswerHandler)
	root.Handle("/", authSvc.Required(regMux))
	ts := httptest.NewServer(root)
	defer ts.Close()

	cardBody, _ := json.Marshal(map[string]any{
		"roomId":       rm.ID,
		"kind":         "question",
		"title":        "Deploy window?",
		"text":         "Pick a time",
		"choices":      []string{"Morning", "Evening"},
		"waitingOnIds": []string{alice.ID},
	})
	creq, _ := http.NewRequest("POST", ts.URL+"/api/persona/cards", bytes.NewReader(cardBody))
	creq.Header.Set("Content-Type", "application/json")
	creq.Header.Set("Authorization", "Bearer "+helperKey)
	cresp, err := http.DefaultClient.Do(creq)
	if err != nil || cresp.StatusCode != 201 {
		t.Fatalf("create card: err=%v status=%v", err, cresp.StatusCode)
	}
	var created store.CardView
	_ = json.NewDecoder(cresp.Body).Decode(&created)
	cresp.Body.Close()

	postAnswer := func(payload map[string]any) (int, map[string]any) {
		b, _ := json.Marshal(payload)
		req, _ := http.NewRequest("POST", ts.URL+"/api/cards/"+created.ID+"/answer", bytes.NewReader(b))
		req.Header.Set("Content-Type", "application/json")
		req.AddCookie(&http.Cookie{Name: "chattermax_session", Value: aliceTok})
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&out)
		return resp.StatusCode, out
	}
	deleteUndo := func(query string) (int, map[string]any) {
		req, _ := http.NewRequest("DELETE", ts.URL+"/api/cards/"+created.ID+"/answer"+query, nil)
		req.AddCookie(&http.Cookie{Name: "chattermax_session", Value: aliceTok})
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&out)
		return resp.StatusCode, out
	}

	// Phone answers Morning, then another device changes it to Evening.
	code, firstBody := postAnswer(map[string]any{"rev": created.Rev, "choice": "Morning", "note": "phone note"})
	if code != 200 {
		t.Fatalf("first answer = %d, want 200", code)
	}
	firstAt := fmt.Sprint(firstBody["answers"].([]any)[0].(map[string]any)["at"])
	code, _ = postAnswer(map[string]any{"rev": created.Rev, "choice": "Evening", "note": "deliberate change", "seenAnswerAt": firstAt})
	if code != 200 {
		t.Fatalf("change to Evening = %d, want 200", code)
	}

	// Old page (without seenAnswerAt) presses Undo -> MUST be 409, nothing deleted, own reload sentence!
	code, u := deleteUndo("?rev=" + fmt.Sprint(created.Rev))
	if code != 409 {
		t.Fatalf("old page undo without seenAnswerAt = %d, want 409 (body=%v)", code, u)
	}
	if got := fmt.Sprint(u["error"]); got != "Reload the page to take this back" {
		t.Fatalf("old page undo error = %q, want %q", got, "Reload the page to take this back")
	}
	cardAfterUndo, _ := u["card"].(map[string]any)
	ansAfterUndo, _ := cardAfterUndo["answers"].([]any)
	if len(ansAfterUndo) != 1 || ansAfterUndo[0].(map[string]any)["choice"] != "Evening" {
		t.Fatalf("Evening answer must remain intact after old-page undo 409, got %+v", ansAfterUndo)
	}

	// Old page then tries to answer as if first (without seenAnswerAt) -> MUST also be 409!
	code, u2 := postAnswer(map[string]any{"rev": created.Rev, "choice": "Morning", "note": ""})
	if code != 409 || u2["code"] != "answer_changed" {
		t.Fatalf("old page follow-up answer = (%d, %v), want (409, code=answer_changed)", code, u2)
	}
	cardAfterAns, _ := u2["card"].(map[string]any)
	ansAfterAns, _ := cardAfterAns["answers"].([]any)
	if len(ansAfterAns) != 1 || ansAfterAns[0].(map[string]any)["choice"] != "Evening" {
		t.Fatalf("Evening answer must still remain intact, got %+v", ansAfterAns)
	}
}

func openCardSyncTestStore(t *testing.T) *store.Store {
	t.Helper()
	dsn := os.Getenv("CHATTERMAX_TEST_DSN")
	if dsn == "" {
		t.Skip("set CHATTERMAX_TEST_DSN to run card sync/conflict test")
	}
	ctx := context.Background()
	pool, err := db.Open(ctx, dsn)
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(pool.Close)
	files, _ := filepath.Glob("../../migrations/*.sql")
	sort.Strings(files)
	conn, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	if _, err := conn.Exec(ctx, `SELECT pg_advisory_lock(7384001)`); err != nil {
		conn.Release()
		t.Fatalf("lock: %v", err)
	}
	for _, f := range files {
		sqlBytes, rerr := os.ReadFile(f)
		if rerr != nil {
			_, _ = conn.Exec(ctx, `SELECT pg_advisory_unlock(7384001)`)
			conn.Release()
			t.Fatalf("read %s: %v", f, rerr)
		}
		if _, err := conn.Exec(ctx, string(sqlBytes)); err != nil {
			_, _ = conn.Exec(ctx, `SELECT pg_advisory_unlock(7384001)`)
			conn.Release()
			t.Fatalf("migration %s: %v", filepath.Base(f), err)
		}
	}
	_, _ = conn.Exec(ctx, `SELECT pg_advisory_unlock(7384001)`)
	conn.Release()
	return store.New(pool)
}

func TestCardRemovedPrivateRoomMemberGetsNoCardBroadcast(t *testing.T) {
	ctx := context.Background()
	st := openCardSyncTestStore(t)
	suf := fmt.Sprintf("%d", time.Now().UnixNano())
	alice, err := st.UpsertUserBySubject(ctx, "priv-alice-"+suf, "Alice", "", "")
	if err != nil {
		t.Fatal(err)
	}
	bob, err := st.UpsertUserBySubject(ctx, "priv-bob-"+suf, "Bob", "", "")
	if err != nil {
		t.Fatal(err)
	}
	sv, err := st.CreateServer(ctx, "priv-card-sv-"+suf, "Private Card Server", alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.AddServerMember(ctx, sv.ID, bob.ID, "member"); err != nil {
		t.Fatal(err)
	}
	privRoom, err := st.CreateRoom(ctx, sv.ID, "vault-"+suf, "vault", "private", "", alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.AddRoomMember(ctx, privRoom.ID, alice.ID, "member"); err != nil {
		t.Fatal(err)
	}
	if err := st.AddRoomMember(ctx, privRoom.ID, bob.ID, "member"); err != nil {
		t.Fatal(err)
	}
	pubRoom, err := st.CreateRoom(ctx, sv.ID, "lobby-"+suf, "lobby", "public", "", alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	persona, err := st.CreatePersona(ctx, sv.ID, alice.ID, "helper-priv-"+suf, "Helper", "", "host")
	if err != nil {
		t.Fatal(err)
	}
	pKey, err := st.MintPersonaKey(ctx, persona.ID, "priv-key")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.GrantPersonaRoom(ctx, persona.ID, privRoom.ID, alice.ID); err != nil {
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

	hub := gateway.NewHub()
	authSvc := auth.NewService(st, auth.NewAuthenticator("dev", ""), "", false)
	api := New(st, "dev", dnd.New("", ""))
	api.SetAccessSyncer(hub)
	api.SetCardBroadcaster(hub)
	api.SetCardUserResolver(authSvc.UserFromRequest)

	regMux := http.NewServeMux()
	api.Register(regMux)
	root := http.NewServeMux()
	root.Handle("/gateway", gateway.NewHandler(hub, st, authSvc.UserFromRequest, dnd.New("", "")))
	root.HandleFunc("POST /api/persona/cards", api.PersonaCreateCardHandler)
	root.HandleFunc("PATCH /api/persona/cards/{id}", api.PersonaUpdateCardHandler)
	root.HandleFunc("POST /api/cards/{id}/answer", api.AnswerCardHandler)
	root.HandleFunc("DELETE /api/cards/{id}/answer", api.UndoCardAnswerHandler)
	root.Handle("/", authSvc.Required(regMux))
	ts := httptest.NewServer(root)
	defer ts.Close()

	// Bob holds an open WebSocket on the public lobby room (never subscribed to privRoom).
	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") + "/gateway"
	bobConn := dialTestWS(t, wsURL, &http.Cookie{Name: "chattermax_session", Value: bobTok})
	readFrameMatching(t, bobConn, 3*time.Second, func(f map[string]any) bool { return f["type"] == "ready" })
	if err := bobConn.WriteJSON(map[string]any{"type": "subscribe", "channels": []string{pubRoom.ID}}); err != nil {
		t.Fatal(err)
	}
	readFrameMatching(t, bobConn, 3*time.Second, func(f map[string]any) bool { return f["type"] == "history" && f["channel"] == pubRoom.ID })

	// Persona creates a private-room card waiting on Alice and Bob.
	cardBody, _ := json.Marshal(map[string]any{
		"roomId":       privRoom.ID,
		"kind":         "question",
		"title":        "Vault secret",
		"text":         "Private details",
		"choices":      []string{"Approve", "Hold"},
		"waitingOnIds": []string{alice.ID, bob.ID},
	})
	req, _ := http.NewRequest("POST", ts.URL+"/api/persona/cards", bytes.NewReader(cardBody))
	req.Header.Set("Authorization", "Bearer "+pKey)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("create card: %v", err)
	}
	if resp.StatusCode != 201 {
		var errBody map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&errBody)
		t.Fatalf("create card: status=%d body=%v", resp.StatusCode, errBody)
	}
	var created store.CardView
	_ = json.NewDecoder(resp.Body).Decode(&created)
	resp.Body.Close()

	// Bob answers once before being removed so Bob is in both WaitingOn AND Answers.
	bobAnsBody, _ := json.Marshal(map[string]any{"rev": created.Rev, "choice": "Approve", "note": "before removal"})
	req2, _ := http.NewRequest("POST", ts.URL+"/api/cards/"+created.ID+"/answer", bytes.NewReader(bobAnsBody))
	req2.Header.Set("Content-Type", "application/json")
	req2.AddCookie(&http.Cookie{Name: "chattermax_session", Value: bobTok})
	resp2, err := http.DefaultClient.Do(req2)
	if err != nil || resp2.StatusCode != 200 {
		t.Fatalf("bob answer: status=%v err=%v", resp2.StatusCode, err)
	}
	resp2.Body.Close()

	// Read Bob's pre-removal card.changed frame cleanly (without timing out the websocket).
	readFrameMatching(t, bobConn, 3*time.Second, func(f map[string]any) bool {
		if f["type"] != "card.changed" {
			return false
		}
		card, _ := f["card"].(map[string]any)
		ans, _ := card["answers"].([]any)
		return len(ans) == 1
	})

	// Remove Bob from the private room.
	if _, err := st.RemovePrivateRoomMember(ctx, privRoom.ID, alice.ID, bob.ID); err != nil {
		t.Fatal(err)
	}

	// Alice answers the private card. Bob must receive ZERO card.changed frames!
	aliceAnsBody, _ := json.Marshal(map[string]any{"rev": created.Rev, "choice": "Hold", "note": "confidential note"})
	req3, _ := http.NewRequest("POST", ts.URL+"/api/cards/"+created.ID+"/answer", bytes.NewReader(aliceAnsBody))
	req3.Header.Set("Content-Type", "application/json")
	req3.AddCookie(&http.Cookie{Name: "chattermax_session", Value: aliceTok})
	resp3, err := http.DefaultClient.Do(req3)
	if err != nil || resp3.StatusCode != 200 {
		t.Fatalf("alice answer: status=%v err=%v", resp3.StatusCode, err)
	}
	resp3.Body.Close()

	_ = bobConn.SetReadDeadline(time.Now().Add(400 * time.Millisecond))
	for {
		_, raw, rerr := bobConn.ReadMessage()
		if rerr != nil {
			break
		}
		var frame map[string]any
		if json.Unmarshal(raw, &frame) == nil && frame["type"] == "card.changed" {
			t.Fatalf("removed private-room member received leaked card.changed frame: %s", string(raw))
		}
	}
}

func TestCardSeenAnswerAtNonUTCOffset(t *testing.T) {
	ctx := context.Background()
	st := openCardSyncTestStore(t)
	suf := fmt.Sprintf("%d", time.Now().UnixNano())
	alice, err := st.UpsertUserBySubject(ctx, "tz-alice-"+suf, "Alice", "", "")
	if err != nil {
		t.Fatal(err)
	}
	sv, err := st.CreateServer(ctx, "tz-card-sv-"+suf, "TZ Server", alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	room, err := st.CreateRoom(ctx, sv.ID, "general-"+suf, "general", "public", "", alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	persona, err := st.CreatePersona(ctx, sv.ID, alice.ID, "helper-tz-"+suf, "Helper", "", "host")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.GrantPersonaRoom(ctx, persona.ID, room.ID, alice.ID); err != nil {
		t.Fatal(err)
	}
	hv, _, _, err := st.CreateCardWithNotifications(ctx, persona, store.CreateCardInput{
		RoomID:       room.ID,
		Title:        "Timezone check?",
		Choices:      []string{"Morning", "Evening"},
		WaitingOnIDs: []string{alice.ID},
	})
	if err != nil {
		t.Fatal(err)
	}

	// First answer.
	empty := ""
	c1, err := st.AnswerCardWithSeen(ctx, alice.ID, hv.ID, hv.Rev, "Morning", "first", &empty)
	if err != nil {
		t.Fatalf("first answer: %v", err)
	}
	if len(c1.Answers) != 1 {
		t.Fatalf("expected 1 answer, got %d", len(c1.Answers))
	}
	if c1.Answers[0].AnsweredAt.Location() != time.UTC {
		t.Fatalf("expected AnsweredAt in UTC, got %v", c1.Answers[0].AnsweredAt.Location())
	}

	// Reformat timestamp in a non-UTC offset (-06:00) and verify Change succeeds!
	cst := time.FixedZone("CST", -6*3600)
	nonUTC1 := c1.Answers[0].AnsweredAt.In(cst).Format(time.RFC3339Nano)
	c2, err := st.AnswerCardWithSeen(ctx, alice.ID, hv.ID, c1.Rev, "Evening", "changed", &nonUTC1)
	if err != nil {
		t.Fatalf("deliberate change with -06:00 seenAnswerAt failed: %v (token=%s)", err, nonUTC1)
	}

	// Reformat second timestamp in +05:30 offset and verify Undo succeeds!
	ist := time.FixedZone("IST", 5*3600+30*60)
	nonUTC2 := c2.Answers[0].AnsweredAt.In(ist).Format(time.RFC3339Nano)
	c3, err := st.UndoCardAnswerWithCheck(ctx, alice.ID, hv.ID, c2.Rev, false, &nonUTC2)
	if err != nil {
		t.Fatalf("undo with +05:30 seenAnswerAt failed: %v (token=%s)", err, nonUTC2)
	}
	if len(c3.Answers) != 0 {
		t.Fatalf("expected 0 answers after undo, got %d", len(c3.Answers))
	}
}
