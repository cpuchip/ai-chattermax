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

func TestPausedPersonaSilencesTypingAndStatus(t *testing.T) {
	dsn := os.Getenv("CHATTERMAX_TEST_DSN")
	if dsn == "" {
		t.Skip("set CHATTERMAX_TEST_DSN to run paused persona typing/status test")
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
	alice, err := st.UpsertUserBySubject(ctx, "ps-alice-"+suf, "Alice", "", "")
	if err != nil {
		t.Fatal(err)
	}
	bob, err := st.UpsertUserBySubject(ctx, "ps-bob-"+suf, "Bob", "", "")
	if err != nil {
		t.Fatal(err)
	}
	sv, err := st.CreateServer(ctx, "ps-sv-"+suf, "Pause Silence", alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.AddServerMember(ctx, sv.ID, bob.ID, "member"); err != nil {
		t.Fatal(err)
	}
	rm, err := st.CreateRoom(ctx, sv.ID, "ps-rm-"+suf, "lab", "public", "", alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	helper, err := st.CreatePersona(ctx, sv.ID, alice.ID, "ps-helper-"+suf, "Helper", "", "host")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.GrantPersonaRoom(ctx, helper.ID, rm.ID, alice.ID); err != nil {
		t.Fatal(err)
	}
	helperKey, err := st.MintPersonaKey(ctx, helper.ID, "ps-key")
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

	hub := gateway.NewHub()
	authSvc := auth.NewService(st, auth.NewAuthenticator("dev", ""), "", false)
	api := New(st, "dev", dnd.New("", ""))
	api.SetAccessSyncer(hub)
	api.SetCardBroadcaster(hub)
	api.SetTaskBroadcaster(hub)

	regMux := http.NewServeMux()
	api.Register(regMux)
	root := http.NewServeMux()
	root.Handle("/gateway", gateway.NewHandler(hub, st, authSvc.UserFromRequest, dnd.New("", "")))
	root.Handle("/", authSvc.Required(regMux))

	ts := httptest.NewServer(root)
	defer ts.Close()
	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") + "/gateway"

	doPatch := func(path, tok string, body any) int {
		b, _ := json.Marshal(body)
		req, _ := http.NewRequest("PATCH", ts.URL+path, bytes.NewReader(b))
		req.Header.Set("Content-Type", "application/json")
		req.AddCookie(&http.Cookie{Name: "chattermax_session", Value: tok})
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("PATCH %s: %v", path, err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}

	wsAlice := dialTestWS(t, wsURL, &http.Cookie{Name: "chattermax_session", Value: aliceTok})
	readFrameMatching(t, wsAlice, 3*time.Second, func(f map[string]any) bool { return f["type"] == "ready" })
	_ = wsAlice.WriteJSON(map[string]any{"type": "subscribe", "channels": []string{rm.ID}})
	readFrameMatching(t, wsAlice, 3*time.Second, func(f map[string]any) bool { return f["type"] == "history" && f["channel"] == rm.ID })

	wsBob := dialTestWS(t, wsURL, &http.Cookie{Name: "chattermax_session", Value: bobTok})
	readFrameMatching(t, wsBob, 3*time.Second, func(f map[string]any) bool { return f["type"] == "ready" })
	_ = wsBob.WriteJSON(map[string]any{"type": "subscribe", "channels": []string{rm.ID}})
	readFrameMatching(t, wsBob, 3*time.Second, func(f map[string]any) bool { return f["type"] == "history" && f["channel"] == rm.ID })

	wsHelper := dialTestWS(t, wsURL+"?key="+helperKey, nil)
	readFrameMatching(t, wsHelper, 3*time.Second, func(f map[string]any) bool { return f["type"] == "ready" })
	_ = wsHelper.WriteJSON(map[string]any{"type": "subscribe", "channels": []string{rm.ID}})
	readFrameMatching(t, wsHelper, 3*time.Second, func(f map[string]any) bool { return f["type"] == "history" && f["channel"] == rm.ID })

	// 1. Before pause: Helper sets active "working" status + note and sends typing -> Alice sees both.
	_ = wsHelper.WriteJSON(map[string]any{"type": "status", "state": "working", "channel": rm.ID, "note": "reading logs"})
	stBefore := readFrameMatching(t, wsAlice, 3*time.Second, func(f map[string]any) bool {
		return f["type"] == "status" && f["whoId"] == helper.ID && f["state"] == "working"
	})
	if stBefore["note"] != "reading logs" {
		t.Fatalf("expected initial status note, got %+v", stBefore)
	}
	_ = wsHelper.WriteJSON(map[string]any{"type": "typing", "channel": rm.ID})
	readFrameMatching(t, wsAlice, 3*time.Second, func(f map[string]any) bool {
		return f["type"] == "typing" && f["whoId"] == helper.ID && f["stop"] != true
	})

	// 2. Alice pauses Helper -> active status and typing must clear immediately.
	if code := doPatch("/api/personas/"+helper.ID+"/pause", aliceTok, map[string]any{"paused": true}); code != 200 {
		t.Fatalf("pause status = %d, want 200", code)
	}
	readFrameMatching(t, wsAlice, 3*time.Second, func(f map[string]any) bool {
		return f["type"] == "persona.paused" && f["personaId"] == helper.ID && f["paused"] == true
	})
	// Ping presence snapshot: paused persona must NOT carry working status or note.
	_ = wsAlice.WriteJSON(map[string]any{"type": "ping", "channel": rm.ID})
	pres := readFrameMatching(t, wsAlice, 3*time.Second, func(f map[string]any) bool {
		return f["type"] == "presence" && f["channel"] == rm.ID
	})
	for _, raw := range pres["roster"].([]any) {
		p := raw.(map[string]any)
		if p["id"] == helper.ID {
			if fmt.Sprint(p["status"]) != "" && p["status"] != nil {
				t.Fatalf("paused persona kept stale status in presence roster: %+v", p)
			}
			if fmt.Sprint(p["statusNote"]) != "" && p["statusNote"] != nil {
				t.Fatalf("paused persona kept stale statusNote in presence roster: %+v", p)
			}
		}
	}

	// 3. While paused: a fresh persona connection (bypassing any 3s typing rate limit) tries typing AND status + note -> neither may go out!
	wsHelper2 := dialTestWS(t, wsURL+"?key="+helperKey, nil)
	readFrameMatching(t, wsHelper2, 3*time.Second, func(f map[string]any) bool { return f["type"] == "ready" })
	_ = wsHelper2.WriteJSON(map[string]any{"type": "subscribe", "channels": []string{rm.ID}})
	readFrameMatching(t, wsHelper2, 3*time.Second, func(f map[string]any) bool { return f["type"] == "history" && f["channel"] == rm.ID })
	_ = wsHelper2.WriteJSON(map[string]any{"type": "status", "state": "working", "channel": rm.ID, "note": "secret paused work"})
	_ = wsHelper2.WriteJSON(map[string]any{"type": "typing", "channel": rm.ID})
	time.Sleep(150 * time.Millisecond)
	_ = wsBob.WriteJSON(map[string]any{"type": "typing", "channel": rm.ID})

	_ = wsAlice.SetReadDeadline(time.Now().Add(3 * time.Second))
	for {
		var f map[string]any
		if err := wsAlice.ReadJSON(&f); err != nil {
			t.Fatalf("waiting for sentinel human typing frame: %v", err)
		}
		if f["type"] == "typing" && f["whoId"] == helper.ID && f["stop"] != true {
			t.Fatalf("paused agent typing leaked to room: %+v", f)
		}
		if f["type"] == "status" && f["whoId"] == helper.ID && fmt.Sprint(f["state"]) != "" {
			t.Fatalf("paused agent status leaked to room: %+v", f)
		}
		if f["type"] == "typing" && f["whoKind"] == "human" && f["whoId"] == bob.ID {
			break
		}
	}

	// 4. Resume Helper -> status and typing work again on wsHelper2 (whose paused frames were dropped cleanly).
	if code := doPatch("/api/personas/"+helper.ID+"/pause", aliceTok, map[string]any{"paused": false}); code != 200 {
		t.Fatalf("resume status = %d, want 200", code)
	}
	readFrameMatching(t, wsAlice, 3*time.Second, func(f map[string]any) bool {
		return f["type"] == "persona.paused" && f["personaId"] == helper.ID && f["paused"] == false
	})
	_ = wsHelper2.WriteJSON(map[string]any{"type": "status", "state": "working", "channel": rm.ID, "note": "back on duty"})
	stAfter := readFrameMatching(t, wsAlice, 3*time.Second, func(f map[string]any) bool {
		return f["type"] == "status" && f["whoId"] == helper.ID && f["state"] == "working"
	})
	if stAfter["note"] != "back on duty" {
		t.Fatalf("expected resumed status note, got %+v", stAfter)
	}
	_ = wsHelper2.WriteJSON(map[string]any{"type": "typing", "channel": rm.ID})
	readFrameMatching(t, wsAlice, 3*time.Second, func(f map[string]any) bool {
		return f["type"] == "typing" && f["whoId"] == helper.ID && f["stop"] != true
	})
}
