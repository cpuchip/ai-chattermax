package store

import (
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestPeopleOnlyAllAgentWriteRoadsAndTwins(t *testing.T) {
	st, ctx := testStore(t)

	alice, err := st.UpsertUserBySubject(ctx, uniq("po-a"), "Alice", "", "")
	if err != nil {
		t.Fatal(err)
	}
	bob, err := st.UpsertUserBySubject(ctx, uniq("po-b"), "Bob", "", "")
	if err != nil {
		t.Fatal(err)
	}
	sv, err := st.CreateServer(ctx, uniq("po-sv"), "People Only Ship", alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.AddServerMember(ctx, sv.ID, bob.ID, "member"); err != nil {
		t.Fatal(err)
	}
	room, err := st.CreateRoom(ctx, sv.ID, uniq("po-rm"), "chat", "public", "", alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	if room.PeopleOnly {
		t.Fatalf("new room must default people_only to false")
	}
	cora, err := st.CreatePersona(ctx, sv.ID, alice.ID, uniq("po-cora"), "Cora", "", "host")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.GrantPersonaRoom(ctx, cora.ID, room.ID, alice.ID); err != nil {
		t.Fatal(err)
	}

	// Seed resources while people_only is off so agent mutation roads can be exercised.
	humanSeed, err := st.InsertRoomUserMessage(ctx, room.ID, alice.ID, "hello room")
	if err != nil {
		t.Fatal(err)
	}
	agentMsgToEdit, err := st.InsertRoomPersonaMessage(ctx, room.ID, cora.ID, nil, "draft note")
	if err != nil {
		t.Fatal(err)
	}
	agentMsgToDelete, err := st.InsertRoomPersonaMessage(ctx, room.ID, cora.ID, nil, "old note to remove")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.AddReaction(ctx, humanSeed.ID, nil, &cora.ID, "👍"); err != nil {
		t.Fatal(err)
	}
	card, _, err := st.CreateCard(ctx, cora, CreateCardInput{
		RoomID:       room.ID,
		Kind:         "question",
		Title:        "When should we ship?",
		Text:         "Pick a time.",
		Choices:      []string{"Tonight", "Tomorrow"},
		WaitingOnIDs: []string{alice.ID},
		Level:        "needs_answer",
	})
	if err != nil {
		t.Fatal(err)
	}
	taskActor := PersonaTaskActor(cora)
	humanActor := UserTaskActor(alice)
	task, err := st.CreateTask(ctx, humanActor, CreateTaskInput{
		RoomID: room.ID,
		Title:  "Paint the hull",
		Reason: "Keep it bright",
		Goal: &TaskGoalInput{
			Outcome:    "Hull is painted",
			Criteria:   []TaskCriterionInput{{Name: "Coat", Text: "Two even coats", PersonDecides: true}},
			OutOfScope: "Sails",
			Reason:     "Initial goal",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	otherTask, err := st.CreateTask(ctx, humanActor, CreateTaskInput{
		RoomID: room.ID,
		Title:  "Pack brushes",
		Reason: "Clean up",
	})
	if err != nil {
		t.Fatal(err)
	}

	// Turn people_only ON.
	on := true
	prev, updated, err := st.UpdateRoomWork(ctx, room.ID, RoomWorkPatch{
		ActorUserID: alice.ID,
		PeopleOnly:  &on,
	}, time.Now().UTC())
	if err != nil {
		t.Fatalf("enable people_only: %v", err)
	}
	if prev.PeopleOnly || !updated.PeopleOnly {
		t.Fatalf("expected false->true transition, got %v->%v", prev.PeopleOnly, updated.PeopleOnly)
	}

	// Every agent write road must fail with ErrPeopleOnlyRoom.
	pid := cora.ID
	rootID := humanSeed.ID
	newTitle := "Changed title"
	roads := []struct {
		name string
		fn   func() error
	}{
		{"message", func() error {
			_, err := st.InsertRoomPersonaMessage(ctx, room.ID, cora.ID, nil, "blocked")
			return err
		}},
		{"thread_reply", func() error {
			_, err := st.InsertRoomPersonaMessageInThread(ctx, room.ID, cora.ID, nil, &rootID, &rootID, "blocked reply")
			return err
		}},
		{"message_with_attachments", func() error {
			_, err := st.InsertRoomMessageWithAttachmentsThread(ctx, room.ID, nil, &pid, nil, nil, nil, "blocked pic", nil, nil)
			return err
		}},
		{"edit_own_message", func() error {
			_, err := st.EditMessageByPersona(ctx, agentMsgToEdit.ID, cora.ID, "rewritten")
			return err
		}},
		{"create_card", func() error {
			_, _, err := st.CreateCard(ctx, cora, CreateCardInput{
				RoomID:       room.ID,
				Kind:         "question",
				Title:        "Second question",
				Text:         "Should be blocked.",
				Choices:      []string{"Yes", "No"},
				WaitingOnIDs: []string{alice.ID},
			})
			return err
		}},
		{"update_card", func() error {
			_, _, err := st.UpdateCard(ctx, cora.ID, card.ID, UpdateCardInput{Title: &newTitle})
			return err
		}},
		{"create_task", func() error {
			_, err := st.CreateTask(ctx, taskActor, CreateTaskInput{RoomID: room.ID, Title: "Agent task"})
			return err
		}},
		{"task_face", func() error {
			_, err := st.UpdateTaskFace(ctx, taskActor, task.ID, "", "new line")
			return err
		}},
		{"task_goal", func() error {
			_, err := st.SetTaskGoal(ctx, taskActor, task.ID, TaskGoalInput{
				Outcome:    "New outcome",
				Criteria:   []TaskCriterionInput{{Name: "Check", Text: "Done"}},
				OutOfScope: "None",
				Reason:     "Blocked edit",
			})
			return err
		}},
		{"task_goal_redact", func() error {
			_, err := st.RedactTaskGoal(ctx, taskActor, task.ID, 1, "blocked redact")
			return err
		}},
		{"task_promise", func() error {
			_, err := st.PromiseTask(ctx, taskActor, task.ID, "I will do it")
			return err
		}},
		{"task_unpromise", func() error {
			_, err := st.ReleaseTaskPromise(ctx, taskActor, task.ID, "stepping back")
			return err
		}},
		{"task_stuck", func() error {
			_, err := st.SetTaskStuck(ctx, taskActor, task.ID, true, "blocked reason")
			return err
		}},
		{"task_handin", func() error {
			_, err := st.SubmitTaskHandin(ctx, taskActor, task.ID, TaskHandinInput{Summary: "done"})
			return err
		}},
		{"task_check", func() error {
			_, err := st.CheckTask(ctx, taskActor, task.ID, TaskCheckInput{GoalVersion: 1, Verdict: "passed"})
			return err
		}},
		{"task_link", func() error {
			_, err := st.AddTaskLink(ctx, taskActor, task.ID, "part_of", "task", otherTask.ID)
			return err
		}},
		{"task_unlink", func() error {
			_, err := st.RemoveTaskLink(ctx, taskActor, task.ID, "00000000-0000-0000-0000-000000000001")
			return err
		}},
		{"resolve_sub_persona", func() error {
			_, _, err := st.ResolveSubPersona(ctx, cora.ID, room.ID, "Scout")
			return err
		}},
		{"start_initiative", func() error {
			_, err := st.StartInitiative(ctx, room.ID, nil, &pid)
			return err
		}},
	}
	for _, road := range roads {
		err := road.fn()
		if !errors.Is(err, ErrPeopleOnlyRoom) {
			t.Errorf("road %q: got err=%v, want ErrPeopleOnlyRoom", road.name, err)
		}
	}

	// Part 3: in a people_only room, reactions stay ALLOWED when grant is 'write'
	// (capped at 3 distinct emoji per agent and message).
	if err := st.AddReaction(ctx, humanSeed.ID, nil, &pid, "👀"); err != nil {
		t.Fatalf("second reaction in people_only room should succeed: %v", err)
	}
	if err := st.AddReaction(ctx, humanSeed.ID, nil, &pid, "🎉"); err != nil {
		t.Fatalf("third reaction in people_only room should succeed: %v", err)
	}
	// Re-adding an existing emoji is a no-op (still <= 3).
	if err := st.AddReaction(ctx, humanSeed.ID, nil, &pid, "👍"); err != nil {
		t.Fatalf("re-adding existing reaction should be idempotent: %v", err)
	}
	// A 4th distinct emoji is refused with ErrReactionLimit.
	if err := st.AddReaction(ctx, humanSeed.ID, nil, &pid, "🔥"); !errors.Is(err, ErrReactionLimit) {
		t.Fatalf("4th distinct emoji: got err=%v, want ErrReactionLimit", err)
	}
	if err := st.RemoveReaction(ctx, humanSeed.ID, nil, &pid, "🎉"); err != nil {
		t.Fatalf("removing own reaction in people_only room should succeed: %v", err)
	}

	// Narrowing Cora's grant to 'read' blocks even reactions inside people_only.
	readMode := "read"
	if _, err := st.UpdatePersonaRoomGrant(ctx, RoomGrantPatch{
		PersonaID: cora.ID, RoomID: room.ID, ActorUserID: alice.ID, ActorName: "Alice", ActorIsAdmin: true, WriteMode: &readMode,
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.AddReaction(ctx, humanSeed.ID, nil, &pid, "🎉"); !errors.Is(err, ErrPersonaReadOnly) {
		t.Fatalf("read-only grant reaction add: got %v, want ErrPersonaReadOnly", err)
	}
	if err := st.RemoveReaction(ctx, humanSeed.ID, nil, &pid, "👀"); !errors.Is(err, ErrPersonaReadOnly) {
		t.Fatalf("read-only grant reaction remove: got %v, want ErrPersonaReadOnly", err)
	}
	writeMode := "write"
	if _, err := st.UpdatePersonaRoomGrant(ctx, RoomGrantPatch{
		PersonaID: cora.ID, RoomID: room.ID, ActorUserID: alice.ID, ActorName: "Alice", ActorIsAdmin: true, WriteMode: &writeMode,
	}); err != nil {
		t.Fatal(err)
	}

	// Deleting a task is human-only even when people_only is off.
	if _, err := st.DeleteTask(ctx, taskActor, task.ID); !errors.Is(err, ErrTaskForbidden) && !errors.Is(err, ErrPeopleOnlyRoom) {
		t.Errorf("task_delete: got err=%v, want ErrTaskForbidden or ErrPeopleOnlyRoom", err)
	}

	// Reading stays allowed for the granted persona.
	canRead, err := st.PersonaCanAccessRoom(ctx, cora.ID, room.ID)
	if err != nil || !canRead {
		t.Fatalf("persona read access broken: ok=%v err=%v", canRead, err)
	}
	grantedRooms, err := st.PersonaRooms(ctx, cora.ID)
	if err != nil {
		t.Fatal(err)
	}
	foundPeopleOnly := false
	for _, gr := range grantedRooms {
		if gr.ID == room.ID {
			foundPeopleOnly = gr.PeopleOnly
		}
	}
	if !foundPeopleOnly {
		t.Fatalf("PersonaRooms did not report peopleOnly=true for room %s", room.ID)
	}

	// Deleting an agent's own old message stays ALLOWED.
	if _, err := st.DeleteMessageByPersona(ctx, agentMsgToDelete.ID, cora.ID); err != nil {
		t.Fatalf("DeleteMessageByPersona should stay allowed in people_only room: %v", err)
	}

	// Human twins all succeed inside the same people_only room.
	if _, err := st.InsertRoomUserMessage(ctx, room.ID, bob.ID, "human message works"); err != nil {
		t.Fatalf("human message twin failed: %v", err)
	}
	if _, err := st.InsertRoomUserMessageInThread(ctx, room.ID, bob.ID, "human reply works", &rootID, &rootID); err != nil {
		t.Fatalf("human thread reply twin failed: %v", err)
	}
	if err := st.AddReaction(ctx, humanSeed.ID, &bob.ID, nil, "🎉"); err != nil {
		t.Fatalf("human reaction add twin failed: %v", err)
	}
	if err := st.RemoveReaction(ctx, humanSeed.ID, &bob.ID, nil, "🎉"); err != nil {
		t.Fatalf("human reaction remove twin failed: %v", err)
	}
	if _, err := st.EditRoomMessageByUser(ctx, room.ID, humanSeed.ID, alice.ID, "hello room edited"); err != nil {
		t.Fatalf("human edit twin failed: %v", err)
	}
	if _, err := st.CreateTask(ctx, humanActor, CreateTaskInput{RoomID: room.ID, Title: "Human task works"}); err != nil {
		t.Fatalf("human task twin failed: %v", err)
	}
	if _, err := st.StartInitiative(ctx, room.ID, &alice.ID, nil); err != nil {
		t.Fatalf("human start initiative twin failed: %v", err)
	}

	// Switch OFF lets agents write again.
	off := false
	if _, updated, err := st.UpdateRoomWork(ctx, room.ID, RoomWorkPatch{
		ActorUserID: alice.ID,
		PeopleOnly:  &off,
	}, time.Now().UTC()); err != nil {
		t.Fatal(err)
	} else if updated.PeopleOnly {
		t.Fatalf("expected people_only=false after turning off")
	}
	if _, err := st.InsertRoomPersonaMessage(ctx, room.ID, cora.ID, nil, "allowed again"); err != nil {
		t.Fatalf("agent message after switch off failed: %v", err)
	}
	if err := st.AddReaction(ctx, humanSeed.ID, nil, &pid, "🎉"); err != nil {
		t.Fatalf("agent reaction after switch off failed: %v", err)
	}
}

func TestPeopleOnlyMutualExclusionAndWakes(t *testing.T) {
	st, ctx := testStore(t)

	alice, _ := st.UpsertUserBySubject(ctx, uniq("pom-a"), "Alice", "", "")
	sv, _ := st.CreateServer(ctx, uniq("pom-sv"), "Exclusion Ship", alice.ID)
	room, _ := st.CreateRoom(ctx, sv.ID, uniq("pom-rm"), "ops", "public", "", alice.ID)
	cora, _ := st.CreatePersona(ctx, sv.ID, alice.ID, uniq("pom-cora"), "Cora", "", "host")
	_ = st.GrantPersonaRoom(ctx, cora.ID, room.ID, alice.ID)

	// DB CHECK constraint rejects both flags at once.
	_, err := st.pool.Exec(ctx, `UPDATE rooms SET room_kind = 'working', people_only = true WHERE id = $1`, room.ID)
	if err == nil {
		t.Fatalf("expected DB CHECK constraint error for working + people_only")
	}

	// UpdateRoomWork rejects requesting both explicitly in one call.
	working := "working"
	on := true
	dur := 4
	if _, _, err := st.UpdateRoomWork(ctx, room.ID, RoomWorkPatch{
		ActorUserID:   alice.ID,
		RoomKind:      &working,
		DurationHours: &dur,
		PeopleOnly:    &on,
	}, time.Now().UTC()); !errors.Is(err, ErrRoomWorkInvalid) {
		t.Fatalf("expected ErrRoomWorkInvalid for simultaneous working+peopleOnly, got %v", err)
	}

	// Enable working room, then flip people_only on -> working turns off atomically.
	if _, updated, err := st.UpdateRoomWork(ctx, room.ID, RoomWorkPatch{
		ActorUserID:   alice.ID,
		RoomKind:      &working,
		DurationHours: &dur,
	}, time.Now().UTC()); err != nil || updated.RoomKind != "working" || updated.PeopleOnly {
		t.Fatalf("enable working: roomKind=%q peopleOnly=%v err=%v", updated.RoomKind, updated.PeopleOnly, err)
	}
	if _, updated, err := st.UpdateRoomWork(ctx, room.ID, RoomWorkPatch{
		ActorUserID: alice.ID,
		PeopleOnly:  &on,
	}, time.Now().UTC()); err != nil || !updated.PeopleOnly || updated.RoomKind != "people" || updated.WorkingUntil != nil {
		t.Fatalf("enable people_only over working: kind=%q peopleOnly=%v until=%v err=%v", updated.RoomKind, updated.PeopleOnly, updated.WorkingUntil, err)
	}

	// Enabling working again turns people_only off.
	if _, updated, err := st.UpdateRoomWork(ctx, room.ID, RoomWorkPatch{
		ActorUserID:   alice.ID,
		RoomKind:      &working,
		DurationHours: &dur,
	}, time.Now().UTC()); err != nil || updated.RoomKind != "working" || updated.PeopleOnly {
		t.Fatalf("enable working over people_only: kind=%q peopleOnly=%v err=%v", updated.RoomKind, updated.PeopleOnly, err)
	}

	// Card wake created before flip is held back while people_only stands.
	card, _, err := st.CreateCard(ctx, cora, CreateCardInput{
		RoomID:       room.ID,
		Kind:         "question",
		Title:        "Hold wake?",
		Text:         "Should not wake while people_only.",
		Choices:      []string{"Yes", "No"},
		WaitingOnIDs: []string{alice.ID},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.AnswerCard(ctx, alice.ID, card.ID, card.Rev, "Yes", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := st.pool.Exec(ctx, `UPDATE cards SET pending_until = now() - interval '2 minutes' WHERE id = $1`, card.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.UpdateRoomWork(ctx, room.ID, RoomWorkPatch{
		ActorUserID: alice.ID,
		PeopleOnly:  &on,
	}, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	wakes, err := st.RunCardWakePass(ctx, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range wakes {
		if w.RoomID == room.ID && w.WakeMessage != nil {
			t.Fatalf("card wake fired inside people_only room: %+v", w)
		}
	}

	// Old-server SQL compatibility: INSERT without people_only and SELECT without people_only both work.
	legacySlug := uniq("po-legacy")
	var legacyID string
	var legacyDefault bool
	if err := st.pool.QueryRow(ctx, `
		INSERT INTO rooms (server_id, slug, name, visibility)
		VALUES ($1, $2, 'Legacy', 'public')
		RETURNING id::text, people_only`, sv.ID, legacySlug).Scan(&legacyID, &legacyDefault); err != nil {
		t.Fatalf("legacy room insert failed: %v", err)
	}
	if legacyDefault {
		t.Fatalf("legacy insert defaulted people_only=true")
	}
	var readName string
	if err := st.pool.QueryRow(ctx, `SELECT name FROM rooms WHERE id = $1`, legacyID).Scan(&readName); err != nil || readName != "Legacy" {
		t.Fatalf("legacy room select failed: %q %v", readName, err)
	}
}

func TestPeopleOnlyConcurrentFlipSerialization(t *testing.T) {
	st, ctx := testStore(t)

	alice, _ := st.UpsertUserBySubject(ctx, uniq("poc-a"), "Alice", "", "")
	sv, _ := st.CreateServer(ctx, uniq("poc-sv"), "Race Ship", alice.ID)
	room, _ := st.CreateRoom(ctx, sv.ID, uniq("poc-rm"), "race", "public", "", alice.ID)
	cora, _ := st.CreatePersona(ctx, sv.ID, alice.ID, uniq("poc-cora"), "Cora", "", "host")
	_ = st.GrantPersonaRoom(ctx, cora.ID, room.ID, alice.ID)

	var wg sync.WaitGroup
	errs := make(chan error, 40)
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := 0; i < 20; i++ {
			flag := i%2 == 0
			if _, _, err := st.UpdateRoomWork(ctx, room.ID, RoomWorkPatch{
				ActorUserID: alice.ID,
				PeopleOnly:  &flag,
			}, time.Now().UTC()); err != nil {
				errs <- err
			}
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 20; i++ {
			_, err := st.InsertRoomPersonaMessage(ctx, room.ID, cora.ID, nil, "concurrent message")
			if err != nil && !errors.Is(err, ErrPeopleOnlyRoom) {
				errs <- err
			}
		}
	}()
	wg.Wait()
	close(errs)
	for err := range errs {
		if !strings.Contains(err.Error(), "deadlock") {
			t.Fatalf("unexpected concurrent error: %v", err)
		}
		t.Fatalf("deadlock during concurrent people_only flip: %v", err)
	}
}

func TestGrantMatrixAndAdminLocks(t *testing.T) {
	st, ctx := testStore(t)

	// Pure matrix check across all 6 (peopleOnly x writeMode) combinations.
	matrix := []struct {
		peopleOnly bool
		grantMode  string
		wantEff    string
		wantWrite  bool
		wantReact  bool
	}{
		{false, "write", "write", true, true},
		{false, "react", "react", false, true},
		{false, "read", "read", false, false},
		{true, "write", "react", false, true},
		{true, "react", "react", false, true},
		{true, "read", "read", false, false},
	}
	for _, tc := range matrix {
		got := EffectiveWriteMode(tc.peopleOnly, tc.grantMode)
		if got != tc.wantEff {
			t.Errorf("EffectiveWriteMode(%v, %q) = %q, want %q", tc.peopleOnly, tc.grantMode, got, tc.wantEff)
		}
		if (got == "write") != tc.wantWrite || (got == "write" || got == "react") != tc.wantReact {
			t.Errorf("EffectiveWriteMode(%v, %q) capabilities mismatch: %q", tc.peopleOnly, tc.grantMode, got)
		}
	}
	if WireRespondPolicy("passive") != "mentioned" {
		t.Fatalf("WireRespondPolicy(passive) = %q, want mentioned", WireRespondPolicy("passive"))
	}

	alice, _ := st.UpsertUserBySubject(ctx, uniq("gm-a"), "Alice", "", "")
	bob, _ := st.UpsertUserBySubject(ctx, uniq("gm-b"), "Bob", "", "")
	admin2, _ := st.UpsertUserBySubject(ctx, uniq("gm-a2"), "Carol", "", "")
	sv, _ := st.CreateServer(ctx, uniq("gm-sv"), "Grant Ship", alice.ID)
	_ = st.AddServerMember(ctx, sv.ID, bob.ID, "member")
	_ = st.AddServerMember(ctx, sv.ID, admin2.ID, "admin")
	room, _ := st.CreateRoom(ctx, sv.ID, uniq("gm-rm"), "general", "public", "", alice.ID)
	erin, _ := st.CreatePersona(ctx, sv.ID, bob.ID, uniq("gm-erin"), "Erin", "", "host")
	_ = st.GrantPersonaRoom(ctx, erin.ID, room.ID, bob.ID)

	reactMode, readMode, writeMode := "react", "read", "write"
	passivePol, mentionedPol := "passive", "mentioned"

	// Owner narrows own agent -> NOT admin-locked -> owner can widen back.
	g, err := st.UpdatePersonaRoomGrant(ctx, RoomGrantPatch{
		PersonaID: erin.ID, RoomID: room.ID, ActorUserID: bob.ID, ActorName: "Bob", ActorIsAdmin: false, WriteMode: &reactMode,
	})
	if err != nil || g.WriteMode != "react" || g.WriteModeByAdmin {
		t.Fatalf("owner self-narrow: %+v err=%v", g, err)
	}
	g, err = st.UpdatePersonaRoomGrant(ctx, RoomGrantPatch{
		PersonaID: erin.ID, RoomID: room.ID, ActorUserID: bob.ID, ActorName: "Bob", ActorIsAdmin: false, WriteMode: &writeMode,
	})
	if err != nil || g.WriteMode != "write" || g.WriteModeByAdmin {
		t.Fatalf("owner self-widen: %+v err=%v", g, err)
	}

	// Admin narrows Bob's agent -> admin-locked with attribution.
	g, err = st.UpdatePersonaRoomGrant(ctx, RoomGrantPatch{
		PersonaID: erin.ID, RoomID: room.ID, ActorUserID: alice.ID, ActorName: "Alice", ActorIsAdmin: true,
		WriteMode: &reactMode, RespondPolicySet: true, RespondPolicy: &passivePol,
	})
	if err != nil || !g.WriteModeByAdmin || !g.RespondPolicyByAdmin || g.WriteModeByName != "Alice" || g.EffectiveRespondPolicy != "passive" {
		t.Fatalf("admin narrow: %+v err=%v", g, err)
	}

	// PersonaRooms reports wire-safe respondPolicy="mentioned", effectiveRespondPolicy="passive", and reactionNote.
	rooms, err := st.PersonaRooms(ctx, erin.ID)
	if err != nil || len(rooms) != 1 {
		t.Fatalf("PersonaRooms: %+v err=%v", rooms, err)
	}
	if rooms[0].RespondPolicy != "mentioned" || rooms[0].EffectiveRespondPolicy != "passive" || rooms[0].WriteMode != "react" || rooms[0].ReactionNote == "" {
		t.Fatalf("unexpected PersonaRooms metadata: %+v", rooms[0])
	}

	// Non-admin owner CANNOT widen write mode or respond policy.
	if _, err := st.UpdatePersonaRoomGrant(ctx, RoomGrantPatch{
		PersonaID: erin.ID, RoomID: room.ID, ActorUserID: bob.ID, ActorName: "Bob", ActorIsAdmin: false, WriteMode: &writeMode,
	}); !errors.Is(err, ErrGrantAdminLocked) {
		t.Fatalf("owner widen writeMode: got %v, want ErrGrantAdminLocked", err)
	}
	if _, err := st.UpdatePersonaRoomGrant(ctx, RoomGrantPatch{
		PersonaID: erin.ID, RoomID: room.ID, ActorUserID: bob.ID, ActorName: "Bob", ActorIsAdmin: false, RespondPolicySet: true, RespondPolicy: &mentionedPol,
	}); !errors.Is(err, ErrGrantAdminLocked) {
		t.Fatalf("owner widen respondPolicy: got %v, want ErrGrantAdminLocked", err)
	}

	// Non-admin owner MAY narrow further (react -> read): shows the owner's
	// name while preserving the admin floor lock & attribution.
	g, err = st.UpdatePersonaRoomGrant(ctx, RoomGrantPatch{
		PersonaID: erin.ID, RoomID: room.ID, ActorUserID: bob.ID, ActorName: "Bob", ActorIsAdmin: false, WriteMode: &readMode,
	})
	if err != nil || g.WriteMode != "read" || g.WriteModeByAdmin || g.WriteModeByName != "Bob" || g.AdminWriteModeLock != "react" || g.AdminWriteModeByName != "Alice" {
		t.Fatalf("owner narrow further: %+v err=%v", g, err)
	}
	// Owner widening past the admin floor ("write") is still refused, while
	// returning to the admin floor ("react") is allowed and restores Alice's name.
	if _, err := st.UpdatePersonaRoomGrant(ctx, RoomGrantPatch{
		PersonaID: erin.ID, RoomID: room.ID, ActorUserID: bob.ID, ActorName: "Bob", ActorIsAdmin: false, WriteMode: &writeMode,
	}); !errors.Is(err, ErrGrantAdminLocked) {
		t.Fatalf("owner widen past admin floor after narrow: got %v, want ErrGrantAdminLocked", err)
	}
	g, err = st.UpdatePersonaRoomGrant(ctx, RoomGrantPatch{
		PersonaID: erin.ID, RoomID: room.ID, ActorUserID: bob.ID, ActorName: "Bob", ActorIsAdmin: false, WriteMode: &reactMode,
	})
	if err != nil || g.WriteMode != "react" || !g.WriteModeByAdmin || g.WriteModeByName != "Alice" {
		t.Fatalf("owner return to admin floor: %+v err=%v", g, err)
	}

	// Different admin lifts/widens and clears attribution.
	g, err = st.UpdatePersonaRoomGrant(ctx, RoomGrantPatch{
		PersonaID: erin.ID, RoomID: room.ID, ActorUserID: admin2.ID, ActorName: "Carol", ActorIsAdmin: true,
		WriteMode: &writeMode, RespondPolicySet: true, RespondPolicy: nil,
	})
	if err != nil || g.WriteMode != "write" || g.WriteModeByAdmin || g.WriteModeByName != "" || g.RespondPolicy != nil || g.RespondPolicyByAdmin {
		t.Fatalf("admin2 widen: %+v err=%v", g, err)
	}

	// Admin narrowing their own agent keeps own-level control (by_admin=false).
	cora, _ := st.CreatePersona(ctx, sv.ID, alice.ID, uniq("gm-cora"), "Cora", "", "host")
	_ = st.GrantPersonaRoom(ctx, cora.ID, room.ID, alice.ID)
	g, err = st.UpdatePersonaRoomGrant(ctx, RoomGrantPatch{
		PersonaID: cora.ID, RoomID: room.ID, ActorUserID: alice.ID, ActorName: "Alice", ActorIsAdmin: true, WriteMode: &readMode,
	})
	if err != nil || g.WriteModeByAdmin {
		t.Fatalf("admin narrowing own agent should not set by_admin: %+v err=%v", g, err)
	}

	// Admin-lock bypass check: even when effective rank matches agent default
	// ("mentioned"), a non-admin owner may NOT clear an admin-locked override via nil.
	if _, err := st.UpdatePersonaRoomGrant(ctx, RoomGrantPatch{
		PersonaID: erin.ID, RoomID: room.ID, ActorUserID: alice.ID, ActorName: "Alice", ActorIsAdmin: true,
		RespondPolicySet: true, RespondPolicy: &mentionedPol,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.UpdatePersonaRoomGrant(ctx, RoomGrantPatch{
		PersonaID: erin.ID, RoomID: room.ID, ActorUserID: bob.ID, ActorName: "Bob", ActorIsAdmin: false,
		RespondPolicySet: true, RespondPolicy: nil,
	}); !errors.Is(err, ErrGrantAdminLocked) {
		t.Fatalf("owner clearing admin-locked mentioned via nil: got %v, want ErrGrantAdminLocked", err)
	}

	// PersonaRoomsForUser must mask people_only on private rooms the viewer cannot open.
	privRoom, err := st.CreateRoom(ctx, sv.ID, uniq("gm-priv"), "secret", "private", "hidden", alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	on := true
	if _, _, err := st.UpdateRoomWork(ctx, privRoom.ID, RoomWorkPatch{ActorUserID: alice.ID, PeopleOnly: &on}, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	_ = st.GrantPersonaRoom(ctx, erin.ID, privRoom.ID, alice.ID)
	bobView, err := st.PersonaRoomsForUser(ctx, erin.ID, bob.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, vr := range bobView {
		if vr.ID == privRoom.ID && vr.PeopleOnly {
			t.Fatalf("PersonaRoomsForUser leaked people_only=true for hidden private room")
		}
	}
}
