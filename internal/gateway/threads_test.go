package gateway

import (
	"context"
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

func TestGatewayThreads_BellAddressingAndLegacyReply(t *testing.T) {
	dsn := os.Getenv("CHATTERMAX_TEST_DSN")
	if dsn == "" {
		t.Skip("set CHATTERMAX_TEST_DSN to run gateway thread tests")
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
	suf := fmt.Sprintf("gwt-%d", time.Now().UnixNano())

	alice, _ := st.UpsertUserBySubject(ctx, "a-"+suf, "Alice", "a-"+suf+"@example.com", "")
	bob, _ := st.UpsertUserBySubject(ctx, "b-"+suf, "Bob", "b-"+suf+"@example.com", "")
	charlie, _ := st.UpsertUserBySubject(ctx, "c-"+suf, "Charlie", "c-"+suf+"@example.com", "")
	dave, _ := st.UpsertUserBySubject(ctx, "d-"+suf, "Dave", "d-"+suf+"@example.com", "")
	sv, _ := st.CreateServer(ctx, "sv-"+suf, "GW Threads "+suf, alice.ID)
	_ = st.AddServerMember(ctx, sv.ID, bob.ID, "member")
	_ = st.AddServerMember(ctx, sv.ID, charlie.ID, "member")
	_ = st.AddServerMember(ctx, sv.ID, dave.ID, "member")
	room, _ := st.CreateRoom(ctx, sv.ID, "gen-"+suf, "general", "public", "", alice.ID)

	pA, _ := st.CreatePersona(ctx, sv.ID, alice.ID, "scout-"+suf, "Scout", "", "claude")
	pB, _ := st.CreatePersona(ctx, sv.ID, alice.ID, "pilot-"+suf, "Pilot", "", "claude")
	_ = st.GrantPersonaRoom(ctx, pA.ID, room.ID, alice.ID)
	_ = st.GrantPersonaRoom(ctx, pB.ID, room.ID, alice.ID)
	_, _ = st.MintPersonaKey(ctx, pA.ID, "k1")
	_, _ = st.MintPersonaKey(ctx, pB.ID, "k2")

	hub := NewHub()
	h := NewHandler(hub, st, nil, dnd.New("", ""))
	mkClient := func(id, name, kind string) *Client {
		c := &Client{hub: hub, send: make(chan []byte, 64), who: Participant{ID: id, Name: name, Kind: kind}, subs: map[string]bool{}}
		hub.register(c)
		hub.subscribe(c, room.ID)
		return c
	}
	cAlice := mkClient(alice.ID, alice.DisplayName, "human")
	cBob := mkClient(bob.ID, bob.DisplayName, "human")

	// 1. Alice posts root message
	h.handleMessage(cAlice, clientFrame{Type: "message", Channel: room.ID, Body: "Root topic"}, &alice, nil)
	top, _ := st.ListRoomMessagesTopLevel(ctx, room.ID, 10)
	if len(top) != 1 {
		t.Fatalf("expected 1 root message, got %d", len(top))
	}
	root := top[0]

	// 2. Bob replies in thread mentioning @Dave -> ONLY Alice (wrote root) and Dave (named) get the bell; Charlie gets NONE!
	h.handleMessage(cBob, clientFrame{Type: "message", Channel: room.ID, ThreadRootID: root.ID, Body: "Hey @Dave look here"}, &bob, nil)
	nAlice, _ := st.ListNotifications(ctx, alice.ID, 10)
	nDave, _ := st.ListNotifications(ctx, dave.ID, 10)
	nCharlie, _ := st.ListNotifications(ctx, charlie.ID, 10)
	if len(nAlice) != 1 || nAlice[0].ThreadRootID != root.ID {
		t.Fatalf("Alice should get 1 thread bell, got %+v", nAlice)
	}
	if len(nDave) != 1 || nDave[0].ThreadRootID != root.ID {
		t.Fatalf("Dave should get 1 mention bell, got %+v", nDave)
	}
	if len(nCharlie) != 0 {
		t.Fatalf("Charlie (neither wrote nor named) must get 0 bells, got %+v", nCharlie)
	}

	// 3. Persona A writes a root; Bob replies in thread naming @Pilot -> ONLY Pilot is addressed (NOT Scout!)
	pRoot, err := st.InsertRoomPersonaMessage(ctx, room.ID, pA.ID, nil, "Scout root")
	if err != nil {
		t.Fatalf("pRoot: %v", err)
	}
	rep, err := st.InsertRoomUserMessageInThread(ctx, room.ID, bob.ID, "Hey @Pilot check this", &pRoot.ID, &pRoot.ID)
	if err != nil {
		t.Fatalf("rep: %v", err)
	}
	addressed, _, _, _ := h.addressedPersonas(ctx, room.ID, "room", rep)
	if len(addressed) != 1 || addressed[0] != pB.ID {
		t.Fatalf("addressed = %v, want only Pilot (%s)", addressed, pB.ID)
	}

	// 4. Older client (no threadRootId, only replyTo targeting a message inside thread) lands IN the thread!
	h.handleMessage(cAlice, clientFrame{Type: "message", Channel: room.ID, ReplyTo: rep.ID, Body: "Legacy reply into thread"}, &alice, nil)
	_, replies, total, err := st.ListThreadMessages(ctx, room.ID, pRoot.ID, 20)
	if err != nil {
		t.Fatalf("ListThreadMessages: %v", err)
	}
	if total != 2 || len(replies) != 2 || replies[1].ThreadRootID != pRoot.ID {
		t.Fatalf("legacy reply did not land in thread: total=%d replies=%+v", total, replies)
	}
}
