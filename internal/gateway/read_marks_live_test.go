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

func TestLiveRoomUnreadAndReadMarks(t *testing.T) {
	dsn := os.Getenv("CHATTERMAX_TEST_DSN")
	if dsn == "" {
		t.Skip("set CHATTERMAX_TEST_DSN to run live room unread tests")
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
	suf := fmt.Sprintf("live-u-%d", time.Now().UnixNano())

	alice, _ := st.UpsertUserBySubject(ctx, "a-"+suf, "Alice", "", "")
	bob, _ := st.UpsertUserBySubject(ctx, "b-"+suf, "Bob", "", "")
	cora, _ := st.UpsertUserBySubject(ctx, "c-"+suf, "Cora", "", "")
	sv, _ := st.CreateServer(ctx, "sv-"+suf, "Live Unread "+suf, alice.ID)
	_ = st.AddServerMember(ctx, sv.ID, bob.ID, "member")
	_ = st.AddServerMember(ctx, sv.ID, cora.ID, "member")

	roomA, _ := st.CreateRoom(ctx, sv.ID, "a-"+suf, "Room A", "public", "", alice.ID)
	roomB, _ := st.CreateRoom(ctx, sv.ID, "b-"+suf, "Room B", "public", "", alice.ID)
	priv, _ := st.CreateRoom(ctx, sv.ID, "p-"+suf, "Private", "private", "", alice.ID)
	_ = st.AddRoomMember(ctx, priv.ID, alice.ID, "moderator")
	_ = st.AddRoomMember(ctx, priv.ID, bob.ID, "member")

	persona, _ := st.CreatePersona(ctx, sv.ID, alice.ID, "helper-"+suf, "Helper", "", "claude")
	_ = st.GrantPersonaRoom(ctx, persona.ID, roomB.ID, alice.ID)

	hub := NewHub()
	hub.SetRoomAccessChecker(func(c context.Context, roomID string, who Participant) (bool, error) {
		if who.Kind == "human" {
			return st.UserCanAccessRoom(c, roomID, who.ID)
		}
		return st.PersonaCanAccessRoom(c, who.ID, roomID)
	})
	hub.SetRoomAccessFilter(st.FilterRoomAccessibleUserIDs)
	h := NewHandler(hub, st, nil, dnd.New("", ""))

	mkClient := func(id, name, kind string, subRooms ...string) *Client {
		c := &Client{hub: hub, send: make(chan []byte, 64), who: Participant{ID: id, Name: name, Kind: kind}, subs: map[string]bool{}}
		hub.register(c)
		for _, r := range subRooms {
			hub.subscribe(c, r)
		}
		return c
	}

	// Alice has TWO devices open on roomA (NOT subscribed to roomB!).
	aliceDev1 := mkClient(alice.ID, alice.DisplayName, "human", roomA.ID)
	aliceDev2 := mkClient(alice.ID, alice.DisplayName, "human", roomA.ID)
	bobClient := mkClient(bob.ID, bob.DisplayName, "human", roomB.ID, priv.ID)
	coraClient := mkClient(cora.ID, cora.DisplayName, "human", roomA.ID)
	personaClient := mkClient(persona.ID, persona.DisplayName, "persona", roomB.ID)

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

	// 1. Bob writes in roomB while Alice is standing in roomA: both Alice devices receive room.unread (op=add),
	// Bob (sender) does NOT, and Helper (agent) does NOT.
	h.handleMessage(bobClient, clientFrame{Type: "message", Channel: roomB.ID, Body: "hello from B"}, &bob, nil)
	if got := drainType(aliceDev1, "room.unread"); len(got) != 1 || got[0]["channel"] != roomB.ID || got[0]["op"] != "add" {
		t.Fatalf("aliceDev1 expected 1 room.unread add for roomB, got %+v", got)
	}
	if got := drainType(aliceDev2, "room.unread"); len(got) != 1 || got[0]["channel"] != roomB.ID || got[0]["op"] != "add" {
		t.Fatalf("aliceDev2 expected 1 room.unread add for roomB, got %+v", got)
	}
	if got := drainType(bobClient, "room.unread"); len(got) != 0 {
		t.Fatalf("sender bob must not receive room.unread for own message, got %+v", got)
	}
	if got := drainType(personaClient, "room.unread"); len(got) != 0 {
		t.Fatalf("persona must never receive room.unread, got %+v", got)
	}
	_ = drainType(coraClient, "room.unread")

	// 2. Alice's read mark syncs ONLY to Alice's two devices (never Bob or persona).
	hub.SendRoomReadMark(alice.ID, sv.ID, roomB.ID, 42, "m-42", 0, 42)
	if got := drainType(aliceDev1, "room.read"); len(got) != 1 || got[0]["channel"] != roomB.ID {
		t.Fatalf("aliceDev1 expected room.read, got %+v", got)
	}
	if got := drainType(aliceDev2, "room.read"); len(got) != 1 || got[0]["channel"] != roomB.ID {
		t.Fatalf("aliceDev2 expected room.read, got %+v", got)
	}
	if got := drainType(bobClient, "room.read"); len(got) != 0 {
		t.Fatalf("bob must never receive alice's room.read, got %+v", got)
	}
	if got := drainType(personaClient, "room.read"); len(got) != 0 {
		t.Fatalf("persona must never receive room.read, got %+v", got)
	}

	// 3. Private channel access & removal while connected:
	// Cora (not a member) gets 0 frames; Bob (member) gets 1 frame.
	h.handleMessage(aliceDev1, clientFrame{Type: "message", Channel: priv.ID, Body: "private 1"}, &alice, nil)
	if got := drainType(coraClient, "room.unread"); len(got) != 0 {
		t.Fatalf("cora without access must not receive private room.unread, got %+v", got)
	}
	if got := drainType(bobClient, "room.unread"); len(got) != 1 || got[0]["channel"] != priv.ID {
		t.Fatalf("bob in priv expected room.unread, got %+v", got)
	}
	// Remove Bob from priv while Bob stays connected.
	if _, err := st.RemovePrivateRoomMember(ctx, priv.ID, alice.ID, bob.ID); err != nil {
		t.Fatalf("RemovePrivateRoomMember: %v", err)
	}
	hub.UnsubscribeUserChannel(bob.ID, priv.ID)
	_ = drainType(bobClient, "unsubscribed")

	// Alice sends another message in priv: removed Bob gets ZERO room.unread frames!
	h.handleMessage(aliceDev1, clientFrame{Type: "message", Channel: priv.ID, Body: "private 2 after removal"}, &alice, nil)
	if got := drainType(bobClient, "room.unread"); len(got) != 0 {
		t.Fatalf("removed bob must receive ZERO room.unread frames over live connection, got %+v", got)
	}

	// 4. Deleting a countable room message broadcasts room.unread op=remove to authorized humans (not sender, not persona).
	msgToDel, err := st.InsertRoomUserMessage(ctx, roomB.ID, bob.ID, "delete me")
	if err != nil {
		t.Fatal(err)
	}
	hub.BroadcastMessageDeleted(roomB.ID, "room", msgToDel, nil, nil, nil)
	if got := drainType(aliceDev1, "room.unread"); len(got) != 1 || got[0]["op"] != "remove" {
		t.Fatalf("aliceDev1 expected room.unread op=remove on delete, got %+v", got)
	}
	if got := drainType(bobClient, "room.unread"); len(got) != 0 {
		t.Fatalf("bob sender must not receive room.unread op=remove for own message, got %+v", got)
	}
	if got := drainType(personaClient, "room.unread"); len(got) != 0 {
		t.Fatalf("persona must never receive room.unread op=remove, got %+v", got)
	}

	// 5. Editing an unread message (human or agent) must never emit room.unread.
	msgHumanEdit, err := st.InsertRoomUserMessage(ctx, roomB.ID, bob.ID, "edit me human")
	if err != nil {
		t.Fatal(err)
	}
	hub.BroadcastMessageEdited(roomB.ID, "room", msgHumanEdit, nil)
	if got := drainType(aliceDev1, "room.unread"); len(got) != 0 {
		t.Fatalf("human edit must emit ZERO room.unread frames, got %+v", got)
	}
	msgAgentEdit, err := st.InsertRoomPersonaMessage(ctx, roomB.ID, persona.ID, nil, "edit me agent")
	if err != nil {
		t.Fatal(err)
	}
	hub.BroadcastMessageEdited(roomB.ID, "room", msgAgentEdit, nil)
	if got := drainType(aliceDev1, "room.unread"); len(got) != 0 {
		t.Fatalf("agent edit must emit ZERO room.unread frames, got %+v", got)
	}

	// 6. BroadcastRoomMessage for a human/agent picture note emits room.unread op=add,
	// whereas BroadcastRoomMessage for a system wake message emits none.
	picNoteMsg, err := st.InsertRoomUserMessage(ctx, roomB.ID, bob.ID, "note on picture")
	if err != nil {
		t.Fatal(err)
	}
	hub.BroadcastRoomMessage(roomB.ID, picNoteMsg, nil)
	if got := drainType(aliceDev1, "room.unread"); len(got) != 1 || got[0]["op"] != "add" || got[0]["channel"] != roomB.ID {
		t.Fatalf("BroadcastRoomMessage for human note expected 1 room.unread add, got %+v", got)
	}
	if got := drainType(bobClient, "room.unread"); len(got) != 0 {
		t.Fatalf("sender bob must not get room.unread for own picture note, got %+v", got)
	}
	if got := drainType(personaClient, "room.unread"); len(got) != 0 {
		t.Fatalf("persona must never get room.unread from BroadcastRoomMessage, got %+v", got)
	}
	sysWakeMsg := store.Message{
		ID:         picNoteMsg.ID,
		Num:        picNoteMsg.Num + 100,
		RoomID:     roomB.ID,
		SenderKind: "system",
		Body:       "wake notice",
	}
	hub.BroadcastRoomMessage(roomB.ID, sysWakeMsg, nil)
	if got := drainType(aliceDev1, "room.unread"); len(got) != 0 {
		t.Fatalf("system wake BroadcastRoomMessage must emit ZERO room.unread frames, got %+v", got)
	}
}
