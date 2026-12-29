package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/cpuchip/ai-chattermax/internal/db"
	"github.com/cpuchip/ai-chattermax/internal/dnd"
	"github.com/cpuchip/ai-chattermax/internal/store"
)

func TestSpokenFlagHumanAllowedAgentRefused(t *testing.T) {
	dsn := os.Getenv("CHATTERMAX_TEST_DSN")
	if dsn == "" {
		dsn = os.Getenv("TEST_DATABASE_URL")
	}
	if dsn == "" {
		t.Skip("set CHATTERMAX_TEST_DSN or TEST_DATABASE_URL to run spoken flag tests")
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
	suf := fmt.Sprintf("spk-%d", time.Now().UnixNano())

	alice, err := st.UpsertUserBySubject(ctx, "a-"+suf, "Alice", "a-"+suf+"@example.com", "")
	if err != nil {
		t.Fatal(err)
	}
	sv, err := st.CreateServer(ctx, "sv-"+suf, "Voice Room "+suf, alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	room, err := st.CreateRoom(ctx, sv.ID, "bridge-"+suf, "Bridge", "public", "", alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	persona, err := st.CreatePersona(ctx, sv.ID, alice.ID, "scout-"+suf, "Scout", "mcp", "local")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.GrantPersonaRoom(ctx, persona.ID, room.ID, alice.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := st.MintPersonaKey(ctx, persona.ID, "k1"); err != nil {
		t.Fatal(err)
	}
	pKeys, err := st.ListPersonaKeys(ctx, persona.ID)
	if err != nil || len(pKeys) == 0 {
		t.Fatal("missing persona key")
	}
	if err := st.SetPersonaDMEnabled(ctx, persona.ID, true); err != nil {
		t.Fatal(err)
	}
	dm, err := st.OpenDMWithPersona(ctx, alice.ID, persona.ID)
	if err != nil {
		t.Fatal(err)
	}

	hub := NewHub()
	h := NewHandler(hub, st, nil, dnd.New("", ""))

	humanClient := &Client{
		who:  Participant{ID: alice.ID, Name: alice.DisplayName, Kind: "human"},
		send: make(chan []byte, 32),
		subs: make(map[string]bool),
		hub:  hub,
	}
	personaClient := &Client{
		who:   Participant{ID: persona.ID, Name: persona.DisplayName, Kind: "persona"},
		send:  make(chan []byte, 32),
		subs:  make(map[string]bool),
		hub:   hub,
		keyID: pKeys[0].ID,
	}
	hub.register(humanClient)
	hub.register(personaClient)
	hub.subscribe(humanClient, room.ID)
	hub.subscribe(personaClient, room.ID)
	hub.subscribe(humanClient, dm.ID)
	hub.subscribe(personaClient, dm.ID)

	// 1. Human sends spoken room message: broadcast + persisted with spoken=true.
	h.handleMessage(humanClient, clientFrame{
		Type:    "message",
		Channel: room.ID,
		Body:    "Please move the round table",
		Spoken:  true,
		Echo:    true,
	}, &alice, nil)

	var rootMsgID string
	drainMsg := func(ch <-chan []byte) (messageFrame, bool) {
		for {
			select {
			case raw := <-ch:
				var mf messageFrame
				if json.Unmarshal(raw, &mf) == nil && mf.Type == "message" {
					return mf, true
				}
			default:
				return messageFrame{}, false
			}
		}
	}
	mf, ok := drainMsg(humanClient.send)
	if !ok {
		t.Fatalf("expected echoed human message frame")
	}
	if !mf.Message.Spoken {
		t.Fatalf("expected human spoken message to carry spoken=true")
	}
	rootMsgID = mf.Message.ID

	// Verify agent subscriber received spoken=true too.
	pmf, ok := drainMsg(personaClient.send)
	if !ok || !pmf.Message.Spoken {
		t.Fatalf("expected persona subscriber to receive spoken=true, got ok=%v spoken=%v", ok, pmf.Message.Spoken)
	}

	// 2. Human sends spoken thread reply and spoken DM.
	h.handleMessage(humanClient, clientFrame{
		Type:         "message",
		Channel:      room.ID,
		Body:         "Thread voice reply",
		ThreadRootID: rootMsgID,
		Spoken:       true,
		Echo:         true,
	}, &alice, nil)
	tmf, ok := drainMsg(humanClient.send)
	if !ok || !tmf.Message.Spoken || tmf.Message.ThreadRootID != rootMsgID {
		t.Fatalf("expected spoken thread reply, got ok=%v spoken=%v root=%q", ok, tmf.Message.Spoken, tmf.Message.ThreadRootID)
	}

	h.handleMessage(humanClient, clientFrame{
		Type:    "message",
		Channel: dm.ID,
		Body:    "Direct voice message",
		Spoken:  true,
		Echo:    true,
	}, &alice, nil)
	dmf, ok := drainMsg(humanClient.send)
	if !ok || !dmf.Message.Spoken {
		t.Fatalf("expected spoken DM, got ok=%v spoken=%v", ok, dmf.Message.Spoken)
	}

	// 3. Human sends normal typed message: spoken=false.
	h.handleMessage(humanClient, clientFrame{
		Type:    "message",
		Channel: room.ID,
		Body:    "Typed normally",
		Echo:    true,
	}, &alice, nil)
	typedFrame, ok := drainMsg(humanClient.send)
	if !ok || typedFrame.Message.Spoken {
		t.Fatalf("expected typed message spoken=false, got ok=%v spoken=%v", ok, typedFrame.Message.Spoken)
	}

	// Drain persona channel before agent-refusal test.
	for len(personaClient.send) > 0 {
		<-personaClient.send
	}

	// 4. Agent (persona) attempts spoken=true in room AND DM: server MUST refuse.
	for _, chID := range []string{room.ID, dm.ID} {
		h.handleMessage(personaClient, clientFrame{
			Type:    "message",
			Channel: chID,
			Body:    "Agent claiming spoken",
			Spoken:  true,
			Echo:    true,
		}, nil, &persona)

		select {
		case raw := <-personaClient.send:
			var ef errorFrame
			if err := json.Unmarshal(raw, &ef); err != nil || ef.Type != "error" || !strings.Contains(ef.Message, "spoken") {
				t.Fatalf("channel %s: expected spoken error frame, got %s", chID, string(raw))
			}
		default:
			t.Fatalf("channel %s: expected refusal error frame for persona spoken=true", chID)
		}
	}

	// 5. History reload confirms spoken flag persisted and agent's refused lines were never stored.
	msgs, err := st.ListRoomMessages(ctx, room.ID, 50)
	if err != nil {
		t.Fatal(err)
	}
	var sawSpoken, sawTyped bool
	for _, m := range msgs {
		if m.Body == "Agent claiming spoken" {
			t.Fatalf("refused agent spoken message was stored in room!")
		}
		if m.Body == "Please move the round table" {
			if !m.Spoken {
				t.Fatalf("reloaded spoken room message lost spoken=true")
			}
			sawSpoken = true
		}
		if m.Body == "Typed normally" {
			if m.Spoken {
				t.Fatalf("reloaded typed message unexpectedly marked spoken=true")
			}
			sawTyped = true
		}
	}
	if !sawSpoken || !sawTyped {
		t.Fatalf("missing expected room messages: sawSpoken=%v sawTyped=%v", sawSpoken, sawTyped)
	}

	dmMsgs, err := st.ListDMMessages(ctx, dm.ID, 50)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range dmMsgs {
		if m.Body == "Agent claiming spoken" {
			t.Fatalf("refused agent spoken message was stored in DM!")
		}
		if m.Body == "Direct voice message" && !m.Spoken {
			t.Fatalf("reloaded spoken DM lost spoken=true")
		}
	}
}
