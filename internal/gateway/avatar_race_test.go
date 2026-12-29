package gateway

import (
	"fmt"
	"sync"
	"testing"
)

func TestBroadcastUserAvatarConcurrentWithSnapshotAndRoster(t *testing.T) {
	h := NewHub()
	c := &Client{
		who:  Participant{ID: "u-alice", Name: "Alice", Kind: "human"},
		send: make(chan []byte, 64),
		subs: make(map[string]bool),
	}
	h.register(c)
	h.subscribe(c, "room-1")

	var wg sync.WaitGroup
	wg.Add(3)

	// Writer goroutine mimicking HTTP POST /api/me/avatar -> BroadcastUserAvatar.
	go func() {
		defer wg.Done()
		for i := 0; i < 200; i++ {
			h.BroadcastUserAvatar("u-alice", fmt.Sprintf("/api/avatars/av_%032x.jpg", i), []string{"u-alice"})
		}
	}()

	// Reader goroutine mimicking readPump presence/mood/reaction marshaling via snapshotWho.
	go func() {
		defer wg.Done()
		for i := 0; i < 200; i++ {
			who := h.snapshotWho(c)
			_ = marshal(presenceFrame{Type: "presence", Channel: "room-1", State: "join", Who: &who})
			_ = h.rosterFor("room-1", "human")
		}
	}()

	// Concurrent mood updater + drain send channel so it doesn't stall.
	go func() {
		defer wg.Done()
		for i := 0; i < 200; i++ {
			h.setMood(c, "🙂")
			select {
			case <-c.send:
			default:
			}
		}
	}()

	wg.Wait()
	finalWho := h.snapshotWho(c)
	if finalWho.Avatar == "" {
		t.Fatalf("expected updated avatar on client after broadcasts")
	}
}
