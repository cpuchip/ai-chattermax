package store

import (
	"fmt"
	"testing"
	"time"
)

func TestOpenBoardPrivacyAndProofMatrix(t *testing.T) {
	st, ctx := testStore(t)

	alice, err := st.UpsertUserBySubject(ctx, uniq("ob-a"), "Alice", "", "")
	if err != nil {
		t.Fatal(err)
	}
	bob, err := st.UpsertUserBySubject(ctx, uniq("ob-b"), "Bob", "", "")
	if err != nil {
		t.Fatal(err)
	}
	sv, err := st.CreateServer(ctx, uniq("ob-sv"), "Bridge", alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.AddServerMember(ctx, sv.ID, bob.ID, "member"); err != nil {
		t.Fatal(err)
	}
	pubRoom, err := st.CreateRoom(ctx, sv.ID, uniq("ob-pub"), "Public", "public", "", alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	privRoom, err := st.CreateRoom(ctx, sv.ID, uniq("ob-priv"), "Secret", "private", "", alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.AddRoomMember(ctx, privRoom.ID, alice.ID, "moderator"); err != nil {
		t.Fatal(err)
	}
	workRoom, err := st.CreateRoom(ctx, sv.ID, uniq("ob-wrk"), "Work", "public", "", alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.pool.Exec(ctx, `UPDATE rooms SET room_kind = 'working', working_paused = true WHERE id = $1`, workRoom.ID); err != nil {
		t.Fatal(err)
	}
	cora, err := st.CreatePersona(ctx, sv.ID, alice.ID, uniq("ob-cora"), "Cora", "", "host")
	if err != nil {
		t.Fatal(err)
	}
	for _, rid := range []string{pubRoom.ID, privRoom.ID, workRoom.ID} {
		if err := st.GrantPersonaRoom(ctx, cora.ID, rid, alice.ID); err != nil {
			t.Fatal(err)
		}
	}

	// 1. Private room twin + cross-room waiter count privacy:
	// Public parent task; 1 public child + 2 private children linked as part_of parent.
	parentTask, err := st.CreateTask(ctx, UserTaskActor(alice), CreateTaskInput{
		RoomID: pubRoom.ID,
		Title:  "Parent hub",
		Asked:  &TaskActorRef{Kind: "user", ID: bob.ID},
	})
	if err != nil {
		t.Fatal(err)
	}
	pubChild, err := st.CreateTask(ctx, UserTaskActor(alice), CreateTaskInput{RoomID: pubRoom.ID, Title: "Pub child"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddTaskLink(ctx, UserTaskActor(alice), pubChild.ID, "part_of", "task", parentTask.ID); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		privChild, err := st.CreateTask(ctx, UserTaskActor(alice), CreateTaskInput{
			RoomID: privRoom.ID,
			Title:  fmt.Sprintf("TOP_SECRET_CHILD_%d", i),
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := st.AddTaskLink(ctx, UserTaskActor(alice), privChild.ID, "part_of", "task", parentTask.ID); err != nil {
			t.Fatal(err)
		}
	}
	// Private card for Alice only.
	if _, _, err := st.CreateCard(ctx, cora, CreateCardInput{
		RoomID:       privRoom.ID,
		Title:        "SECRET_PRIV_CARD",
		Choices:      []string{"Yes", "No"},
		WaitingOnIDs: []string{alice.ID},
	}); err != nil {
		t.Fatal(err)
	}

	// Alice sees 3 waiters on parentTask (1 pub + 2 priv); Bob sees ONLY 1 (no private count leak!).
	aliceBoard, err := st.ListOpenForUser(ctx, alice.ID, sv.ID)
	if err != nil {
		t.Fatal(err)
	}
	bobBoard, err := st.ListOpenForUser(ctx, bob.ID, sv.ID)
	if err != nil {
		t.Fatal(err)
	}
	findWaiter := func(b OpenBoard, id string) (OpenItem, bool) {
		for _, grp := range [][]OpenItem{b.WaitsForYou, b.Stuck, b.Working, b.FinishedWeek} {
			for _, it := range grp {
				if it.ID == id {
					return it, true
				}
			}
		}
		return OpenItem{}, false
	}
	ap, ok := findWaiter(aliceBoard, parentTask.ID)
	if !ok || ap.WaiterCount != 3 {
		t.Fatalf("alice parent waiterCount=%d found=%v, want 3", ap.WaiterCount, ok)
	}
	bp, ok := findWaiter(bobBoard, parentTask.ID)
	if !ok || bp.WaiterCount != 1 {
		t.Fatalf("bob parent waiterCount=%d found=%v, want 1 (must not leak private children)", bp.WaiterCount, ok)
	}
	if _, leaked := findWaiter(bobBoard, privRoom.ID); leaked {
		t.Fatalf("private room leaked")
	}
	for _, grp := range [][]OpenItem{bobBoard.WaitsForYou, bobBoard.Stuck, bobBoard.Working, bobBoard.FinishedWeek} {
		for _, it := range grp {
			if it.RoomID == privRoom.ID {
				t.Fatalf("private room item leaked to Bob: %+v", it)
			}
		}
	}

	// 2. Taken out of a room a moment ago twin:
	if err := st.AddRoomMember(ctx, privRoom.ID, bob.ID, "member"); err != nil {
		t.Fatal(err)
	}
	bobBoardIn, err := st.ListOpenForUser(ctx, bob.ID, sv.ID)
	if err != nil {
		t.Fatal(err)
	}
	bpIn, _ := findWaiter(bobBoardIn, parentTask.ID)
	if bpIn.WaiterCount != 3 {
		t.Fatalf("bob after joining privRoom expected waiterCount=3, got %d", bpIn.WaiterCount)
	}
	if _, err := st.pool.Exec(ctx, `DELETE FROM room_members WHERE room_id = $1 AND user_id = $2`, privRoom.ID, bob.ID); err != nil {
		t.Fatal(err)
	}
	bobBoardOut, err := st.ListOpenForUser(ctx, bob.ID, sv.ID)
	if err != nil {
		t.Fatal(err)
	}
	bpOut, _ := findWaiter(bobBoardOut, parentTask.ID)
	if bpOut.WaiterCount != 1 {
		t.Fatalf("bob after removal expected waiterCount=1, got %d", bpOut.WaiterCount)
	}

	// 3. Deleted source message twin:
	srcMsg, err := st.insertRoomMessage(ctx, pubRoom.ID, &alice.ID, nil, nil, nil, nil, "Origin message", false)
	if err != nil {
		t.Fatal(err)
	}
	srcTask, err := st.CreateTask(ctx, UserTaskActor(alice), CreateTaskInput{
		RoomID:          pubRoom.ID,
		Title:           "From msg",
		SourceMessageID: srcMsg.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	bBeforeDel, _ := st.ListOpenForUser(ctx, alice.ID, sv.ID)
	stBefore, _ := findWaiter(bBeforeDel, srcTask.ID)
	if stBefore.SourceMessageID != srcMsg.ID {
		t.Fatalf("expected sourceMessageId before delete, got %q", stBefore.SourceMessageID)
	}
	if _, err := st.pool.Exec(ctx, `UPDATE messages SET deleted_at = now() WHERE id = $1`, srcMsg.ID); err != nil {
		t.Fatal(err)
	}
	bAfterDel, _ := st.ListOpenForUser(ctx, alice.ID, sv.ID)
	stAfter, _ := findWaiter(bAfterDel, srcTask.ID)
	if stAfter.SourceMessageID != "" {
		t.Fatalf("expected empty sourceMessageId after message delete, got %q", stAfter.SourceMessageID)
	}

	// 4. Stopped working room + two people answering at once + undo + quiet bell parity + persona privacy:
	sharedCard, _, err := st.CreateCard(ctx, cora, CreateCardInput{
		RoomID:       workRoom.ID,
		Title:        "Deploy window",
		Choices:      []string{"Now", "Tomorrow"},
		WaitingOnIDs: []string{alice.ID, bob.ID},
	})
	if err != nil {
		t.Fatal(err)
	}
	// Agent-asked task in working room: visible to Bob, does NOT increment badge!
	agTask, err := st.CreateTask(ctx, PersonaTaskActor(cora), CreateTaskInput{
		RoomID: workRoom.ID,
		Title:  "Check logs",
		Asked:  &TaskActorRef{Kind: "user", ID: bob.ID},
	})
	if err != nil {
		t.Fatal(err)
	}

	bobWork, err := st.ListOpenForUser(ctx, bob.ID, sv.ID)
	if err != nil {
		t.Fatal(err)
	}
	scBob, ok := findWaiter(bobWork, sharedCard.ID)
	if !ok || !scBob.RoomStopped || scBob.CountsOnBadge || scBob.Group != "waits_for_you" {
		t.Fatalf("unexpected sharedCard for bob in stopped work room: %+v ok=%v", scBob, ok)
	}
	atBob, ok := findWaiter(bobWork, agTask.ID)
	if !ok || atBob.CountsOnBadge || atBob.Group != "waits_for_you" {
		t.Fatalf("agent-asked task in working room should be in waits_for_you with countsOnBadge=false, got %+v", atBob)
	}

	// Alice answers sharedCard -> Alice gets pendingUndo (countsOnBadge=false), Bob STILL waits (countsOnBadge=false while stopped), Persona sees NO answer!
	if _, err := st.AnswerCard(ctx, alice.ID, sharedCard.ID, sharedCard.Rev, "Now", "my reason"); err != nil {
		t.Fatal(err)
	}
	aliceAns, _ := st.ListOpenForUser(ctx, alice.ID, sv.ID)
	scAlice, _ := findWaiter(aliceAns, sharedCard.ID)
	if !scAlice.PendingUndo || scAlice.CountsOnBadge {
		t.Fatalf("expected alice pendingUndo=true countsOnBadge=false, got %+v", scAlice)
	}
	bobStill, _ := st.ListOpenForUser(ctx, bob.ID, sv.ID)
	scBobStill, _ := findWaiter(bobStill, sharedCard.ID)
	if scBobStill.PendingUndo || scBobStill.CountsOnBadge {
		t.Fatalf("expected bob still waiting with countsOnBadge=false while stopped, got %+v", scBobStill)
	}
	personaBoard, err := st.ListOpenForPersona(ctx, cora.ID, sv.ID)
	if err != nil {
		t.Fatal(err)
	}
	scPersona, ok := findWaiter(personaBoard, sharedCard.ID)
	if !ok || scPersona.Card == nil || len(scPersona.Card.Answers) != 0 {
		t.Fatalf("persona must not see pending/partial card answer, got %+v", scPersona)
	}

	// Alice undoes -> back to waiting (still countsOnBadge=false while stopped)!
	if _, err := st.UndoCardAnswerWithRev(ctx, alice.ID, sharedCard.ID, sharedCard.Rev, true); err != nil {
		t.Fatal(err)
	}
	aliceUndo, _ := st.ListOpenForUser(ctx, alice.ID, sv.ID)
	scAliceUndo, _ := findWaiter(aliceUndo, sharedCard.ID)
	if scAliceUndo.PendingUndo || scAliceUndo.CountsOnBadge {
		t.Fatalf("expected alice back to waiting (quiet while stopped) after undo, got %+v", scAliceUndo)
	}

	// Silent room parity: card stays in waits_for_you, countsOnBadge=false!
	if _, err := st.SetRoomNotificationPref(ctx, bob.ID, workRoom.ID, "silent"); err != nil {
		t.Fatal(err)
	}
	bobSilent, _ := st.ListOpenForUser(ctx, bob.ID, sv.ID)
	scBobSilent, _ := findWaiter(bobSilent, sharedCard.ID)
	if scBobSilent.Group != "waits_for_you" || scBobSilent.CountsOnBadge {
		t.Fatalf("silent room card should stay in waits_for_you with countsOnBadge=false, got %+v", scBobSilent)
	}

	// 5. Withdrawn card twin:
	if _, _, err := st.UpdateCard(ctx, cora.ID, sharedCard.ID, UpdateCardInput{Withdraw: true}); err != nil {
		t.Fatal(err)
	}
	aliceAfterWithdraw, _ := st.ListOpenForUser(ctx, alice.ID, sv.ID)
	if _, exists := findWaiter(aliceAfterWithdraw, sharedCard.ID); exists {
		t.Fatalf("withdrawn card must not appear in open board")
	}

	// 6. Waiter sort order: parentTask (no goal yet, asked to Bob, waiterCount=3) sorts first in Alice's WaitsForYou ahead of 0-waiter tasks.
	if len(aliceAfterWithdraw.WaitsForYou) == 0 || aliceAfterWithdraw.WaitsForYou[0].ID != parentTask.ID || aliceAfterWithdraw.WaitsForYou[0].WaiterCount != 3 {
		t.Fatalf("expected parentTask (waiterCount=3) first in WaitsForYou, got %+v", aliceAfterWithdraw.WaitsForYou)
	}

	// 7. Bystander human visibility during 60s undo window: single-waiter card for Alice answered
	// remains visible to Bob in Working until finalized (never vanishes for 60s).
	soloCard, _, err := st.CreateCard(ctx, cora, CreateCardInput{
		RoomID:       pubRoom.ID,
		Title:        "Solo card undo visibility",
		Choices:      []string{"Go", "Hold"},
		WaitingOnIDs: []string{alice.ID},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.AnswerCard(ctx, alice.ID, soloCard.ID, soloCard.Rev, "Go", ""); err != nil {
		t.Fatal(err)
	}
	bobDuringUndo, err := st.ListOpenForUser(ctx, bob.ID, sv.ID)
	if err != nil {
		t.Fatal(err)
	}
	soloBob, found := findWaiter(bobDuringUndo, soloCard.ID)
	if !found || soloBob.Group != "working" {
		t.Fatalf("expected answered card in undo window visible to bystander Bob in Working, got found=%v item=%+v", found, soloBob)
	}
}

func TestOpenBoard200RowsUnderOneSecond(t *testing.T) {
	st, ctx := testStore(t)

	alice, err := st.UpsertUserBySubject(ctx, uniq("op-a"), "Alice", "", "")
	if err != nil {
		t.Fatal(err)
	}
	sv, err := st.CreateServer(ctx, uniq("op-sv"), "Perf", alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	room, err := st.CreateRoom(ctx, sv.ID, uniq("op-r"), "Main", "public", "", alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 200; i++ {
		if _, err := st.pool.Exec(ctx, `
			INSERT INTO tasks (server_id, room_id, kind, title, state, created_by_kind, created_by_id, created_by_name)
			VALUES ($1, $2, 'task', $3, 'waiting', 'user', $4, 'Alice')`,
			sv.ID, room.ID, fmt.Sprintf("Task %d", i), alice.ID); err != nil {
			t.Fatal(err)
		}
	}
	start := time.Now()
	board, err := st.ListOpenForUser(ctx, alice.ID, sv.ID)
	elapsed := time.Since(start)
	if err != nil {
		t.Fatal(err)
	}
	total := len(board.WaitsForYou) + len(board.Stuck) + len(board.Working) + len(board.FinishedWeek)
	if total != 200 {
		t.Fatalf("expected 200 open rows, got %d", total)
	}
	if elapsed >= time.Second {
		t.Fatalf("expected 200 open rows in under 1s, took %s", elapsed)
	}
}

func TestOpenStoppedWorkingRoomCardBadge(t *testing.T) {
	st, ctx := testStore(t)

	alice, _ := st.UpsertUserBySubject(ctx, uniq("ops-a"), "Alice", "", "")
	sv, _ := st.CreateServer(ctx, uniq("ops-sv"), "Stopped Open", alice.ID)
	workRoom, _ := st.CreateRoom(ctx, sv.ID, uniq("ops-wrk"), "bench", "public", "", alice.ID)
	cora, _ := st.CreatePersona(ctx, sv.ID, alice.ID, uniq("ops-c"), "Cora", "", "host")
	_ = st.GrantPersonaRoom(ctx, cora.ID, workRoom.ID, alice.ID)
	if _, err := st.pool.Exec(ctx, `UPDATE rooms SET room_kind = 'working', working_paused = true WHERE id = $1`, workRoom.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.CreateCard(ctx, cora, CreateCardInput{
		RoomID: workRoom.ID, Title: "Stopped question?", Text: "Wait or go", Choices: []string{"Go", "Wait"}, WaitingOnIDs: []string{alice.ID}, Level: "roadblock",
	}); err != nil {
		t.Fatal(err)
	}

	// While stopped, the card sits in WaitsForYou without incrementing WaitingCount.
	stopped, err := st.ListOpenForUser(ctx, alice.ID, sv.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(stopped.WaitsForYou) != 1 || stopped.WaitingCount != 0 || stopped.WaitsForYou[0].CountsOnBadge {
		t.Fatalf("stopped working room card must not count on badge: count=%d item=%+v", stopped.WaitingCount, stopped.WaitsForYou)
	}

	// Once the stop lifts, the open card counts normally again.
	if _, err := st.pool.Exec(ctx, `UPDATE rooms SET working_paused = false WHERE id = $1`, workRoom.ID); err != nil {
		t.Fatal(err)
	}
	resumed, err := st.ListOpenForUser(ctx, alice.ID, sv.ID)
	if err != nil {
		t.Fatal(err)
	}
	if resumed.WaitingCount != 1 || !resumed.WaitsForYou[0].CountsOnBadge {
		t.Fatalf("resumed working room card must count on badge: count=%d item=%+v", resumed.WaitingCount, resumed.WaitsForYou)
	}
}

func TestOpenGoalWaitingAndCardAlertAndHumanBody(t *testing.T) {
	st, ctx := testStore(t)

	alice, _ := st.UpsertUserBySubject(ctx, uniq("gch-a"), "Alice", "", "")
	bob, _ := st.UpsertUserBySubject(ctx, uniq("gch-b"), "Bob", "", "")
	sv, _ := st.CreateServer(ctx, uniq("gch-sv"), "Goal Ship", alice.ID)
	_ = st.AddServerMember(ctx, sv.ID, bob.ID, "member")
	privRoom, _ := st.CreateRoom(ctx, sv.ID, uniq("gch-prv"), "vault", "private", "", alice.ID)
	if err := st.AddRoomMember(ctx, privRoom.ID, alice.ID, "moderator"); err != nil {
		t.Fatal(err)
	}
	if err := st.AddRoomMember(ctx, privRoom.ID, bob.ID, "member"); err != nil {
		t.Fatal(err)
	}
	cora, _ := st.CreatePersona(ctx, sv.ID, alice.ID, uniq("gch-c"), "Cora", "", "host")
	_ = st.GrantPersonaRoom(ctx, cora.ID, privRoom.ID, alice.ID)

	// S5: task with no goal stands under WaitsForYou with "Waiting for you to write the goal".
	task, err := st.CreateTask(ctx, TaskActor{Kind: "user", ID: alice.ID, Name: "Alice"}, CreateTaskInput{
		RoomID: privRoom.ID, Title: "Paint the hull",
	})
	if err != nil {
		t.Fatal(err)
	}
	board, err := st.ListOpenForUser(ctx, alice.ID, sv.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(board.WaitsForYou) != 1 || board.WaitsForYou[0].ID != task.ID || board.WaitsForYou[0].Needed != "Waiting for you to write the goal" {
		t.Fatalf("no-goal task should be in WaitsForYou with write-goal line: waits=%+v working=%+v", board.WaitsForYou, board.Working)
	}
	if len(board.Working) != 0 {
		t.Fatalf("no-goal task should not be in Working for maker: %+v", board.Working)
	}
	if board.WaitingCount != 1 || !board.WaitsForYou[0].CountsOnBadge {
		t.Fatalf("maker should get WaitingCount=1 on goal-less task: count=%d item=%+v", board.WaitingCount, board.WaitsForYou[0])
	}

	// Twin: another person in the same room sees the goal-less task in Working ("Waiting for a goal"), count +0.
	bobBoard, err := st.ListOpenForUser(ctx, bob.ID, sv.ID)
	if err != nil {
		t.Fatal(err)
	}
	if bobBoard.WaitingCount != 0 || len(bobBoard.WaitsForYou) != 0 {
		t.Fatalf("non-maker should not get badge or WaitsForYou entry for goal-less task: count=%d waits=%+v", bobBoard.WaitingCount, bobBoard.WaitsForYou)
	}
	if len(bobBoard.Working) != 1 || bobBoard.Working[0].ID != task.ID || bobBoard.Working[0].Needed != "Waiting for a goal" || bobBoard.Working[0].CountsOnBadge {
		t.Fatalf("non-maker should see goal-less task in Working with 'Waiting for a goal' and CountsOnBadge=false: %+v", bobBoard.Working)
	}

	// Twin: once Alice writes a goal and Bob promises it, Alice sees it in Working.
	if _, err := st.SetTaskGoal(ctx, TaskActor{Kind: "user", ID: alice.ID, Name: "Alice"}, task.ID, TaskGoalInput{
		Outcome: "Hull painted", Criteria: []TaskCriterionInput{{Name: "coats", Text: "Two even coats", PersonDecides: true}},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.PromiseTask(ctx, TaskActor{Kind: "user", ID: bob.ID, Name: "Bob"}, task.ID, "On it"); err != nil {
		t.Fatal(err)
	}
	afterGoal, err := st.ListOpenForUser(ctx, alice.ID, sv.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(afterGoal.WaitsForYou) != 0 || len(afterGoal.Working) != 1 || afterGoal.Working[0].ID != task.ID {
		t.Fatalf("task with goal promised by Bob should move to Working: waits=%+v working=%+v", afterGoal.WaitsForYou, afterGoal.Working)
	}

	// S1/S2: decision_card alert fetches CardTitle fresh in ListNotifications (never in live push or Snippet).
	var liveNotifs []CreatedNotification
	hv, _, err := st.createCard(ctx, cora, CreateCardInput{
		RoomID: privRoom.ID, Title: "Launch at dawn?", Text: "Check tide", Choices: []string{"Go", "Hold"}, WaitingOnIDs: []string{alice.ID},
	}, &liveNotifs)
	if err != nil {
		t.Fatal(err)
	}
	if len(liveNotifs) != 1 || liveNotifs[0].Notification.CardTitle != "" || liveNotifs[0].Notification.Snippet != DecisionCardNotifBody {
		t.Fatalf("live decision_card push must omit CardTitle and keep privacy-safe Snippet: %+v", liveNotifs)
	}
	notifs, err := st.ListNotifications(ctx, alice.ID, 20)
	if err != nil {
		t.Fatal(err)
	}
	if len(notifs) != 1 || notifs[0].CardID != hv.ID || notifs[0].CardTitle != "Launch at dawn?" || notifs[0].RoomVisibility != "private" || notifs[0].Snippet != DecisionCardNotifBody {
		t.Fatalf("unexpected decision_card notification: %+v", notifs)
	}

	// MUST C: old stored wake message gets HumanBody "<name> answered: <title>" while Body stays untouched for agents.
	if _, err := st.AnswerCard(ctx, alice.ID, hv.ID, hv.Rev, "Go", ""); err != nil {
		t.Fatal(err)
	}
	rawBody := `Card answered: "Launch at dawn?" (card ` + hv.ID + `). Use chattermax_card_read to read the answers.`
	if _, err := st.pool.Exec(ctx, `
		INSERT INTO messages (room_id, sender_user_id, sender_persona_id, sender_system, system_target_persona_id, body)
		VALUES ($1, NULL, $2, true, $2, $3)`, privRoom.ID, cora.ID, rawBody); err != nil {
		t.Fatal(err)
	}
	msgs, err := st.ListRoomMessages(ctx, privRoom.ID, 20)
	if err != nil {
		t.Fatal(err)
	}
	last := msgs[len(msgs)-1]
	if last.Body != rawBody {
		t.Fatalf("wire body must stay unchanged: got %q", last.Body)
	}
	if last.HumanBody != "Alice answered: Launch at dawn?" {
		t.Fatalf("expected HumanBody %q, got %q", "Alice answered: Launch at dawn?", last.HumanBody)
	}
}
