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

func TestMessageAboutCardServerRules(t *testing.T) {
	dsn := os.Getenv("CHATTERMAX_TEST_DSN")
	if dsn == "" {
		dsn = os.Getenv("TEST_DATABASE_URL")
	}
	if dsn == "" {
		t.Skip("set CHATTERMAX_TEST_DSN or TEST_DATABASE_URL to run about-card tests")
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
	suf := fmt.Sprintf("ac-%d", time.Now().UnixNano())

	alice, err := st.UpsertUserBySubject(ctx, "a-"+suf, "Alice", "a-"+suf+"@example.com", "")
	if err != nil {
		t.Fatal(err)
	}
	sv1, err := st.CreateServer(ctx, "sv1-"+suf, "Harbor", alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	sv2, err := st.CreateServer(ctx, "sv2-"+suf, "Drydock", alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	pubRoom, err := st.CreateRoom(ctx, sv1.ID, "general-"+suf, "general", "public", "", alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	privRoom, err := st.CreateRoom(ctx, sv1.ID, "workshop-"+suf, "workshop", "private", "", alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.AddRoomMember(ctx, privRoom.ID, alice.ID, "member"); err != nil {
		t.Fatal(err)
	}
	otherSvRoom, err := st.CreateRoom(ctx, sv2.ID, "other-"+suf, "other", "public", "", alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	peopleOnlyRoom, err := st.CreateRoom(ctx, sv1.ID, "quiet-"+suf, "quiet", "public", "", alice.ID)
	if err != nil {
		t.Fatal(err)
	}

	cora, err := st.CreatePersona(ctx, sv1.ID, alice.ID, "cora-"+suf, "Cora", "mcp", "local")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.GrantPersonaRoom(ctx, cora.ID, pubRoom.ID, alice.ID); err != nil {
		t.Fatal(err)
	}
	if err := st.GrantPersonaRoom(ctx, cora.ID, privRoom.ID, alice.ID); err != nil {
		t.Fatal(err)
	}
	if err := st.GrantPersonaRoom(ctx, cora.ID, peopleOnlyRoom.ID, alice.ID); err != nil {
		t.Fatal(err)
	}

	// Create one card in privRoom, one card in otherSvRoom, and one card in peopleOnlyRoom (before toggling peopleOnly).
	privCard, _, err := st.CreateCard(ctx, cora, store.CreateCardInput{
		RoomID:       privRoom.ID,
		Kind:         "question",
		Title:        "Pick winch rope",
		Text:         "Hemp or nylon?",
		Choices:      []string{"Hemp", "Nylon"},
		WaitingOnIDs: []string{alice.ID},
	})
	if err != nil {
		t.Fatal(err)
	}
	cora2, err := st.CreatePersona(ctx, sv2.ID, alice.ID, "cora2-"+suf, "CoraTwo", "mcp", "local")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.GrantPersonaRoom(ctx, cora2.ID, otherSvRoom.ID, alice.ID); err != nil {
		t.Fatal(err)
	}
	otherSvCard, _, err := st.CreateCard(ctx, cora2, store.CreateCardInput{
		RoomID:       otherSvRoom.ID,
		Kind:         "question",
		Title:        "Drydock hull color",
		Text:         "Blue or gray?",
		Choices:      []string{"Blue", "Gray"},
		WaitingOnIDs: []string{alice.ID},
	})
	if err != nil {
		t.Fatal(err)
	}
	quietCard, _, err := st.CreateCard(ctx, cora, store.CreateCardInput{
		RoomID:       peopleOnlyRoom.ID,
		Kind:         "question",
		Title:        "Quiet room choice",
		Text:         "A or B?",
		Choices:      []string{"A", "B"},
		WaitingOnIDs: []string{alice.ID},
	})
	if err != nil {
		t.Fatal(err)
	}
	// Mark peopleOnlyRoom as people-only (read-only for agents).
	if _, _, err := st.UpdateRoomWork(ctx, peopleOnlyRoom.ID, store.RoomWorkPatch{
		PeopleOnly: boolPtr(true),
	}, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}

	hub := NewHub()
	h := NewHandler(hub, st, nil, dnd.New("", ""))
	humanClient := &Client{
		send: make(chan []byte, 64),
		who:  Participant{ID: alice.ID, Name: alice.DisplayName, Kind: "human"},
		subs: make(map[string]bool),
		hub:  hub,
	}
	rawKey, err := st.MintPersonaKey(ctx, cora.ID, "test")
	if err != nil {
		t.Fatal(err)
	}
	_, coraKeyID, okKey, err := st.ValidatePersonaKeyWithID(ctx, rawKey)
	if err != nil || !okKey || coraKeyID == "" {
		t.Fatalf("validate persona key: ok=%v kid=%q err=%v", okKey, coraKeyID, err)
	}
	personaClient := &Client{
		send:  make(chan []byte, 64),
		who:   Participant{ID: cora.ID, Name: cora.DisplayName, Kind: "persona"},
		keyID: coraKeyID,
		subs:  make(map[string]bool),
		hub:   hub,
	}
	hub.register(humanClient)
	hub.register(personaClient)
	for _, rID := range []string{pubRoom.ID, privRoom.ID, peopleOnlyRoom.ID} {
		hub.subscribe(humanClient, rID)
		hub.subscribe(personaClient, rID)
	}
	drain := func(c *Client) {
		for {
			select {
			case <-c.send:
			default:
				return
			}
		}
	}
	nextError := func(c *Client) (string, bool) {
		for {
			select {
			case raw := <-c.send:
				var ef errorFrame
				if json.Unmarshal(raw, &ef) == nil && ef.Type == "error" {
					return ef.Message, true
				}
			default:
				return "", false
			}
		}
	}
	nextMessage := func(c *Client) (messageFrame, bool) {
		for {
			select {
			case raw := <-c.send:
				var mf messageFrame
				if json.Unmarshal(raw, &mf) == nil && mf.Type == "message" {
					return mf, true
				}
			default:
				return messageFrame{}, false
			}
		}
	}

	// 1. Happy path: human sends spoken message about privCard in privRoom (its own room).
	drain(humanClient)
	drain(personaClient)
	h.handleMessage(humanClient, clientFrame{
		Type:        "message",
		Channel:     privRoom.ID,
		Body:        "How long is the nylon rope?",
		Spoken:      true,
		AboutCardID: privCard.ID,
		Echo:        true,
	}, &alice, nil)

	hmf, ok := nextMessage(humanClient)
	if !ok {
		t.Fatalf("expected echoed message for human on valid aboutCardId")
	}
	if !hmf.Message.Spoken {
		t.Fatalf("expected spoken=true on echoed message")
	}
	if hmf.Message.AboutCard == nil || hmf.Message.AboutCard.ID != privCard.ID || hmf.Message.AboutCard.Title != privCard.Title {
		t.Fatalf("expected aboutCard={%s, %q}, got %+v", privCard.ID, privCard.Title, hmf.Message.AboutCard)
	}
	pmf, ok := nextMessage(personaClient)
	if !ok {
		t.Fatalf("expected persona subscriber to receive about-card message")
	}
	if pmf.Message.AboutCard == nil || pmf.Message.AboutCard.ID != privCard.ID || pmf.Message.AboutCard.Title != privCard.Title {
		t.Fatalf("expected persona frame to carry structured aboutCard, got %+v", pmf.Message.AboutCard)
	}
	addressedCora := false
	for _, id := range pmf.Addressed {
		if id == cora.ID {
			addressedCora = true
		}
	}
	if !addressedCora {
		t.Fatalf("expected card owner persona %s to be addressed automatically, got %v", cora.ID, pmf.Addressed)
	}

	// Reload history and verify aboutCard + spoken survived round-trip, and annotateAddressed wakes Cora on catch-up.
	hist, err := st.ListRoomMessages(ctx, privRoom.ID, 10)
	if err != nil {
		t.Fatal(err)
	}
	h.annotateAddressed(ctx, privRoom.ID, "room", hist)
	foundInHist := false
	for _, m := range hist {
		if m.ID == hmf.Message.ID {
			foundInHist = true
			if !m.Spoken || m.AboutCard == nil || m.AboutCard.ID != privCard.ID || m.AboutCard.Title != privCard.Title {
				t.Fatalf("history lost spoken/aboutCard: %+v", m)
			}
			catchupAddressed := false
			for _, id := range m.Addressed {
				if id == cora.ID {
					catchupAddressed = true
				}
			}
			if !catchupAddressed {
				t.Fatalf("history catch-up annotateAddressed must address card owner %s, got %v", cora.ID, m.Addressed)
			}
		}
	}
	if !foundInHist {
		t.Fatalf("sent about-card message missing from history")
	}

	// 2. Private room card NEVER reaches another room (pubRoom), even for a member of both.
	drain(humanClient)
	drain(personaClient)
	h.handleMessage(humanClient, clientFrame{
		Type:        "message",
		Channel:     pubRoom.ID,
		Body:        "Trying to mention private card in general",
		Spoken:      true,
		AboutCardID: privCard.ID,
		Echo:        true,
	}, &alice, nil)
	crossRoomErr, ok := nextError(humanClient)
	if !ok || crossRoomErr == "" {
		t.Fatalf("expected error refusing private-room card in another room")
	}
	if _, got := nextMessage(personaClient); got {
		t.Fatalf("private-room card message must never broadcast to another room")
	}

	// 3. Card of another server is refused with the EXACT same error as a nonexistent card (no existence oracle).
	drain(humanClient)
	h.handleMessage(humanClient, clientFrame{
		Type:        "message",
		Channel:     pubRoom.ID,
		Body:        "Cross-server card",
		AboutCardID: otherSvCard.ID,
		Echo:        true,
	}, &alice, nil)
	crossServerErr, ok := nextError(humanClient)
	if !ok || crossServerErr == "" {
		t.Fatalf("expected error refusing card from another server")
	}
	drain(humanClient)
	h.handleMessage(humanClient, clientFrame{
		Type:        "message",
		Channel:     pubRoom.ID,
		Body:        "Missing card",
		AboutCardID: "00000000-0000-0000-0000-000000000099",
		Echo:        true,
	}, &alice, nil)
	missingCardErr, ok := nextError(humanClient)
	if !ok || missingCardErr == "" {
		t.Fatalf("expected error refusing missing card")
	}
	if crossRoomErr != missingCardErr || crossServerErr != missingCardErr {
		t.Fatalf("errors must not leak card existence: crossRoom=%q crossServer=%q missing=%q", crossRoomErr, crossServerErr, missingCardErr)
	}

	// 4. Read-only / people-only room refuses aboutCardId on the server.
	drain(humanClient)
	drain(personaClient)
	h.handleMessage(humanClient, clientFrame{
		Type:        "message",
		Channel:     peopleOnlyRoom.ID,
		Body:        "Trying to talk about card in people-only room",
		Spoken:      true,
		AboutCardID: quietCard.ID,
		Echo:        true,
	}, &alice, nil)
	if errMsg, ok := nextError(humanClient); !ok || errMsg == "" {
		t.Fatalf("expected error refusing aboutCardId in people-only room")
	}
	if _, got := nextMessage(personaClient); got {
		t.Fatalf("people-only room must not broadcast refused aboutCardId message")
	}

	// 5. Paused room refuses aboutCardId on the server.
	if _, _, err := st.UpdateRoomWork(ctx, privRoom.ID, store.RoomWorkPatch{
		RoomKind:        strPtr("working"),
		WorkingPaused:   boolPtr(true),
		ActorUserID:   alice.ID,
	}, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	drain(humanClient)
	drain(personaClient)
	h.handleMessage(humanClient, clientFrame{
		Type:        "message",
		Channel:     privRoom.ID,
		Body:        "Trying to talk about card in paused room",
		Spoken:      true,
		AboutCardID: privCard.ID,
		Echo:        true,
	}, &alice, nil)
	if errMsg, ok := nextError(humanClient); !ok || errMsg == "" {
		t.Fatalf("expected error refusing aboutCardId in paused room")
	}
	if _, got := nextMessage(personaClient); got {
		t.Fatalf("paused room must not broadcast refused aboutCardId message")
	}

	// 6. Unpause room, answer card, and verify a spoken message about the already-answered card still lands cleanly.
	if _, _, err := st.UpdateRoomWork(ctx, privRoom.ID, store.RoomWorkPatch{
		WorkingPaused:   boolPtr(false),
		ActorUserID:   alice.ID,
	}, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AnswerCard(ctx, alice.ID, privCard.ID, privCard.Rev, "Hemp", ""); err != nil {
		t.Fatal(err)
	}
	drain(humanClient)
	h.handleMessage(humanClient, clientFrame{
		Type:        "message",
		Channel:     privRoom.ID,
		Body:        "One last thought after answering",
		Spoken:      true,
		AboutCardID: privCard.ID,
		Echo:        true,
	}, &alice, nil)
	if afterAns, ok := nextMessage(humanClient); !ok || afterAns.Message.AboutCard == nil || afterAns.Message.AboutCard.ID != privCard.ID {
		t.Fatalf("expected spoken message about already-answered card to still land with aboutCard, got ok=%v msg=%+v", ok, afterAns)
	}

	// 7. Server member outside privRoom trying to link privCard in pubRoom gets the exact same uniform error as a missing card.
	outsider, err := st.UpsertUserBySubject(ctx, "out-"+suf, "Bob", "out-"+suf+"@example.com", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.AddServerMember(ctx, sv1.ID, outsider.ID, "member"); err != nil {
		t.Fatal(err)
	}
	outsiderClient := &Client{
		send: make(chan []byte, 64),
		who:  Participant{ID: outsider.ID, Name: outsider.DisplayName, Kind: "human"},
		subs: make(map[string]bool),
		hub:  hub,
	}
	hub.register(outsiderClient)
	drain(outsiderClient)
	h.handleMessage(outsiderClient, clientFrame{
		Type:        "message",
		Channel:     pubRoom.ID,
		Body:        "Trying to peek at private card",
		AboutCardID: privCard.ID,
		Echo:        true,
	}, &outsider, nil)
	outsiderErr, ok := nextError(outsiderClient)
	if !ok || outsiderErr != missingCardErr {
		t.Fatalf("outsider error must match missing card error: got ok=%v %q want %q", ok, outsiderErr, missingCardErr)
	}

	// 8. Persona with read-only grant in privRoom is refused when sending aboutCardId.
	if _, err := st.UpdatePersonaRoomGrant(ctx, store.RoomGrantPatch{
		PersonaID:   cora.ID,
		RoomID:      privRoom.ID,
		ActorUserID: alice.ID,
		ActorName:   alice.DisplayName,
		WriteMode:   strPtr("read"),
	}); err != nil {
		t.Fatal(err)
	}
	drain(personaClient)
	drain(humanClient)
	h.handleMessage(personaClient, clientFrame{
		Type:        "message",
		Channel:     privRoom.ID,
		Body:        "Read-only persona trying to speak about card",
		AboutCardID: privCard.ID,
		Echo:        true,
	}, nil, &cora)
	if errMsg, ok := nextError(personaClient); !ok || errMsg == "" {
		t.Fatalf("expected error refusing aboutCardId from read-only persona")
	}
	if _, got := nextMessage(humanClient); got {
		t.Fatalf("read-only persona aboutCardId message must not broadcast")
	}
}

func strPtr(s string) *string { return &s }
func boolPtr(b bool) *bool    { return &b }
