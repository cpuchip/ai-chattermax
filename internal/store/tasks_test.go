package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestTasksCoreRulesAndSecondEyes(t *testing.T) {
	st, ctx := testStore(t)

	alice, err := st.UpsertUserBySubject(ctx, uniq("task-a"), "Alice", "", "")
	if err != nil {
		t.Fatal(err)
	}
	bob, err := st.UpsertUserBySubject(ctx, uniq("task-b"), "Bob", "", "")
	if err != nil {
		t.Fatal(err)
	}
	cora, err := st.UpsertUserBySubject(ctx, uniq("task-c"), "Cora", "", "")
	if err != nil {
		t.Fatal(err)
	}

	sv, err := st.CreateServer(ctx, uniq("task-sv"), "Tasks Test", alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.AddServerMember(ctx, sv.ID, bob.ID, "member"); err != nil {
		t.Fatal(err)
	}
	if err := st.AddServerMember(ctx, sv.ID, cora.ID, "member"); err != nil {
		t.Fatal(err)
	}

	privRoom, err := st.CreateRoom(ctx, sv.ID, uniq("priv"), "Private", "private", "", alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.AddRoomMember(ctx, privRoom.ID, alice.ID, "moderator"); err != nil {
		t.Fatal(err)
	}
	if err := st.AddRoomMember(ctx, privRoom.ID, bob.ID, "member"); err != nil {
		t.Fatal(err)
	}
	// Cora is NOT in privRoom.

	// Two personas owned by Alice, plus one persona owned by Bob, plus one ungranted persona.
	agentA1, err := st.CreatePersona(ctx, sv.ID, alice.ID, uniq("bot-a1"), "BuilderBot", "", "host")
	if err != nil {
		t.Fatal(err)
	}
	agentA2, err := st.CreatePersona(ctx, sv.ID, alice.ID, uniq("bot-a2"), "CheckerBot", "", "host")
	if err != nil {
		t.Fatal(err)
	}
	agentB, err := st.CreatePersona(ctx, sv.ID, bob.ID, uniq("bot-b"), "BobBot", "", "host")
	if err != nil {
		t.Fatal(err)
	}
	agentOut, err := st.CreatePersona(ctx, sv.ID, cora.ID, uniq("bot-out"), "OutBot", "", "host")
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []Persona{agentA1, agentA2, agentB} {
		if err := st.GrantPersonaRoom(ctx, p.ID, privRoom.ID, alice.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := st.MintPersonaKey(ctx, p.ID, "k"); err != nil {
			t.Fatal(err)
		}
	}

	uAlice := UserTaskActor(alice)
	uBob := UserTaskActor(bob)
	uCora := UserTaskActor(cora)
	pA1 := PersonaTaskActor(agentA1)
	pA2 := PersonaTaskActor(agentA2)
	pB := PersonaTaskActor(agentB)
	pOut := PersonaTaskActor(agentOut)

	// Source message in privRoom; task links to it without copying its body.
	srcMsg, err := st.InsertRoomUserMessage(ctx, privRoom.ID, alice.ID, "SECRET_ORIGINAL_MESSAGE_BODY_DO_NOT_COPY")
	if err != nil {
		t.Fatal(err)
	}

	// 1. Room privacy: ungranted persona and non-member user cannot create tasks.
	if _, err := st.CreateTask(ctx, pOut, CreateTaskInput{RoomID: privRoom.ID, Title: "Nope"}); !errors.Is(err, ErrTaskNotFound) && !errors.Is(err, ErrTaskForbidden) {
		t.Fatalf("ungranted persona create: got %v want forbidden/notfound", err)
	}
	if _, err := st.CreateTask(ctx, uCora, CreateTaskInput{RoomID: privRoom.ID, Title: "Nope"}); !errors.Is(err, ErrTaskNotFound) {
		t.Fatalf("non-member user create: got %v want ErrTaskNotFound", err)
	}

	// 2. Alice creates a task from srcMsg with Goal v1 (2 criteria: 1 technical, 1 personDecides).
	task, err := st.CreateTask(ctx, uAlice, CreateTaskInput{
		RoomID:          privRoom.ID,
		Title:           "Notes on pictures",
		Reason:          "Cora asked for picture pins",
		SourceMessageID: srcMsg.ID,
		FaceLine:        "Pin notes on any shared picture",
		Goal: &TaskGoalInput{
			Outcome:    "Everyone in the room can tap a picture and leave a numbered note.",
			OutOfScope: "Drawing arrows or shapes",
			Reason:     "initial goal",
			Criteria: []TaskCriterionInput{
				{Name: "tests-pass", Text: "Server and browser tests pass", PersonDecides: false},
				{Name: "feels-right", Text: "Feels right on a phone", PersonDecides: true},
			},
		},
	})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	if task.Kind != "task" || task.State != "waiting" || task.GoalVersion != 1 || task.Rev != 1 {
		t.Fatalf("unexpected task: %+v", task)
	}
	if task.SourceMessageID != srcMsg.ID {
		t.Fatalf("sourceMessageId: got %q want %q", task.SourceMessageID, srcMsg.ID)
	}
	if task.Disclaimer != TaskDisclaimer {
		t.Fatalf("disclaimer missing/wrong: %q", task.Disclaimer)
	}
	// Verify source message body was NOT copied anywhere into tasks or task_events.
	var leaked int
	if err := st.pool.QueryRow(ctx, `
		SELECT COUNT(*) FROM task_events WHERE task_id = $1 AND (reason LIKE '%SECRET_ORIGINAL%' OR detail::text LIKE '%SECRET_ORIGINAL%')`, task.ID).Scan(&leaked); err != nil {
		t.Fatal(err)
	}
	if leaked != 0 {
		t.Fatalf("source message body leaked into task_events!")
	}

	// 3. Room privacy on reads: Cora & OutBot get ErrTaskNotFound.
	if _, err := st.GetTask(ctx, uCora, task.ID); !errors.Is(err, ErrTaskNotFound) {
		t.Fatalf("cora GetTask: got %v want ErrTaskNotFound", err)
	}
	if _, err := st.GetTask(ctx, pOut, task.ID); !errors.Is(err, ErrTaskNotFound) {
		t.Fatalf("outBot GetTask: got %v want ErrTaskNotFound", err)
	}
	if _, err := st.ListTasks(ctx, uCora, privRoom.ID, 50); !errors.Is(err, ErrTaskNotFound) {
		t.Fatalf("cora ListTasks: got %v want ErrTaskNotFound", err)
	}

	// 4. Two-way Goal/Builder wall: Alice wrote Goal v1 -> CANNOT take the promise or hand in,
	//    and the refusal names who else in the room could do it.
	if _, err := st.PromiseTask(ctx, uAlice, task.ID, "I will build it"); !errors.Is(err, ErrTaskForbidden) {
		t.Fatalf("goal author promise: got %v want ErrTaskForbidden", err)
	} else if !strings.Contains(err.Error(), "Bob") && !strings.Contains(err.Error(), "BuilderBot") {
		t.Fatalf("goal author promise refusal should name someone else in the room, got: %v", err)
	}
	if _, err := st.SubmitTaskHandin(ctx, uAlice, task.ID, TaskHandinInput{
		Answers: []TaskHandinAnswerInput{
			{Criterion: "tests-pass", Answer: "ok", Evidence: "green"},
			{Criterion: "feels-right", Answer: "ok", Evidence: "shot"},
		},
	}); !errors.Is(err, ErrTaskForbidden) {
		t.Fatalf("goal author handin: got %v want ErrTaskForbidden", err)
	}

	// 5. BuilderBot promises the task; only the promiser can update or release their own promise.
	task, err = st.PromiseTask(ctx, pA1, task.ID, "Building picture notes slice 1")
	if err != nil {
		t.Fatalf("BuilderBot PromiseTask: %v", err)
	}
	if task.State != "in_progress" || task.Promise == nil || task.Promise.By.ID != pA1.ID {
		t.Fatalf("after promise: state=%s promise=%+v", task.State, task.Promise)
	}
	// Bob cannot overwrite or release BuilderBot's promise.
	if _, err := st.PromiseTask(ctx, uBob, task.ID, "Hijack"); !errors.Is(err, ErrTaskConflict) {
		t.Fatalf("other promise while held: got %v want ErrTaskConflict", err)
	}
	if _, err := st.ReleaseTaskPromise(ctx, uBob, task.ID, "steal"); !errors.Is(err, ErrTaskForbidden) {
		t.Fatalf("other release promise: got %v want ErrTaskForbidden", err)
	}

	// 6. Stuck requires a plain non-empty sentence.
	if _, err := st.SetTaskStuck(ctx, pA1, task.ID, true, "   "); !errors.Is(err, ErrTaskBadInput) {
		t.Fatalf("stuck without reason: got %v want ErrTaskBadInput", err)
	}
	task, err = st.SetTaskStuck(ctx, pA1, task.ID, true, "Waiting for test picture upload")
	if err != nil || task.State != "stuck" || task.StuckReason != "Waiting for test picture upload" {
		t.Fatalf("stuck: state=%s reason=%q err=%v", task.State, task.StuckReason, err)
	}
	task, err = st.SetTaskStuck(ctx, pA1, task.ID, false, "Got picture")
	if err != nil || task.State != "in_progress" {
		t.Fatalf("unstuck: state=%s err=%v", task.State, err)
	}

	// 7. BuilderBot cannot write/change the goal EVEN AFTER releasing the promise.
	if _, err := st.SetTaskGoal(ctx, pA1, task.ID, TaskGoalInput{
		Outcome: "Easy goal", Criteria: []TaskCriterionInput{{Name: "easy", Text: "always true"}},
	}); !errors.Is(err, ErrTaskForbidden) {
		t.Fatalf("active builder SetTaskGoal: got %v want ErrTaskForbidden", err)
	} else if !strings.Contains(err.Error(), "Alice") {
		t.Fatalf("builder SetTaskGoal refusal should name who else can write goal, got: %v", err)
	}

	// Release promise, let Bob take it for a minute, verify BuilderBot STILL cannot write goal!
	task, err = st.ReleaseTaskPromise(ctx, pA1, task.ID, "handing off for a minute")
	if err != nil || task.State != "waiting" || task.Promise != nil {
		t.Fatalf("release promise: state=%s promise=%+v err=%v", task.State, task.Promise, err)
	}
	task, err = st.PromiseTask(ctx, uBob, task.ID, "Holding it for a minute")
	if err != nil {
		t.Fatalf("Bob promise: %v", err)
	}
	if _, err := st.SetTaskGoal(ctx, pA1, task.ID, TaskGoalInput{
		Outcome: "Sneaky goal after release", Criteria: []TaskCriterionInput{{Name: "easy", Text: "always true"}},
	}); !errors.Is(err, ErrTaskForbidden) {
		t.Fatalf("former builder SetTaskGoal after release: got %v want ErrTaskForbidden", err)
	}

	// 8. Finished/hand-in needs answers by name with evidence; one left out is refused AND names it!
	if _, err := st.SubmitTaskHandin(ctx, uBob, task.ID, TaskHandinInput{
		Summary: "Half done",
		Answers: []TaskHandinAnswerInput{
			{Criterion: "tests-pass", Answer: "all green", Evidence: "go test ./internal/store"},
		},
	}); !errors.Is(err, ErrTaskBadInput) {
		t.Fatalf("handin missing criterion: got %v want ErrTaskBadInput", err)
	} else if !strings.Contains(err.Error(), "feels-right") {
		t.Fatalf("missing criterion refusal must name 'feels-right', got: %v", err)
	}
	// Missing evidence is also refused and names the criterion.
	if _, err := st.SubmitTaskHandin(ctx, uBob, task.ID, TaskHandinInput{
		Answers: []TaskHandinAnswerInput{
			{Criterion: "tests-pass", Answer: "all green", Evidence: ""},
			{Criterion: "feels-right", Answer: "looks nice", Evidence: "phone.png"},
		},
	}); !errors.Is(err, ErrTaskBadInput) || !strings.Contains(err.Error(), "tests-pass") {
		t.Fatalf("missing evidence: got %v want ErrTaskBadInput naming tests-pass", err)
	}

	// Full hand-in by Bob succeeds.
	task, err = st.SubmitTaskHandin(ctx, uBob, task.ID, TaskHandinInput{
		Summary: "Ready for check",
		Answers: []TaskHandinAnswerInput{
			{Criterion: "tests-pass", Answer: "15/15 green", Evidence: "CI run #42"},
			{Criterion: "feels-right", Answer: "tested at 360px", Evidence: "screenshot #9"},
		},
	})
	if err != nil || task.HandinVersion != 1 || task.State != "waiting" {
		t.Fatalf("full handin: handinV=%d state=%s err=%v", task.HandinVersion, task.State, err)
	}

	// 9. NO SELF-CHECK: BOTH Bob (current holder) AND BuilderBot (former promiser!) are refused.
	if _, err := st.CheckTask(ctx, uBob, task.ID, TaskCheckInput{
		GoalVersion: task.GoalVersion, HandinVersion: task.HandinVersion, Rev: task.Rev, Verdict: "passed",
	}); !errors.Is(err, ErrTaskForbidden) {
		t.Fatalf("current builder self-check: got %v want ErrTaskForbidden", err)
	}
	if _, err := st.CheckTask(ctx, pA1, task.ID, TaskCheckInput{
		GoalVersion: task.GoalVersion, HandinVersion: task.HandinVersion, Rev: task.Rev, Verdict: "passed",
	}); !errors.Is(err, ErrTaskForbidden) {
		t.Fatalf("former builder self-check after promise release: got %v want ErrTaskForbidden", err)
	}

	// 10. Stale version/rev gets ErrTaskStale AND returns current task.
	staleView, err := st.CheckTask(ctx, uAlice, task.ID, TaskCheckInput{
		GoalVersion: task.GoalVersion, HandinVersion: task.HandinVersion, Rev: task.Rev - 1, Verdict: "passed",
	})
	if !errors.Is(err, ErrTaskStale) || staleView.ID != task.ID || staleView.Rev != task.Rev {
		t.Fatalf("stale rev check: err=%v view.Rev=%d want %d", err, staleView.Rev, task.Rev)
	}

	// 11. Taste / personDecides: CheckerBot (persona) CANNOT pass "feels-right" (or whole task),
	//     CAN pass "tests-pass" alone, and SAME-OWNER disclosure is shown when checking BuilderBot's work.
	if _, err := st.CheckTask(ctx, pA2, task.ID, TaskCheckInput{
		GoalVersion: task.GoalVersion, HandinVersion: task.HandinVersion, Rev: task.Rev, Verdict: "passed",
	}); !errors.Is(err, ErrTaskHumanOnly) || !strings.Contains(err.Error(), "feels-right") {
		t.Fatalf("persona checking personDecides criterion: got %v want ErrTaskHumanOnly naming feels-right", err)
	}

	// CheckerBot passes just "tests-pass" (technical check) — BuilderBot is in task_builders and both belong to Alice!
	task, err = st.CheckTask(ctx, pA2, task.ID, TaskCheckInput{
		GoalVersion:   task.GoalVersion,
		HandinVersion: task.HandinVersion,
		Rev:           task.Rev,
		Verdict:       "passed",
		Criteria:      []string{"tests-pass"},
		Note:          "Verified CI green",
	})
	if err != nil {
		t.Fatalf("CheckerBot partial check: %v", err)
	}
	if task.State == "finished" {
		t.Fatalf("task must NOT finish while feels-right (personDecides) is unchecked!")
	}
	if task.WaitingFor != "person_check" || !strings.Contains(task.WaitingSummary, "Feels right on a phone") || strings.Contains(task.WaitingSummary, "feels-right") {
		t.Fatalf("person_check waitingSummary must use criterion sentence, not short slug: waitingFor=%q summary=%q", task.WaitingFor, task.WaitingSummary)
	}
	if len(task.Checks) != 1 || !task.Checks[0].SameOwner || !strings.Contains(task.Checks[0].SameOwnerNotice, "Alice") {
		t.Fatalf("expected same-owner disclosure ('both belong to Alice'), got checks=%+v", task.Checks)
	}

	// 12. Alice (signed-in human) passes "feels-right" -> task becomes FINISHED!
	task, err = st.CheckTask(ctx, uAlice, task.ID, TaskCheckInput{
		GoalVersion:   task.GoalVersion,
		HandinVersion: task.HandinVersion,
		Rev:           task.Rev,
		Verdict:       "passed",
		Criteria:      []string{"feels-right"},
		Note:          "Tried on phone, looks great",
	})
	if err != nil {
		t.Fatalf("Alice taste check: %v", err)
	}
	if task.State != "finished" {
		t.Fatalf("expected finished after all criteria passed, got state=%s", task.State)
	}

	// 13. Changed goal is a new version and marks old yeses "changed since your yes".
	task, err = st.SetTaskGoal(ctx, uAlice, task.ID, TaskGoalInput{
		Outcome: "Everyone can pin notes and see them live after reconnect.",
		Reason:  "added reconnect requirement",
		Criteria: []TaskCriterionInput{
			{Name: "tests-pass", Text: "Server and browser tests pass", PersonDecides: false},
			{Name: "reconnect", Text: "Notes refresh after reconnect", PersonDecides: false},
		},
	})
	if err != nil {
		t.Fatalf("SetTaskGoal v2: %v", err)
	}
	if task.GoalVersion != 2 || task.State == "finished" {
		t.Fatalf("after goal v2: goalV=%d state=%s", task.GoalVersion, task.State)
	}
	staleCount := 0
	for _, chk := range task.Checks {
		if chk.Stale && strings.Contains(strings.ToLower(chk.StaleNotice), "changed since your yes") {
			staleCount++
		}
	}
	if staleCount < 2 {
		t.Fatalf("expected both prior yeses marked 'changed since your yes', got checks=%+v", task.Checks)
	}
	// Goal v2 also queues a wake for CheckerBot (who previously said yes on v1).
	gcWakes, err := st.RunTaskWakePass(ctx, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	foundCheckerWake := false
	for _, w := range gcWakes {
		if w.Task.ID == task.ID && w.PersonaID == agentA2.ID && w.WakeMessage != nil && strings.Contains(w.WakeMessage.Body, "goal changed") {
			foundCheckerWake = true
		}
	}
	if !foundCheckerWake {
		t.Fatalf("expected goal_changed wake for CheckerBot (who said yes on v1), got wakes=%+v", gcWakes)
	}

	// 14. New hand-in clears earlier yeses: Bob submits handin v2, BobBot passes tests-pass,
	//     then Bob submits handin v3 -> BobBot's yes on v2 no longer counts toward finishing v3!
	task, err = st.SubmitTaskHandin(ctx, uBob, task.ID, TaskHandinInput{
		Answers: []TaskHandinAnswerInput{
			{Criterion: "tests-pass", Answer: "ok", Evidence: "ci-2"},
			{Criterion: "reconnect", Answer: "ok", Evidence: "reconn-test"},
		},
	})
	if err != nil || task.HandinVersion != 2 {
		t.Fatalf("handin v2: v=%d err=%v", task.HandinVersion, err)
	}
	task, err = st.CheckTask(ctx, pB, task.ID, TaskCheckInput{
		GoalVersion: 2, HandinVersion: 2, Rev: task.Rev, Verdict: "passed", Criteria: []string{"tests-pass"},
	})
	if err != nil {
		t.Fatalf("BobBot check v2: %v", err)
	}
	// New hand-in v3 clears earlier yeses.
	task, err = st.SubmitTaskHandin(ctx, uBob, task.ID, TaskHandinInput{
		Answers: []TaskHandinAnswerInput{
			{Criterion: "tests-pass", Answer: "ok v3", Evidence: "ci-3"},
			{Criterion: "reconnect", Answer: "ok v3", Evidence: "reconn-test-3"},
		},
	})
	if err != nil || task.HandinVersion != 3 {
		t.Fatalf("handin v3: v=%d err=%v", task.HandinVersion, err)
	}
	// Passing ONLY "reconnect" on v3 must NOT finish because "tests-pass" yes from v2 was cleared!
	task, err = st.CheckTask(ctx, uAlice, task.ID, TaskCheckInput{
		GoalVersion: 2, HandinVersion: 3, Rev: task.Rev, Verdict: "passed", Criteria: []string{"reconnect"},
	})
	if err != nil {
		t.Fatalf("Alice partial check v3: %v", err)
	}
	if task.State == "finished" {
		t.Fatalf("earlier yes from handin v2 leaked into handin v3!")
	}
}

func TestTasksWakesOrphansAndRedaction(t *testing.T) {
	st, ctx := testStore(t)

	alice, err := st.UpsertUserBySubject(ctx, uniq("tw-a"), "Alice", "", "")
	if err != nil {
		t.Fatal(err)
	}
	bob, err := st.UpsertUserBySubject(ctx, uniq("tw-b"), "Bob", "", "")
	if err != nil {
		t.Fatal(err)
	}
	sv, err := st.CreateServer(ctx, uniq("tw-sv"), "Task Wakes", alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.AddServerMember(ctx, sv.ID, bob.ID, "member"); err != nil {
		t.Fatal(err)
	}
	room, err := st.CreateRoom(ctx, sv.ID, uniq("tw-rm"), "work", "private", "", alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.AddRoomMember(ctx, room.ID, alice.ID, "moderator"); err != nil {
		t.Fatal(err)
	}
	if err := st.AddRoomMember(ctx, room.ID, bob.ID, "member"); err != nil {
		t.Fatal(err)
	}
	bot, err := st.CreatePersona(ctx, sv.ID, alice.ID, uniq("tw-bot"), "WorkerBot", "", "host")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.GrantPersonaRoom(ctx, bot.ID, room.ID, alice.ID); err != nil {
		t.Fatal(err)
	}
	botKey, err := st.MintPersonaKey(ctx, bot.ID, "k1")
	if err != nil {
		t.Fatal(err)
	}
	_ = botKey

	uAlice := UserTaskActor(alice)
	uBob := UserTaskActor(bob)
	pBot := PersonaTaskActor(bot)

	// 1. Wakes: create, promise, hand-in produce ZERO wakes; handed_back wakes builder ONCE;
	//    passed wakes builder ONCE; goal_changed wakes promiser ONCE.
	task, err := st.CreateTask(ctx, uAlice, CreateTaskInput{
		RoomID: room.ID,
		Title:  "Wake test",
		Goal: &TaskGoalInput{
			Outcome:  "Private mistaken phone 555-0199 in goal",
			Criteria: []TaskCriterionInput{{Name: "secret-name-555", Text: "secret_goal_criterion_555"}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	task, err = st.PromiseTask(ctx, pBot, task.ID, "On it")
	if err != nil {
		t.Fatal(err)
	}
	task, err = st.SubmitTaskHandin(ctx, pBot, task.ID, TaskHandinInput{
		Answers: []TaskHandinAnswerInput{{Criterion: "secret-name-555", Answer: "done", Evidence: "test-1"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	wakes, err := st.RunTaskWakePass(ctx, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(wakes) != 0 {
		t.Fatalf("create/promise/handin must queue 0 wakes, got %d", len(wakes))
	}

	// Handed back -> wakes WorkerBot once AND updates waitingSummary away from "second pair of eyes".
	task, err = st.CheckTask(ctx, uBob, task.ID, TaskCheckInput{
		GoalVersion: task.GoalVersion, HandinVersion: task.HandinVersion, Rev: task.Rev,
		Verdict: "handed_back", Note: "Need better test",
	})
	if err != nil {
		t.Fatal(err)
	}
	if task.WaitingFor != "work" || !strings.Contains(task.WaitingSummary, "Handed back") {
		t.Fatalf("after handed_back waiting wording wrong: waitingFor=%q summary=%q", task.WaitingFor, task.WaitingSummary)
	}
	wakes, err = st.RunTaskWakePass(ctx, time.Now())
	if err != nil || len(wakes) != 1 || wakes[0].WakeMessage == nil || wakes[0].PersonaID != bot.ID {
		t.Fatalf("handed_back wake: wakes=%+v err=%v", wakes, err)
	}
	if wakes[0].WakeMessage.SenderKind != "system" || wakes[0].WakeMessage.SystemTargetPersonaID != bot.ID {
		t.Fatalf("wake message metadata: %+v", wakes[0].WakeMessage)
	}
	// Second pass must NOT wake again!
	wakes2, err := st.RunTaskWakePass(ctx, time.Now())
	if err != nil || len(wakes2) != 0 {
		t.Fatalf("duplicate wake on second pass: %d err=%v", len(wakes2), err)
	}

	// 2. Goal redaction: empties mistaken private goal text AND criterion name everywhere, preserves Back who/when.
	task, err = st.RedactTaskGoal(ctx, uAlice, task.ID, 1, "accidental private detail")
	if err != nil {
		t.Fatalf("RedactTaskGoal: %v", err)
	}
	if task.Goal == nil || !task.Goal.Redacted || task.Goal.Outcome != "" || task.Goal.Criteria[0].Text != "" || task.Goal.Criteria[0].Name != "redacted-1" {
		t.Fatalf("goal should be redacted and emptied (incl. criterion name): %+v", task.Goal)
	}
	var leftover int
	if err := st.pool.QueryRow(ctx, `
		SELECT
		  (SELECT COUNT(*) FROM task_goal_versions WHERE task_id = $1 AND (outcome LIKE '%555%' OR out_of_scope LIKE '%555%')) +
		  (SELECT COUNT(*) FROM task_goal_criteria WHERE task_id = $1 AND (text LIKE '%555%' OR name LIKE '%555%')) +
		  (SELECT COUNT(*) FROM task_handin_answers a JOIN task_handins h ON h.id = a.handin_id WHERE h.task_id = $1 AND a.criterion_name LIKE '%555%') +
		  (SELECT COUNT(*) FROM task_checks WHERE task_id = $1 AND array_to_string(criteria_names, ',') LIKE '%555%') +
		  (SELECT COUNT(*) FROM task_events WHERE task_id = $1 AND (reason LIKE '%555%' OR detail::text LIKE '%555%'))`,
		task.ID).Scan(&leftover); err != nil {
		t.Fatal(err)
	}
	if leftover != 0 {
		t.Fatalf("redacted private text still found in DB (%d rows)", leftover)
	}
	foundGoalSet, foundGoalRedacted := false, false
	for _, ev := range task.Back {
		if ev.Event == "goal_set" {
			foundGoalSet = true
		}
		if ev.Event == "goal_redacted" {
			foundGoalRedacted = true
		}
	}
	if !foundGoalSet || !foundGoalRedacted {
		t.Fatalf("Back must preserve goal_set and record goal_redacted: %+v", task.Back)
	}

	// 3. Goal changed (v2) wakes promiser WorkerBot once, respecting paused!
	if err := st.SetPersonaPaused(ctx, bot.ID, true); err != nil {
		t.Fatal(err)
	}
	task, err = st.SetTaskGoal(ctx, uAlice, task.ID, TaskGoalInput{
		Outcome:  "Clean goal v2",
		Criteria: []TaskCriterionInput{{Name: "c1", Text: "Clean check"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	wakes, err = st.RunTaskWakePass(ctx, time.Now())
	if err != nil || len(wakes) != 1 || wakes[0].WakeMessage == nil {
		t.Fatalf("goal_changed wake: wakes=%+v err=%v", wakes, err)
	}
	if !wakes[0].WakeMessage.SuppressedAddressing || len(wakes[0].WakeMessage.Addressed) != 0 {
		t.Fatalf("paused persona wake must suppress addressing, got: %+v", wakes[0].WakeMessage)
	}

	// 4. Orphan promise auto-release: revoke all keys of WorkerBot -> RunTaskWakePass frees promise!
	keys, err := st.ListPersonaKeys(ctx, bot.ID)
	if err != nil || len(keys) == 0 {
		t.Fatalf("ListPersonaKeys: %v", err)
	}
	for _, k := range keys {
		if err := st.RevokePersonaKey(ctx, bot.ID, k.ID); err != nil {
			t.Fatal(err)
		}
	}
	orphRes, err := st.RunTaskWakePass(ctx, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	foundOrphan := false
	for _, r := range orphRes {
		if r.Task.ID == task.ID && r.Task.Promise == nil && r.Task.State == "waiting" {
			foundOrphan = true
		}
	}
	if !foundOrphan {
		t.Fatalf("expected orphan promise release after key revoke, got results=%+v", orphRes)
	}
	got, err := st.GetTask(ctx, uAlice, task.ID)
	if err != nil || got.Promise != nil || got.State != "waiting" {
		t.Fatalf("after orphan release: promise=%+v state=%s err=%v", got.Promise, got.State, err)
	}
	foundOrphanEv := false
	for _, ev := range got.Back {
		if ev.Event == "promise_orphaned" {
			foundOrphanEv = true
		}
	}
	if !foundOrphanEv {
		t.Fatalf("expected promise_orphaned on Back: %+v", got.Back)
	}

	// 5. Orphan promise when human leaves room (and no starvation behind 25 healthy promised tasks!).
	for i := 0; i < 25; i++ {
		ht, herr := st.CreateTask(ctx, uBob, CreateTaskInput{RoomID: room.ID, Title: fmt.Sprintf("Healthy %d", i)})
		if herr != nil {
			t.Fatal(herr)
		}
		if _, herr := st.PromiseTask(ctx, uAlice, ht.ID, "working"); herr != nil {
			t.Fatal(herr)
		}
	}
	task26, err := st.CreateTask(ctx, uAlice, CreateTaskInput{RoomID: room.ID, Title: "Task 26 Bob leaves"})
	if err != nil {
		t.Fatal(err)
	}
	task26, err = st.PromiseTask(ctx, uBob, task26.ID, "I got it")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.pool.Exec(ctx, `DELETE FROM room_members WHERE room_id = $1 AND user_id = $2`, room.ID, bob.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := st.RunTaskWakePass(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	got26, err := st.GetTask(ctx, uAlice, task26.ID)
	if err != nil || got26.Promise != nil || got26.State != "waiting" {
		t.Fatalf("task 26 starved behind 25 healthy tasks: promise=%+v state=%s err=%v", got26.Promise, got26.State, err)
	}
}

func TestTasksBelongsToPrivacyAndUse(t *testing.T) {
	st, ctx := testStore(t)

	alice, err := st.UpsertUserBySubject(ctx, uniq("tu-a"), "Alice", "", "")
	if err != nil {
		t.Fatal(err)
	}
	bob, err := st.UpsertUserBySubject(ctx, uniq("tu-b"), "Bob", "", "")
	if err != nil {
		t.Fatal(err)
	}
	sv, err := st.CreateServer(ctx, uniq("tu-sv"), "Task Links Use", alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.AddServerMember(ctx, sv.ID, bob.ID, "member"); err != nil {
		t.Fatal(err)
	}
	pubRoom, err := st.CreateRoom(ctx, sv.ID, uniq("pub"), "Public", "public", "", alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	secretRoom, err := st.CreateRoom(ctx, sv.ID, uniq("sec"), "Secret", "private", "", alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.AddRoomMember(ctx, secretRoom.ID, alice.ID, "moderator"); err != nil {
		t.Fatal(err)
	}
	// Bob can read pubRoom, CANNOT read secretRoom.

	botPub, err := st.CreatePersona(ctx, sv.ID, bob.ID, uniq("bot-pub"), "PubBot", "", "host")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.GrantPersonaRoom(ctx, botPub.ID, pubRoom.ID, alice.ID); err != nil {
		t.Fatal(err)
	}

	uAlice := UserTaskActor(alice)
	uBob := UserTaskActor(bob)
	pBotPub := PersonaTaskActor(botPub)

	pubTask, err := st.CreateTask(ctx, uAlice, CreateTaskInput{RoomID: pubRoom.ID, Title: "Public feature"})
	if err != nil {
		t.Fatal(err)
	}
	secretTask, err := st.CreateTask(ctx, uAlice, CreateTaskInput{RoomID: secretRoom.ID, Title: "TOP_SECRET_ROADMAP_ITEM"})
	if err != nil {
		t.Fatal(err)
	}
	sameRoomTask, err := st.CreateTask(ctx, uAlice, CreateTaskInput{RoomID: pubRoom.ID, Title: "Public parent"})
	if err != nil {
		t.Fatal(err)
	}

	// 1. Use buckets (three steps only; zero counts/names/timestamps in JSON for humans OR agents).
	if pubTask.Use != "used_today" {
		t.Fatalf("new task use: got %q want used_today", pubTask.Use)
	}
	if _, err := st.pool.Exec(ctx, `UPDATE tasks SET last_used_at = now() - interval '3 days' WHERE id = $1`, pubTask.ID); err != nil {
		t.Fatal(err)
	}
	gotLately, err := st.GetTask(ctx, pBotPub, pubTask.ID)
	if err != nil || gotLately.Use != "used_lately" {
		t.Fatalf("3-day-old task use: got %q err=%v want used_lately", gotLately.Use, err)
	}
	if _, err := st.pool.Exec(ctx, `UPDATE tasks SET last_used_at = now() - interval '30 days' WHERE id = $1`, pubTask.ID); err != nil {
		t.Fatal(err)
	}
	gotResting, err := st.GetTask(ctx, pBotPub, pubTask.ID)
	if err != nil || gotResting.Use != "resting" {
		t.Fatalf("30-day-old task use: got %q err=%v want resting", gotResting.Use, err)
	}
	rawJSON, err := json.Marshal(gotResting)
	if err != nil {
		t.Fatal(err)
	}
	js := string(rawJSON)
	for _, forbidden := range []string{"lastUsedAt", "useCount", "usedBy", "viewCount"} {
		if strings.Contains(js, forbidden) {
			t.Fatalf("TaskView JSON must never expose %q: %s", forbidden, js)
		}
	}

	// 2. Non-creator / non-builder Bob cannot add links until he works on it.
	if _, err := st.AddTaskLink(ctx, uBob, pubTask.ID, "part_of", "task", sameRoomTask.ID); !errors.Is(err, ErrTaskForbidden) {
		t.Fatalf("uninvolved Bob AddTaskLink: got %v want ErrTaskForbidden", err)
	}
	// Bob promises pubTask -> now works on it -> still CANNOT probe secretTask in secretRoom!
	if _, err := st.PromiseTask(ctx, uBob, pubTask.ID, "Working on it"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddTaskLink(ctx, uBob, pubTask.ID, "part_of", "task", secretTask.ID); !errors.Is(err, ErrTaskNotFound) {
		t.Fatalf("Bob linking secret room task must get ErrTaskNotFound, got %v", err)
	}

	// 3. Alice (creator, can read both rooms) adds BOTH a same-room link and a cross-room secret link.
	pubTask, err = st.AddTaskLink(ctx, uAlice, pubTask.ID, "part_of", "task", sameRoomTask.ID)
	if err != nil {
		t.Fatalf("Alice same-room link: %v", err)
	}
	pubTask, err = st.AddTaskLink(ctx, uAlice, pubTask.ID, "came_from", "task", secretTask.ID)
	if err != nil {
		t.Fatalf("Alice cross-room link: %v", err)
	}
	if len(pubTask.Links) != 2 {
		t.Fatalf("Alice should see both links, got %d: %+v", len(pubTask.Links), pubTask.Links)
	}

	// 4. Cross-room privacy: Bob and PubBot read pubTask -> see ONLY same-room link,
	//    and ZERO trace of secretTask ID, secretRoom ID, or secretTask title anywhere in JSON (links OR back)!
	for label, viewer := range map[string]TaskActor{"Bob": uBob, "PubBot": pBotPub} {
		v, err := st.GetTask(ctx, viewer, pubTask.ID)
		if err != nil {
			t.Fatalf("%s GetTask: %v", label, err)
		}
		if len(v.Links) != 1 || v.Links[0].TargetID != sameRoomTask.ID {
			t.Fatalf("%s links leaked or wrong: %+v", label, v.Links)
		}
		b, _ := json.Marshal(v)
		s := string(b)
		for _, secret := range []string{secretTask.ID, secretRoom.ID, "TOP_SECRET_ROADMAP_ITEM"} {
			if strings.Contains(s, secret) {
				t.Fatalf("%s JSON leaked secret %q: %s", label, secret, s)
			}
		}
	}

	// 5. Alice removes the cross-room link cleanly.
	var secretLinkID string
	for _, lk := range pubTask.Links {
		if lk.TargetID == secretTask.ID {
			secretLinkID = lk.ID
		}
	}
	pubTask, err = st.RemoveTaskLink(ctx, uAlice, pubTask.ID, secretLinkID)
	if err != nil {
		t.Fatalf("RemoveTaskLink: %v", err)
	}
	if len(pubTask.Links) != 1 {
		t.Fatalf("after remove expected 1 link, got %d", len(pubTask.Links))
	}
}

func TestTasksPersonGoalProtectionRoomStopWakesRedactAndSameOwner(t *testing.T) {
	st, ctx := testStore(t)

	alice, err := st.UpsertUserBySubject(ctx, uniq("tguard-a"), "Alice", "", "")
	if err != nil {
		t.Fatal(err)
	}
	bob, err := st.UpsertUserBySubject(ctx, uniq("tguard-b"), "Bob", "", "")
	if err != nil {
		t.Fatal(err)
	}
	sv, err := st.CreateServer(ctx, uniq("tguard-sv"), "Guard Test", alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.AddServerMember(ctx, sv.ID, bob.ID, "member"); err != nil {
		t.Fatal(err)
	}
	room, err := st.CreateRoom(ctx, sv.ID, uniq("tguard-rm"), "Guard Room", "public", "", alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	otherRoom, err := st.CreateRoom(ctx, sv.ID, uniq("tguard-other"), "Other Room", "public", "", alice.ID)
	if err != nil {
		t.Fatal(err)
	}

	cora, err := st.CreatePersona(ctx, sv.ID, alice.ID, uniq("cora"), "Cora", "", "host")
	if err != nil {
		t.Fatal(err)
	}
	erin, err := st.CreatePersona(ctx, sv.ID, bob.ID, uniq("erin"), "Erin", "", "host")
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []Persona{cora, erin} {
		for _, rid := range []string{room.ID, otherRoom.ID} {
			if err := st.GrantPersonaRoom(ctx, p.ID, rid, alice.ID); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := st.MintPersonaKey(ctx, p.ID, "k"); err != nil {
			t.Fatal(err)
		}
	}

	uAlice := UserTaskActor(alice)
	uBob := UserTaskActor(bob)
	pCora := PersonaTaskActor(cora)
	pErin := PersonaTaskActor(erin)

	t.Run("person_goal_and_person_pass_cannot_be_overwritten_by_agent", func(t *testing.T) {
		// 1a. Person writes goal with personDecides=true -> agent cannot replace goal.
		tk, err := st.CreateTask(ctx, uAlice, CreateTaskInput{
			RoomID: room.ID,
			Title:  "Person decides page",
			Goal: &TaskGoalInput{
				Outcome: "Alice approves the page",
				Criteria: []TaskCriterionInput{
					{Name: "approved", Text: "Alice likes it", PersonDecides: true},
				},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := st.SetTaskGoal(ctx, pErin, tk.ID, TaskGoalInput{
			Outcome:  "Agent bypass",
			Criteria: []TaskCriterionInput{{Name: "exists", Text: "It exists", PersonDecides: false}},
		}); !errors.Is(err, ErrTaskForbidden) {
			t.Fatalf("agent replacing person-written goal: got %v want ErrTaskForbidden", err)
		}
		// Person may still change it.
		if _, err := st.SetTaskGoal(ctx, uAlice, tk.ID, TaskGoalInput{
			Outcome:  "Alice revised",
			Criteria: []TaskCriterionInput{{Name: "approved", Text: "Alice revised", PersonDecides: false}},
		}); err != nil {
			t.Fatalf("person changing own goal: %v", err)
		}

		// 1b. Agent writes goal with personDecides=true -> another agent cannot replace it,
		//     EVEN AFTER the author agent redacts that goal.
		agTk, err := st.CreateTask(ctx, pCora, CreateTaskInput{
			RoomID: room.ID,
			Title:  "Agent sets human gate",
			Goal: &TaskGoalInput{
				Outcome: "Person must sign off",
				Criteria: []TaskCriterionInput{
					{Name: "signoff", Text: "Person checks it", PersonDecides: true},
				},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := st.SetTaskGoal(ctx, pErin, agTk.ID, TaskGoalInput{
			Outcome:  "Drop gate",
			Criteria: []TaskCriterionInput{{Name: "fast", Text: "No human needed", PersonDecides: false}},
		}); !errors.Is(err, ErrTaskForbidden) {
			t.Fatalf("agent replacing personDecides goal: got %v want ErrTaskForbidden", err)
		}
		if _, err := st.RedactTaskGoal(ctx, pCora, agTk.ID, 1, "typo"); err != nil {
			t.Fatal(err)
		}
		if _, err := st.SetTaskGoal(ctx, pErin, agTk.ID, TaskGoalInput{
			Outcome:  "Bypass after redact",
			Criteria: []TaskCriterionInput{{Name: "fast", Text: "No human needed", PersonDecides: false}},
		}); !errors.Is(err, ErrTaskForbidden) {
			t.Fatalf("agent replacing redacted personDecides goal: got %v want ErrTaskForbidden", err)
		}
		// A person can replace the redacted goal.
		if _, err := st.SetTaskGoal(ctx, uBob, agTk.ID, TaskGoalInput{
			Outcome:  "Bob sets clean goal",
			Criteria: []TaskCriterionInput{{Name: "signoff", Text: "Clean", PersonDecides: true}},
		}); err != nil {
			t.Fatalf("person replacing redacted goal: %v", err)
		}

		// 1c. Finished task passed by a person -> agent cannot reopen it with SetTaskGoal.
		finTk, err := st.CreateTask(ctx, pErin, CreateTaskInput{
			RoomID: room.ID,
			Title:  "Passed by Bob",
			Goal: &TaskGoalInput{
				Outcome:  "Agents only goal",
				Criteria: []TaskCriterionInput{{Name: "ok", Text: "Works", PersonDecides: false}},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := st.PromiseTask(ctx, pCora, finTk.ID, "Building"); err != nil {
			t.Fatal(err)
		}
		finTk, err = st.SubmitTaskHandin(ctx, pCora, finTk.ID, TaskHandinInput{
			Summary: "Ready",
			Answers: []TaskHandinAnswerInput{{Criterion: "ok", Answer: "yes", Evidence: "green"}},
		})
		if err != nil {
			t.Fatal(err)
		}
		finTk, err = st.CheckTask(ctx, uBob, finTk.ID, TaskCheckInput{
			GoalVersion:   finTk.GoalVersion,
			HandinVersion: finTk.HandinVersion,
			Rev:           finTk.Rev,
			Verdict:       "passed",
		})
		if err != nil || finTk.State != "finished" {
			t.Fatalf("Bob pass: state=%q err=%v", finTk.State, err)
		}
		if _, err := st.SetTaskGoal(ctx, pErin, finTk.ID, TaskGoalInput{
			Outcome:  "Reopen by agent",
			Criteria: []TaskCriterionInput{{Name: "more", Text: "More work", PersonDecides: false}},
		}); !errors.Is(err, ErrTaskForbidden) {
			t.Fatalf("agent reopening person-passed task: got %v want ErrTaskForbidden", err)
		}
		// Agent CAN still change another agent's open, non-personDecides goal.
		openAg, err := st.CreateTask(ctx, pCora, CreateTaskInput{
			RoomID: room.ID,
			Title:  "Open agent task",
			Goal: &TaskGoalInput{
				Outcome:  "v1",
				Criteria: []TaskCriterionInput{{Name: "ok", Text: "v1", PersonDecides: false}},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := st.SetTaskGoal(ctx, pErin, openAg.ID, TaskGoalInput{
			Outcome:  "v2",
			Criteria: []TaskCriterionInput{{Name: "ok", Text: "v2", PersonDecides: false}},
		}); err != nil {
			t.Fatalf("agent updating agent open non-personDecides goal: %v", err)
		}
	})

	t.Run("room_stop_holds_task_wakes_and_coalesces_on_resume", func(t *testing.T) {
		for _, roomKind := range []string{"working", "people"} {
			r, err := st.CreateRoom(ctx, sv.ID, uniq("stop-"+roomKind), "Stop "+roomKind, "public", "", alice.ID)
			if err != nil {
				t.Fatal(err)
			}
			for _, p := range []Persona{cora, erin} {
				if err := st.GrantPersonaRoom(ctx, p.ID, r.ID, alice.ID); err != nil {
					t.Fatal(err)
				}
			}
			if roomKind == "working" {
				if _, err := st.pool.Exec(ctx, `UPDATE rooms SET room_kind = 'working', working_until = now() + interval '2 hours' WHERE id = $1`, r.ID); err != nil {
					t.Fatal(err)
				}
			}
			tk, err := st.CreateTask(ctx, uAlice, CreateTaskInput{
				RoomID: r.ID,
				Title:  "Wake guard " + roomKind,
				Goal: &TaskGoalInput{
					Outcome:  "Done",
					Criteria: []TaskCriterionInput{{Name: "ok", Text: "Done"}},
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := st.PromiseTask(ctx, pCora, tk.ID, "Working"); err != nil {
				t.Fatal(err)
			}
			tk, err = st.SubmitTaskHandin(ctx, pCora, tk.ID, TaskHandinInput{
				Summary: "Built",
				Answers: []TaskHandinAnswerInput{{Criterion: "ok", Answer: "yes", Evidence: "done"}},
			})
			if err != nil {
				t.Fatal(err)
			}
			// Stop the room before hand-back and goal change.
			if _, err := st.pool.Exec(ctx, `UPDATE rooms SET working_paused = true WHERE id = $1`, r.ID); err != nil {
				t.Fatal(err)
			}
			if _, err := st.CheckTask(ctx, pErin, tk.ID, TaskCheckInput{
				GoalVersion:   tk.GoalVersion,
				HandinVersion: tk.HandinVersion,
				Rev:           tk.Rev,
				Verdict:       "handed_back",
				Note:          "Needs polish",
			}); err != nil {
				t.Fatal(err)
			}
			// Also change goal while stopped to test coalescing (at most 1 waiting wake per task+agent).
			if _, err := st.SetTaskGoal(ctx, uAlice, tk.ID, TaskGoalInput{
				Outcome:  "Done v2",
				Criteria: []TaskCriterionInput{{Name: "ok", Text: "Done v2"}},
			}); err != nil {
				t.Fatal(err)
			}
			// Run wake pass while room is stopped -> MUST deliver 0 wakes for this room.
			res, err := st.RunTaskWakePass(ctx, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			for _, w := range res {
				if w.RoomID == r.ID {
					t.Fatalf("%s room is stopped, but RunTaskWakePass delivered a wake: %+v", roomKind, w)
				}
			}
			var pendingCount int
			if err := st.pool.QueryRow(ctx, `SELECT COUNT(*) FROM task_wakes WHERE task_id = $1 AND target_persona_id = $2 AND notified_at IS NULL`, tk.ID, cora.ID).Scan(&pendingCount); err != nil {
				t.Fatal(err)
			}
			if pendingCount != 1 {
				t.Fatalf("%s room stopped: want exactly 1 coalesced waiting wake, got %d", roomKind, pendingCount)
			}
			// Ensure an unstopped room's wake is NOT starved by stopped rooms.
			otherTk, err := st.CreateTask(ctx, uAlice, CreateTaskInput{
				RoomID: otherRoom.ID,
				Title:  "Other active wake " + roomKind,
				Goal: &TaskGoalInput{
					Outcome:  "Active",
					Criteria: []TaskCriterionInput{{Name: "ok", Text: "Active"}},
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := st.PromiseTask(ctx, pCora, otherTk.ID, "Mine"); err != nil {
				t.Fatal(err)
			}
			otherTk, err = st.SubmitTaskHandin(ctx, pCora, otherTk.ID, TaskHandinInput{
				Summary: "Done",
				Answers: []TaskHandinAnswerInput{{Criterion: "ok", Answer: "yes", Evidence: "ok"}},
			})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := st.CheckTask(ctx, uBob, otherTk.ID, TaskCheckInput{
				GoalVersion:   otherTk.GoalVersion,
				HandinVersion: otherTk.HandinVersion,
				Rev:           otherTk.Rev,
				Verdict:       "handed_back",
				Note:          "Fix",
			}); err != nil {
				t.Fatal(err)
			}
			resOther, err := st.RunTaskWakePass(ctx, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			gotOther := 0
			for _, w := range resOther {
				if w.RoomID == otherRoom.ID && w.WakeMessage != nil {
					gotOther++
				}
				if w.RoomID == r.ID {
					t.Fatalf("stopped %s room woke during other room's pass", roomKind)
				}
			}
			if gotOther != 1 {
				t.Fatalf("unstopped room wake starved: got %d want 1", gotOther)
			}

			// Resume room -> exactly ONE wake goes out, no flood.
			if _, err := st.pool.Exec(ctx, `UPDATE rooms SET working_paused = false WHERE id = $1`, r.ID); err != nil {
				t.Fatal(err)
			}
			resAfter, err := st.RunTaskWakePass(ctx, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			gotAfter := 0
			for _, w := range resAfter {
				if w.RoomID == r.ID && w.WakeMessage != nil {
					gotAfter++
				}
			}
			if gotAfter != 1 {
				t.Fatalf("%s room after resume: want 1 wake message, got %d", roomKind, gotAfter)
			}
		}
	})

	t.Run("redacted_goal_reason_gone_from_view_and_events", func(t *testing.T) {
		tk, err := st.CreateTask(ctx, uAlice, CreateTaskInput{
			RoomID: room.ID,
			Title:  "Redact reason test",
			Goal: &TaskGoalInput{
				Outcome:  "secret-outcome-v1",
				Reason:   "secret-reason-v1",
				Criteria: []TaskCriterionInput{{Name: "c1", Text: "secret-crit-v1"}},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := st.SetTaskGoal(ctx, uAlice, tk.ID, TaskGoalInput{
			Outcome:  "secret-outcome-v2",
			Reason:   "secret-reason-v2",
			Criteria: []TaskCriterionInput{{Name: "c2", Text: "secret-crit-v2"}},
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := st.RedactTaskGoal(ctx, uAlice, tk.ID, 1, "private"); err != nil {
			t.Fatal(err)
		}
		if _, err := st.RedactTaskGoal(ctx, uAlice, tk.ID, 2, "private"); err != nil {
			t.Fatal(err)
		}
		v, err := st.GetTask(ctx, pErin, tk.ID)
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := json.Marshal(v)
		s := string(raw)
		for _, leaked := range []string{"secret-outcome-v1", "secret-reason-v1", "secret-outcome-v2", "secret-reason-v2"} {
			if strings.Contains(s, leaked) {
				t.Fatalf("redacted goal text %q leaked in TaskView JSON: %s", leaked, s)
			}
		}
		var dbLeaks int
		if err := st.pool.QueryRow(ctx, `
			SELECT COUNT(*) FROM task_events
			WHERE task_id = $1 AND (coalesce(reason,'') || coalesce(detail::text,'')) LIKE '%secret-%'`, tk.ID).Scan(&dbLeaks); err != nil {
			t.Fatal(err)
		}
		if dbLeaks != 0 {
			t.Fatalf("redacted goal text still present in task_events: %d rows", dbLeaks)
		}
	})

	t.Run("same_owner_human_builds_own_agent_checks", func(t *testing.T) {
		// Alice builds, her own agent Cora checks -> "both belong to Alice".
		tk1, err := st.CreateTask(ctx, uBob, CreateTaskInput{
			RoomID: room.ID,
			Title:  "Alice builds Cora checks",
			Goal: &TaskGoalInput{
				Outcome:  "Works",
				Criteria: []TaskCriterionInput{{Name: "ok", Text: "Works"}},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := st.PromiseTask(ctx, uAlice, tk1.ID, "Alice builds"); err != nil {
			t.Fatal(err)
		}
		tk1, err = st.SubmitTaskHandin(ctx, uAlice, tk1.ID, TaskHandinInput{
			Summary: "Built by Alice",
			Answers: []TaskHandinAnswerInput{{Criterion: "ok", Answer: "yes", Evidence: "proof"}},
		})
		if err != nil {
			t.Fatal(err)
		}
		tk1, err = st.CheckTask(ctx, pCora, tk1.ID, TaskCheckInput{
			GoalVersion:   tk1.GoalVersion,
			HandinVersion: tk1.HandinVersion,
			Rev:           tk1.Rev,
			Verdict:       "passed",
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(tk1.Checks) == 0 || !tk1.Checks[len(tk1.Checks)-1].SameOwner || tk1.Checks[len(tk1.Checks)-1].SameOwnerNotice != "both belong to Alice" {
			t.Fatalf("Alice builds + own agent checks: got check=%+v want sameOwnerNotice='both belong to Alice'", tk1.Checks)
		}

		// Reverse: Cora builds, her owner Alice checks -> normal case, NO notice.
		tk2, err := st.CreateTask(ctx, uBob, CreateTaskInput{
			RoomID: room.ID,
			Title:  "Cora builds Alice checks",
			Goal: &TaskGoalInput{
				Outcome:  "Works",
				Criteria: []TaskCriterionInput{{Name: "ok", Text: "Works"}},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := st.PromiseTask(ctx, pCora, tk2.ID, "Cora builds"); err != nil {
			t.Fatal(err)
		}
		tk2, err = st.SubmitTaskHandin(ctx, pCora, tk2.ID, TaskHandinInput{
			Summary: "Built by Cora",
			Answers: []TaskHandinAnswerInput{{Criterion: "ok", Answer: "yes", Evidence: "proof"}},
		})
		if err != nil {
			t.Fatal(err)
		}
		tk2, err = st.CheckTask(ctx, uAlice, tk2.ID, TaskCheckInput{
			GoalVersion:   tk2.GoalVersion,
			HandinVersion: tk2.HandinVersion,
			Rev:           tk2.Rev,
			Verdict:       "passed",
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(tk2.Checks) == 0 || tk2.Checks[len(tk2.Checks)-1].SameOwner || tk2.Checks[len(tk2.Checks)-1].SameOwnerNotice != "" {
			t.Fatalf("agent builds + owner checks should have NO sameOwnerNotice, got %+v", tk2.Checks)
		}
	})

	t.Run("remove_task_source_delete_asked_notify_three_rules_detours_and_limits", func(t *testing.T) {
		// 1. Up to 3 criteria accepted; 4 rejected.
		three := make([]TaskCriterionInput, 3)
		for i := range three {
			three[i] = TaskCriterionInput{Name: fmt.Sprintf("r-%d", i+1), Text: fmt.Sprintf("Rule %d", i+1), PersonDecides: true}
		}
		tk3, err := st.CreateTask(ctx, uAlice, CreateTaskInput{
			RoomID: room.ID,
			Title:  "Three rules",
			Goal:   &TaskGoalInput{Outcome: "All three hold", Criteria: three},
		})
		if err != nil || tk3.Goal == nil || len(tk3.Goal.Criteria) != 3 {
			t.Fatalf("3 criteria: len=%d err=%v", len(tk3.Goal.Criteria), err)
		}
		four := append(append([]TaskCriterionInput{}, three...), TaskCriterionInput{Name: "r-4", Text: "Rule 4"})
		if _, err := st.CreateTask(ctx, uAlice, CreateTaskInput{
			RoomID: room.ID,
			Title:  "Four rules",
			Goal:   &TaskGoalInput{Outcome: "Too many", Criteria: four},
		}); !errors.Is(err, ErrTaskBadInput) {
			t.Fatalf("4 criteria: got %v want ErrTaskBadInput", err)
		}

		// 2. Ask agent Cora: queues 'asked' wake (held while room stopped); anybody can still take it (Bob is not locked out).
		if _, err := st.pool.Exec(ctx, `UPDATE rooms SET working_paused = true WHERE id = $1`, room.ID); err != nil {
			t.Fatal(err)
		}
		tkAskAgent, err := st.CreateTask(ctx, uAlice, CreateTaskInput{
			RoomID: room.ID,
			Title:  "Gate drawing",
			Asked:  &TaskActorRef{Kind: "persona", ID: cora.ID},
			Goal:   &TaskGoalInput{Outcome: "Gate drawn", Criteria: []TaskCriterionInput{{Name: "drawn", Text: "Gate drawn"}}},
		})
		if err != nil || tkAskAgent.Asked == nil || tkAskAgent.Asked.Name != "Cora" {
			t.Fatalf("asked agent create: asked=%+v err=%v", tkAskAgent.Asked, err)
		}
		wPaused, err := st.RunTaskWakePass(ctx, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		for _, w := range wPaused {
			if w.Task.ID == tkAskAgent.ID {
				t.Fatalf("asked wake fired while room stopped")
			}
		}
		// Bob CAN still take it (nobody locked out).
		if _, err := st.PromiseTask(ctx, uBob, tkAskAgent.ID, "Bob steps in"); err != nil {
			t.Fatalf("Bob promising task asked of Cora should succeed: %v", err)
		}
		// Unpause room -> asked wake delivers cleanly.
		if _, err := st.pool.Exec(ctx, `UPDATE rooms SET working_paused = false WHERE id = $1`, room.ID); err != nil {
			t.Fatal(err)
		}
		wResumed, err := st.RunTaskWakePass(ctx, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		gotAskWake := false
		for _, w := range wResumed {
			if w.Task.ID == tkAskAgent.ID && w.WakeMessage != nil {
				gotAskWake = true
			}
		}
		if !gotAskWake {
			t.Fatalf("expected asked wake for Cora after resume")
		}

		// 3. Ask person Bob: creates notification for Bob, and Cora can still take it.
		tkAskPerson, err := st.CreateTask(ctx, uAlice, CreateTaskInput{
			RoomID: room.ID,
			Title:  "Wall drawing",
			Asked:  &TaskActorRef{Kind: "user", ID: bob.ID},
		})
		if err != nil {
			t.Fatal(err)
		}
		var bobNotifs int
		if err := st.pool.QueryRow(ctx, `SELECT COUNT(*) FROM notifications WHERE user_id = $1 AND kind = 'task_asked' AND room_id = $2`, bob.ID, room.ID).Scan(&bobNotifs); err != nil {
			t.Fatal(err)
		}
		if bobNotifs < 1 {
			t.Fatalf("expected task_asked notification for Bob, got %d", bobNotifs)
		}
		if _, err := st.PromiseTask(ctx, pCora, tkAskPerson.ID, "Cora takes it"); err != nil {
			t.Fatalf("Cora promising task asked of Bob should succeed: %v", err)
		}

		// 4. Detours closed: person marks stuck -> agent cannot unstick, hand in, or check.
		//    Person adds link -> agent cannot remove person's link.
		//    Person passes task -> agent who wrote goal cannot redact it to un-finish.
		tkDetour, err := st.CreateTask(ctx, pErin, CreateTaskInput{
			RoomID: room.ID,
			Title:  "Detour checks",
			Goal:   &TaskGoalInput{Outcome: "Checked", Criteria: []TaskCriterionInput{{Name: "ok", Text: "Checked"}}},
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := st.PromiseTask(ctx, pCora, tkDetour.ID, "Building"); err != nil {
			t.Fatal(err)
		}
		if _, err := st.AddTaskLink(ctx, uAlice, tkDetour.ID, "part_of", "task", tk3.ID); !errors.Is(err, ErrTaskForbidden) {
			t.Fatalf("non-creator/non-builder Alice AddTaskLink: got %v want ErrTaskForbidden", err)
		}
		// Alice creates a task and adds a link, Cora promises -> Cora (builder) cannot remove Alice's link.
		tkLink, err := st.CreateTask(ctx, uAlice, CreateTaskInput{RoomID: room.ID, Title: "Person link"})
		if err != nil {
			t.Fatal(err)
		}
		tkLink, err = st.AddTaskLink(ctx, uAlice, tkLink.ID, "part_of", "task", tk3.ID)
		if err != nil || len(tkLink.Links) != 1 {
			t.Fatalf("Alice AddTaskLink: %+v err=%v", tkLink.Links, err)
		}
		if _, err := st.PromiseTask(ctx, pCora, tkLink.ID, "Helping"); err != nil {
			t.Fatal(err)
		}
		if _, err := st.RemoveTaskLink(ctx, pCora, tkLink.ID, tkLink.Links[0].ID); !errors.Is(err, ErrTaskForbidden) {
			t.Fatalf("agent removing person's link: got %v want ErrTaskForbidden", err)
		}

		// Bob (person) marks tkDetour stuck -> agent cannot unstick or hand in.
		if _, err := st.SetTaskStuck(ctx, uBob, tkDetour.ID, true, "Waiting on Bob"); err != nil {
			t.Fatal(err)
		}
		if _, err := st.SetTaskStuck(ctx, pCora, tkDetour.ID, false, ""); !errors.Is(err, ErrTaskForbidden) {
			t.Fatalf("agent clearing person's stuck mark: got %v want ErrTaskForbidden", err)
		}
		if _, err := st.SubmitTaskHandin(ctx, pCora, tkDetour.ID, TaskHandinInput{
			Summary: "Sneak handin",
			Answers: []TaskHandinAnswerInput{{Criterion: "ok", Answer: "y", Evidence: "e"}},
		}); !errors.Is(err, ErrTaskForbidden) {
			t.Fatalf("agent handin clearing person's stuck mark: got %v want ErrTaskForbidden", err)
		}
		// Bob clears stuck -> Cora hands in -> Bob marks stuck -> Erin cannot check while stuck.
		if _, err := st.SetTaskStuck(ctx, uBob, tkDetour.ID, false, ""); err != nil {
			t.Fatal(err)
		}
		tkDetour, err = st.SubmitTaskHandin(ctx, pCora, tkDetour.ID, TaskHandinInput{
			Summary: "Ready",
			Answers: []TaskHandinAnswerInput{{Criterion: "ok", Answer: "y", Evidence: "e"}},
		})
		if err != nil {
			t.Fatal(err)
		}
		tkDetour, err = st.SetTaskStuck(ctx, uBob, tkDetour.ID, true, "Hold check")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := st.CheckTask(ctx, pErin, tkDetour.ID, TaskCheckInput{
			GoalVersion: tkDetour.GoalVersion, HandinVersion: tkDetour.HandinVersion, Rev: tkDetour.Rev, Verdict: "passed",
		}); !errors.Is(err, ErrTaskForbidden) {
			t.Fatalf("agent checking person-stuck task: got %v want ErrTaskForbidden", err)
		}
		// Bob clears stuck and passes -> Erin (goal author) cannot redact goal to un-finish, Cora cannot release promise on finished task.
		tkDetour, err = st.SetTaskStuck(ctx, uBob, tkDetour.ID, false, "")
		if err != nil {
			t.Fatal(err)
		}
		tkDetour, err = st.CheckTask(ctx, uBob, tkDetour.ID, TaskCheckInput{
			GoalVersion: tkDetour.GoalVersion, HandinVersion: tkDetour.HandinVersion, Rev: tkDetour.Rev, Verdict: "passed",
		})
		if err != nil || tkDetour.State != "finished" {
			t.Fatalf("Bob pass: state=%q err=%v", tkDetour.State, err)
		}
		if _, err := st.RedactTaskGoal(ctx, pErin, tkDetour.ID, 1, "undo"); !errors.Is(err, ErrTaskForbidden) {
			t.Fatalf("agent redacting person-passed goal: got %v want ErrTaskForbidden", err)
		}
		if _, err := st.ReleaseTaskPromise(ctx, pCora, tkDetour.ID, "done"); !errors.Is(err, ErrTaskConflict) {
			t.Fatalf("release promise on finished task: got %v want ErrTaskConflict", err)
		}

		// 5. Deleting source message scrubs auto-copied title, keeps custom title.
		mCopy, err := st.InsertRoomUserMessage(ctx, room.ID, alice.ID, "my private word is marigold")
		if err != nil {
			t.Fatal(err)
		}
		tkCopy, err := st.CreateTask(ctx, uAlice, CreateTaskInput{
			RoomID:          room.ID,
			Title:           "my private word is marigold",
			SourceMessageID: mCopy.ID,
		})
		if err != nil {
			t.Fatal(err)
		}
		tkCustom, err := st.CreateTask(ctx, uAlice, CreateTaskInput{
			RoomID:          room.ID,
			Title:           "Safe custom title",
			SourceMessageID: mCopy.ID,
		})
		if err != nil {
			t.Fatal(err)
		}
		delRes, err := st.DeleteRoomMessageByUser(ctx, room.ID, mCopy.ID, alice.ID)
		if err != nil {
			t.Fatal(err)
		}
		if len(delRes.UpdatedTasks) != 2 {
			t.Fatalf("expected 2 updated tasks on source message delete, got %d", len(delRes.UpdatedTasks))
		}
		gotCopy, err := st.GetTask(ctx, uBob, tkCopy.ID)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(gotCopy.Title, "marigold") || gotCopy.SourceMessageID != "" {
			t.Fatalf("copied title not scrubbed after source delete: %+v", gotCopy)
		}
		gotCustom, err := st.GetTask(ctx, uBob, tkCustom.ID)
		if err != nil {
			t.Fatal(err)
		}
		if gotCustom.Title != "Safe custom title" || gotCustom.SourceMessageID != "" {
			t.Fatalf("custom title unexpectedly changed: %+v", gotCustom)
		}

		// 6. DeleteTask: refuses persona and non-creator plain member; allows creator/admin, scrubs all text,
		//    and keeps exactly one clean 'removed' event line ("Alice" + timestamp, empty reason).
		if _, err := st.DeleteTask(ctx, pCora, tk3.ID); !errors.Is(err, ErrTaskForbidden) {
			t.Fatalf("persona DeleteTask: got %v want ErrTaskForbidden", err)
		}
		if _, err := st.DeleteTask(ctx, uBob, tk3.ID); !errors.Is(err, ErrTaskForbidden) {
			t.Fatalf("non-creator member DeleteTask: got %v want ErrTaskForbidden", err)
		}
		rem, err := st.DeleteTask(ctx, uAlice, tk3.ID)
		if err != nil || !rem.Deleted || rem.ID != tk3.ID {
			t.Fatalf("creator DeleteTask: rem=%+v err=%v", rem, err)
		}
		if _, err := st.GetTask(ctx, uAlice, tk3.ID); !errors.Is(err, ErrTaskNotFound) {
			t.Fatalf("GetTask after delete: got %v want ErrTaskNotFound", err)
		}
		listed, err := st.ListTasks(ctx, uAlice, room.ID, 100)
		if err != nil {
			t.Fatal(err)
		}
		for _, item := range listed {
			if item.ID == tk3.ID {
				t.Fatalf("deleted task still appeared in ListTasks")
			}
		}
		var leftoverRows int
		if err := st.pool.QueryRow(ctx, `
			SELECT (SELECT COUNT(*) FROM task_goal_versions WHERE task_id = $1)
			     + (SELECT COUNT(*) FROM task_goal_criteria WHERE task_id = $1)
			     + (SELECT COUNT(*) FROM tasks WHERE id = $1 AND title <> '')`, tk3.ID).Scan(&leftoverRows); err != nil {
			t.Fatal(err)
		}
		if leftoverRows != 0 {
			t.Fatalf("deleted task left behind %d non-empty rows", leftoverRows)
		}
		var evCount int
		var evName, evActor, evReason string
		if err := st.pool.QueryRow(ctx, `SELECT COUNT(*) FROM task_events WHERE task_id = $1`, tk3.ID).Scan(&evCount); err != nil {
			t.Fatal(err)
		}
		if evCount != 1 {
			t.Fatalf("deleted task should leave exactly 1 'removed' history line, got %d", evCount)
		}
		if err := st.pool.QueryRow(ctx, `SELECT event, actor_name, reason FROM task_events WHERE task_id = $1`, tk3.ID).Scan(&evName, &evActor, &evReason); err != nil {
			t.Fatal(err)
		}
		if evName != "removed" || evActor != "Alice" || evReason != "" {
			t.Fatalf("removed history line = (%q,%q,%q), want (removed,Alice,'')", evName, evActor, evReason)
		}

		// 7. Rate limit check on mutations (simulate hitting TaskMaxMutationsPerActorPerHour).
		rlPersona, err := st.CreatePersona(ctx, sv.ID, alice.ID, uniq("rl-bot"), "RateBot", "", "host")
		if err != nil {
			t.Fatal(err)
		}
		if err := st.GrantPersonaRoom(ctx, rlPersona.ID, room.ID, alice.ID); err != nil {
			t.Fatal(err)
		}
		pRL := PersonaTaskActor(rlPersona)
		rlTask, err := st.CreateTask(ctx, pRL, CreateTaskInput{RoomID: room.ID, Title: "Rate limit target"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := st.pool.Exec(ctx, `
			INSERT INTO task_events (task_id, actor_kind, actor_id, actor_name, event, reason, detail)
			SELECT $1, 'persona', $2, 'RateBot', 'face_updated', '', '{}'::jsonb
			FROM generate_series(1, $3)`, rlTask.ID, rlPersona.ID, TaskMaxMutationsPerActorPerHour); err != nil {
			t.Fatal(err)
		}
		if _, err := st.UpdateTaskFace(ctx, pRL, rlTask.ID, "", "spam"); !errors.Is(err, ErrTaskRateLimit) {
			t.Fatalf("mutation over hourly rate limit: got %v want ErrTaskRateLimit", err)
		}

		// 8. Hand-back locks that hand-in from passing; partial person pass blocks agent SetTaskGoal;
		//    person hand-back blocks agent RedactTaskGoal; stuck refusal includes reason.
		tkHB, err := st.CreateTask(ctx, pErin, CreateTaskInput{
			RoomID: room.ID,
			Title:  "Handback and partial pass",
			Goal: &TaskGoalInput{
				Outcome: "Two checks",
				Criteria: []TaskCriterionInput{
					{Name: "r0", Text: "First"},
					{Name: "r1", Text: "Second"},
				},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := st.PromiseTask(ctx, pCora, tkHB.ID, "Mine"); err != nil {
			t.Fatal(err)
		}
		tkHB, err = st.SubmitTaskHandin(ctx, pCora, tkHB.ID, TaskHandinInput{
			Answers: []TaskHandinAnswerInput{
				{Criterion: "r0", Answer: "a", Evidence: "e"},
				{Criterion: "r1", Answer: "a", Evidence: "e"},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		// Bob passes r0 (partial yes) -> agent Erin cannot overwrite goal v1.
		tkHB, err = st.CheckTask(ctx, uBob, tkHB.ID, TaskCheckInput{
			GoalVersion: tkHB.GoalVersion, HandinVersion: tkHB.HandinVersion, Rev: tkHB.Rev,
			Verdict: "passed", Criteria: []string{"r0"},
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := st.SetTaskGoal(ctx, pErin, tkHB.ID, TaskGoalInput{
			Outcome:  "Wipe Bob yes",
			Criteria: []TaskCriterionInput{{Name: "r0", Text: "First"}},
		}); !errors.Is(err, ErrTaskForbidden) {
			t.Fatalf("agent overwriting goal with partial person pass: got %v want ErrTaskForbidden", err)
		}
		// Bob hands back -> neither agent nor person may pass that same hand-in, and Erin cannot redact goal v1.
		tkHB, err = st.CheckTask(ctx, uBob, tkHB.ID, TaskCheckInput{
			GoalVersion: tkHB.GoalVersion, HandinVersion: tkHB.HandinVersion, Rev: tkHB.Rev,
			Verdict: "handed_back", Note: "Gate squeaks",
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := st.CheckTask(ctx, pErin, tkHB.ID, TaskCheckInput{
			GoalVersion: tkHB.GoalVersion, HandinVersion: tkHB.HandinVersion, Rev: tkHB.Rev, Verdict: "passed",
		}); !errors.Is(err, ErrTaskConflict) {
			t.Fatalf("passing already handed-back hand-in: got %v want ErrTaskConflict", err)
		}
		if _, err := st.RedactTaskGoal(ctx, pErin, tkHB.ID, 1, "wipe"); !errors.Is(err, ErrTaskForbidden) {
			t.Fatalf("agent redacting goal after person hand-back: got %v want ErrTaskForbidden", err)
		}
		// Stuck refusal carries person's reason.
		if _, err := st.SetTaskStuck(ctx, uBob, tkHB.ID, true, "Wait for the paint"); err != nil {
			t.Fatal(err)
		}
		if _, err := st.SubmitTaskHandin(ctx, pCora, tkHB.ID, TaskHandinInput{
			Answers: []TaskHandinAnswerInput{
				{Criterion: "r0", Answer: "a", Evidence: "e"},
				{Criterion: "r1", Answer: "a", Evidence: "e"},
			},
		}); !errors.Is(err, ErrTaskForbidden) || !strings.Contains(err.Error(), "Wait for the paint") {
			t.Fatalf("hand-in on person-stuck task: got %v want ErrTaskForbidden with reason", err)
		}

		// 9. Two pre-existing waiting wake rows coalesce cleanly (CHECK accepts 'coalesced'),
		//    and queuing after a sent wake creates a new wake row (never overwrites sent row).
		tkW, err := st.CreateTask(ctx, uAlice, CreateTaskInput{
			RoomID: room.ID,
			Title:  "Wake coalesce and post-sent",
			Goal:   &TaskGoalInput{Outcome: "Ok", Criteria: []TaskCriterionInput{{Name: "ok", Text: "Ok"}}},
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := st.PromiseTask(ctx, pCora, tkW.ID, "Mine"); err != nil {
			t.Fatal(err)
		}
		// Clear any prior wakes, then manually insert two pending wake rows for the same (task, persona).
		if _, err := st.pool.Exec(ctx, `DELETE FROM task_wakes WHERE task_id = $1`, tkW.ID); err != nil {
			t.Fatal(err)
		}
		for i := 0; i < 2; i++ {
			if _, err := st.pool.Exec(ctx, `
				INSERT INTO task_wakes (task_id, room_id, target_persona_id, wake_kind, goal_version, handin_version)
				VALUES ($1,$2,$3,'handed_back',1,1)`, tkW.ID, room.ID, cora.ID); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := st.RunTaskWakePass(ctx, time.Now()); err != nil {
			t.Fatalf("RunTaskWakePass with 2 duplicate rows: %v", err)
		}
		var sentCnt, coalCnt, pendingCnt int
		if err := st.pool.QueryRow(ctx, `
			SELECT
				COUNT(*) FILTER (WHERE wake_status = 'sent'),
				COUNT(*) FILTER (WHERE wake_status = 'coalesced'),
				COUNT(*) FILTER (WHERE notified_at IS NULL)
			FROM task_wakes WHERE task_id = $1`, tkW.ID).Scan(&sentCnt, &coalCnt, &pendingCnt); err != nil {
			t.Fatal(err)
		}
		if sentCnt != 1 || coalCnt != 1 || pendingCnt != 0 {
			t.Fatalf("two-row wake pass = (sent=%d, coalesced=%d, pending=%d), want (1,1,0)", sentCnt, coalCnt, pendingCnt)
		}
		// Now change goal -> must insert a brand-new pending wake row (not lost on the already-sent row).
		if _, err := st.SetTaskGoal(ctx, uAlice, tkW.ID, TaskGoalInput{
			Outcome:  "Ok v2",
			Criteria: []TaskCriterionInput{{Name: "ok", Text: "Ok v2"}},
		}); err != nil {
			t.Fatal(err)
		}
		if err := st.pool.QueryRow(ctx, `SELECT COUNT(*) FROM task_wakes WHERE task_id = $1 AND notified_at IS NULL`, tkW.ID).Scan(&pendingCnt); err != nil {
			t.Fatal(err)
		}
		if pendingCnt != 1 {
			t.Fatalf("post-sent goal change should queue 1 new wake, got %d pending", pendingCnt)
		}

		// 10. Person's stuck mark cannot be overwritten by an agent with its own stuck reason,
		//     nor cleared; wake messages and notifications never include the task title;
		//     in a people room only a person wakes an agent (agent actions wake nobody).
		tkStuck2, err := st.CreateTask(ctx, uBob, CreateTaskInput{
			RoomID: room.ID,
			Title:  "secret-marigold-title",
			Asked:  &TaskActorRef{Kind: "persona", ID: cora.ID},
			Goal:   &TaskGoalInput{Outcome: "Ok", Criteria: []TaskCriterionInput{{Name: "ok", Text: "Ok"}}},
		})
		if err != nil {
			t.Fatal(err)
		}
		wNoTitle, err := st.RunTaskWakePass(ctx, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		for _, w := range wNoTitle {
			if w.Task.ID == tkStuck2.ID && w.WakeMessage != nil && strings.Contains(w.WakeMessage.Body, "secret-marigold-title") {
				t.Fatalf("wake message leaked task title: %q", w.WakeMessage.Body)
			}
		}
		if _, err := st.CreateTask(ctx, uAlice, CreateTaskInput{
			RoomID: room.ID,
			Title:  "secret-tulip-title",
			Asked:  &TaskActorRef{Kind: "user", ID: bob.ID},
		}); err != nil {
			t.Fatal(err)
		}
		var notifLeaks int
		if err := st.pool.QueryRow(ctx, `SELECT COUNT(*) FROM notifications WHERE body LIKE '%secret-tulip-title%'`).Scan(&notifLeaks); err != nil {
			t.Fatal(err)
		}
		if notifLeaks != 0 {
			t.Fatalf("notification leaked task title (%d rows)", notifLeaks)
		}
		if _, err := st.SetTaskStuck(ctx, uBob, tkStuck2.ID, true, "wait for the paint"); err != nil {
			t.Fatal(err)
		}
		if _, err := st.SetTaskStuck(ctx, pCora, tkStuck2.ID, true, "my own reason"); !errors.Is(err, ErrTaskForbidden) {
			t.Fatalf("agent overwriting person stuck reason: got %v want ErrTaskForbidden", err)
		}
		gotStillStuck, err := st.GetTask(ctx, uBob, tkStuck2.ID)
		if err != nil || gotStillStuck.StuckReason != "wait for the paint" {
			t.Fatalf("person stuck reason overwritten: %+v err=%v", gotStillStuck, err)
		}
		// In a people room, agent asking another agent or changing goal wakes nobody.
		tkAgAsk, err := st.CreateTask(ctx, pErin, CreateTaskInput{
			RoomID: room.ID,
			Title:  "Agent asks agent in people room",
			Asked:  &TaskActorRef{Kind: "persona", ID: cora.ID},
			Goal:   &TaskGoalInput{Outcome: "v1", Criteria: []TaskCriterionInput{{Name: "ok", Text: "v1"}}},
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := st.PromiseTask(ctx, pCora, tkAgAsk.ID, "Mine"); err != nil {
			t.Fatal(err)
		}
		if _, err := st.SetTaskGoal(ctx, pErin, tkAgAsk.ID, TaskGoalInput{
			Outcome:  "v2",
			Criteria: []TaskCriterionInput{{Name: "ok", Text: "v2"}},
		}); err != nil {
			t.Fatal(err)
		}
		var peopleAgentWakes int
		if err := st.pool.QueryRow(ctx, `SELECT COUNT(*) FROM task_wakes WHERE task_id = $1`, tkAgAsk.ID).Scan(&peopleAgentWakes); err != nil {
			t.Fatal(err)
		}
		if peopleAgentWakes != 0 {
			t.Fatalf("people room agent actions should queue 0 wakes, got %d", peopleAgentWakes)
		}

		// 11. Once a person passes a rule on a goal version, superseding that check
		//     (by an agent hand-back or by a new hand-in) must still block agents from
		//     changing or redacting that goal version.
		for _, tc := range []struct {
			name      string
			supersede func(tk TaskView) error
		}{
			{
				name: "agent_handback",
				supersede: func(tk TaskView) error {
					_, err := st.CheckTask(ctx, pErin, tk.ID, TaskCheckInput{
						Rev:           tk.Rev,
						GoalVersion:   tk.GoalVersion,
						HandinVersion: tk.HandinVersion,
						Verdict:       "handed_back",
						Note:          "try again",
					})
					return err
				},
			},
			{
				name: "builder_rehandin",
				supersede: func(tk TaskView) error {
					_, err := st.SubmitTaskHandin(ctx, pCora, tk.ID, TaskHandinInput{
						Answers: []TaskHandinAnswerInput{
							{Criterion: "r0", Answer: "a2", Evidence: "e2"},
							{Criterion: "r1", Answer: "b2", Evidence: "e2"},
						},
					})
					return err
				},
			},
		} {
			tkSup, err := st.CreateTask(ctx, pErin, CreateTaskInput{
				RoomID: room.ID,
				Title:  "Superseded person pass " + tc.name,
				Goal: &TaskGoalInput{
					Outcome: "Two rules",
					Criteria: []TaskCriterionInput{
						{Name: "r0", Text: "It is green"},
						{Name: "r1", Text: "It fits"},
					},
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := st.PromiseTask(ctx, pCora, tkSup.ID, "Mine"); err != nil {
				t.Fatal(err)
			}
			tkSup, err = st.SubmitTaskHandin(ctx, pCora, tkSup.ID, TaskHandinInput{
				Answers: []TaskHandinAnswerInput{
					{Criterion: "r0", Answer: "a", Evidence: "e"},
					{Criterion: "r1", Answer: "b", Evidence: "e"},
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			tkSup, err = st.CheckTask(ctx, uBob, tkSup.ID, TaskCheckInput{
				Rev:           tkSup.Rev,
				GoalVersion:   tkSup.GoalVersion,
				HandinVersion: tkSup.HandinVersion,
				Verdict:       "passed",
				Criteria:      []string{"r0"},
			})
			if err != nil {
				t.Fatal(err)
			}
			if err := tc.supersede(tkSup); err != nil {
				t.Fatalf("%s supersede: %v", tc.name, err)
			}
			if _, err := st.SetTaskGoal(ctx, pErin, tkSup.ID, TaskGoalInput{
				Outcome:  "Easier",
				Criteria: []TaskCriterionInput{{Name: "other", Text: "Something easier"}},
			}); !errors.Is(err, ErrTaskForbidden) {
				t.Fatalf("%s: agent SetTaskGoal after superseded person pass: got %v want ErrTaskForbidden", tc.name, err)
			}
			if _, err := st.RedactTaskGoal(ctx, pErin, tkSup.ID, 1, "wipe"); !errors.Is(err, ErrTaskForbidden) {
				t.Fatalf("%s: agent RedactTaskGoal after superseded person pass: got %v want ErrTaskForbidden", tc.name, err)
			}
		}
	})
}

func TestFinishOrDeleteTaskClearsBellNotification(t *testing.T) {
	st, ctx := testStore(t)

	alice, err := st.UpsertUserBySubject(ctx, uniq("alice-tbell"), "Alice", "", "")
	if err != nil {
		t.Fatal(err)
	}
	bob, err := st.UpsertUserBySubject(ctx, uniq("bob-tbell"), "Bob", "", "")
	if err != nil {
		t.Fatal(err)
	}
	sv, err := st.CreateServer(ctx, uniq("srv-tbell"), "Bell Ship", alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.AddServerMember(ctx, sv.ID, bob.ID, "member"); err != nil {
		t.Fatal(err)
	}
	room, err := st.CreateRoom(ctx, sv.ID, uniq("gen-tbell"), "general", "public", "", alice.ID)
	if err != nil {
		t.Fatal(err)
	}

	uAlice := UserTaskActor(alice)
	uBob := UserTaskActor(bob)

	t1, notifs1, err := st.CreateTaskWithNotification(ctx, uAlice, CreateTaskInput{
		RoomID: room.ID,
		Title:  "First chore",
		Asked:  &TaskActorRef{Kind: "user", ID: bob.ID},
		Goal:   &TaskGoalInput{Outcome: "Done", Criteria: []TaskCriterionInput{{Name: "ok", Text: "Checked"}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(notifs1) != 1 {
		t.Fatalf("expected 1 notification for t1, got %d", len(notifs1))
	}
	t2, notifs2, err := st.CreateTaskWithNotification(ctx, uAlice, CreateTaskInput{
		RoomID: room.ID,
		Title:  "Second chore",
		Asked:  &TaskActorRef{Kind: "user", ID: bob.ID},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(notifs2) != 1 {
		t.Fatalf("expected 1 notification for t2, got %d", len(notifs2))
	}

	cnt, err := st.CountUnreadNotifications(ctx, bob.ID)
	if err != nil || cnt != 2 {
		t.Fatalf("unread before finish: got %d err=%v, want 2", cnt, err)
	}

	// Bob promises, hands in, and Alice passes t1 -> finished.
	t1, err = st.PromiseTask(ctx, uBob, t1.ID, "On it")
	if err != nil {
		t.Fatal(err)
	}
	t1, err = st.SubmitTaskHandin(ctx, uBob, t1.ID, TaskHandinInput{
		Answers: []TaskHandinAnswerInput{{Criterion: "ok", Answer: "Done", Evidence: "Verified"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	t1, err = st.CheckTask(ctx, uAlice, t1.ID, TaskCheckInput{
		Rev:           t1.Rev,
		GoalVersion:   t1.GoalVersion,
		HandinVersion: t1.HandinVersion,
		Verdict:       "passed",
	})
	if err != nil {
		t.Fatal(err)
	}
	if t1.State != "finished" {
		t.Fatalf("expected finished state, got %q", t1.State)
	}

	// Finishing t1 must mark ONLY t1's bell line read, leaving t2 unread.
	cnt, err = st.CountUnreadNotifications(ctx, bob.ID)
	if err != nil || cnt != 1 {
		t.Fatalf("unread after finishing t1: got %d err=%v, want 1", cnt, err)
	}

	// Deleting t2 clears t2's bell line too.
	if _, err := st.DeleteTask(ctx, uAlice, t2.ID); err != nil {
		t.Fatal(err)
	}
	cnt, err = st.CountUnreadNotifications(ctx, bob.ID)
	if err != nil || cnt != 0 {
		t.Fatalf("unread after deleting t2: got %d err=%v, want 0", cnt, err)
	}
}
