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

func TestGatewayMentions_BellAndHighlightNeverContradict(t *testing.T) {
	dsn := os.Getenv("CHATTERMAX_TEST_DSN")
	if dsn == "" {
		t.Skip("set CHATTERMAX_TEST_DSN to run gateway mention highlight tests")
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
	suf := fmt.Sprintf("mh-%d", time.Now().UnixNano())

	// Unique first name ("Alice Mercer"), two users sharing first name ("Sam One", "Sam Two"), and another sender ("Bob Stone").
	alice, _ := st.UpsertUserBySubject(ctx, "a-"+suf, "Alice Mercer", "a-"+suf+"@example.com", "")
	bob, _ := st.UpsertUserBySubject(ctx, "b-"+suf, "Bob Stone", "b-"+suf+"@example.com", "")
	sam1, _ := st.UpsertUserBySubject(ctx, "s1-"+suf, "Sam One", "s1-"+suf+"@example.com", "")
	sam2, _ := st.UpsertUserBySubject(ctx, "s2-"+suf, "Sam Two", "s2-"+suf+"@example.com", "")
	sv, _ := st.CreateServer(ctx, "sv-"+suf, "Mention Parity "+suf, alice.ID)
	_ = st.AddServerMember(ctx, sv.ID, bob.ID, "member")
	_ = st.AddServerMember(ctx, sv.ID, sam1.ID, "member")
	_ = st.AddServerMember(ctx, sv.ID, sam2.ID, "member")
	room, _ := st.CreateRoom(ctx, sv.ID, "gen-"+suf, "general", "public", "", alice.ID)

	persona, _ := st.CreatePersona(ctx, sv.ID, alice.ID, "helper-"+suf, "Helper", "", "claude")
	_ = st.GrantPersonaRoom(ctx, persona.ID, room.ID, alice.ID)
	if _, err := st.MintPersonaKey(ctx, persona.ID, "k1"); err != nil {
		t.Fatalf("MintPersonaKey: %v", err)
	}
	pKeys, err := st.ListPersonaKeys(ctx, persona.ID)
	if err != nil || len(pKeys) == 0 {
		t.Fatalf("ListPersonaKeys: %v (%d)", err, len(pKeys))
	}

	hub := NewHub()
	h := NewHandler(hub, st, nil, dnd.New("", ""))
	mkClient := func(id, name, kind string) *Client {
		c := &Client{hub: hub, send: make(chan []byte, 128), who: Participant{ID: id, Name: name, Kind: kind}, subs: map[string]bool{}}
		hub.register(c)
		hub.subscribe(c, room.ID)
		return c
	}
	cAlice := mkClient(alice.ID, alice.DisplayName, "human")
	cBob := mkClient(bob.ID, bob.DisplayName, "human")
	cSam1 := mkClient(sam1.ID, sam1.DisplayName, "human")
	cSam2 := mkClient(sam2.ID, sam2.DisplayName, "human")
	cPersona := mkClient(persona.ID, persona.DisplayName, "persona")
	cPersona.keyID = pKeys[0].ID

	drainMessages := func(c *Client) []store.Message {
		var out []store.Message
		for {
			select {
			case raw := <-c.send:
				var probe struct {
					Type    string        `json:"type"`
					Message store.Message `json:"message"`
				}
				if json.Unmarshal(raw, &probe) == nil && probe.Type == "message" {
					out = append(out, probe.Message)
				}
			default:
				return out
			}
		}
	}

	// Send a comprehensive set of messages covering every mention rule:
	// 1. Unique first name (@Alice -> Alice Mercer)
	h.handleMessage(cBob, clientFrame{Type: "message", Channel: room.ID, Body: "Hey @Alice please take a look"}, &bob, nil)
	// 2. Duplicate first name (@Sam -> ambiguous between Sam One and Sam Two: NEITHER belled, NEITHER highlighted)
	h.handleMessage(cBob, clientFrame{Type: "message", Channel: room.ID, Body: "Hey @Sam ambiguous first name"}, &bob, nil)
	// 3. Disambiguated full name without spaces (@SamOne -> ONLY Sam One)
	h.handleMessage(cBob, clientFrame{Type: "message", Channel: room.ID, Body: "Hey @SamOne specific call"}, &bob, nil)
	// 4. Name in inline code (`@Alice`) and in quotes ("@Alice"): exact same decision as the bell
	h.handleMessage(cBob, clientFrame{Type: "message", Channel: room.ID, Body: "Literal `@Alice` inside code"}, &bob, nil)
	h.handleMessage(cBob, clientFrame{Type: "message", Channel: room.ID, Body: "Quoted \"@Alice\" in text"}, &bob, nil)
	// 5. Own message (@Alice by Alice): NEVER belled, NEVER highlighted
	h.handleMessage(cAlice, clientFrame{Type: "message", Channel: room.ID, Body: "I am @Alice talking to myself"}, &alice, nil)
	// 6. Agent message calling @Alice: belled and highlighted for Alice
	h.handleMessage(cPersona, clientFrame{Type: "message", Channel: room.ID, Body: "Ready for review, @Alice."}, nil, &persona)

	// Record each client's own live broadcast frames so we verify per-recipient CallsMe
	// parity (and that personas never receive CallsMe=true).
	liveForClient := map[string]map[string]store.Message{
		alice.ID:   {},
		bob.ID:     {},
		sam1.ID:    {},
		sam2.ID:    {},
		persona.ID: {},
	}
	collectLive := func() {
		for _, pair := range []struct {
			id string
			c  *Client
		}{
			{alice.ID, cAlice},
			{bob.ID, cBob},
			{sam1.ID, cSam1},
			{sam2.ID, cSam2},
			{persona.ID, cPersona},
		} {
			for _, m := range drainMessages(pair.c) {
				liveForClient[pair.id][m.ID] = m
			}
		}
	}
	collectLive()

	// 7. Thread replies: one plain thread reply (rings 'thread' bell for Alice as root author, NOT 'mention'),
	//    and one thread reply calling @SamTwo (rings 'mention' bell for SamTwo, 'thread' bell for Alice).
	topMsgs, err := st.ListRoomMessagesTopLevel(ctx, room.ID, 20)
	if err != nil {
		t.Fatalf("ListRoomMessagesTopLevel: %v", err)
	}
	var aliceRoot store.Message
	for _, m := range topMsgs {
		if m.SenderID == alice.ID {
			aliceRoot = m
			break
		}
	}
	if aliceRoot.ID == "" {
		t.Fatalf("alice root message not found")
	}
	h.handleMessage(cBob, clientFrame{Type: "message", Channel: room.ID, ThreadRootID: aliceRoot.ID, Body: "Plain thread reply without naming anyone"}, &bob, nil)
	h.handleMessage(cBob, clientFrame{Type: "message", Channel: room.ID, ThreadRootID: aliceRoot.ID, Body: "Thread call for @SamTwo"}, &bob, nil)
	collectLive()

	users := []struct {
		u store.User
		c *Client
	}{
		{alice, cAlice},
		{bob, cBob},
		{sam1, cSam1},
		{sam2, cSam2},
	}

	// Verify exact parity between mention notifications (bell) and CallsMe / live MentionedUserIDs for EVERY user and EVERY message.
	allMsgs, err := st.ListRoomMessages(ctx, room.ID, 50)
	if err != nil {
		t.Fatalf("ListRoomMessages: %v", err)
	}
	if len(allMsgs) != 9 {
		t.Fatalf("expected 9 persisted messages (7 top-level + 2 thread), got %d", len(allMsgs))
	}
	for _, entry := range users {
		notifs, err := st.ListNotifications(ctx, entry.u.ID, 50)
		if err != nil {
			t.Fatalf("ListNotifications(%s): %v", entry.u.DisplayName, err)
		}
		bellMention := map[string]bool{}
		for _, n := range notifs {
			if n.Kind == "mention" && n.MessageID != "" {
				bellMention[n.MessageID] = true
			}
		}

		// A. Store MarkCallsMe must match bellMention for every single message (main + thread).
		marked := append([]store.Message(nil), allMsgs...)
		if err := st.MarkCallsMe(ctx, entry.u.ID, marked); err != nil {
			t.Fatalf("MarkCallsMe(%s): %v", entry.u.DisplayName, err)
		}
		for _, m := range marked {
			want := bellMention[m.ID]
			if m.CallsMe != want {
				t.Errorf("user=%s msg=%q: MarkCallsMe=%v, bell(kind=mention)=%v (must never contradict)", entry.u.DisplayName, m.Body, m.CallsMe, want)
			}
			// B. Live broadcast CallsMe on this user's own frame must ALSO match bellMention.
			if live, ok := liveForClient[entry.u.ID][m.ID]; ok {
				if live.CallsMe != want {
					t.Errorf("user=%s msg=%q: live CallsMe=%v, bell(kind=mention)=%v", entry.u.DisplayName, m.Body, live.CallsMe, want)
				}
			}
		}

		// C. Gateway sendHistory for this human must populate CallsMe identically to bellMention.
		_ = drainMessages(entry.c)
		h.sendHistory(entry.c, room.ID, "room", "", 0, nil, 50, false)
		var histMsgs []store.Message
		for {
			select {
			case raw := <-entry.c.send:
				var hf struct {
					Type     string          `json:"type"`
					Messages []store.Message `json:"messages"`
				}
				if json.Unmarshal(raw, &hf) == nil && hf.Type == "history" {
					histMsgs = hf.Messages
				}
			default:
				goto gotHist
			}
		}
	gotHist:
		if len(histMsgs) == 0 {
			t.Fatalf("sendHistory returned 0 messages for %s", entry.u.DisplayName)
		}
		for _, m := range histMsgs {
			want := bellMention[m.ID]
			if m.CallsMe != want {
				t.Errorf("sendHistory user=%s msg=%q: CallsMe=%v, bell(kind=mention)=%v", entry.u.DisplayName, m.Body, m.CallsMe, want)
			}
		}
	}

	// Personas must never receive CallsMe=true on live frames.
	for _, pm := range liveForClient[persona.ID] {
		if pm.CallsMe {
			t.Errorf("persona connection received CallsMe=true on msg=%q", pm.Body)
		}
	}

	// Explicit sanity assertions on specific tricky cases:
	// - Alice was belled+highlighted on unique first name, code, quotes, and agent call, NOT on own message or plain thread reply.
	aliceCopy := append([]store.Message(nil), allMsgs...)
	_ = st.MarkCallsMe(ctx, alice.ID, aliceCopy)
	byBody := map[string]store.Message{}
	for _, m := range aliceCopy {
		byBody[m.Body] = m
	}
	if !byBody["Hey @Alice please take a look"].CallsMe {
		t.Errorf("unique first name @Alice should call Alice Mercer")
	}
	if !byBody["Ready for review, @Alice."].CallsMe {
		t.Errorf("agent calling @Alice should call Alice Mercer")
	}
	if byBody["I am @Alice talking to myself"].CallsMe {
		t.Errorf("own message must never call self")
	}
	if byBody["Plain thread reply without naming anyone"].CallsMe {
		t.Errorf("plain thread notification (kind=thread) must not set CallsMe")
	}

	// - Duplicate first name @Sam calls NEITHER Sam One nor Sam Two; @SamOne calls ONLY Sam One; thread @SamTwo calls ONLY Sam Two.
	sam1Copy := append([]store.Message(nil), allMsgs...)
	sam2Copy := append([]store.Message(nil), allMsgs...)
	_ = st.MarkCallsMe(ctx, sam1.ID, sam1Copy)
	_ = st.MarkCallsMe(ctx, sam2.ID, sam2Copy)
	s1ByBody := map[string]store.Message{}
	s2ByBody := map[string]store.Message{}
	for _, m := range sam1Copy {
		s1ByBody[m.Body] = m
	}
	for _, m := range sam2Copy {
		s2ByBody[m.Body] = m
	}
	if s1ByBody["Hey @Sam ambiguous first name"].CallsMe || s2ByBody["Hey @Sam ambiguous first name"].CallsMe {
		t.Errorf("ambiguous @Sam must call neither Sam One nor Sam Two")
	}
	if !s1ByBody["Hey @SamOne specific call"].CallsMe || s2ByBody["Hey @SamOne specific call"].CallsMe {
		t.Errorf("@SamOne must call only Sam One")
	}
	if s1ByBody["Thread call for @SamTwo"].CallsMe || !s2ByBody["Thread call for @SamTwo"].CallsMe {
		t.Errorf("thread @SamTwo must call only Sam Two")
	}
}
