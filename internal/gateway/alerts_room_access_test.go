package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"testing"
	"time"

	"github.com/cpuchip/ai-chattermax/internal/db"
	"github.com/cpuchip/ai-chattermax/internal/dnd"
	"github.com/cpuchip/ai-chattermax/internal/store"
)

func TestAlertsFollowRoomAccess(t *testing.T) {
	dsn := os.Getenv("CHATTERMAX_TEST_DSN")
	if dsn == "" {
		t.Skip("set CHATTERMAX_TEST_DSN to run alert room access tests")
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
	suf := fmt.Sprintf("ara-%d", time.Now().UnixNano())

	alice, _ := st.UpsertUserBySubject(ctx, "a-"+suf, "Alice", "a-"+suf+"@example.com", "")
	bob, _ := st.UpsertUserBySubject(ctx, "b-"+suf, "Bob", "b-"+suf+"@example.com", "")
	cora, _ := st.UpsertUserBySubject(ctx, "c-"+suf, "Cora", "c-"+suf+"@example.com", "")
	sv, _ := st.CreateServer(ctx, "sv-"+suf, "Access Room "+suf, alice.ID)
	_ = st.AddServerMember(ctx, sv.ID, bob.ID, "member")
	_ = st.AddServerMember(ctx, sv.ID, cora.ID, "member")

	pub, err := st.CreateRoom(ctx, sv.ID, "pub-"+suf, "public-room", "public", "", alice.ID)
	if err != nil {
		t.Fatalf("pub: %v", err)
	}
	priv, err := st.CreateRoom(ctx, sv.ID, "priv-"+suf, "private-room", "private", "", alice.ID)
	if err != nil {
		t.Fatalf("priv: %v", err)
	}
	if err := st.AddRoomMember(ctx, priv.ID, alice.ID, "moderator"); err != nil {
		t.Fatalf("add alice to priv: %v", err)
	}
	if err := st.AddRoomMember(ctx, priv.ID, bob.ID, "member"); err != nil {
		t.Fatalf("add bob to priv: %v", err)
	}

	persona, err := st.CreatePersona(ctx, sv.ID, alice.ID, "helper-"+suf, "Helper", "", "claude")
	if err != nil {
		t.Fatalf("persona: %v", err)
	}
	_ = st.GrantPersonaRoom(ctx, persona.ID, priv.ID, alice.ID)
	if _, err := st.MintPersonaKey(ctx, persona.ID, "k1"); err != nil {
		t.Fatalf("mint key: %v", err)
	}
	pKeys, err := st.ListPersonaKeys(ctx, persona.ID)
	if err != nil || len(pKeys) == 0 {
		t.Fatalf("list keys: %v", err)
	}

	hub := NewHub()
	h := NewHandler(hub, st, nil, dnd.New("", ""))
	mkClient := func(id, name, kind string, subRooms ...string) *Client {
		c := &Client{hub: hub, send: make(chan []byte, 64), who: Participant{ID: id, Name: name, Kind: kind}, subs: map[string]bool{}}
		hub.register(c)
		for _, r := range subRooms {
			hub.subscribe(c, r)
		}
		return c
	}
	cAlice := mkClient(alice.ID, alice.DisplayName, "human", pub.ID, priv.ID)
	cBob := mkClient(bob.ID, bob.DisplayName, "human", pub.ID, priv.ID)
	cCora := mkClient(cora.ID, cora.DisplayName, "human", pub.ID)
	cPersona := mkClient(persona.ID, persona.DisplayName, "persona", priv.ID)
	cPersona.keyID = pKeys[0].ID

	drainNotifs := func(c *Client) []store.Notification {
		var out []store.Notification
		for {
			select {
			case raw := <-c.send:
				var nf notificationFrame
				if json.Unmarshal(raw, &nf) == nil && nf.Type == "notification" {
					out = append(out, nf.Notification)
				}
			default:
				return out
			}
		}
	}

	// 1. Private room: Cora is NOT a room member; human and agent mentions must produce
	//    neither a live notification frame nor a listed notification row.
	h.handleMessage(cAlice, clientFrame{Type: "message", Channel: priv.ID, Body: "Note for @Cora in private room"}, &alice, nil)
	h.handleMessage(cPersona, clientFrame{Type: "message", Channel: priv.ID, Body: "Agent note for @Cora in private room"}, nil, &persona)

	if live := drainNotifs(cCora); len(live) != 0 {
		t.Errorf("Cora without private room access got %d live alerts, want 0: %+v", len(live), live)
	}
	if list, err := st.ListNotifications(ctx, cora.ID, 50); err != nil {
		t.Fatalf("ListNotifications(cora): %v", err)
	} else if len(list) != 0 {
		t.Errorf("Cora without private room access got %d listed alerts, want 0: %+v", len(list), list)
	}

	// 2. Private room: Bob IS a room member; mention arrives live and in list.
	h.handleMessage(cAlice, clientFrame{Type: "message", Channel: priv.ID, Body: "Note for @Bob in private room"}, &alice, nil)
	if live := drainNotifs(cBob); len(live) != 1 {
		t.Errorf("Bob with private room access got %d live alerts, want 1", len(live))
	}
	bobList, err := st.ListNotifications(ctx, bob.ID, 50)
	if err != nil {
		t.Fatalf("ListNotifications(bob): %v", err)
	}
	if len(bobList) != 1 || bobList[0].RoomID != priv.ID {
		t.Fatalf("Bob with private room access got %+v, want 1 alert in priv", bobList)
	}
	privMsgID := bobList[0].MessageID

	// 3. Remove Bob from private room: previously created alert must disappear from
	//    ListNotifications, including after the message is edited.
	if _, err := pool.Exec(ctx, `DELETE FROM room_members WHERE room_id = $1 AND user_id = $2`, priv.ID, bob.ID); err != nil {
		t.Fatalf("remove bob from priv: %v", err)
	}
	if _, err := st.EditRoomMessageByUser(ctx, priv.ID, privMsgID, alice.ID, "Edited private text"); err != nil {
		t.Fatalf("edit priv msg: %v", err)
	}
	if bobAfter, err := st.ListNotifications(ctx, bob.ID, 50); err != nil {
		t.Fatalf("ListNotifications(bob after removal): %v", err)
	} else if len(bobAfter) != 0 {
		t.Errorf("Bob after removal from private room still sees %d alerts, want 0: %+v", len(bobAfter), bobAfter)
	}

	// 4. Public room unchanged: Cora still receives live and listed alerts.
	h.handleMessage(cAlice, clientFrame{Type: "message", Channel: pub.ID, Body: "Hello @Cora in public room"}, &alice, nil)
	if live := drainNotifs(cCora); len(live) != 1 {
		t.Errorf("Cora in public room got %d live alerts, want 1", len(live))
	}
	if list, err := st.ListNotifications(ctx, cora.ID, 50); err != nil {
		t.Fatalf("ListNotifications(cora public): %v", err)
	} else if len(list) != 1 || list[0].RoomID != pub.ID {
		t.Errorf("Cora in public room got %+v, want 1 alert in pub", list)
	}
}
