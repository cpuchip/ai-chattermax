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
	"sync"
	"testing"
	"time"

	static "github.com/cpuchip/ai-chattermax"
	"github.com/cpuchip/ai-chattermax/internal/auth"
	"github.com/cpuchip/ai-chattermax/internal/db"
	"github.com/cpuchip/ai-chattermax/internal/dnd"
	"github.com/cpuchip/ai-chattermax/internal/gateway"
	"github.com/cpuchip/ai-chattermax/internal/store"
)

func TestOrphanStopAllCasesAndWorkRev(t *testing.T) {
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

	alice, _ := st.UpsertUserBySubject(ctx, "os-ali-"+tag, "Alice", "", "")
	bob, _ := st.UpsertUserBySubject(ctx, "os-bob-"+tag, "Bob", "", "")
	cora, _ := st.UpsertUserBySubject(ctx, "os-cor-"+tag, "Cora", "", "")
	sv, _ := st.CreateServer(ctx, "os-sv-"+tag, "Orphan Ship", alice.ID)
	_ = st.AddServerMember(ctx, sv.ID, bob.ID, "member")
	_ = st.AddServerMember(ctx, sv.ID, cora.ID, "member")
	room, _ := st.CreateRoom(ctx, sv.ID, "os-rm-"+tag, "bridge", "public", "", alice.ID)
	until := time.Now().UTC().Add(2 * time.Hour)
	_, _ = st.SetRoomWorkState(ctx, room.ID, "working", &until, false)
	aliceSess, _ := st.CreateSession(ctx, alice.ID)
	bobSess, _ := st.CreateSession(ctx, bob.ID)

	authSvc := auth.NewService(st, auth.NewAuthenticator("dev", ""), "", false)
	hub := gateway.NewHub()
	api := New(st, "google", dnd.New("", ""))
	api.SetAccessSyncer(hub)
	gw := gateway.NewHandler(hub, st, authSvc.UserFromRequest, dnd.New("", ""))
	protected := http.NewServeMux()
	api.Register(protected)
	root := http.NewServeMux()
	root.Handle("GET /gateway", gw)
	root.Handle("/api/", authSvc.Required(protected))
	ts := httptest.NewServer(root)
	defer ts.Close()

	doReq := func(sess string, body map[string]any) (int, map[string]any) {
		t.Helper()
		b, _ := json.Marshal(body)
		req, _ := http.NewRequest("PATCH", ts.URL+"/api/rooms/"+room.ID+"/work", bytes.NewReader(b))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", ts.URL)
		req.AddCookie(&http.Cookie{Name: "chattermax_session", Value: sess})
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		var out map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&out)
		resp.Body.Close()
		return resp.StatusCode, out
	}

	// Setup: Cora sets the only stop, then Cora leaves server -> nameless/orphan stop.
	if _, _, _, err := st.SetRoomStopByUser(ctx, room.ID, cora.ID, true, false); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `DELETE FROM server_members WHERE server_id = $1 AND user_id = $2`, sv.ID, cora.ID); err != nil {
		t.Fatal(err)
	}
	gateway.ExpireWorkingRoomsOnce(ctx, st, hub, time.Now().UTC())

	// Member Bob tries Resume (403), then Stop too -> Lift my stop -> room MUST stay stopped!
	if code, _ := doReq(bobSess, map[string]any{"workingPaused": false}); code != 403 {
		t.Fatalf("bob lifting orphan = %d, want 403", code)
	}
	if code, _ := doReq(bobSess, map[string]any{"workingPaused": true}); code != 200 {
		t.Fatalf("bob stop too = %d, want 200", code)
	}
	if code, d := doReq(bobSess, map[string]any{"workingPaused": false}); code != 200 || d["workingPaused"] != true {
		t.Fatalf("bob lift own stop beside orphan = %d workingPaused=%v, want 200 + true", code, d["workingPaused"])
	}
	if rm, _ := st.GetRoom(ctx, room.ID); !rm.WorkingPaused || !rm.WorkingPausedOrphan || len(rm.Stops) != 0 {
		t.Fatalf("after bob stop+lift: paused=%v orphan=%v stops=%v, want true/true/[]", rm.WorkingPaused, rm.WorkingPausedOrphan, rm.Stops)
	}

	// Restart with nameless stop standing -> stays stopped with orphan=true and zero names.
	if err := st.ReconcileRoomStops(ctx); err != nil {
		t.Fatal(err)
	}
	if rm, _ := st.GetRoom(ctx, room.ID); !rm.WorkingPaused || !rm.WorkingPausedOrphan || len(rm.Stops) != 0 {
		t.Fatalf("after restart: paused=%v orphan=%v stops=%v, want true/true/[]", rm.WorkingPaused, rm.WorkingPausedOrphan, rm.Stops)
	}

	// Owner Alice has her own stop beside the nameless one; Lift my stop lifts ONLY hers.
	if code, _ := doReq(aliceSess, map[string]any{"workingPaused": true}); code != 200 {
		t.Fatalf("alice stop too = %d", code)
	}
	if code, d := doReq(aliceSess, map[string]any{"workingPaused": false}); code != 200 || d["workingPaused"] != true || d["workingPausedOrphan"] != true {
		t.Fatalf("alice lift own beside orphan = %d body=%v, want 200 + paused=true + orphan=true", code, d)
	}
	// Owner explicit Resume WITH extendHours in one request lifts the nameless stop.
	if code, d := doReq(aliceSess, map[string]any{"extendHours": 4, "workingPaused": false}); code != 200 || d["workingPaused"] == true || d["workingPausedOrphan"] == true {
		t.Fatalf("owner resume with extendHours = %d body=%v, want 200 + running + orphan cleared", code, d)
	}

	// Way back to 14 lifted a nameless stop -> forward ReconcileRoomStops clears BOTH list and orphan mark.
	if _, err := pool.Exec(ctx, `UPDATE rooms SET working_paused = false, working_paused_orphan = true WHERE id = $1`, room.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO room_stops (room_id, user_id) VALUES ($1, $2) ON CONFLICT DO NOTHING`, room.ID, alice.ID); err != nil {
		t.Fatal(err)
	}
	if err := st.ReconcileRoomStops(ctx); err != nil {
		t.Fatal(err)
	}
	if rm, _ := st.GetRoom(ctx, room.ID); rm.WorkingPaused || rm.WorkingPausedOrphan || len(rm.Stops) != 0 {
		t.Fatalf("reconcile after R14 lift = paused=%v orphan=%v stops=%v, want false/false/[]", rm.WorkingPaused, rm.WorkingPausedOrphan, rm.Stops)
	}

	// Stop pressed on 14 after a way back (paused=true, list empty, orphan=false) -> startup sets orphan=true!
	if _, err := pool.Exec(ctx, `UPDATE rooms SET working_paused = true, working_paused_orphan = false WHERE id = $1`, room.ID); err != nil {
		t.Fatal(err)
	}
	if err := st.ReconcileRoomStops(ctx); err != nil {
		t.Fatal(err)
	}
	if rm, _ := st.GetRoom(ctx, room.ID); !rm.WorkingPaused || !rm.WorkingPausedOrphan || len(rm.Stops) != 0 {
		t.Fatalf("reconcile R14 stop = paused=%v orphan=%v stops=%v, want true/true/[]", rm.WorkingPaused, rm.WorkingPausedOrphan, rm.Stops)
	}
	// Member Bob still cannot bypass that R14-pressed stop via Stop+Lift!
	doReq(bobSess, map[string]any{"workingPaused": true})
	doReq(bobSess, map[string]any{"workingPaused": false})
	if rm, _ := st.GetRoom(ctx, room.ID); !rm.WorkingPaused || !rm.WorkingPausedOrphan {
		t.Fatalf("bob bypassed R14-pressed stop: paused=%v orphan=%v", rm.WorkingPaused, rm.WorkingPausedOrphan)
	}
	// Owner lifts with roomKind switch in one request.
	if code, d := doReq(aliceSess, map[string]any{"roomKind": "people", "workingPaused": false}); code != 200 || d["workingPaused"] == true || d["workingPausedOrphan"] == true {
		t.Fatalf("owner resume with roomKind=people = %d body=%v", code, d)
	}

	// Concurrent Stop/Lift increments monotonic workRev on every transition.
	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") + "/gateway"
	wsA := dialTestWS(t, wsURL, &http.Cookie{Name: "chattermax_session", Value: aliceSess})
	defer wsA.Close()
	readFrameMatching(t, wsA, 3*time.Second, func(f map[string]any) bool { return f["type"] == "ready" })
	_ = wsA.WriteJSON(map[string]any{"type": "subscribe", "channel": room.ID})
	readFrameMatching(t, wsA, 3*time.Second, func(f map[string]any) bool { return f["type"] == "history" })

	beforeRev, _ := st.GetRoom(ctx, room.ID)
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); doReq(aliceSess, map[string]any{"workingPaused": true}) }()
	go func() { defer wg.Done(); doReq(bobSess, map[string]any{"workingPaused": true}) }()
	wg.Wait()
	afterRev, _ := st.GetRoom(ctx, room.ID)
	if afterRev.WorkRev < beforeRev.WorkRev+2 {
		t.Fatalf("expected workRev to advance by >=2, got %d -> %d", beforeRev.WorkRev, afterRev.WorkRev)
	}
	// Drain room.updated frame and verify workRev present.
	upd := readFrameMatching(t, wsA, 3*time.Second, func(f map[string]any) bool {
		return f["type"] == "room.updated" && f["channel"] == room.ID
	})
	if _, ok := upd["workRev"].(float64); !ok {
		t.Fatalf("room.updated missing numeric workRev: %+v", upd)
	}
}
