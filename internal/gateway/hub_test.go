package gateway

import (
	"encoding/json"
	"testing"

	"github.com/cpuchip/ai-chattermax/internal/store"
)

func newTestClient(id string) *Client {
	return &Client{
		send: make(chan []byte, 8),
		who:  Participant{ID: id, Name: id, Kind: "human"},
		subs: make(map[string]bool),
	}
}

func drained(c *Client) bool {
	select {
	case <-c.send:
		return true
	default:
		return false
	}
}

func TestHubSubscribeRosterBroadcast(t *testing.T) {
	h := NewHub()
	a, b := newTestClient("a"), newTestClient("b")
	h.register(a)
	h.register(b)
	h.subscribe(a, "r1")
	h.subscribe(b, "r1")

	roster := h.roster("r1")
	if len(roster) != 2 {
		t.Fatalf("roster = %d, want 2", len(roster))
	}

	// broadcast to r1 except a → only b receives.
	h.broadcast("r1", []byte(`{"x":1}`), a)
	if drained(a) {
		t.Error("sender a should not receive its own broadcast")
	}
	if !drained(b) {
		t.Error("b should have received the broadcast")
	}
}

func TestHubSubscribeIdempotent(t *testing.T) {
	h := NewHub()
	a := newTestClient("a")
	h.register(a)
	if !h.subscribe(a, "r1") {
		t.Error("first subscribe should report true")
	}
	if h.subscribe(a, "r1") {
		t.Error("re-subscribe should report false")
	}
	if got := len(h.roster("r1")); got != 1 {
		t.Errorf("roster deduped = %d, want 1", got)
	}
}

func TestHubUnregisterCleansChannels(t *testing.T) {
	h := NewHub()
	a, b := newTestClient("a"), newTestClient("b")
	h.register(a)
	h.register(b)
	h.subscribe(a, "r1")
	h.subscribe(b, "r1")

	chans, _, _ := h.unregister(a)
	if len(chans) != 1 || chans[0] != "r1" {
		t.Fatalf("unregister returned %v, want [r1]", chans)
	}
	roster := h.roster("r1")
	if len(roster) != 1 || roster[0].ID != "b" {
		t.Errorf("after unregister roster = %v, want only b", roster)
	}
	// a broadcast no longer reaches a.
	h.broadcast("r1", []byte("x"), nil)
	if drained(a) {
		t.Error("unregistered client should not receive broadcasts")
	}
	if !drained(b) {
		t.Error("b should still receive")
	}
}

func TestEnqueueAfterCloseIsSafe(t *testing.T) {
	c := newTestClient("a")
	c.closeSend()
	// must not panic (closed guard).
	c.enqueue([]byte("x"))
}

// The echo policy in one place (claks treaty Q3, ruled 2026-08-25): the sender
// is excluded by default (optimistic UI), included when a command transformed
// the body, and included when the client opted in with "echo": true.
func TestBroadcastExcept(t *testing.T) {
	c := newTestClient("a")
	if broadcastExcept(c, false, false) != c {
		t.Error("plain message: sender should be excluded (optimistic UI default)")
	}
	if broadcastExcept(c, true, false) != nil {
		t.Error("transformed message: sender must receive the authoritative result")
	}
	if broadcastExcept(c, false, true) != nil {
		t.Error("echo opt-in: sender must receive its own broadcast frame")
	}
	if broadcastExcept(c, true, true) != nil {
		t.Error("both: sender must receive the frame")
	}
}

func TestHubUnsubscribePersonaChannelNotifiesPersona(t *testing.T) {
	h := NewHub()
	persona := &Client{
		send: make(chan []byte, 8),
		who:  Participant{ID: "p1", Name: "Alpha", Kind: "persona"},
		subs: make(map[string]bool),
	}
	other := newTestClient("u1")
	h.register(persona)
	h.register(other)
	h.subscribe(persona, "r1")
	h.subscribe(persona, "r2")
	h.subscribe(other, "r1")

	h.UnsubscribePersonaChannel("p1", "r1")

	// Persona must receive an "unsubscribed" frame for r1 while keeping r2.
	select {
	case raw := <-persona.send:
		got := string(raw)
		want := `{"type":"unsubscribed","channel":"r1"}`
		if got != want {
			t.Fatalf("persona frame = %s, want %s", got, want)
		}
	default:
		t.Fatal("persona did not receive unsubscribed frame")
	}
	if persona.subs["r1"] {
		t.Error("persona should no longer be subscribed to r1")
	}
	if !persona.subs["r2"] {
		t.Error("persona should still be subscribed to r2")
	}
	// Other client in r1 receives presence leave (not unsubscribed).
	select {
	case raw := <-other.send:
		if got := string(raw); got == `{"type":"unsubscribed","channel":"r1"}` {
			t.Fatalf("other client should not receive unsubscribed frame, got %s", got)
		}
	default:
		t.Fatal("other client did not receive presence leave frame")
	}
}

func TestBroadcastTaskChangedCapsBackAt20(t *testing.T) {
	h := NewHub()
	sub := newTestClient("u1")
	h.register(sub)
	h.subscribe(sub, "r1")

	back := make([]store.TaskEventView, 35)
	for i := range back {
		back[i] = store.TaskEventView{ID: int64(i + 1), Event: "face_updated"}
	}
	h.BroadcastTaskChanged("r1", store.TaskView{
		ID:   "t1",
		Rev:  35,
		Back: back,
	}, nil)

	select {
	case raw := <-sub.send:
		var f taskChangedFrame
		if err := json.Unmarshal(raw, &f); err != nil {
			t.Fatalf("unmarshal frame: %v", err)
		}
		if f.Task.BackTotal != 35 {
			t.Fatalf("BackTotal = %d, want 35", f.Task.BackTotal)
		}
		if len(f.Task.Back) != store.TaskBroadcastBackLimit {
			t.Fatalf("broadcast Back len = %d, want %d", len(f.Task.Back), store.TaskBroadcastBackLimit)
		}
		if f.Task.Back[0].ID != 16 || f.Task.Back[len(f.Task.Back)-1].ID != 35 {
			t.Fatalf("broadcast Back range = [%d..%d], want [16..35]", f.Task.Back[0].ID, f.Task.Back[len(f.Task.Back)-1].ID)
		}
	default:
		t.Fatal("subscriber did not receive task.changed frame")
	}
}

func TestUnregisterSkipsLeaveWhenAnotherSocketRemains(t *testing.T) {
	h := NewHub()
	p1 := &Client{hub: h, send: make(chan []byte, 4), who: Participant{ID: "p1", Name: "Beacon", Kind: "persona"}, subs: make(map[string]bool)}
	p2 := &Client{hub: h, send: make(chan []byte, 4), who: Participant{ID: "p1", Name: "Beacon", Kind: "persona"}, subs: make(map[string]bool)}
	h.register(p1)
	h.register(p2)
	h.subscribe(p1, "r1")
	h.subscribe(p2, "r1")

	// Closing the older socket while the newer socket is still subscribed must NOT emit a leave for r1.
	left, _, _ := h.unregister(p1)
	if len(left) != 0 {
		t.Fatalf("expected 0 leave channels while second socket remains live, got %v", left)
	}
	// Closing the last remaining socket MUST emit leave for r1.
	left2, _, _ := h.unregister(p2)
	if len(left2) != 1 || left2[0] != "r1" {
		t.Fatalf("expected leave for [r1] after final socket closes, got %v", left2)
	}
}

func TestBroadcastTaskChangedExtraHumanUsers(t *testing.T) {
	h := NewHub()
	aliceSub := newTestClient("u-alice")
	aliceOther := newTestClient("u-alice")
	bobOther := newTestClient("u-bob")
	coraOutside := newTestClient("u-cora")
	botOutside := &Client{hub: h, send: make(chan []byte, 4), who: Participant{ID: "p1", Name: "Helper", Kind: "persona"}, subs: make(map[string]bool)}

	for _, c := range []*Client{aliceSub, aliceOther, bobOther, coraOutside, botOutside} {
		h.register(c)
	}
	h.subscribe(aliceSub, "r-ops")

	h.BroadcastTaskChanged("r-ops", store.TaskView{ID: "t-1", RoomID: "r-ops", Title: "Check seal", Rev: 1}, []string{"u-alice", "u-bob"})

	// Subscribed human gets exactly 1 frame (not duplicated).
	if len(aliceSub.send) != 1 {
		t.Fatalf("aliceSub frames = %d, want 1", len(aliceSub.send))
	}
	// Unsubscribed other device of Alice and authorized Bob each get 1 frame.
	if len(aliceOther.send) != 1 {
		t.Fatalf("aliceOther frames = %d, want 1", len(aliceOther.send))
	}
	if len(bobOther.send) != 1 {
		t.Fatalf("bobOther frames = %d, want 1", len(bobOther.send))
	}
	// Unauthorized human Cora and unsubscribed persona get 0 frames.
	if len(coraOutside.send) != 0 {
		t.Fatalf("coraOutside frames = %d, want 0", len(coraOutside.send))
	}
	if len(botOutside.send) != 0 {
		t.Fatalf("botOutside frames = %d, want 0", len(botOutside.send))
	}
}
