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

	// Phone undoes the answer -> Computer MUST receive live card.changed with empty answers.
	ureq, _ := http.NewRequest("DELETE", ts.URL+"/api/cards/"+created.ID+"/answer?rev="+fmt.Sprint(created.Rev), nil)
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
