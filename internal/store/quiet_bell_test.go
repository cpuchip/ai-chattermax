package store

import (
	"errors"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestTruncateRunesMultiByte(t *testing.T) {
	input := strings.Repeat("🦊", 125)
	got := TruncateRunes(input, 120)
	if !utf8.ValidString(got) {
		t.Fatalf("TruncateRunes produced invalid UTF-8")
	}
	if n := utf8.RuneCountInString(got); n != 120 {
		t.Fatalf("expected 120 runes, got %d", n)
	}
	if got != strings.Repeat("🦊", 120) {
		t.Fatalf("unexpected truncated content")
	}
	if TruncateRunes("hello", 120) != "hello" {
		t.Fatalf("expected short string unchanged")
	}
}

func TestQuietBellPeopleVsWorkingDefaults(t *testing.T) {
	st, ctx := testStore(t)

	alice, err := st.UpsertUserBySubject(ctx, uniq("qb-a"), "Alice", "", "")
	if err != nil {
		t.Fatal(err)
	}
	bob, err := st.UpsertUserBySubject(ctx, uniq("qb-b"), "Bob", "", "")
	if err != nil {
		t.Fatal(err)
	}
	sv, err := st.CreateServer(ctx, uniq("qb-sv"), "Quiet Bell", alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.AddServerMember(ctx, sv.ID, bob.ID, "member"); err != nil {
		t.Fatal(err)
	}
	peopleRoom, err := st.CreateRoom(ctx, sv.ID, uniq("qb-ppl"), "People", "public", "", alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	workRoom, err := st.CreateRoom(ctx, sv.ID, uniq("qb-wrk"), "Work", "public", "", alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.pool.Exec(ctx, `UPDATE rooms SET room_kind = 'working' WHERE id = $1`, workRoom.ID); err != nil {
		t.Fatal(err)
	}
	cora, err := st.CreatePersona(ctx, sv.ID, alice.ID, uniq("qb-cora"), "Cora", "", "host")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.GrantPersonaRoom(ctx, cora.ID, peopleRoom.ID, alice.ID); err != nil {
		t.Fatal(err)
	}
	if err := st.GrantPersonaRoom(ctx, cora.ID, workRoom.ID, alice.ID); err != nil {
		t.Fatal(err)
	}

	// Working room defaults: person mention & decision card ring; agent mention, thread, and agent task are silent.
	q, err := st.IsRoomNotifQuiet(ctx, bob.ID, workRoom.ID, "mention", "human")
	if err != nil || q {
		t.Fatalf("working room person mention: quiet=%v err=%v, want false", q, err)
	}
	q, err = st.IsRoomNotifQuiet(ctx, bob.ID, workRoom.ID, "mention", "persona")
	if err != nil || !q {
		t.Fatalf("working room agent mention: quiet=%v err=%v, want true", q, err)
	}
	q, err = st.IsRoomNotifQuiet(ctx, bob.ID, workRoom.ID, "thread", "persona")
	if err != nil || !q {
		t.Fatalf("working room agent thread: quiet=%v err=%v, want true", q, err)
	}
	q, err = st.IsRoomNotifQuiet(ctx, bob.ID, workRoom.ID, "thread", "human")
	if err != nil || !q {
		t.Fatalf("working room person thread: quiet=%v err=%v, want true", q, err)
	}
	q, err = st.IsRoomNotifQuiet(ctx, bob.ID, workRoom.ID, "decision_card", "persona")
	if err != nil || q {
		t.Fatalf("working room decision_card: quiet=%v err=%v, want false", q, err)
	}

	// People room defaults: everything except room_resting rings.
	for _, tc := range []struct{ kind, sender string }{
		{"mention", "human"},
		{"mention", "persona"},
		{"thread", "human"},
		{"thread", "persona"},
		{"decision_card", "persona"},
		{"task_asked", "user"},
		{"task_asked", "persona"},
	} {
		q, err := st.IsRoomNotifQuiet(ctx, bob.ID, peopleRoom.ID, tc.kind, tc.sender)
		if err != nil || q {
			t.Fatalf("people room (%s, %s): quiet=%v err=%v, want false", tc.kind, tc.sender, q, err)
		}
	}

	// Persist twin mention messages in working room: human vs agent.
	humanMsg, err := st.insertRoomMessage(ctx, workRoom.ID, &alice.ID, nil, nil, nil, nil, "Ping @Bob from Alice", false)
	if err != nil {
		t.Fatal(err)
	}
	agentMsg, err := st.insertRoomMessage(ctx, workRoom.ID, nil, &cora.ID, nil, nil, nil, "Ping @Bob from Cora", false)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.CreateNotificationWithQuiet(ctx, bob.ID, "mention", humanMsg.ID, workRoom.ID, false); err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.CreateNotificationWithQuiet(ctx, bob.ID, "mention", agentMsg.ID, workRoom.ID, true); err != nil {
		t.Fatal(err)
	}

	// MarkCallsMe must stay true for BOTH human and agent mentions (gold edge stays).
	msgs := []Message{humanMsg, agentMsg}
	if err := st.MarkCallsMe(ctx, bob.ID, msgs); err != nil {
		t.Fatal(err)
	}
	if !msgs[0].CallsMe || !msgs[1].CallsMe {
		t.Fatalf("expected CallsMe=true on both messages, got human=%v agent=%v", msgs[0].CallsMe, msgs[1].CallsMe)
	}

	// Task asked in working room: person rings (returned for WS), agent silent (not returned).
	_, personTaskNotifs, err := st.CreateTaskWithNotification(ctx, UserTaskActor(alice), CreateTaskInput{
		RoomID: workRoom.ID,
		Title:  "Secret person task title",
		Asked:  &TaskActorRef{Kind: "user", ID: bob.ID},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(personTaskNotifs) != 1 || personTaskNotifs[0].Notification.Quiet {
		t.Fatalf("expected 1 non-quiet task_asked notif from person, got %+v", personTaskNotifs)
	}
	_, agentTaskNotifs, err := st.CreateTaskWithNotification(ctx, PersonaTaskActor(cora), CreateTaskInput{
		RoomID: workRoom.ID,
		Title:  "Secret agent task title",
		Asked:  &TaskActorRef{Kind: "user", ID: bob.ID},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(agentTaskNotifs) != 0 {
		t.Fatalf("expected 0 live task_asked notifs from agent in working room, got %+v", agentTaskNotifs)
	}

	// Decision card in working room: rings with privacy-safe body and zero question text.
	_, _, cardNotifs, err := st.CreateCardWithNotifications(ctx, cora, CreateCardInput{
		RoomID:       workRoom.ID,
		Title:        "TOP_SECRET_QUESTION_TITLE",
		Text:         "TOP_SECRET_QUESTION_BODY",
		Choices:      []string{"Yes", "No"},
		WaitingOnIDs: []string{bob.ID},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(cardNotifs) != 1 || cardNotifs[0].Notification.Quiet {
		t.Fatalf("expected 1 non-quiet decision_card notif, got %+v", cardNotifs)
	}

	list, err := st.ListNotifications(ctx, bob.ID, 50)
	if err != nil {
		t.Fatal(err)
	}
	var sawHumanMention, sawAgentMention, sawDecisionCard, sawTaskAsked int
	for _, n := range list {
		if n.MessageID == humanMsg.ID {
			sawHumanMention++
		}
		if n.MessageID == agentMsg.ID {
			sawAgentMention++
		}
		if n.Kind == "decision_card" {
			sawDecisionCard++
			if n.Snippet != DecisionCardNotifBody {
				t.Fatalf("expected decision_card snippet %q, got %q", DecisionCardNotifBody, n.Snippet)
			}
			if strings.Contains(n.Snippet, "TOP_SECRET") {
				t.Fatalf("decision_card notification leaked question text: %q", n.Snippet)
			}
		}
		if n.Kind == "task_asked" {
			sawTaskAsked++
			if strings.Contains(n.Snippet, "Secret") {
				t.Fatalf("task_asked notification leaked task title: %q", n.Snippet)
			}
		}
	}
	if sawHumanMention != 1 || sawAgentMention != 0 || sawDecisionCard != 1 || sawTaskAsked != 1 {
		t.Fatalf("unexpected working room list counts: human=%d agent=%d card=%d task=%d",
			sawHumanMention, sawAgentMention, sawDecisionCard, sawTaskAsked)
	}
}

func TestQuietBellExplicitSilentAndCalled(t *testing.T) {
	st, ctx := testStore(t)

	alice, err := st.UpsertUserBySubject(ctx, uniq("qbs-a"), "Alice", "", "")
	if err != nil {
		t.Fatal(err)
	}
	bob, err := st.UpsertUserBySubject(ctx, uniq("qbs-b"), "Bob", "", "")
	if err != nil {
		t.Fatal(err)
	}
	sv, err := st.CreateServer(ctx, uniq("qbs-sv"), "Quiet Bell Silent", alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.AddServerMember(ctx, sv.ID, bob.ID, "member"); err != nil {
		t.Fatal(err)
	}
	room, err := st.CreateRoom(ctx, sv.ID, uniq("qbs-r"), "General", "public", "", alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	cora, err := st.CreatePersona(ctx, sv.ID, alice.ID, uniq("qbs-c"), "Cora", "", "host")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.GrantPersonaRoom(ctx, cora.ID, room.ID, alice.ID); err != nil {
		t.Fatal(err)
	}

	// Reject invalid mode.
	if _, err := st.SetRoomNotificationPref(ctx, bob.ID, room.ID, "all"); !errors.Is(err, ErrRoomNotifBadMode) {
		t.Fatalf("expected ErrRoomNotifBadMode for 'all', got %v", err)
	}

	// Set silent.
	pref, err := st.SetRoomNotificationPref(ctx, bob.ID, room.ID, "silent")
	if err != nil || pref.Mode != "silent" {
		t.Fatalf("set silent failed: pref=%+v err=%v", pref, err)
	}
	if !strings.Contains(pref.Summary, "Nothing rings") {
		t.Fatalf("unexpected silent summary: %q", pref.Summary)
	}

	// In silent mode, even a person mention is quiet on the bell, but keeps CallsMe=true.
	q, err := st.IsRoomNotifQuiet(ctx, bob.ID, room.ID, "mention", "human")
	if err != nil || !q {
		t.Fatalf("silent room human mention: quiet=%v err=%v, want true", q, err)
	}
	msg, err := st.insertRoomMessage(ctx, room.ID, &alice.ID, nil, nil, nil, nil, "Quiet @Bob", false)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.CreateNotificationWithQuiet(ctx, bob.ID, "mention", msg.ID, room.ID, true); err != nil {
		t.Fatal(err)
	}
	msgs := []Message{msg}
	if err := st.MarkCallsMe(ctx, bob.ID, msgs); err != nil {
		t.Fatal(err)
	}
	if !msgs[0].CallsMe {
		t.Fatalf("expected CallsMe=true even in silent room")
	}

	// Decision card stays visible in Alerts list with quiet=true and zero question text.
	_, _, cardNotifs, err := st.CreateCardWithNotifications(ctx, cora, CreateCardInput{
		RoomID:       room.ID,
		Title:        "SECRET_SILENT_CARD",
		Text:         "Do not leak this",
		Choices:      []string{"Option A", "Option B"},
		WaitingOnIDs: []string{bob.ID},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(cardNotifs) != 1 || !cardNotifs[0].Notification.Quiet {
		t.Fatalf("expected 1 quiet decision_card notif, got %+v", cardNotifs)
	}

	list, err := st.ListNotifications(ctx, bob.ID, 50)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].Kind != "decision_card" || !list[0].Quiet || list[0].Snippet != DecisionCardNotifBody {
		t.Fatalf("expected only quiet decision_card in silent room list, got %+v", list)
	}

	// Switch back to called.
	pref, err = st.SetRoomNotificationPref(ctx, bob.ID, room.ID, "called")
	if err != nil || pref.Mode != "called" {
		t.Fatalf("set called failed: pref=%+v err=%v", pref, err)
	}
	q, err = st.IsRoomNotifQuiet(ctx, bob.ID, room.ID, "mention", "human")
	if err != nil || q {
		t.Fatalf("called room human mention: quiet=%v err=%v, want false", q, err)
	}
}

func TestQuietBellRemovedFromPrivateRoom(t *testing.T) {
	st, ctx := testStore(t)

	alice, err := st.UpsertUserBySubject(ctx, uniq("qbr-a"), "Alice", "", "")
	if err != nil {
		t.Fatal(err)
	}
	bob, err := st.UpsertUserBySubject(ctx, uniq("qbr-b"), "Bob", "", "")
	if err != nil {
		t.Fatal(err)
	}
	sv, err := st.CreateServer(ctx, uniq("qbr-sv"), "Quiet Bell Priv", alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.AddServerMember(ctx, sv.ID, bob.ID, "member"); err != nil {
		t.Fatal(err)
	}
	priv, err := st.CreateRoom(ctx, sv.ID, uniq("qbr-p"), "Private", "private", "", alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.AddRoomMember(ctx, priv.ID, alice.ID, "moderator"); err != nil {
		t.Fatal(err)
	}
	if err := st.AddRoomMember(ctx, priv.ID, bob.ID, "member"); err != nil {
		t.Fatal(err)
	}
	cora, err := st.CreatePersona(ctx, sv.ID, alice.ID, uniq("qbr-c"), "Cora", "", "host")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.GrantPersonaRoom(ctx, cora.ID, priv.ID, alice.ID); err != nil {
		t.Fatal(err)
	}

	msg, err := st.insertRoomMessage(ctx, priv.ID, &alice.ID, nil, nil, nil, nil, "Hey @Bob", false)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.CreateNotificationWithQuiet(ctx, bob.ID, "mention", msg.ID, priv.ID, false); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := st.CreateCardWithNotifications(ctx, cora, CreateCardInput{
		RoomID:       priv.ID,
		Title:        "Priv decision",
		Text:         "Secret",
		Choices:      []string{"Yes", "No"},
		WaitingOnIDs: []string{bob.ID},
	}); err != nil {
		t.Fatal(err)
	}

	before, err := st.ListNotifications(ctx, bob.ID, 50)
	if err != nil || len(before) != 2 {
		t.Fatalf("expected 2 notifications before removal, got %d err=%v", len(before), err)
	}

	// Remove Bob from the private room.
	if _, err := st.pool.Exec(ctx, `DELETE FROM room_members WHERE room_id = $1 AND user_id = $2`, priv.ID, bob.ID); err != nil {
		t.Fatal(err)
	}

	after, err := st.ListNotifications(ctx, bob.ID, 50)
	if err != nil || len(after) != 0 {
		t.Fatalf("expected 0 notifications after removal, got %+v err=%v", after, err)
	}
	if _, err := st.GetRoomNotificationPref(ctx, bob.ID, priv.ID); !errors.Is(err, ErrRoomNotifNotFound) {
		t.Fatalf("expected ErrRoomNotifNotFound on GET pref after removal, got %v", err)
	}
	if _, err := st.SetRoomNotificationPref(ctx, bob.ID, priv.ID, "silent"); !errors.Is(err, ErrRoomNotifNotFound) {
		t.Fatalf("expected ErrRoomNotifNotFound on SET pref after removal, got %v", err)
	}
}

func TestQuietBellCardLifecycleAndStoppedWorkingRoom(t *testing.T) {
	st, ctx := testStore(t)
	unreadLoud := func(uid string) int {
		t.Helper()
		list, err := st.ListNotifications(ctx, uid, 50)
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		for _, item := range list {
			if item.ReadAt == nil && !item.Quiet {
				n++
			}
		}
		return n
	}

	alice, _ := st.UpsertUserBySubject(ctx, uniq("qbc-a"), "Alice", "", "")
	bob, _ := st.UpsertUserBySubject(ctx, uniq("qbc-b"), "Bob", "", "")
	sv, _ := st.CreateServer(ctx, uniq("qbc-sv"), "Card Bell Ship", alice.ID)
	_ = st.AddServerMember(ctx, sv.ID, bob.ID, "member")
	room, _ := st.CreateRoom(ctx, sv.ID, uniq("qbc-rm"), "ops", "public", "", alice.ID)
	cora, _ := st.CreatePersona(ctx, sv.ID, alice.ID, uniq("qbc-c"), "Cora", "", "host")
	_ = st.GrantPersonaRoom(ctx, cora.ID, room.ID, alice.ID)

	// Two open cards: answering card1 clears card1's alert for Bob while card2 keeps ringing.
	c1, _, notifs1, err := st.CreateCardWithNotifications(ctx, cora, CreateCardInput{
		RoomID: room.ID, Title: "First?", Text: "Pick one", Choices: []string{"A", "B"}, WaitingOnIDs: []string{alice.ID, bob.ID},
	})
	if err != nil || len(notifs1) != 2 {
		t.Fatalf("create c1: notifs=%d err=%v", len(notifs1), err)
	}
	c2, _, notifs2, err := st.CreateCardWithNotifications(ctx, cora, CreateCardInput{
		RoomID: room.ID, Title: "Second?", Text: "Keep ringing", Choices: []string{"X", "Y"}, WaitingOnIDs: []string{alice.ID, bob.ID},
	})
	if err != nil || len(notifs2) != 2 {
		t.Fatalf("create c2: notifs=%d err=%v", len(notifs2), err)
	}

	if unread := unreadLoud(bob.ID); unread != 2 {
		t.Fatalf("bob unread before answer: %d, want 2", unread)
	}
	// Bob answers c1 -> Bob has 1 unread (c2 stays ringing), Alice still has 2 unread.
	if _, err := st.AnswerCard(ctx, bob.ID, c1.ID, c1.Rev, "A", ""); err != nil {
		t.Fatal(err)
	}
	if unread := unreadLoud(bob.ID); unread != 1 {
		t.Fatalf("bob unread after answering c1: %d, want 1", unread)
	}
	if unread := unreadLoud(alice.ID); unread != 2 {
		t.Fatalf("alice unread after bob answered c1: %d, want 2", unread)
	}
	// Bob takes back his answer on c1 -> Bob has 2 unread again.
	if _, err := st.UndoCardAnswer(ctx, bob.ID, c1.ID); err != nil {
		t.Fatal(err)
	}
	if unread := unreadLoud(bob.ID); unread != 2 {
		t.Fatalf("bob unread after undo c1: %d, want 2", unread)
	}
	// Cora withdraws c2 -> read for everyone (both Alice and Bob drop to 1 unread).
	if _, _, err := st.UpdateCard(ctx, cora.ID, c2.ID, UpdateCardInput{Withdraw: true}); err != nil {
		t.Fatal(err)
	}
	if unread := unreadLoud(bob.ID); unread != 1 {
		t.Fatalf("bob unread after withdraw c2: %d, want 1", unread)
	}
	if unread := unreadLoud(alice.ID); unread != 1 {
		t.Fatalf("alice unread after withdraw c2: %d, want 1", unread)
	}

	// Stopped working room: new question (even roadblock) stays silent (Alerts line only, no unread count).
	workRoom, _ := st.CreateRoom(ctx, sv.ID, uniq("qbc-wrk"), "bench", "public", "", alice.ID)
	_ = st.GrantPersonaRoom(ctx, cora.ID, workRoom.ID, alice.ID)
	if _, err := st.pool.Exec(ctx, `UPDATE rooms SET room_kind = 'working', working_paused = true WHERE id = $1`, workRoom.ID); err != nil {
		t.Fatal(err)
	}
	_, _, stoppedNotifs, err := st.CreateCardWithNotifications(ctx, cora, CreateCardInput{
		RoomID: workRoom.ID, Title: "Roadblock?", Text: "Stopped room", Choices: []string{"Go", "Wait"}, WaitingOnIDs: []string{bob.ID}, Level: "roadblock",
	})
	if err != nil || len(stoppedNotifs) != 1 || !stoppedNotifs[0].Notification.Quiet {
		t.Fatalf("expected 1 quiet roadblock notif in stopped room, got %+v err=%v", stoppedNotifs, err)
	}
	// Unread count remains 1 (still only c1 from ops, NOT the stopped working room card).
	if unread := unreadLoud(bob.ID); unread != 1 {
		t.Fatalf("bob unread with stopped-room roadblock: %d, want 1", unread)
	}
	// Lifting the stop does NOT retroactively ring the stopped-room card.
	if _, err := st.pool.Exec(ctx, `UPDATE rooms SET working_paused = false WHERE id = $1`, workRoom.ID); err != nil {
		t.Fatal(err)
	}
	if unread := unreadLoud(bob.ID); unread != 1 {
		t.Fatalf("bob unread after lifting stop: %d, want 1 (no belated ring)", unread)
	}
}
