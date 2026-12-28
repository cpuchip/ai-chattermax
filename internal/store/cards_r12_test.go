package store

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func TestCardsRelease12Requirements(t *testing.T) {
	st, ctx := testStore(t)

	alice, err := st.UpsertUserBySubject(ctx, uniq("r12-a"), "Alice", "", "")
	if err != nil {
		t.Fatal(err)
	}
	bob, err := st.UpsertUserBySubject(ctx, uniq("r12-b"), "Bob", "", "")
	if err != nil {
		t.Fatal(err)
	}
	sv, err := st.CreateServer(ctx, uniq("r12-sv"), "R12", alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.AddServerMember(ctx, sv.ID, bob.ID, "member"); err != nil {
		t.Fatal(err)
	}
	room, err := st.CreateRoom(ctx, sv.ID, uniq("r12-rm"), "ops", "private", "", alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.AddRoomMember(ctx, room.ID, alice.ID, "moderator"); err != nil {
		t.Fatal(err)
	}
	if err := st.AddRoomMember(ctx, room.ID, bob.ID, "member"); err != nil {
		t.Fatal(err)
	}
	p, err := st.CreatePersona(ctx, sv.ID, alice.ID, uniq("r12-p"), "Bot", "", "host")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.GrantPersonaRoom(ctx, p.ID, room.ID, alice.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := st.MintPersonaKey(ctx, p.ID, "k"); err != nil {
		t.Fatal(err)
	}

	// (4) Refuse unshowable choices: ending in "...", ending in "…", empty, double.
	for _, bad := range [][]string{{"Maybe..."}, {"Maybe…"}, {""}, {"Yes", "yes"}} {
		if _, _, err := st.CreateCard(ctx, p, CreateCardInput{
			RoomID: room.ID, Title: "Bad choices", Choices: bad, WaitingOn: []string{"Alice"},
		}); !errors.Is(err, ErrCardBadInput) {
			t.Fatalf("expected ErrCardBadInput for choices=%v, got %v", bad, err)
		}
	}

	// (3) Own words without a choice count as an answer; empty choice + empty note refused; "Later" refused.
	cOwn, _, err := st.CreateCard(ctx, p, CreateCardInput{
		RoomID: room.ID, Title: "Own words", Choices: []string{"Yes", "No"}, WaitingOn: []string{"Alice"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.AnswerCard(ctx, alice.ID, cOwn.ID, 1, "Later", ""); !errors.Is(err, ErrCardBadInput) {
		t.Fatalf("Later answer: got %v want ErrCardBadInput", err)
	}
	if _, err := st.AnswerCard(ctx, alice.ID, cOwn.ID, 1, "", "   "); !errors.Is(err, ErrCardBadInput) {
		t.Fatalf("empty choice + empty note: got %v want ErrCardBadInput", err)
	}
	ansOwn, err := st.AnswerCard(ctx, alice.ID, cOwn.ID, 1, "", "Let us ship tomorrow instead")
	if err != nil || ansOwn.State != "answered" || ansOwn.Answers[0].Choice != "" || ansOwn.Answers[0].Note != "Let us ship tomorrow instead" {
		t.Fatalf("own words answer failed: %+v err=%v", ansOwn, err)
	}

	// (1) Every conflict on Undo returns the current card alongside the error.
	// Undo with stale rev -> ErrCardStaleRev + current card.
	cur, err := st.UndoCardAnswerWithRev(ctx, alice.ID, cOwn.ID, 99, true)
	if !errors.Is(err, ErrCardStaleRev) || cur.ID != cOwn.ID || cur.Rev != 1 {
		t.Fatalf("stale undo: err=%v card=%+v", err, cur)
	}
	// Drain wake so next tests stay clean.
	if _, err := st.RunCardWakePass(ctx, ansOwn.PendingUntil.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	// Undo after wake -> ErrCardUndoExpired + current card populated.
	cur2, err := st.UndoCardAnswer(ctx, alice.ID, cOwn.ID)
	if !errors.Is(err, ErrCardUndoExpired) || cur2.ID != cOwn.ID || cur2.WakeStatus != "sent" {
		t.Fatalf("expired undo missing card: err=%v card=%+v", err, cur2)
	}
	// Answer after wake -> ErrCardLocked + current card populated.
	cur3, err := st.AnswerCard(ctx, alice.ID, cOwn.ID, 1, "Yes", "")
	if !errors.Is(err, ErrCardLocked) || cur3.ID != cOwn.ID || cur3.WakeStatus != "sent" {
		t.Fatalf("locked answer missing card: err=%v card=%+v", err, cur3)
	}

	// (2) When NOBODY who was asked is left and there's NO answer:
	// auto-withdrawn, rev up, owner agent woken once with exact sentence in same tx!
	cGone, _, err := st.CreateCard(ctx, p, CreateCardInput{
		RoomID: room.ID, Title: "Waiter gone", Choices: []string{"Yes"}, WaitingOn: []string{"Bob"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.pool.Exec(ctx, `DELETE FROM room_members WHERE room_id = $1 AND user_id = $2`, room.ID, bob.ID); err != nil {
		t.Fatal(err)
	}
	wakes, err := st.RunCardWakePass(ctx, time.Now())
	if err != nil || len(wakes) != 1 {
		t.Fatalf("expected 1 auto-withdraw wake, got %d err=%v", len(wakes), err)
	}
	w := wakes[0]
	if w.HumanCard.State != "withdrawn" || w.HumanCard.Rev != cGone.Rev+1 {
		t.Fatalf("expected withdrawn with rev+1, got state=%s rev=%d", w.HumanCard.State, w.HumanCard.Rev)
	}
	if w.WakeMessage == nil || w.WakeMessage.SenderKind != "system" || !strings.Contains(w.WakeMessage.Body, "nobody who was asked is here any more") {
		t.Fatalf("unexpected wake message: %+v", w.WakeMessage)
	}
	// Second pass must NOT wake again.
	wakes2, err := st.RunCardWakePass(ctx, time.Now().Add(time.Minute))
	if err != nil || len(wakes2) != 0 {
		t.Fatalf("expected no duplicate auto-withdraw wake, got %d err=%v", len(wakes2), err)
	}

	// (2b, lepton #37865) One answered and then EVERYBODY asked is gone (the answerer too):
	// MUST settle as "answered" with pending_until = now + 60s, and wake once!
	if err := st.AddRoomMember(ctx, room.ID, bob.ID, "member"); err != nil {
		t.Fatal(err)
	}
	carol, err := st.UpsertUserBySubject(ctx, uniq("r12-c"), "Carol", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.AddServerMember(ctx, sv.ID, carol.ID, "member"); err != nil {
		t.Fatal(err)
	}
	if err := st.AddRoomMember(ctx, room.ID, carol.ID, "member"); err != nil {
		t.Fatal(err)
	}
	cTwoGone, _, err := st.CreateCard(ctx, p, CreateCardInput{
		RoomID: room.ID, Title: "Two gone after one answer", Choices: []string{"Yes"}, WaitingOn: []string{"Bob", "Carol"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.AnswerCard(ctx, bob.ID, cTwoGone.ID, 1, "Yes", "leaving now"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.pool.Exec(ctx, `DELETE FROM room_members WHERE room_id = $1 AND user_id IN ($2,$3)`, room.ID, bob.ID, carol.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := st.RunCardWakePass(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	settledGone, err := st.GetCardForUser(ctx, alice.ID, cTwoGone.ID)
	if err != nil || settledGone.State != "answered" || settledGone.PendingUntil == nil {
		t.Fatalf("all-gone card with 1 answer did not settle: state=%s pending=%v err=%v", settledGone.State, settledGone.PendingUntil, err)
	}
	wakesGone, err := st.RunCardWakePass(ctx, settledGone.PendingUntil.Add(time.Second))
	if err != nil || len(wakesGone) != 1 || wakesGone[0].HumanCard.State != "answered" || len(wakesGone[0].PersonaCard.Answers) != 1 {
		t.Fatalf("all-gone card with 1 answer did not wake cleanly: %+v err=%v", wakesGone, err)
	}
}
