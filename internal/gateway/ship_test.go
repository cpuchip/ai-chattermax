package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/cpuchip/ai-chattermax/internal/db"
	"github.com/cpuchip/ai-chattermax/internal/dnd"
	"github.com/cpuchip/ai-chattermax/internal/ship"
	"github.com/cpuchip/ai-chattermax/internal/store"
)

func TestShipGatewayEndToEnd(t *testing.T) {
	dsn := os.Getenv("CHATTERMAX_TEST_DSN")
	if dsn == "" {
		t.Skip("set CHATTERMAX_TEST_DSN to run ship gateway tests")
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	pool, err := db.Open(ctx, dsn)
	if err != nil {
		t.Fatalf("open: %v", err)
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
		sqlBytes, _ := os.ReadFile(f)
		if _, err := conn.Exec(ctx, string(sqlBytes)); err != nil {
			_, _ = conn.Exec(ctx, `SELECT pg_advisory_unlock(7384001)`)
			conn.Release()
			t.Fatalf("apply %s: %v", f, err)
		}
	}
	_, _ = conn.Exec(ctx, `SELECT pg_advisory_unlock(7384001)`)
	conn.Release()

	st := store.New(pool)
	suf := fmt.Sprintf("ship-%d", time.Now().UnixNano())

	alice, _ := st.UpsertUserBySubject(ctx, "sa-"+suf, "Alice", "", "")
	bob, _ := st.UpsertUserBySubject(ctx, "sb-"+suf, "Bob", "", "")
	cora, _ := st.UpsertUserBySubject(ctx, "sc-"+suf, "Cora", "", "")
	sv, _ := st.CreateServer(ctx, "sv-"+suf, "Ship "+suf, alice.ID)
	_ = st.AddServerMember(ctx, sv.ID, bob.ID, "member")
	// Cora is NOT a member of sv.
	persona, _ := st.CreatePersona(ctx, sv.ID, alice.ID, "bot-"+suf, "Helper", "", "claude")

	var clockMu sync.Mutex
	now := time.Date(2026, 12, 30, 1, 0, 0, 0, time.UTC)
	nowFn := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		clockMu.Lock()
		now = now.Add(d)
		clockMu.Unlock()
	}

	asset := &ship.Asset{
		ServerID:  sv.ID,
		Seats:     map[string]int{alice.ID: 0, bob.ID: 1},
		AllowedAt: ship.DefaultAllowedAt(),
		Partners:  map[string][]ship.PartnerConfig{}, // empty in step 1
	}

	hub := NewHub()
	sm := NewShipManagerForTest(ctx, asset, st, hub, 10*time.Millisecond, 150*time.Second, 30*time.Second, nowFn)
	defer sm.Stop()
	hub.SetShipManager(sm)
	h := NewHandler(hub, st, nil, dnd.New("", ""))

	mkClient := func(id, name, kind string) *Client {
		c := &Client{hub: hub, send: make(chan []byte, 128), who: Participant{ID: id, Name: name, Kind: kind}, subs: map[string]bool{}}
		hub.register(c)
		return c
	}
	drainType := func(c *Client, typ string) []map[string]any {
		var out []map[string]any
		for {
			select {
			case raw := <-c.send:
				var m map[string]any
				if json.Unmarshal(raw, &m) == nil && m["type"] == typ {
					out = append(out, m)
				}
			default:
				return out
			}
		}
	}

	aliceW1 := mkClient(alice.ID, alice.DisplayName, "human")
	aliceW2 := mkClient(alice.ID, alice.DisplayName, "human")
	bobC := mkClient(bob.ID, bob.DisplayName, "human")
	coraC := mkClient(cora.ID, cora.DisplayName, "human")
	botC := mkClient(persona.ID, persona.DisplayName, "persona")

	// 1. Agent joins -> ship.error (never chat error), NO ship.state!
	h.handleShipJoin(botC, clientFrame{Type: "ship.join", ServerID: sv.ID}, nil, &persona)
	if errs := drainType(botC, "ship.error"); len(errs) != 1 {
		t.Fatalf("agent ship.join expected 1 ship.error, got %+v", errs)
	}
	if states := drainType(botC, "ship.state"); len(states) != 0 {
		t.Fatalf("agent must never receive ship.state, got %+v", states)
	}

	// 2. Non-member Cora joins -> ship.error, NO ship.state!
	h.handleShipJoin(coraC, clientFrame{Type: "ship.join", ServerID: sv.ID}, &cora, nil)
	if errs := drainType(coraC, "ship.error"); len(errs) != 1 {
		t.Fatalf("non-member ship.join expected 1 ship.error, got %+v", errs)
	}
	if states := drainType(coraC, "ship.state"); len(states) != 0 {
		t.Fatalf("non-member must never receive ship.state, got %+v", states)
	}

	findCrew := func(list []any, id string) map[string]any {
		for _, item := range list {
			m := item.(map[string]any)
			if m["id"] == id {
				return m
			}
		}
		return nil
	}

	// 3. Alice (fixed seat 0) and Bob (dynamic seat 3) join.
	h.handleShipJoin(aliceW1, clientFrame{Type: "ship.join", ServerID: sv.ID, Win: "w1"}, &alice, nil)
	h.handleShipJoin(bobC, clientFrame{Type: "ship.join", ServerID: sv.ID, Win: "b1"}, &bob, nil)
	sm.FlushIfDirty()
	aStates := drainType(aliceW1, "ship.state")
	if len(aStates) == 0 {
		t.Fatalf("alice expected ship.state")
	}
	last := aStates[len(aStates)-1]
	if last["you"] != alice.ID {
		t.Fatalf("expected you=%s, got %v", alice.ID, last["you"])
	}
	crew := last["crew"].([]any)
	if len(crew) != 2 {
		t.Fatalf("expected 2 crew aboard, got %d (%+v)", len(crew), crew)
	}
	cAlice := findCrew(crew, alice.ID)
	cBob := findCrew(crew, bob.ID)
	if cAlice == nil || int(cAlice["seat"].(float64)) != 0 {
		t.Fatalf("alice expected fixed seat 0, got %+v", cAlice)
	}
	if cBob == nil || int(cBob["seat"].(float64)) != 1 {
		t.Fatalf("bob expected fixed seat 1, got %+v", cBob)
	}
	// Unseated server member cannot board (step 1: seats 0..2 only).
	unseated, _ := st.UpsertUserBySubject(ctx, "su-"+suf, "Unseated", "", "")
	_ = st.AddServerMember(ctx, sv.ID, unseated.ID, "member")
	unseatedC := mkClient(unseated.ID, unseated.DisplayName, "human")
	h.handleShipJoin(unseatedC, clientFrame{Type: "ship.join", ServerID: sv.ID}, &unseated, nil)
	if errs := drainType(unseatedC, "ship.error"); len(errs) != 1 {
		t.Fatalf("unseated member ship.join expected 1 ship.error, got %+v", errs)
	}
	// Idle flush emits ZERO frames when nothing changed.
	_ = drainType(bobC, "ship.state")
	sm.FlushIfDirty()
	if idle := drainType(bobC, "ship.state"); len(idle) != 0 {
		t.Fatalf("idle FlushIfDirty must emit 0 frames, got %d", len(idle))
	}

	// 4. Invalid ship.me (NaN/string/1e9/bad at) rejected with ship.error; forged id/name/seat ignored!
	for _, badJSON := range []string{
		fmt.Sprintf(`{"type":"ship.me","serverId":%q,"at":"seat","e":[1e9,0,0],"y":0,"p":0}`, sv.ID),
		fmt.Sprintf(`{"type":"ship.me","serverId":%q,"at":"seat","e":["NaN",0,0],"y":0,"p":0}`, sv.ID),
		fmt.Sprintf(`{"type":"ship.me","serverId":%q,"at":"seat","e":[1,0,0],"y":"bad","p":0}`, sv.ID),
		fmt.Sprintf(`{"type":"ship.me","serverId":%q,"at":"mars","e":[1,0,0],"y":0,"p":0}`, sv.ID),
	} {
		h.handleShipMe(aliceW1, []byte(badJSON), &alice, nil)
		if errs := drainType(aliceW1, "ship.error"); len(errs) != 1 {
			t.Fatalf("expected ship.error for bad pose %s, got %+v", badJSON, errs)
		}
	}
	// Forged id/name/seat in ship.me MUST be ignored (server uses Alice's session identity!).
	forged := fmt.Sprintf(`{"type":"ship.me","serverId":%q,"id":%q,"name":"Impostor","seat":6,"at":"nest","e":[1.5,-1.0,0.5],"y":0.4,"p":-0.1}`, sv.ID, bob.ID)
	h.handleShipMe(aliceW1, []byte(forged), &alice, nil)
	sm.FlushIfDirty()
	bStates := drainType(bobC, "ship.state")
	if len(bStates) == 0 {
		t.Fatalf("bob expected updated ship.state after alice moved")
	}
	bCrew := bStates[len(bStates)-1]["crew"].([]any)
	aEntry := findCrew(bCrew, alice.ID)
	if aEntry == nil || aEntry["name"] != "Alice" || int(aEntry["seat"].(float64)) != 0 || aEntry["at"] != "nest" {
		t.Fatalf("forged fields must be ignored; expected Alice at nest seat 0, got %+v", aEntry)
	}

	// 5. Two windows of one person = ONE crew entry; front window drives pose; closing one keeps Alice aboard.
	h.handleShipJoin(aliceW2, clientFrame{Type: "ship.join", ServerID: sv.ID, Win: "w2"}, &alice, nil)
	// Background window w1 sends pose with front:false -> must NOT overwrite front window w2!
	h.handleShipMe(aliceW2, []byte(fmt.Sprintf(`{"type":"ship.me","serverId":%q,"win":"w2","at":"window","e":[2,0,0],"y":0.2,"p":0,"front":true}`, sv.ID)), &alice, nil)
	h.handleShipMe(aliceW1, []byte(fmt.Sprintf(`{"type":"ship.me","serverId":%q,"win":"w1","at":"outside","e":[3,0,0],"y":0.3,"p":0,"front":false}`, sv.ID)), &alice, nil)
	sm.FlushIfDirty()
	bStates = drainType(bobC, "ship.state")
	bCrew = bStates[len(bStates)-1]["crew"].([]any)
	if len(bCrew) != 2 {
		t.Fatalf("two windows of Alice must still be 1 person (2 total crew), got %d", len(bCrew))
	}
	if aWin := findCrew(bCrew, alice.ID); aWin == nil || aWin["at"] != "window" {
		t.Fatalf("front window w2 ('window') must win over background w1, got %+v", aWin)
	}
	// Closing w2 promotes w1 without removing Alice from the ship.
	h.handleShipLeave(aliceW2, &alice, nil)
	sm.FlushIfDirty()
	if sm.AboardCount(sv.ID) != 2 {
		t.Fatalf("closing 1 of Alice's 2 windows must keep Alice aboard, count=%d", sm.AboardCount(sv.ID))
	}

	// 6. Rate limit: >12 me/s from one connection are dropped.
	advance(2 * time.Second)
	accepted := 0
	for i := 0; i < 16; i++ {
		ok, err := sm.UpdatePose(bobC, sv.ID, "b1", "table", []float64{float64(i), 0, 0}, 0, 0, nil)
		if err != nil {
			t.Fatalf("valid pose %d err: %v", i, err)
		}
		if ok {
			accepted++
		}
	}
	if accepted != 12 {
		t.Fatalf("expected exactly 12 me/s accepted, got %d", accepted)
	}

	// 7. Table persists across server restart while places are gone, and rapid writes (<400ms) are throttled.
	star := "star"
	h.handleShipTable(aliceW1, clientFrame{Type: "ship.table", ServerID: sv.ID, What: &star}, &alice, nil)
	// Immediate second write (within 400ms) to clear is throttled silently so "star" stays.
	empty := ""
	h.handleShipTable(aliceW1, clientFrame{Type: "ship.table", ServerID: sv.ID, What: &empty}, &alice, nil)
	if errs := drainType(aliceW1, "ship.error"); len(errs) != 0 {
		t.Fatalf("throttled ship.table must drop silently without ship.error, got %+v", errs)
	}
	badItem := "spaceship"
	h.handleShipTable(aliceW1, clientFrame{Type: "ship.table", ServerID: sv.ID, What: &badItem}, &alice, nil)
	if errs := drainType(aliceW1, "ship.error"); len(errs) != 1 {
		t.Fatalf("invalid table item expected 1 ship.error, got %+v", errs)
	}

	// 8. Member removed directly from server_members in DB -> CheckMembership evicts Bob!
	if _, err := pool.Exec(ctx, `DELETE FROM server_members WHERE server_id = $1::uuid AND user_id = $2::uuid`, sv.ID, bob.ID); err != nil {
		t.Fatal(err)
	}
	sm.CheckMembership(ctx)
	if kicked := drainType(bobC, "ship.kicked"); len(kicked) != 1 {
		t.Fatalf("removed member Bob expected ship.kicked, got %+v", kicked)
	}
	if sm.AboardCount(sv.ID) != 1 {
		t.Fatalf("expected only Alice aboard after Bob evicted, count=%d", sm.AboardCount(sv.ID))
	}

	// 9. Silence of 150 seconds removes Alice automatically!
	advance(151 * time.Second)
	sm.SweepSilent()
	if sm.AboardCount(sv.ID) != 0 {
		t.Fatalf("expected 0 aboard after 151s silence, got %d", sm.AboardCount(sv.ID))
	}

	// 10. Server restart: new ShipManager loads persisted table ("star") with empty crew (places gone!).
	sm2 := NewShipManagerForTest(ctx, asset, st, hub, 10*time.Millisecond, 150*time.Second, 30*time.Second, nowFn)
	defer sm2.Stop()
	hub.SetShipManager(sm2)
	if sm2.AboardCount(sv.ID) != 0 {
		t.Fatalf("after restart aboard count must be 0, got %d", sm2.AboardCount(sv.ID))
	}
	_ = drainType(aliceW1, "ship.state")
	h.handleShipJoin(aliceW1, clientFrame{Type: "ship.join", ServerID: sv.ID, Win: "w3"}, &alice, nil)
	rStates := drainType(aliceW1, "ship.state")
	if len(rStates) == 0 {
		t.Fatalf("alice expected ship.state after restart")
	}
	rLast := rStates[len(rStates)-1]
	rCrew := rLast["crew"].([]any)
	if len(rCrew) != 1 || rCrew[0].(map[string]any)["at"] != "outside" {
		t.Fatalf("after restart places must reset to fresh join ('outside'), got %+v", rCrew)
	}
	rTable := rLast["table"].(map[string]any)
	if rTable["what"] != "star" || rTable["by"] != alice.ID || rTable["byName"] != "Alice" {
		t.Fatalf("after restart ship_table 'star' with byName must persist, got %+v", rTable)
	}

	// 11. Slow line coalescing: Client with shipNotify holds ONLY the newest state!
	slowC := &Client{hub: hub, send: make(chan []byte, 4), shipNotify: make(chan struct{}, 1), who: Participant{ID: alice.ID, Name: "Alice", Kind: "human"}, subs: map[string]bool{}}
	slowC.enqueueShipState([]byte(`{"seq":1}`))
	slowC.enqueueShipState([]byte(`{"seq":2}`))
	slowC.enqueueShipState([]byte(`{"seq":3}`))
	got := string(slowC.takeShipState())
	if got != `{"seq":3}` {
		t.Fatalf("slow line must receive only newest state seq=3, got %s", got)
	}
}
