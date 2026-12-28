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

func TestPerPersonRoomStops(t *testing.T) {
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

	alice, err := st.UpsertUserBySubject(ctx, "rs-ali-"+tag, "Alice", "", "")
	if err != nil {
		t.Fatal(err)
	}
	bob, err := st.UpsertUserBySubject(ctx, "rs-bob-"+tag, "Bob", "", "")
	if err != nil {
		t.Fatal(err)
	}
	cora, err := st.UpsertUserBySubject(ctx, "rs-cor-"+tag, "Cora", "", "")
	if err != nil {
		t.Fatal(err)
	}
	sv, err := st.CreateServer(ctx, "rs-sv-"+tag, "Stop Ship", alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.AddServerMember(ctx, sv.ID, bob.ID, "member"); err != nil {
		t.Fatal(err)
	}
	room, err := st.CreateRoom(ctx, sv.ID, "rs-rm-"+tag, "bridge", "public", "", alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	priv, err := st.CreateRoom(ctx, sv.ID, "rs-pv-"+tag, "secret", "private", "", alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	_ = st.AddRoomMember(ctx, priv.ID, alice.ID, "moderator")
	bot, err := st.CreatePersona(ctx, sv.ID, alice.ID, "rs-bot-"+tag, "BotOne", "", "host")
	if err != nil {
		t.Fatal(err)
	}
	_ = st.GrantPersonaRoom(ctx, bot.ID, room.ID, alice.ID)
	botKey, err := st.MintPersonaKey(ctx, bot.ID, "k")
	if err != nil {
		t.Fatal(err)
	}
	aliceSess, _ := st.CreateSession(ctx, alice.ID)
	bobSess, _ := st.CreateSession(ctx, bob.ID)
	coraSess, _ := st.CreateSession(ctx, cora.ID)

	authSvc := auth.NewService(st, auth.NewAuthenticator("dev", ""), "", false)
	hub := gateway.NewHub()
	api := New(st, "google", dnd.New("", ""))
	api.SetAccessSyncer(hub)

	protected := http.NewServeMux()
	api.Register(protected)
	root := http.NewServeMux()
	root.Handle("/api/", authSvc.Required(protected))
	ts := httptest.NewServer(root)
	defer ts.Close()

	doReq := func(method, path, sess, bearer string, body any) (*http.Response, map[string]any) {
		t.Helper()
		b, _ := json.Marshal(body)
		req, err := http.NewRequest(method, ts.URL+path, bytes.NewReader(b))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", ts.URL)
		if sess != "" {
			req.AddCookie(&http.Cookie{Name: "chattermax_session", Value: sess})
		}
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		var out map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&out)
		resp.Body.Close()
		return resp, out
	}

	stopNames := func(m map[string]any) []string {
		raw, _ := m["stops"].([]any)
		var out []string
		for _, item := range raw {
			if obj, ok := item.(map[string]any); ok {
				if n, ok := obj["name"].(string); ok {
					out = append(out, n)
				}
			}
		}
		return out
	}

	// Owner enables working room.
	r, _ := doReq("PATCH", "/api/rooms/"+room.ID+"/work", aliceSess, "", map[string]any{"roomKind": "working", "durationHours": 2})
	if r.StatusCode != 200 {
		t.Fatalf("owner enable working = %d", r.StatusCode)
	}

	// 1. Plain member Bob can press Stop (200), room becomes stopped with Bob's stop.
	r, d := doReq("PATCH", "/api/rooms/"+room.ID+"/work", bobSess, "", map[string]any{"workingPaused": true})
	if r.StatusCode != 200 {
		t.Fatalf("member stop status = %d, want 200 (body=%v)", r.StatusCode, d)
	}
	if d["workingPaused"] != true {
		t.Fatalf("member stop workingPaused=%v, want true", d["workingPaused"])
	}
	if got := stopNames(d); len(got) != 1 || got[0] != "Bob" {
		t.Fatalf("member stop stops=%v, want [Bob]", got)
	}

	// 2. Plain member cannot change roomKind, durationHours, extendHours, or workingUntil.
	for _, body := range []map[string]any{
		{"roomKind": "people"},
		{"durationHours": 4},
		{"extendHours": 1},
		{"workingUntil": time.Now().UTC().Add(3 * time.Hour).Format(time.RFC3339)},
		{"roomKind": "working", "workingPaused": true},
	} {
		r, _ = doReq("PATCH", "/api/rooms/"+room.ID+"/work", bobSess, "", body)
		if r.StatusCode != 403 {
			t.Errorf("member PATCH %v = %d, want 403", body, r.StatusCode)
		}
	}

	// 3. Outsider and private-room non-member get 404; agent key gets 401/403.
	r, _ = doReq("PATCH", "/api/rooms/"+room.ID+"/work", coraSess, "", map[string]any{"workingPaused": true})
	if r.StatusCode != 404 {
		t.Errorf("outsider stop = %d, want 404", r.StatusCode)
	}
	r, _ = doReq("PATCH", "/api/rooms/"+priv.ID+"/work", bobSess, "", map[string]any{"workingPaused": true})
	if r.StatusCode != 404 {
		t.Errorf("private non-member stop = %d, want 404", r.StatusCode)
	}
	r, _ = doReq("PATCH", "/api/rooms/"+room.ID+"/work", "", botKey, map[string]any{"workingPaused": true})
	if r.StatusCode != 401 && r.StatusCode != 403 {
		t.Errorf("agent stop = %d, want 401/403", r.StatusCode)
	}
	r, _ = doReq("PATCH", "/api/rooms/"+room.ID+"/work", aliceSess, botKey, map[string]any{"workingPaused": true})
	if r.StatusCode != 403 {
		t.Errorf("cookie+bearer stop = %d, want 403", r.StatusCode)
	}

	// 4. Owner Alice CANNOT lift Bob's stop (403); room stays stopped.
	r, d = doReq("PATCH", "/api/rooms/"+room.ID+"/work", aliceSess, "", map[string]any{"workingPaused": false})
	if r.StatusCode != 403 {
		t.Fatalf("alice lifting bob stop = %d, want 403 (body=%v)", r.StatusCode, d)
	}
	if rm, _ := st.GetRoom(ctx, room.ID); !rm.WorkingPaused {
		t.Fatalf("alice lifted bob stop: room workingPaused=false, want true")
	}

	// 5. Alice adds her own stop -> both stand. Bob lifts his -> Alice's stays. Alice lifts hers -> resumed.
	r, d = doReq("PATCH", "/api/rooms/"+room.ID+"/work", aliceSess, "", map[string]any{"workingPaused": true})
	if r.StatusCode != 200 || len(stopNames(d)) != 2 {
		t.Fatalf("alice add stop = %d stops=%v, want 200 + 2 stops", r.StatusCode, stopNames(d))
	}
	r, d = doReq("PATCH", "/api/rooms/"+room.ID+"/work", bobSess, "", map[string]any{"workingPaused": false})
	if r.StatusCode != 200 || d["workingPaused"] != true {
		t.Fatalf("bob lift own stop = %d workingPaused=%v, want 200 + true", r.StatusCode, d["workingPaused"])
	}
	if got := stopNames(d); len(got) != 1 || got[0] != "Alice" {
		t.Fatalf("after bob lift stops=%v, want [Alice]", got)
	}
	r, d = doReq("PATCH", "/api/rooms/"+room.ID+"/work", aliceSess, "", map[string]any{"workingPaused": false})
	if r.StatusCode != 200 || d["workingPaused"] == true {
		t.Fatalf("alice lift own stop = %d workingPaused=%v, want 200 + false", r.StatusCode, d["workingPaused"])
	}

	// 6. 40-round concurrency race: Bob stops & lifts while Alice stops at the same moment.
	for i := 0; i < 40; i++ {
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			doReq("PATCH", "/api/rooms/"+room.ID+"/work", aliceSess, "", map[string]any{"workingPaused": true})
		}()
		go func() {
			defer wg.Done()
			doReq("PATCH", "/api/rooms/"+room.ID+"/work", bobSess, "", map[string]any{"workingPaused": true})
		}()
		wg.Wait()
		rm, _ := st.GetRoom(ctx, room.ID)
		if !rm.WorkingPaused {
			t.Fatalf("race round %d: both stopped, workingPaused=false", i)
		}
		wg.Add(2)
		go func() {
			defer wg.Done()
			doReq("PATCH", "/api/rooms/"+room.ID+"/work", bobSess, "", map[string]any{"workingPaused": false})
		}()
		go func() {
			defer wg.Done()
			doReq("PATCH", "/api/rooms/"+room.ID+"/work", aliceSess, "", map[string]any{"workingPaused": true})
		}()
		wg.Wait()
		rm, _ = st.GetRoom(ctx, room.ID)
		if !rm.WorkingPaused {
			t.Fatalf("race round %d: bob lifted while alice stopped, workingPaused=false", i)
		}
		doReq("PATCH", "/api/rooms/"+room.ID+"/work", aliceSess, "", map[string]any{"workingPaused": false})
	}

	// 7. Stop survives expiry, roomKind switch, and fresh store ("restart").
	doReq("PATCH", "/api/rooms/"+room.ID+"/work", bobSess, "", map[string]any{"workingPaused": true})
	past := time.Now().UTC().Add(-time.Minute)
	if _, err := pool.Exec(ctx, `UPDATE rooms SET working_until = $2 WHERE id = $1`, room.ID, past); err != nil {
		t.Fatal(err)
	}
	if n := gateway.ExpireWorkingRoomsOnce(ctx, st, hub, time.Now().UTC()); n != 1 {
		t.Fatalf("ExpireWorkingRoomsOnce = %d, want 1", n)
	}
	reloaded := store.New(pool)
	afterExp, _ := reloaded.GetRoom(ctx, room.ID)
	if afterExp.RoomKind != "people" || !afterExp.WorkingPaused {
		t.Fatalf("after expiry: roomKind=%q workingPaused=%v, want people + true", afterExp.RoomKind, afterExp.WorkingPaused)
	}
	doReq("PATCH", "/api/rooms/"+room.ID+"/work", aliceSess, "", map[string]any{"roomKind": "working", "durationHours": 2})
	doReq("PATCH", "/api/rooms/"+room.ID+"/work", aliceSess, "", map[string]any{"roomKind": "people"})
	afterSwitch, _ := reloaded.GetRoom(ctx, room.ID)
	if !afterSwitch.WorkingPaused {
		t.Fatalf("switching to people cleared Bob's stop")
	}

	// 8. Bob leaves server -> Bob's stop is removed, working_paused STAYS true (never auto-resumes),
	// room gets exact line, and owner Alice can lift the orphaned stop.
	if _, err := pool.Exec(ctx, `DELETE FROM server_members WHERE server_id = $1 AND user_id = $2`, sv.ID, bob.ID); err != nil {
		t.Fatal(err)
	}
	gateway.ExpireWorkingRoomsOnce(ctx, st, hub, time.Now().UTC())
	afterLeave, _ := reloaded.GetRoom(ctx, room.ID)
	if !afterLeave.WorkingPaused {
		t.Fatalf("after Bob left server, workingPaused=false, want true (never auto-resume)")
	}
	if len(afterLeave.Stops) != 0 {
		t.Fatalf("after Bob left server, stops=%+v, want empty", afterLeave.Stops)
	}
	msgs, _ := st.ListRoomMessages(ctx, room.ID, 20)
	foundLeaveLine := false
	for _, m := range msgs {
		if m.SystemNotice && strings.Contains(m.Body, "Bob is no longer in this room. Their stop is lifted.") {
			foundLeaveLine = true
		}
	}
	if !foundLeaveLine {
		t.Errorf("missing system notice after Bob left server with a stop standing")
	}
	// Plain member cannot lift the orphaned stop; owner Alice can.
	erin, err := st.UpsertUserBySubject(ctx, "rs-erin-"+tag, "Erin", "", "")
	if err != nil {
		t.Fatal(err)
	}
	_ = st.AddServerMember(ctx, sv.ID, erin.ID, "member")
	erinSess, _ := st.CreateSession(ctx, erin.ID)
	r, _ = doReq("PATCH", "/api/rooms/"+room.ID+"/work", erinSess, "", map[string]any{"workingPaused": false})
	if r.StatusCode != 403 {
		t.Fatalf("plain member lifting orphaned stop = %d, want 403", r.StatusCode)
	}
	r, d = doReq("PATCH", "/api/rooms/"+room.ID+"/work", aliceSess, "", map[string]any{"workingPaused": false})
	if r.StatusCode != 200 || d["workingPaused"] == true {
		t.Fatalf("owner lifting orphaned stop = %d workingPaused=%v, want 200 + false", r.StatusCode, d["workingPaused"])
	}

	// 9. Private room removal: Erin stops priv, then is removed from priv -> stop lifted, room stays stopped.
	_ = st.AddRoomMember(ctx, priv.ID, erin.ID, "member")
	r, _ = doReq("PATCH", "/api/rooms/"+priv.ID+"/work", erinSess, "", map[string]any{"workingPaused": true})
	if r.StatusCode != 200 {
		t.Fatalf("erin stop priv = %d", r.StatusCode)
	}
	if _, err := pool.Exec(ctx, `DELETE FROM room_members WHERE room_id = $1 AND user_id = $2`, priv.ID, erin.ID); err != nil {
		t.Fatal(err)
	}
	gateway.ExpireWorkingRoomsOnce(ctx, st, hub, time.Now().UTC())
	privAfter, _ := reloaded.GetRoom(ctx, priv.ID)
	if !privAfter.WorkingPaused || len(privAfter.Stops) != 0 {
		t.Fatalf("priv after removal: workingPaused=%v stops=%+v, want true + empty", privAfter.WorkingPaused, privAfter.Stops)
	}
	r, _ = doReq("PATCH", "/api/rooms/"+priv.ID+"/work", aliceSess, "", map[string]any{"workingPaused": false})
	if r.StatusCode != 200 {
		t.Fatalf("owner resume priv after removal = %d", r.StatusCode)
	}

	// 10. Account removal: ON DELETE CASCADE removes stop row, rooms.working_paused stays true.
	if err := st.AddRoomMember(ctx, priv.ID, erin.ID, "member"); err != nil {
		t.Fatal(err)
	}
	r, _ = doReq("PATCH", "/api/rooms/"+priv.ID+"/work", erinSess, "", map[string]any{"workingPaused": true})
	if r.StatusCode != 200 {
		t.Fatalf("erin re-stop priv = %d", r.StatusCode)
	}
	// Clear Erin's authored messages first due to the pre-existing single-sender CHECK on messages.
	if _, err := pool.Exec(ctx, `DELETE FROM messages WHERE sender_user_id = $1`, erin.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `DELETE FROM users WHERE id = $1`, erin.ID); err != nil {
		t.Fatal(err)
	}
	privDel, _ := reloaded.GetRoom(ctx, priv.ID)
	if !privDel.WorkingPaused || len(privDel.Stops) != 0 {
		t.Fatalf("priv after account delete: workingPaused=%v stops=%+v, want true + empty", privDel.WorkingPaused, privDel.Stops)
	}

	// 11. ReconcileRoomStops never invents an owner stop on restart, and clears stale rows if lifted on older binary.
	if _, err := pool.Exec(ctx, `DELETE FROM room_stops WHERE room_id = $1`, room.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE rooms SET working_paused = true WHERE id = $1`, room.ID); err != nil {
		t.Fatal(err)
	}
	if err := st.ReconcileRoomStops(ctx); err != nil {
		t.Fatal(err)
	}
	rec1, _ := reloaded.GetRoom(ctx, room.ID)
	if !rec1.WorkingPaused || len(rec1.Stops) != 0 {
		t.Fatalf("reconcile orphaned stop = workingPaused:%v stops:%+v, want true + empty", rec1.WorkingPaused, rec1.Stops)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO room_stops (room_id, user_id) VALUES ($1, $2) ON CONFLICT DO NOTHING`, room.ID, alice.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE rooms SET working_paused = false WHERE id = $1`, room.ID); err != nil {
		t.Fatal(err)
	}
	if err := st.ReconcileRoomStops(ctx); err != nil {
		t.Fatal(err)
	}
	rec2, _ := reloaded.GetRoom(ctx, room.ID)
	if len(rec2.Stops) != 0 {
		t.Fatalf("reconcile lifted stop = %+v, want empty", rec2.Stops)
	}
}
