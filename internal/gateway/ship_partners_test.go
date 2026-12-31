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
	"github.com/cpuchip/ai-chattermax/internal/ship"
	"github.com/cpuchip/ai-chattermax/internal/store"
)

func TestShipPartnersPresenceAndMembership(t *testing.T) {
	dsn := os.Getenv("CHATTERMAX_TEST_DSN")
	if dsn == "" {
		t.Skip("set CHATTERMAX_TEST_DSN to run ship partner presence tests")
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
	suf := fmt.Sprintf("ship-part-%d", time.Now().UnixNano())

	alice, err := st.UpsertUserBySubject(ctx, "pa-"+suf, "Alice", "", "")
	if err != nil {
		t.Fatalf("alice: %v", err)
	}
	bob, err := st.UpsertUserBySubject(ctx, "pb-"+suf, "Bob", "", "")
	if err != nil {
		t.Fatalf("bob: %v", err)
	}
	sv, err := st.CreateServer(ctx, "sv-"+suf, "Harbor "+suf, alice.ID)
	if err != nil {
		t.Fatalf("server: %v", err)
	}
	if err := st.AddServerMember(ctx, sv.ID, bob.ID, "member"); err != nil {
		t.Fatalf("add bob: %v", err)
	}
	otherSv, err := st.CreateServer(ctx, "sv-other-"+suf, "Other "+suf, alice.ID)
	if err != nil {
		t.Fatalf("other server: %v", err)
	}

	// Valid partner persona on sv with an active key.
	partner, err := st.CreatePersona(ctx, sv.ID, alice.ID, "helper-"+suf, "Helper", "", "claude")
	if err != nil {
		t.Fatalf("create partner: %v", err)
	}
	if _, err := st.MintPersonaKey(ctx, partner.ID, "main"); err != nil {
		t.Fatalf("mint partner key: %v", err)
	}
	keys, err := st.ListPersonaKeys(ctx, partner.ID)
	if err != nil || len(keys) == 0 {
		t.Fatalf("list partner keys: %v len=%d", err, len(keys))
	}
	partnerKey := keys[0]
	// Persona on ANOTHER server (with key) and bogus ID must NEVER appear.
	foreignPartner, err := st.CreatePersona(ctx, otherSv.ID, alice.ID, "foreign-"+suf, "Foreign", "", "claude")
	if err != nil {
		t.Fatalf("create foreign partner: %v", err)
	}
	if _, err := st.MintPersonaKey(ctx, foreignPartner.ID, "main"); err != nil {
		t.Fatalf("mint foreign key: %v", err)
	}
	// Persona on sv WITHOUT any key must NEVER appear.
	keylessPartner, err := st.CreatePersona(ctx, sv.ID, alice.ID, "keyless-"+suf, "Keyless", "", "claude")
	if err != nil {
		t.Fatalf("create keyless partner: %v", err)
	}

	var clockMu sync.Mutex
	now := time.Date(2026, 12, 31, 3, 0, 0, 0, time.UTC)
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
		Partners: map[string][]ship.PartnerConfig{
			alice.ID: {
				{ID: partner.ID, Name: "Helper", Look: "warm"},
				{ID: foreignPartner.ID, Name: "Foreign", Look: "cool"},
				{ID: keylessPartner.ID, Name: "Keyless", Look: "dim"},
				{ID: "not-a-uuid", Name: "Bogus", Look: "none"},
			},
		},
	}

	hub := NewHub()
	sm := NewShipManagerForTest(ctx, asset, st, hub, 10*time.Millisecond, 150*time.Second, 30*time.Second, nowFn)
	defer sm.Stop()
	hub.SetShipManager(sm)

	mkHuman := func(u store.User) *Client {
		c := &Client{hub: hub, send: make(chan []byte, 128), who: Participant{ID: u.ID, Name: u.DisplayName, Kind: "human"}, subs: map[string]bool{}}
		hub.register(c)
		return c
	}
	connectPersona := func(p store.Persona) *Client {
		c := &Client{
			hub:          hub,
			send:         make(chan []byte, 128),
			who:          Participant{ID: p.ID, Name: p.DisplayName, Kind: "persona"},
			subs:         map[string]bool{"room:test": true},
			subscribedAt: nowFn(),
		}
		hub.register(c)
		return c
	}
	drainStates := func(c *Client) []map[string]any {
		var out []map[string]any
		for {
			select {
			case raw := <-c.send:
				var m map[string]any
				if json.Unmarshal(raw, &m) == nil && m["type"] == "ship.state" {
					out = append(out, m)
				}
			default:
				return out
			}
		}
	}
	partnerIDsInState := func(m map[string]any) []string {
		crew, _ := m["crew"].([]any)
		var ids []string
		for _, item := range crew {
			cm, _ := item.(map[string]any)
			if cm["kind"] == "partner" {
				if id, ok := cm["id"].(string); ok {
					ids = append(ids, id)
				}
			}
		}
		sort.Strings(ids)
		return ids
	}
	waitForState := func(c *Client, timeout time.Duration, pred func(map[string]any) bool) (map[string]any, bool) {
		deadline := time.Now().Add(timeout)
		for time.Now().Before(deadline) {
			for _, m := range drainStates(c) {
				if pred(m) {
					return m, true
				}
			}
			time.Sleep(15 * time.Millisecond)
		}
		return nil, false
	}

	aliceC := mkHuman(alice)
	bobC := mkHuman(bob)
	// Connect foreign and keyless personas to prove they STILL never appear.
	foreignC := connectPersona(foreignPartner)
	keylessC := connectPersona(keylessPartner)
	defer hub.unregister(foreignC)
	defer hub.unregister(keylessC)

	// 1. Never connected = partner NOT there; aboard count is humans only.
	if err := sm.Join(ctx, aliceC, alice, sv.ID, "w1"); err != nil {
		t.Fatalf("alice join: %v", err)
	}
	if err := sm.Join(ctx, bobC, bob, sv.ID, "w2"); err != nil {
		t.Fatalf("bob join: %v", err)
	}
	sm.FlushIfDirty()
	stAlice := drainStates(aliceC)
	if len(stAlice) == 0 {
		t.Fatalf("expected initial ship.state for Alice")
	}
	if got := partnerIDsInState(stAlice[len(stAlice)-1]); len(got) != 0 {
		t.Fatalf("never-connected partner (or foreign/keyless/bogus) must not appear, got %v", got)
	}
	if cnt := sm.AboardCount(sv.ID); cnt != 2 {
		t.Fatalf("aboard count want 2 humans, got %d", cnt)
	}
	_ = drainStates(bobC)

	// 2. Nobody moves: partner connects -> BOTH Alice and Bob receive ship.state with partner!
	pConn1 := connectPersona(partner)
	if _, ok := waitForState(aliceC, 2*time.Second, func(m map[string]any) bool {
		ids := partnerIDsInState(m)
		return len(ids) == 1 && ids[0] == partner.ID
	}); !ok {
		t.Fatalf("Alice did not receive partner appearance without moving")
	}
	if _, ok := waitForState(bobC, 2*time.Second, func(m map[string]any) bool {
		ids := partnerIDsInState(m)
		return len(ids) == 1 && ids[0] == partner.ID
	}); !ok {
		t.Fatalf("Bob did not receive partner appearance without moving")
	}
	if cnt := sm.AboardCount(sv.ID); cnt != 2 {
		t.Fatalf("aboard count must stay humans-only (2) when partner appears, got %d", cnt)
	}

	// 3. Unchanged state sends NOTHING (no spurious broadcasts on periodic partner ticks).
	time.Sleep(120 * time.Millisecond)
	if extra := drainStates(aliceC); len(extra) != 0 {
		t.Fatalf("expected 0 ship.state frames when partner status unchanged, got %d", len(extra))
	}

	// 4. Listener that reconnects after every message does NOT flicker (stays aboard during <=60s gap, 0 frames sent).
	hub.unregister(pConn1)
	advance(20 * time.Second)
	time.Sleep(120 * time.Millisecond)
	if extra := drainStates(aliceC); len(extra) != 0 {
		t.Fatalf("expected 0 flicker frames during 20s disconnect gap, got %d", len(extra))
	}
	pConn2 := connectPersona(partner)
	time.Sleep(120 * time.Millisecond)
	if extra := drainStates(aliceC); len(extra) != 0 {
		t.Fatalf("expected 0 flicker frames on reconnect within 60s, got %d", len(extra))
	}

	// 5. Disconnect and stay silent 61s -> gone without anybody moving, seen by BOTH Alice and Bob!
	hub.unregister(pConn2)
	advance(61 * time.Second)
	if _, ok := waitForState(aliceC, 2*time.Second, func(m map[string]any) bool {
		return len(partnerIDsInState(m)) == 0
	}); !ok {
		t.Fatalf("Alice did not see partner leave after 61s silence without moving")
	}
	if _, ok := waitForState(bobC, 2*time.Second, func(m map[string]any) bool {
		return len(partnerIDsInState(m)) == 0
	}); !ok {
		t.Fatalf("Bob did not see partner leave after 61s silence without moving")
	}

	// 6. First picture on Join has connected partner AT ONCE (no waiting for next tick).
	sm.Leave(aliceC)
	sm.FlushIfDirty()
	_ = drainStates(aliceC)
	_ = drainStates(bobC)
	pConn3 := connectPersona(partner)
	if err := sm.Join(ctx, aliceC, alice, sv.ID, "w1-rejoin"); err != nil {
		t.Fatalf("alice rejoin: %v", err)
	}
	firstJoinStates := drainStates(aliceC)
	if len(firstJoinStates) == 0 {
		t.Fatalf("expected immediate ship.state on Join")
	}
	if got := partnerIDsInState(firstJoinStates[0]); len(got) != 1 || got[0] != partner.ID {
		t.Fatalf("first picture on Join must include live partner at once, got %v", got)
	}

	// 7. Person leaves -> partner gone from Bob's view too.
	sm.Leave(aliceC)
	if _, ok := waitForState(bobC, 2*time.Second, func(m map[string]any) bool {
		return len(partnerIDsInState(m)) == 0
	}); !ok {
		t.Fatalf("partner must leave when their person leaves")
	}

	// Reboard Alice with partner live, then test key revocation / removal off server:
	// gone AT ONCE at next membership look (NOT after 60s!).
	if err := sm.Join(ctx, aliceC, alice, sv.ID, "w1-revoke"); err != nil {
		t.Fatalf("alice rejoin2: %v", err)
	}
	_ = drainStates(aliceC)
	_ = drainStates(bobC)
	if err := st.RevokePersonaKey(ctx, partner.ID, partnerKey.ID); err != nil {
		t.Fatalf("revoke partner key: %v", err)
	}
	hub.unregister(pConn3)
	// Do NOT advance 60s! Membership look must remove the partner immediately.
	sm.CheckMembership(ctx)
	sm.FlushIfDirty()
	if _, ok := waitForState(aliceC, 2*time.Second, func(m map[string]any) bool {
		return len(partnerIDsInState(m)) == 0
	}); !ok {
		t.Fatalf("partner with revoked key must be gone immediately on CheckMembership, not after 60s")
	}
	if _, ok := waitForState(bobC, 2*time.Second, func(m map[string]any) bool {
		return len(partnerIDsInState(m)) == 0
	}); !ok {
		t.Fatalf("Bob must see revoked-key partner gone immediately on CheckMembership")
	}

	// 8. Agent disabled/taken off server is also gone AT ONCE at next membership look,
	// and after a chat restart (fresh ShipManager) nobody appears until connected.
	p2, err := st.CreatePersona(ctx, sv.ID, alice.ID, "helper2-"+suf, "Helper2", "", "claude")
	if err != nil {
		t.Fatalf("create p2: %v", err)
	}
	if _, err := st.MintPersonaKey(ctx, p2.ID, "main"); err != nil {
		t.Fatalf("mint p2 key: %v", err)
	}
	asset2 := &ship.Asset{
		ServerID:  sv.ID,
		Seats:     map[string]int{alice.ID: 0},
		AllowedAt: ship.DefaultAllowedAt(),
		Partners: map[string][]ship.PartnerConfig{
			alice.ID: {{ID: p2.ID, Name: "Helper2", Look: "warm"}},
		},
	}
	sm2 := NewShipManagerForTest(ctx, asset2, st, hub, 10*time.Millisecond, 150*time.Second, 30*time.Second, nowFn)
	defer sm2.Stop()
	aliceRestart := mkHuman(alice)
	if err := sm2.Join(ctx, aliceRestart, alice, sv.ID, "w-restart"); err != nil {
		t.Fatalf("alice restart join: %v", err)
	}
	restartStates := drainStates(aliceRestart)
	if len(restartStates) == 0 || len(partnerIDsInState(restartStates[0])) != 0 {
		t.Fatalf("after restart, disconnected partner must not appear before connecting")
	}
	// Connect p2 -> appears, then disable p2 -> gone AT ONCE on CheckMembership even while still within 60s!
	p2Conn := connectPersona(p2)
	if _, ok := waitForState(aliceRestart, 2*time.Second, func(m map[string]any) bool {
		ids := partnerIDsInState(m)
		return len(ids) == 1 && ids[0] == p2.ID
	}); !ok {
		t.Fatalf("p2 did not appear after connecting on fresh ShipManager")
	}
	if err := st.DisablePersona(ctx, p2.ID); err != nil {
		t.Fatalf("disable p2: %v", err)
	}
	sm2.CheckMembership(ctx)
	sm2.FlushIfDirty()
	if _, ok := waitForState(aliceRestart, 2*time.Second, func(m map[string]any) bool {
		return len(partnerIDsInState(m)) == 0
	}); !ok {
		t.Fatalf("disabled persona must be gone immediately on CheckMembership, even while connection/grace is active")
	}
	hub.unregister(p2Conn)

	// 9. Empty SHIP_PARTNERS setting = nobody.
	assetEmpty := &ship.Asset{
		ServerID:  sv.ID,
		Seats:     map[string]int{alice.ID: 0},
		AllowedAt: ship.DefaultAllowedAt(),
		Partners:  map[string][]ship.PartnerConfig{},
	}
	smEmpty := NewShipManagerForTest(ctx, assetEmpty, st, hub, 10*time.Millisecond, 150*time.Second, 30*time.Second, nowFn)
	defer smEmpty.Stop()
	aliceEmpty := mkHuman(alice)
	if err := smEmpty.Join(ctx, aliceEmpty, alice, sv.ID, "w-empty"); err != nil {
		t.Fatalf("alice empty join: %v", err)
	}
	emptyStates := drainStates(aliceEmpty)
	if len(emptyStates) == 0 || len(partnerIDsInState(emptyStates[0])) != 0 {
		t.Fatalf("empty SHIP_PARTNERS must attach nobody")
	}
}
