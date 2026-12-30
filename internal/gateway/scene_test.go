package gateway

import (
	"context"
	"encoding/json"
	"testing"
	"time"
)

func drainFrames(c *Client) []map[string]any {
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

// FAULT A (ghost): Sitting via HTTP without an open subscribed page must start
// in the 15 s reconnecting grace and clear automatically when grace expires,
// instead of staying "sitting" forever and blocking others with 409.
func TestSceneSitWithoutSubscriptionStartsInGraceAndExpires(t *testing.T) {
	ctx := context.Background()
	h := NewHub()
	h.SetSeatGrace(80 * time.Millisecond)

	alice := newTestClient("alice")
	h.register(alice)
	h.subscribe(alice, "r1")
	drainFrames(alice)

	bob := Participant{ID: "bob", Name: "Bob", Kind: "human"}
	chairs, _, err := h.SitChair(ctx, "r1", "chair-1", bob)
	if err != nil {
		t.Fatalf("SitChair failed: %v", err)
	}
	if len(chairs) != 1 || chairs[0].UserID != "bob" {
		t.Fatalf("unexpected chairs: %+v", chairs)
	}
	if chairs[0].State != "reconnecting" {
		t.Fatalf("SitChair without subscribed page: state = %q, want %q", chairs[0].State, "reconnecting")
	}

	// While in grace, Alice gets ErrChairTaken.
	if _, _, err := h.SitChair(ctx, "r1", "chair-1", alice.who); err != ErrChairTaken {
		t.Fatalf("other user during grace: err = %v, want ErrChairTaken", err)
	}

	// After grace expires, chair is empty and Alice can sit.
	time.Sleep(130 * time.Millisecond)
	chairs, _ = h.RoomScenePresence(ctx, "r1")
	if len(chairs) != 0 {
		t.Fatalf("chair did not expire after grace: %+v", chairs)
	}
	if _, _, err := h.SitChair(ctx, "r1", "chair-1", alice.who); err != nil {
		t.Fatalf("Alice should sit after Bob's grace expired: %v", err)
	}
}

// FAULT A (ghost2): Tapping one's own chair during the 15 s grace window without
// a subscribed page must NOT clear the grace timer; only a real subscription
// clears grace and transitions the seat to "sitting".
func TestSceneReSitOwnChairDuringGraceDoesNotClearGrace(t *testing.T) {
	ctx := context.Background()
	h := NewHub()
	h.SetSeatGrace(100 * time.Millisecond)

	bob := newTestClient("bob")
	h.register(bob)
	h.subscribe(bob, "r1")

	chairs, _, err := h.SitChair(ctx, "r1", "chair-1", bob.who)
	if err != nil || len(chairs) != 1 || chairs[0].State != "sitting" {
		t.Fatalf("initial subscribed sit failed: chairs=%+v err=%v", chairs, err)
	}

	// Bob's socket drops -> enters grace.
	h.unregister(bob)
	chairs, _ = h.RoomScenePresence(ctx, "r1")
	if len(chairs) != 1 || chairs[0].State != "reconnecting" {
		t.Fatalf("after drop want reconnecting, got %+v", chairs)
	}

	// Bob taps his own chair over HTTP while still disconnected.
	time.Sleep(40 * time.Millisecond)
	chairs, _, err = h.SitChair(ctx, "r1", "chair-1", bob.who)
	if err != nil {
		t.Fatalf("re-sit own chair during grace failed: %v", err)
	}
	if len(chairs) != 1 || chairs[0].State != "reconnecting" {
		t.Fatalf("re-sitting own chair without subscription cleared grace: %+v", chairs)
	}

	// Original grace deadline expires -> chair must empty.
	time.Sleep(90 * time.Millisecond)
	chairs, _ = h.RoomScenePresence(ctx, "r1")
	if len(chairs) != 0 {
		t.Fatalf("chair stayed taken after grace despite no subscription: %+v", chairs)
	}

	// Twin: offline sit followed by a real subscription clears grace and stays sitting.
	chairs, _, err = h.SitChair(ctx, "r1", "chair-1", bob.who)
	if err != nil || len(chairs) != 1 || chairs[0].State != "reconnecting" {
		t.Fatalf("offline sit want reconnecting, got %+v err=%v", chairs, err)
	}
	bob2 := newTestClient("bob")
	h.register(bob2)
	h.subscribe(bob2, "r1")
	time.Sleep(130 * time.Millisecond)
	chairs, _ = h.RoomScenePresence(ctx, "r1")
	if len(chairs) != 1 || chairs[0].State != "sitting" {
		t.Fatalf("real subscription should clear grace and keep sitting: %+v", chairs)
	}
}

// Small: "away" updates go to people only (never to agents), in both ordinary
// and people-only rooms, and persona scene.state payloads omit "away".
func TestSceneAwaySentToPeopleOnly(t *testing.T) {
	for _, peopleOnly := range []bool{false, true} {
		name := "normal_room"
		if peopleOnly {
			name = "people_only_room"
		}
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			h := NewHub()
			h.setRoomPeopleOnly("r1", peopleOnly)

			alice := newTestClient("alice")
			bob := newTestClient("bob")
			bot := newTestPersonaClient("bot1", "Bot")
			h.register(alice)
			h.register(bob)
			h.register(bot)
			h.subscribe(alice, "r1")
			h.subscribe(bob, "r1")
			h.subscribe(bot, "r1")

			if _, _, err := h.SitChair(ctx, "r1", "chair-1", bob.who); err != nil {
				t.Fatalf("SitChair: %v", err)
			}
			drainFrames(alice)
			drainFrames(bob)
			drainFrames(bot)

			// Bob hides his tab -> Alice receives away=true; bot receives ZERO frames.
			h.SetUserAway(ctx, bob, "r1", true)

			aliceFrames := drainFrames(alice)
			if len(aliceFrames) == 0 {
				t.Fatalf("expected human subscriber to receive scene.state on away")
			}
			gotAway := false
			for _, f := range aliceFrames {
				if f["type"] != "scene.state" {
					continue
				}
				chairs, _ := f["chairs"].([]any)
				if len(chairs) == 1 && chairs[0].(map[string]any)["away"] == true {
					gotAway = true
				}
			}
			if !gotAway {
				t.Fatalf("human subscriber did not see bob away=true: %+v", aliceFrames)
			}

			botFrames := drainFrames(bot)
			if len(botFrames) != 0 {
				t.Fatalf("agent subscriber must receive ZERO frames on scene.away, got %+v", botFrames)
			}

			// Even on a subsequent non-away scene.state broadcast (e.g. Alice sits),
			// agent payload must not leak away=true.
			if _, _, err := h.SitChair(ctx, "r1", "chair-2", alice.who); err != nil {
				t.Fatalf("SitChair alice: %v", err)
			}
			for _, f := range drainFrames(bot) {
				if f["type"] != "scene.state" {
					continue
				}
				for _, raw := range f["chairs"].([]any) {
					if raw.(map[string]any)["away"] == true {
						t.Fatalf("agent scene.state chair leaked away=true: %+v", f)
					}
				}
				for _, raw := range f["here"].([]any) {
					if raw.(map[string]any)["away"] == true {
						t.Fatalf("agent scene.state here leaked away=true: %+v", f)
					}
				}
			}
			// Closing 1 of 2 human tabs that flips away=true must route to awayOnlyChans
			// (human-only broadcast), delivering ZERO frames to the agent.
			bobTab2 := newTestClient("bob")
			h.register(bobTab2)
			h.subscribe(bobTab2, "r1") // bobTab2 is active (not away) -> combined away becomes false
			drainFrames(alice)
			drainFrames(bot)
			leftCh, sceneCh, awayOnlyCh := h.unregister(bobTab2)
			if len(leftCh) != 0 || len(sceneCh) != 0 || len(awayOnlyCh) != 1 || awayOnlyCh[0] != "r1" {
				t.Fatalf("closing 1 of 2 tabs flipping away: left=%v scene=%v awayOnly=%v, want [] [] [r1]", leftCh, sceneCh, awayOnlyCh)
			}
			h.BroadcastRoomSceneStateHumans(ctx, "r1")
			if got := drainFrames(bot); len(got) != 0 {
				t.Fatalf("agent must receive ZERO frames on tab-close away flip, got %+v", got)
			}
			if got := drainFrames(alice); len(got) == 0 {
				t.Fatalf("human subscriber should receive scene.state on tab-close away flip")
			}
		})
	}
}

func TestHubBootIDDistinctAndMarshaledInReady(t *testing.T) {
	h1 := NewHub()
	h2 := NewHub()
	if h1.BootID() == "" || h2.BootID() == "" {
		t.Fatalf("expected non-empty boot IDs, got %q and %q", h1.BootID(), h2.BootID())
	}
	if h1.BootID() == h2.BootID() {
		t.Fatalf("expected distinct boot IDs across hub restarts, both got %q", h1.BootID())
	}
	raw := marshal(readyFrame{
		Type:    "ready",
		Session: Participant{ID: "u1", Name: "Alice", Kind: "human"},
		Version: "test",
		BootID:  h1.BootID(),
	})
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("unmarshal readyFrame: %v", err)
	}
	if decoded["bootId"] != h1.BootID() {
		t.Fatalf("readyFrame bootId = %v, want %q", decoded["bootId"], h1.BootID())
	}
}
