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
