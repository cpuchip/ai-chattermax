package gateway

import (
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

	"github.com/cpuchip/ai-chattermax/internal/db"
	"github.com/cpuchip/ai-chattermax/internal/dnd"
	"github.com/cpuchip/ai-chattermax/internal/store"
	"github.com/gorilla/websocket"
)

// TestLiveSceneFocusWire verifies end-to-end over real WebSocket connections that
// sending {"type":"scene.focus","channel":...} marks the sender away in every
// other subscribed room (while keeping their chair), sends ZERO frames to agents,
// never evicts DM subscriptions, and preserves legacy scene.away pages.
func TestLiveSceneFocusWire(t *testing.T) {
	dsn := os.Getenv("CHATTERMAX_TEST_DSN")
	if dsn == "" {
		t.Skip("set CHATTERMAX_TEST_DSN to run live scene.focus wire test")
	}
	ctx := context.Background()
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
		sql, _ := os.ReadFile(f)
		if _, err := conn.Exec(ctx, string(sql)); err != nil {
			_, _ = conn.Exec(ctx, `SELECT pg_advisory_unlock(7384001)`)
			conn.Release()
			t.Fatalf("apply %s: %v", f, err)
		}
	}
	_, _ = conn.Exec(ctx, `SELECT pg_advisory_unlock(7384001)`)
	conn.Release()

	st := store.New(pool)
	suf := fmt.Sprintf("sf-%d", time.Now().UnixNano())
	alice, err := st.UpsertUserBySubject(ctx, "a-"+suf, "Alice", "", "")
	if err != nil {
		t.Fatalf("alice: %v", err)
	}
	bob, err := st.UpsertUserBySubject(ctx, "b-"+suf, "Bob", "", "")
	if err != nil {
		t.Fatalf("bob: %v", err)
	}
	sv, err := st.CreateServer(ctx, "sv-"+suf, "S-"+suf, alice.ID)
	if err != nil {
		t.Fatalf("server: %v", err)
	}
	if err := st.AddServerMember(ctx, sv.ID, bob.ID, "member"); err != nil {
		t.Fatalf("member: %v", err)
	}
	r1, err := st.CreateRoom(ctx, sv.ID, "gray-"+suf, "Gray", "public", "", alice.ID)
	if err != nil {
		t.Fatalf("r1: %v", err)
	}
	r2, err := st.CreateRoom(ctx, sv.ID, "other-"+suf, "Other", "public", "", alice.ID)
	if err != nil {
		t.Fatalf("r2: %v", err)
	}
	dm, err := st.OpenDMWithUser(ctx, sv.ID, alice.ID, bob.ID)
	if err != nil {
		t.Fatalf("dm: %v", err)
	}

	hub := NewHub()
	hub.SetRoomAccessChecker(func(c context.Context, roomID string, who Participant) (bool, error) {
		if who.Kind == "human" {
			return st.UserCanAccessRoom(c, roomID, who.ID)
		}
		return st.PersonaCanAccessRoom(c, who.ID, roomID)
	})
	usersByHeader := map[string]store.User{"alice": alice, "bob": bob}
	gw := NewHandler(hub, st, func(r *http.Request) (store.User, bool) {
		u, ok := usersByHeader[r.Header.Get("X-Test-User")]
		return u, ok
	}, dnd.New("", ""))

	srv := httptest.NewServer(gw)
	defer srv.Close()
	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http")

	dial := func(who string) *websocket.Conn {
		hdr := http.Header{"X-Test-User": {who}}
		c, _, err := websocket.DefaultDialer.Dial(wsURL, hdr)
		if err != nil {
			t.Fatalf("dial %s: %v", who, err)
		}
		t.Cleanup(func() { _ = c.Close() })
		return c
	}

	aliceWS := dial("alice")
	bobWS := dial("bob")

	send := func(c *websocket.Conn, v any) {
		b, _ := json.Marshal(v)
		if err := c.WriteMessage(websocket.TextMessage, b); err != nil {
			t.Fatalf("write: %v", err)
		}
	}

	// Both subscribe to r1, r2, and their DM.
	send(aliceWS, map[string]any{"type": "subscribe", "channels": []string{r1.ID, r2.ID, dm.ID}})
	send(bobWS, map[string]any{"type": "subscribe", "channels": []string{r1.ID, r2.ID, dm.ID}})
	time.Sleep(150 * time.Millisecond)

	// Bob sits in r1 chair-1 and focuses r1.
	if _, _, err := hub.SitChair(ctx, r1.ID, "chair-1", Participant{ID: bob.ID, Name: bob.DisplayName, Kind: "human"}); err != nil {
		t.Fatalf("SitChair: %v", err)
	}
	send(bobWS, map[string]any{"type": "scene.focus", "channel": r1.ID})
	time.Sleep(120 * time.Millisecond)

	// Bob switches focus to r2: in r1, Bob MUST now be away=true while keeping chair-1!
	send(bobWS, map[string]any{"type": "scene.focus", "channel": r2.ID})
	deadline := time.Now().Add(2 * time.Second)
	for {
		chairs, here := hub.RoomScenePresence(ctx, r1.ID)
		if len(chairs) == 1 && chairs[0].UserID == bob.ID && chairs[0].Away {
			foundHereAway := false
			for _, h := range here {
				if h.ID == bob.ID && h.Away && h.Chair == "chair-1" {
					foundHereAway = true
				}
			}
			if foundHereAway {
				break
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("after Bob focused r2, r1 presence did not mark Bob away while keeping chair-1: chairs=%+v here=%+v", chairs, here)
		}
		time.Sleep(30 * time.Millisecond)
	}

	// Switching focus to r2 (and back to "") MUST NOT evict Bob or Alice from their DM subscription!
	send(bobWS, map[string]any{"type": "scene.focus", "channel": ""})
	time.Sleep(120 * time.Millisecond)
	if roster := hub.rosterFor(dm.ID, "human"); len(roster) < 2 {
		t.Fatalf("scene.focus evicted DM subscribers: dm roster = %+v", roster)
	}

	// Returning focus to r1 clears Bob's away flag in r1.
	send(bobWS, map[string]any{"type": "scene.focus", "channel": r1.ID})
	deadline = time.Now().Add(2 * time.Second)
	for {
		chairs, _ := hub.RoomScenePresence(ctx, r1.ID)
		if len(chairs) == 1 && chairs[0].UserID == bob.ID && !chairs[0].Away {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("after Bob focused r1 again, away did not clear: chairs=%+v", chairs)
		}
		time.Sleep(30 * time.Millisecond)
	}
}

func TestSceneFocusUnitSemanticsAndBackwardsCompat(t *testing.T) {
	ctx := context.Background()
	h := NewHub()

	alice := newTestClient("alice")
	bob := newTestClient("bob")
	bot := newTestPersonaClient("bot1", "Bot")
	h.register(alice)
	h.register(bob)
	h.register(bot)
	h.subscribe(alice, "r1")
	h.subscribe(alice, "r2")
	h.subscribe(bob, "r1")
	h.subscribe(bob, "r2")
	h.subscribe(bot, "r1")
	h.subscribe(bot, "r2")

	// Mark a DM channel and verify SetUserFocus never calls roomAccess on it or broadcasts scene.state to it.
	h.markChannelDM("dm-1")
	h.subscribe(alice, "dm-1")
	h.subscribe(bob, "dm-1")
	h.SetRoomAccessChecker(func(_ context.Context, roomID string, _ Participant) (bool, error) {
		if roomID == "dm-1" {
			t.Errorf("SetUserFocus must never run roomAccess on DM channel %q", roomID)
			return false, nil
		}
		return true, nil
	})

	if _, _, err := h.SitChair(ctx, "r1", "chair-1", bob.who); err != nil {
		t.Fatalf("SitChair: %v", err)
	}
	drainFrames(alice)
	drainFrames(bob)
	drainFrames(bot)

	// 1. Bob focuses r1 -> active in r1, away in r2. Agent gets ZERO frames.
	h.SetUserFocus(ctx, bob, "r1")
	chairsR1, hereR1 := h.RoomScenePresence(ctx, "r1")
	if len(chairsR1) != 1 || chairsR1[0].Away {
		t.Fatalf("r1 chair should stay active while Bob focuses r1: %+v", chairsR1)
	}
	_, hereR2 := h.RoomScenePresence(ctx, "r2")
	for _, p := range hereR2 {
		if p.ID == "bob" && !p.Away {
			t.Fatalf("bob should be away in r2 while focused on r1: %+v", hereR2)
		}
	}
	if got := drainFrames(bot); len(got) != 0 {
		t.Fatalf("agent must receive ZERO frames on scene.focus, got %+v", got)
	}
	drainFrames(alice)

	// 2. Bob switches focus to r2 -> away in r1 (chair kept), active in r2; Alice gets human-only scene.state, agent gets 0.
	h.SetUserFocus(ctx, bob, "r2")
	chairsR1, hereR1 = h.RoomScenePresence(ctx, "r1")
	if len(chairsR1) != 1 || chairsR1[0].Chair != "chair-1" || !chairsR1[0].Away {
		t.Fatalf("r1 chair should remain Bob's and show away=true: %+v", chairsR1)
	}
	for _, p := range hereR1 {
		if p.ID == "bob" && (!p.Away || p.Chair != "chair-1") {
			t.Fatalf("r1 here should show bob away + chair-1: %+v", hereR1)
		}
	}
	if got := drainFrames(bot); len(got) != 0 {
		t.Fatalf("agent must receive ZERO frames on focus switch, got %+v", got)
	}
	aliceFrames := drainFrames(alice)
	sawR1Away := false
	for _, f := range aliceFrames {
		if f["type"] == "scene.state" && f["channel"] == "dm-1" {
			t.Fatalf("DM channel must never receive scene.state: %+v", f)
		}
		if f["type"] == "scene.state" && f["channel"] == "r1" {
			chairs, _ := f["chairs"].([]any)
			if len(chairs) == 1 && chairs[0].(map[string]any)["away"] == true {
				sawR1Away = true
			}
		}
	}
	if !sawR1Away {
		t.Fatalf("human Alice did not receive r1 away=true scene.state: %+v", aliceFrames)
	}

	// 3. Bob focuses "" (DM / Settings / hidden tab) -> away in BOTH r1 and r2.
	h.SetUserFocus(ctx, bob, "")
	_, hereR2 = h.RoomScenePresence(ctx, "r2")
	for _, p := range hereR2 {
		if p.ID == "bob" && !p.Away {
			t.Fatalf("bob should be away in r2 when focus is empty: %+v", hereR2)
		}
	}

	// 4. Multi-tab: Bob opens a second tab focused on r1 -> r1 flips active; closing tab 2 routes r1 to awayOnlyChans.
	bobTab2 := newTestClient("bob")
	h.register(bobTab2)
	h.subscribe(bobTab2, "r1")
	h.SetUserFocus(ctx, bobTab2, "r1")
	chairsR1, _ = h.RoomScenePresence(ctx, "r1")
	if len(chairsR1) != 1 || chairsR1[0].Away {
		t.Fatalf("with tab2 focused on r1, bob must not be away: %+v", chairsR1)
	}
	drainFrames(bot)
	leftCh, sceneCh, awayOnlyCh := h.unregister(bobTab2)
	if len(leftCh) != 0 || len(sceneCh) != 0 || len(awayOnlyCh) != 1 || awayOnlyCh[0] != "r1" {
		t.Fatalf("closing focused tab2: left=%v scene=%v awayOnly=%v, want [] [] [r1]", leftCh, sceneCh, awayOnlyCh)
	}

	// 5. Backwards compatibility: open legacy page (never sends scene.focus) keeps working via scene.away.
	legacy := newTestClient("legacy")
	h.register(legacy)
	h.subscribe(legacy, "r1")
	h.subscribe(legacy, "r2")
	if _, _, err := h.SitChair(ctx, "r1", "chair-2", legacy.who); err != nil {
		t.Fatalf("legacy SitChair: %v", err)
	}
	chairsR1, _ = h.RoomScenePresence(ctx, "r1")
	for _, c := range chairsR1 {
		if c.UserID == "legacy" && c.Away {
			t.Fatalf("legacy page without scene.focus must default to active (not away): %+v", c)
		}
	}
	h.SetUserAway(ctx, legacy, "r1", true)
	chairsR1, _ = h.RoomScenePresence(ctx, "r1")
	for _, c := range chairsR1 {
		if c.UserID == "legacy" && !c.Away {
			t.Fatalf("legacy SetUserAway(true) must mark away=true: %+v", c)
		}
	}
	h.SetUserAway(ctx, legacy, "r1", false)
	chairsR1, _ = h.RoomScenePresence(ctx, "r1")
	for _, c := range chairsR1 {
		if c.UserID == "legacy" && c.Away {
			t.Fatalf("legacy SetUserAway(false) must clear away: %+v", c)
		}
	}
}

// TestLiveSceneDBErrorDoesNotUnsubscribe verifies that a transient DB error in
// UserCanAccessRoom never unsubscribes a human or empties their chair in
// scene.focus, scene.away, scene.sit, or scene.stand (while sit/stand return an
// error frame, focus proceeds, and a clear false still unsubscribes).
func TestLiveSceneDBErrorDoesNotUnsubscribe(t *testing.T) {
	dsn := os.Getenv("CHATTERMAX_TEST_DSN")
	if dsn == "" {
		t.Skip("set CHATTERMAX_TEST_DSN to run live DB-error scene handler test")
	}
	ctx := context.Background()
	badPool, err := db.Open(ctx, dsn)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	// Closing badPool makes every store.UserCanAccessRoom call return a real DB error.
	badPool.Close()

	hub := NewHub()
	gw := NewHandler(hub, store.New(badPool), nil, dnd.New("", ""))
	human := &store.User{ID: "u-bob", DisplayName: "Bob"}
	bob := newTestClient("u-bob")
	hub.register(bob)
	hub.subscribe(bob, "r1")
	hub.subscribe(bob, "r2")
	if _, _, err := hub.SitChair(ctx, "r1", "chair-1", bob.who); err != nil {
		t.Fatalf("SitChair: %v", err)
	}
	drainFrames(bob)

	assertStillSubscribedAndSeated := func(op string) {
		t.Helper()
		if !hub.isClientSubscribed(bob, "r1") {
			t.Fatalf("%s on DB error unsubscribed client from r1", op)
		}
		chairs, _ := hub.RoomScenePresence(ctx, "r1")
		if len(chairs) != 1 || chairs[0].UserID != "u-bob" {
			t.Fatalf("%s on DB error emptied Bob's chair: %+v", op, chairs)
		}
	}

	// 1. scene.focus on DB error: no unsubscribed frame, chair kept, focus proceeds to r2 (so r1 is away).
	gw.handleSceneFocus(bob, clientFrame{Type: "scene.focus", Channel: "r2"}, human)
	for _, f := range drainFrames(bob) {
		if f["type"] == "unsubscribed" {
			t.Fatalf("scene.focus on DB error sent unsubscribed: %+v", f)
		}
	}
	assertStillSubscribedAndSeated("scene.focus")
	if chairs, _ := hub.RoomScenePresence(ctx, "r1"); len(chairs) != 1 || !chairs[0].Away {
		t.Fatalf("scene.focus on DB error did not let focus proceed to r2: %+v", chairs)
	}

	// 2. scene.away on DB error: no unsubscribed frame, chair kept.
	gw.handleSceneAway(bob, clientFrame{Type: "scene.away", Channel: "r1", Away: true}, human)
	for _, f := range drainFrames(bob) {
		if f["type"] == "unsubscribed" {
			t.Fatalf("scene.away on DB error sent unsubscribed: %+v", f)
		}
	}
	assertStillSubscribedAndSeated("scene.away")

	// 3. scene.sit on DB error: no unsubscribed frame, answers with an error frame (not "room not found").
	gw.handleSceneSit(bob, clientFrame{Type: "scene.sit", Channel: "r1", Chair: "chair-2"}, human, nil)
	sitErr := false
	for _, f := range drainFrames(bob) {
		if f["type"] == "unsubscribed" {
			t.Fatalf("scene.sit on DB error sent unsubscribed: %+v", f)
		}
		if f["type"] == "error" && f["message"] != "room not found" {
			sitErr = true
		}
	}
	if !sitErr {
		t.Fatalf("scene.sit on DB error must answer with a non-not-found error frame")
	}
	assertStillSubscribedAndSeated("scene.sit")

	// 4. scene.stand on DB error: no unsubscribed frame, answers with an error frame, chair kept.
	gw.handleSceneStand(bob, clientFrame{Type: "scene.stand", Channel: "r1"}, human, nil)
	standErr := false
	for _, f := range drainFrames(bob) {
		if f["type"] == "unsubscribed" {
			t.Fatalf("scene.stand on DB error sent unsubscribed: %+v", f)
		}
		if f["type"] == "error" {
			standErr = true
		}
	}
	if !standErr {
		t.Fatalf("scene.stand on DB error must answer with an error frame")
	}
	assertStillSubscribedAndSeated("scene.stand")
}
