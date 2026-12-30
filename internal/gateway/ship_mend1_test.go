package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand"
	"os"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/cpuchip/ai-chattermax/internal/db"
	"github.com/cpuchip/ai-chattermax/internal/ship"
	"github.com/cpuchip/ai-chattermax/internal/store"
)

// TestShipMend1 verifies all server-side fixes from mend round 1:
//  1. 151 s silence sweep -> next ship.me / ship.table returns ship.rejoin (never chat error) -> rejoin restores aboard.
//  2. Ship errors travel as type "ship.error", never chat "error".
//  3. 12 me/s rate limit handles 400 words at 125 ms pace with +/-12 ms timer jitter (0 dropped).
//  4. ship.table has a 400 ms per-connection brake and serializes DB + memory updates under one lock.
//  5. Rapid concurrent join/leave broadcasts converge to the real aboard count.
func TestShipMend1(t *testing.T) {
	dsn := os.Getenv("CHATTERMAX_TEST_DSN")
	if dsn == "" {
		t.Skip("set CHATTERMAX_TEST_DSN to run ship mend tests")
	}
	ctx := context.Background()
	pool, err := db.Open(ctx, dsn)
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer pool.Close()
	if err := db.Migrate(ctx, pool, os.DirFS("../..")); err != nil {
		t.Fatalf("db.Migrate: %v", err)
	}
	st := store.New(pool)
	suf := strconv.FormatInt(time.Now().UnixNano(), 36)

	alice, err := st.UpsertUserBySubject(ctx, "sm1-a-"+suf, "Alice", "", "")
	if err != nil {
		t.Fatal(err)
	}
	bob, err := st.UpsertUserBySubject(ctx, "sm1-b-"+suf, "Bob", "", "")
	if err != nil {
		t.Fatal(err)
	}
	sv, err := st.CreateServer(ctx, "sm1-sv-"+suf, "Ship Mend", alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.AddServerMember(ctx, sv.ID, bob.ID, "member"); err != nil {
		t.Fatal(err)
	}

	var clockMu sync.Mutex
	fakeNow := time.Date(2026, 12, 30, 1, 0, 0, 0, time.UTC)
	nowFn := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return fakeNow
	}
	advance := func(d time.Duration) {
		clockMu.Lock()
		fakeNow = fakeNow.Add(d)
		clockMu.Unlock()
	}

	hub := NewHub()
	asset := &ship.Asset{
		ServerID:  sv.ID,
		Seats:     map[string]int{alice.ID: 0, bob.ID: 1},
		AllowedAt: ship.DefaultAllowedAt(),
	}
	sm := NewShipManagerForTest(ctx, asset, st, hub, 10*time.Millisecond, 150*time.Second, 30*time.Second, nowFn)
	defer sm.Stop()
	hub.SetShipManager(sm)
	h := &Handler{store: st, hub: hub}

	mkClient := func(id, name string) *Client {
		return &Client{
			hub:        hub,
			send:       make(chan []byte, 256),
			shipNotify: make(chan struct{}, 1),
			who:        Participant{ID: id, Name: name, Kind: "human"},
			subs:       map[string]bool{},
		}
	}
	drainAll := func(c *Client) []map[string]any {
		var out []map[string]any
		for {
			select {
			case raw := <-c.send:
				var m map[string]any
				if json.Unmarshal(raw, &m) == nil {
					out = append(out, m)
				}
			default:
				return out
			}
		}
	}
	countType := func(frames []map[string]any, typ string) int {
		n := 0
		for _, f := range frames {
			if f["type"] == typ {
				n++
			}
		}
		return n
	}

	ca := mkClient(alice.ID, alice.DisplayName)
	cb := mkClient(bob.ID, bob.DisplayName)
	hub.register(ca)
	hub.register(cb)
	defer hub.unregister(ca)
	defer hub.unregister(cb)

	// 1. Silent for 151s -> SweepSilent removes Alice -> next ship.me gets ship.rejoin (NOT error) -> rejoin restores aboard.
	t.Run("rejoin_after_151s_silence", func(t *testing.T) {
		h.handleShipJoin(ca, clientFrame{Type: "ship.join", ServerID: sv.ID, Win: "w1"}, &alice, nil)
		_ = drainAll(ca)
		advance(151 * time.Second)
		sm.SweepSilent()
		if sm.AboardCount(sv.ID) != 0 {
			t.Fatalf("expected 0 aboard after 151s silence, got %d", sm.AboardCount(sv.ID))
		}

		meRaw := fmt.Sprintf(`{"type":"ship.me","serverId":%q,"win":"w1","at":"seat","e":[0,0,0],"y":0,"p":0}`, sv.ID)
		h.handleShipMe(ca, []byte(meRaw), &alice, nil)
		frames := drainAll(ca)
		if countType(frames, "ship.rejoin") != 1 || countType(frames, "error") != 0 {
			t.Fatalf("swept ship.me must emit 1 ship.rejoin and 0 chat errors, got %+v", frames)
		}

		star := "star"
		h.handleShipTable(ca, clientFrame{Type: "ship.table", ServerID: sv.ID, What: &star}, &alice, nil)
		frames = drainAll(ca)
		if countType(frames, "ship.rejoin") != 1 || countType(frames, "error") != 0 {
			t.Fatalf("swept ship.table must emit 1 ship.rejoin and 0 chat errors, got %+v", frames)
		}

		// Rejoining brings Alice back aboard immediately.
		h.handleShipJoin(ca, clientFrame{Type: "ship.join", ServerID: sv.ID, Win: "w1"}, &alice, nil)
		if sm.AboardCount(sv.ID) != 1 {
			t.Fatalf("expected Alice aboard again after ship.rejoin -> ship.join, got %d", sm.AboardCount(sv.ID))
		}
		_ = drainAll(ca)
	})

	// Ensure Alice is aboard for subsequent subtests even if subtest 1 failed on old head.
	h.handleShipJoin(ca, clientFrame{Type: "ship.join", ServerID: sv.ID, Win: "w1"}, &alice, nil)
	_ = drainAll(ca)

	// 2. Ship errors use type "ship.error", never chat "error".
	t.Run("dedicated_ship_error_type", func(t *testing.T) {
		badPose := fmt.Sprintf(`{"type":"ship.me","serverId":%q,"at":"mars","e":[0,0,0],"y":0,"p":0}`, sv.ID)
		h.handleShipMe(ca, []byte(badPose), &alice, nil)
		frames := drainAll(ca)
		if countType(frames, "ship.error") != 1 || countType(frames, "error") != 0 {
			t.Fatalf("bad ship.me must emit ship.error (never chat error), got %+v", frames)
		}
	})

	// 3. 12 me/s rate limit drops 0 of 400 words at 125 ms pace with +/-12 ms timer jitter.
	t.Run("rate_limit_12_me_per_sec_jitter", func(t *testing.T) {
		rng := rand.New(rand.NewSource(42))
		advance(5 * time.Second)
		base := nowFn()
		dropped := 0
		for i := 0; i < 400; i++ {
			jitter := time.Duration(rng.Intn(25)) * time.Millisecond
			clockMu.Lock()
			fakeNow = base.Add(time.Duration(i)*125*time.Millisecond + jitter)
			clockMu.Unlock()
			ok, err := sm.UpdatePose(ca, sv.ID, "w1", "seat", []float64{1, 1, 1}, float64(i), 0, nil)
			if err != nil {
				t.Fatalf("UpdatePose %d err: %v", i, err)
			}
			if !ok {
				dropped++
			}
		}
		if dropped != 0 {
			t.Fatalf("12 me/s limit must drop 0 of 400 jittered 125ms poses, dropped %d", dropped)
		}
	})

	// 4. ship.table brake (400 ms per connection) + serialized DB/memory consistency under concurrent star/clear.
	t.Run("table_brake_and_lock_consistency", func(t *testing.T) {
		h.handleShipJoin(cb, clientFrame{Type: "ship.join", ServerID: sv.ID, Win: "b1"}, &bob, nil)
		advance(2 * time.Second)
		acceptedWrites := 0
		for i := 0; i < 25; i++ {
			if err := sm.SetTable(ctx, ca, sv.ID, "star"); err == nil {
				acceptedWrites++
			}
		}
		if acceptedWrites != 1 {
			t.Fatalf("25 instant SetTable calls must accept only 1 (400ms brake), accepted %d", acceptedWrites)
		}

		differ := 0
		for i := 0; i < 120; i++ {
			advance(500 * time.Millisecond)
			var wg sync.WaitGroup
			wg.Add(2)
			go func() { defer wg.Done(); _ = sm.SetTable(ctx, ca, sv.ID, "star") }()
			go func() { defer wg.Done(); _ = sm.SetTable(ctx, cb, sv.ID, "") }()
			wg.Wait()
			dbRow, err := st.GetShipTable(ctx, sv.ID)
			if err != nil {
				t.Fatalf("GetShipTable: %v", err)
			}
			sm.mu.Lock()
			memRow := sm.table
			sm.mu.Unlock()
			if (dbRow == nil) != (memRow == nil) {
				differ++
			}
		}
		if differ != 0 {
			t.Fatalf("concurrent star/clear must never leave DB and memory disagreeing, differed %d times", differ)
		}
	})

	// 5. Concurrent join/leave converges broadcasted ship.aboard to exact live AboardCount.
	t.Run("aboard_broadcast_converges", func(t *testing.T) {
		var jwg sync.WaitGroup
		for i := 0; i < 20; i++ {
			jwg.Add(2)
			go func() {
				defer jwg.Done()
				_ = sm.Join(ctx, cb, bob, sv.ID, "b1")
			}()
			go func() {
				defer jwg.Done()
				sm.Leave(cb)
			}()
		}
		jwg.Wait()
		sm.Leave(cb)
		if sm.AboardCount(sv.ID) != 1 {
			t.Fatalf("expected 1 aboard after Bob left, got %d", sm.AboardCount(sv.ID))
		}
		frames := drainAll(ca)
		lastCount := -1
		for _, f := range frames {
			if f["type"] == "ship.aboard" {
				if c, ok := f["count"].(float64); ok {
					lastCount = int(c)
				}
			}
		}
		if lastCount != 1 {
			t.Fatalf("final ship.aboard broadcast must match real aboard count 1, got %d", lastCount)
		}
	})
}
