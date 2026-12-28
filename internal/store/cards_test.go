package store

import (
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"
)

func TestCardsSlice1FullMatrix(t *testing.T) {
	st, ctx := testStore(t)

	alice, err := st.UpsertUserBySubject(ctx, uniq("card-a"), "Alice", "", "")
	if err != nil {
		t.Fatal(err)
	}
	bob, err := st.UpsertUserBySubject(ctx, uniq("card-b"), "Bob", "", "")
	if err != nil {
		t.Fatal(err)
	}
	carol, err := st.UpsertUserBySubject(ctx, uniq("card-c"), "Carol", "", "")
	if err != nil {
		t.Fatal(err)
	}

	sv, err := st.CreateServer(ctx, uniq("card-sv"), "Cards Test", alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.AddServerMember(ctx, sv.ID, bob.ID, "member"); err != nil {
		t.Fatal(err)
	}
	if err := st.AddServerMember(ctx, sv.ID, carol.ID, "member"); err != nil {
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
	// Carol is a server member, NOT in privRoom.

	p, err := st.CreatePersona(ctx, sv.ID, alice.ID, uniq("agent-p"), "AgentP", "", "host")
	if err != nil {
		t.Fatal(err)
	}
	q, err := st.CreatePersona(ctx, sv.ID, alice.ID, uniq("agent-q"), "AgentQ", "", "host")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.GrantPersonaRoom(ctx, p.ID, privRoom.ID, alice.ID); err != nil {
		t.Fatal(err)
	}
	pKey, err := st.MintPersonaKey(ctx, p.ID, "active")
	if err != nil {
		t.Fatal(err)
	}
	_ = pKey

	// lepton #6: persona without room grant cannot create cards there.
	_, _, err = st.CreateCard(ctx, q, CreateCardInput{
		RoomID: privRoom.ID, Title: "Nope", Choices: []string{"Yes"}, WaitingOnIDs: []string{alice.ID},
	})
	if !errors.Is(err, ErrCardForbidden) {
		t.Fatalf("ungranted persona create: got %v want ErrCardForbidden", err)
	}

	// Non-empty piece refused until T647.
	_, _, err = st.CreateCard(ctx, p, CreateCardInput{
		RoomID: privRoom.ID, Title: "With piece", Choices: []string{"Yes"}, WaitingOnIDs: []string{alice.ID},
		Piece: &CardPieceRef{ID: "p1", Version: 1, Title: "Stage"},
	})
	if !errors.Is(err, ErrCardBadInput) {
		t.Fatalf("non-empty piece: got %v want ErrCardBadInput", err)
	}

	// "Later" choice refused (always chat-owned).
	_, _, err = st.CreateCard(ctx, p, CreateCardInput{
		RoomID: privRoom.ID, Title: "Bad choice", Choices: []string{"Yes", "Later"}, WaitingOnIDs: []string{alice.ID},
	})
	if !errors.Is(err, ErrCardBadInput) {
		t.Fatalf("Later choice: got %v want ErrCardBadInput", err)
	}

	// lepton #4: cannot ask someone who cannot read the private room (Carol).
	_, _, err = st.CreateCard(ctx, p, CreateCardInput{
		RoomID: privRoom.ID, Title: "Ask stranger", Choices: []string{"Yes"}, WaitingOnIDs: []string{carol.ID},
	})
	if !errors.Is(err, ErrCardBadInput) {
		t.Fatalf("ask non-room member: got %v want ErrCardBadInput", err)
	}

	// 1) Create a 2-person card asking Alice and Bob.
	hv, pv, err := st.CreateCard(ctx, p, CreateCardInput{
		RoomID:       privRoom.ID,
		Title:        "Ship release?",
		Text:         "Line 1\nLine 2",
		Choices:      []string{"Yes", "Change it"},
		WaitingOnIDs: []string{alice.ID, bob.ID},
		Level:        "roadblock",
		Stopped:      "Waiting on sign-off",
	})
	if err != nil {
		t.Fatalf("CreateCard: %v", err)
	}
	if hv.Rev != 1 || pv.State != "open" || hv.Disclaimer != CardDisclaimer {
		t.Fatalf("unexpected created card: hv=%+v pv=%+v", hv, pv)
	}

	// Condition 2: private room visibility — Carol and Q see nothing.
	if _, err := st.GetCardForUser(ctx, carol.ID, hv.ID); !errors.Is(err, ErrCardNotFound) {
		t.Fatalf("carol read private card: got %v want ErrCardNotFound", err)
	}
	if _, err := st.ListCardsForUser(ctx, carol.ID, privRoom.ID, 10); !errors.Is(err, ErrCardNotFound) {
		t.Fatalf("carol list private room: got %v want ErrCardNotFound", err)
	}
	if _, err := st.GetCardForPersona(ctx, q.ID, hv.ID); !errors.Is(err, ErrCardNotFound) {
		t.Fatalf("persona q read private card: got %v want ErrCardNotFound", err)
	}

	// lepton #6: persona Q cannot edit/withdraw P's card.
	newTitle := "Hijack"
	if _, _, err := st.UpdateCard(ctx, q.ID, hv.ID, UpdateCardInput{Title: &newTitle}); !errors.Is(err, ErrCardNotFound) {
		t.Fatalf("persona q edit P card: got %v want ErrCardNotFound", err)
	}

	// Edit before any answer succeeds and bumps rev to 2.
	editedTitle := "Ship release v2?"
	hv, _, err = st.UpdateCard(ctx, p.ID, hv.ID, UpdateCardInput{Title: &editedTitle})
	if err != nil || hv.Rev != 2 {
		t.Fatalf("edit before answer: rev=%d err=%v", hv.Rev, err)
	}

	// Condition 3: stale rev (1) refused with ErrCardStaleRev + current card.
	cur, err := st.AnswerCard(ctx, alice.ID, hv.ID, 1, "Yes", "old rev")
	if !errors.Is(err, ErrCardStaleRev) || cur.Rev != 2 {
		t.Fatalf("stale rev: err=%v cur.Rev=%d", err, cur.Rev)
	}

	// Condition 1: non-waiter (Carol) refused.
	if _, err := st.AnswerCard(ctx, carol.ID, hv.ID, 2, "Yes", ""); !errors.Is(err, ErrCardNotFound) {
		t.Fatalf("non-member carol answer: got %v want ErrCardNotFound", err)
	}

	// Concurrent 2-person taps on exact same rev: both succeed, NO joint result (lepton #1).
	var wg sync.WaitGroup
	errs := make([]error, 2)
	wg.Add(2)
	go func() {
		defer wg.Done()
		_, errs[0] = st.AnswerCard(ctx, alice.ID, hv.ID, 2, "Yes", "looks good")
	}()
	go func() {
		defer wg.Done()
		_, errs[1] = st.AnswerCard(ctx, bob.ID, hv.ID, 2, "Change it", "tweak header")
	}()
	wg.Wait()
	if errs[0] != nil || errs[1] != nil {
		t.Fatalf("concurrent taps failed: %v %v", errs[0], errs[1])
	}

	hvNow, err := st.GetCardForUser(ctx, alice.ID, hv.ID)
	if err != nil || hvNow.State != "answered" || len(hvNow.Answers) != 2 || hvNow.PendingUntil == nil {
		t.Fatalf("after both taps: state=%s answers=%d pending=%v err=%v", hvNow.State, len(hvNow.Answers), hvNow.PendingUntil, err)
	}

	// Condition 4: agent STILL sees open with ZERO answers AND unchanged updatedAt during the 60 s undo window!
	pvNow, err := st.GetCardForPersona(ctx, p.ID, hv.ID)
	if err != nil || pvNow.State != "open" || len(pvNow.Answers) != 0 || pvNow.PendingUntil != nil {
		t.Fatalf("persona leak during undo window: %+v err=%v", pvNow, err)
	}
	if !pvNow.UpdatedAt.Equal(hv.UpdatedAt) {
		t.Fatalf("persona updatedAt moved during tap: before=%v after=%v", hv.UpdatedAt, pvNow.UpdatedAt)
	}

	// lepton #3: edit or withdraw during the running minute gets ErrCardAnswering (exact sentence).
	if _, _, err := st.UpdateCard(ctx, p.ID, hv.ID, UpdateCardInput{Withdraw: true}); !errors.Is(err, ErrCardAnswering) {
		t.Fatalf("withdraw during minute: got %v want ErrCardAnswering", err)
	}

	// lepton #2: BOTH Alice and Bob can undo inside the minute; when Alice undoes,
	// Bob's answer stays (agent still sees open/no answers, edit still refused),
	// while withdrawing a half-answered OPEN card IS allowed (lepton T646 #2b).
	hvAfterUndo1, err := st.UndoCardAnswer(ctx, alice.ID, hv.ID)
	if err != nil || hvAfterUndo1.State != "open" || len(hvAfterUndo1.Answers) != 1 || hvAfterUndo1.PendingUntil != nil {
		t.Fatalf("after first undo: %+v err=%v", hvAfterUndo1, err)
	}
	editTitleBlocked := "Try edit with 1 answer"
	if _, _, err := st.UpdateCard(ctx, p.ID, hv.ID, UpdateCardInput{Title: &editTitleBlocked}); !errors.Is(err, ErrCardAnswering) {
		t.Fatalf("edit with 1 partial answer: got %v want ErrCardAnswering", err)
	}
	// When Bob also undoes (0 answers left), card CAN be edited again (lepton #3)!
	if _, err := st.UndoCardAnswer(ctx, bob.ID, hv.ID); err != nil {
		t.Fatalf("second undo: %v", err)
	}
	reTitle := "Ship release v3?"
	hv, _, err = st.UpdateCard(ctx, p.ID, hv.ID, UpdateCardInput{Title: &reTitle})
	if err != nil || hv.Rev != 3 {
		t.Fatalf("edit after full take-back failed: rev=%d err=%v", hv.Rev, err)
	}

	// Both tap again on rev 3 -> undo at second 59 passes -> wait: test exact wake!
	if _, err := st.AnswerCard(ctx, alice.ID, hv.ID, 3, "Yes", "ship it"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AnswerCard(ctx, bob.ID, hv.ID, 3, "Change it", "wait"); err != nil {
		t.Fatal(err)
	}

	// Condition 5: wake pass at second 59 wakes NOTHING.
	hvSettled, err := st.GetCardForUser(ctx, alice.ID, hv.ID)
	if err != nil || hvSettled.PendingUntil == nil {
		t.Fatalf("expected settled hv with PendingUntil: %+v err=%v", hvSettled, err)
	}
	wakesEarly, err := st.RunCardWakePass(ctx, hvSettled.PendingUntil.Add(-time.Second))
	if err != nil || len(wakesEarly) != 0 {
		t.Fatalf("wake at 59s should be empty: %d err=%v (first=%+v)", len(wakesEarly), err, wakesEarly)
	}

	// Wake pass at second 61 atomically writes a SERVER-AUTHORED system message!
	wakes, err := st.RunCardWakePass(ctx, hvSettled.PendingUntil.Add(time.Second))
	if err != nil || len(wakes) != 1 {
		t.Fatalf("wake at 61s: got %d err=%v", len(wakes), err)
	}
	w := wakes[0]
	if w.WakeMessage == nil || w.WakeMessage.SenderKind != "system" || w.WakeMessage.SenderID != "system" {
		t.Fatalf("expected system wake message, got %+v", w.WakeMessage)
	}
	if len(w.WakeMessage.Addressed) != 1 || w.WakeMessage.Addressed[0] != p.ID {
		t.Fatalf("wake message not addressed to P: %+v", w.WakeMessage.Addressed)
	}
	if w.PersonaCard.State != "answered" || len(w.PersonaCard.Answers) != 2 {
		t.Fatalf("finalized persona card missing answers: %+v", w.PersonaCard)
	}

	// Once notified, undo at second 61 MUST fail with ErrCardUndoExpired.
	if _, err := st.UndoCardAnswer(ctx, alice.ID, hv.ID); !errors.Is(err, ErrCardUndoExpired) {
		t.Fatalf("undo after wake: got %v want ErrCardUndoExpired", err)
	}
	// Running wake pass again MUST be a no-op (never double-wake).
	wakesAgain, err := st.RunCardWakePass(ctx, time.Now().Add(120*time.Second))
	if err != nil || len(wakesAgain) != 0 {
		t.Fatalf("second wake pass should be empty: %d err=%v", len(wakesAgain), err)
	}

	// Catch-up: ListRoomMessagesAfterNum preserves SystemTargetPersonaID for annotateAddressed.
	msgs, err := st.ListRoomMessagesAfterNum(ctx, privRoom.ID, 0, 10)
	if err != nil || len(msgs) != 1 || msgs[0].SystemTargetPersonaID != p.ID || msgs[0].SenderKind != "system" {
		t.Fatalf("catch-up wake message lost metadata: %+v err=%v", msgs, err)
	}

	// Missing waiter after creation (lepton #4): remove Bob from privRoom.
	c2, _, err := st.CreateCard(ctx, p, CreateCardInput{
		RoomID: privRoom.ID, Title: "Waiter leaves", Choices: []string{"Ok"}, WaitingOnIDs: []string{bob.ID},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.pool.Exec(ctx, `DELETE FROM room_members WHERE room_id = $1 AND user_id = $2`, privRoom.ID, bob.ID); err != nil {
		t.Fatal(err)
	}
	c2After, err := st.GetCardForUser(ctx, alice.ID, c2.ID)
	if err != nil || c2After.WaitingStatus != "member_left" || len(c2After.WaitingGone) != 1 || c2After.WaitingGone[0].ID != bob.ID {
		t.Fatalf("missing waiter not surfaced: %+v err=%v", c2After, err)
	}

	// Revoked key during the minute marks wake_status='key_revoked' plainly.
	c3, _, err := st.CreateCard(ctx, p, CreateCardInput{
		RoomID: privRoom.ID, Title: "Key revoked", Choices: []string{"Ok"}, WaitingOnIDs: []string{alice.ID},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.AnswerCard(ctx, alice.ID, c3.ID, 1, "Ok", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := st.pool.Exec(ctx, `UPDATE persona_keys SET revoked_at = now() WHERE persona_id = $1`, p.ID); err != nil {
		t.Fatal(err)
	}
	revWakes, err := st.RunCardWakePass(ctx, time.Now().Add(61*time.Second))
	if err != nil {
		t.Fatalf("revoked key wake err=%v", err)
	}
	var c3Wake *CardWakeResult
	for i := range revWakes {
		if revWakes[i].HumanCard.ID == c3.ID {
			c3Wake = &revWakes[i]
		}
	}
	if c3Wake == nil || c3Wake.HumanCard.WakeStatus != "key_revoked" || c3Wake.WakeMessage != nil {
		t.Fatalf("revoked key wake for c3 missing or wrong: %+v", revWakes)
	}

	// Open-card cap (20): c2 was auto-withdrawn and c3 answered -> 0 open, fill 20 open, 21st refused.
	for i := 0; i < CardMaxOpenPerPersona; i++ {
		if _, _, err := st.CreateCard(ctx, p, CreateCardInput{
			RoomID: privRoom.ID, Title: fmt.Sprintf("Cap %d", i), Choices: []string{"Ok"}, WaitingOnIDs: []string{alice.ID},
		}); err != nil {
			t.Fatalf("cap create %d failed early: %v", i, err)
		}
	}
	if _, _, err := st.CreateCard(ctx, p, CreateCardInput{
		RoomID: privRoom.ID, Title: "Over cap", Choices: []string{"Ok"}, WaitingOnIDs: []string{alice.ID},
	}); !errors.Is(err, ErrCardRateLimited) {
		t.Fatalf("over cap create: got %v want ErrCardRateLimited", err)
	}

	// #37763: choice carrying {piece_id, version} validates against the card's piece
	// and stores version + choice atomically in card_answers.
	_, _, err = st.CreateCard(ctx, p, CreateCardInput{
		RoomID: privRoom.ID, Title: "Bad choice piece", Choices: []string{"Keep v1"},
		ChoicePieces: map[string]CardChoicePiece{"Keep v1": {PieceID: "piece-a", Version: 1}},
		WaitingOnIDs: []string{alice.ID},
	})
	if !errors.Is(err, ErrCardBadInput) {
		t.Fatalf("choicePieces without card piece: got %v want ErrCardBadInput", err)
	}

	// Directly attach a piece_id + choice_pieces to c2 (as T647 will) and verify
	// AnswerCard stores version alongside choice and rejects mismatched piece_id.
	if _, err := st.pool.Exec(ctx, `
		UPDATE cards
		SET state = 'open', rev = 1, notified_at = NULL, wake_status = '',
		    choices = ARRAY['Keep v2','Keep v3'],
		    piece_id = 'piece-stage', piece_version = 3, piece_title = 'Stage',
		    choice_pieces = '{"Keep v2":{"piece_id":"piece-stage","version":2},"Keep v3":{"piece_id":"piece-wrong","version":3}}'::jsonb,
		    waiting_on_ids = ARRAY[$2::uuid]
		WHERE id = $1`, c2.ID, alice.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AnswerCard(ctx, alice.ID, c2.ID, 1, "Keep v3", ""); !errors.Is(err, ErrCardBadInput) {
		t.Fatalf("mismatched piece_id on answer: got %v want ErrCardBadInput", err)
	}
	c2Ans, err := st.AnswerCard(ctx, alice.ID, c2.ID, 1, "Keep v2", "prefer warm light")
	if err != nil || len(c2Ans.Answers) != 1 || c2Ans.Answers[0].PieceID != "piece-stage" || c2Ans.Answers[0].PieceVersion != 2 {
		t.Fatalf("expected piece-stage v2 saved with choice, got %+v err=%v", c2Ans.Answers, err)
	}
	// Drain c2's wake so repeat test runs against the same DB start clean.
	if _, err := st.RunCardWakePass(ctx, c2Ans.PendingUntil.Add(time.Second)); err != nil {
		t.Fatal(err)
	}

	// lepton T646 #3: waiting_on by display names (exact unique match + plain refusal with valid names).
	p2, err := st.CreatePersona(ctx, sv.ID, alice.ID, uniq("agent-n"), "AgentN", "", "host")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.GrantPersonaRoom(ctx, p2.ID, privRoom.ID, alice.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := st.MintPersonaKey(ctx, p2.ID, "active"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.CreateCard(ctx, p2, CreateCardInput{
		RoomID: privRoom.ID, Title: "Bad name", Choices: []string{"Ok"}, WaitingOn: []string{"NoSuchPerson"},
	}); !errors.Is(err, ErrCardBadInput) {
		t.Fatalf("unknown waitingOn name: got %v want ErrCardBadInput", err)
	}
	// Re-add Bob for name lookup + half-answered tests.
	if err := st.AddRoomMember(ctx, privRoom.ID, bob.ID, "member"); err != nil {
		t.Fatal(err)
	}
	byName, _, err := st.CreateCard(ctx, p2, CreateCardInput{
		RoomID: privRoom.ID, Title: "Ask by name", Choices: []string{"Yes", "No"}, WaitingOn: []string{"alice", "bob"},
	})
	if err != nil || len(byName.WaitingOnIDs) != 2 {
		t.Fatalf("create by waitingOn names: %+v err=%v", byName, err)
	}
	// Half-answered open card: Alice taps, then agent withdraws cleanly (lepton #2b),
	// keeping Alice's answer visible to humans while hiding it from the agent.
	if _, err := st.AnswerCard(ctx, alice.ID, byName.ID, 1, "Yes", "keep visible"); err != nil {
		t.Fatal(err)
	}
	wHuman, wPersona, err := st.UpdateCard(ctx, p2.ID, byName.ID, UpdateCardInput{Withdraw: true})
	if err != nil || wHuman.State != "withdrawn" || len(wHuman.Answers) != 1 || len(wPersona.Answers) != 0 {
		t.Fatalf("withdraw half-answered: h=%+v p=%+v err=%v", wHuman, wPersona, err)
	}

	// Half-answered card where the second person leaves: 5 s pass settles automatically (lepton #2a)!
	twoCard, _, err := st.CreateCard(ctx, p2, CreateCardInput{
		RoomID: privRoom.ID, Title: "Two then leave", Choices: []string{"Yes"}, WaitingOn: []string{"Alice", "Bob"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.AnswerCard(ctx, alice.ID, twoCard.ID, 1, "Yes", "still here"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.pool.Exec(ctx, `DELETE FROM room_members WHERE room_id = $1 AND user_id = $2`, privRoom.ID, bob.ID); err != nil {
		t.Fatal(err)
	}
	// First pass settles it into state='answered', pending_until = now + 60s.
	if _, err := st.RunCardWakePass(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	twoSettled, err := st.GetCardForUser(ctx, alice.ID, twoCard.ID)
	if err != nil || twoSettled.State != "answered" || twoSettled.PendingUntil == nil {
		t.Fatalf("5s pass did not settle card after second waiter left: %+v err=%v", twoSettled, err)
	}
	// Second pass after 61 s wakes P2 cleanly!
	twoWakes, err := st.RunCardWakePass(ctx, twoSettled.PendingUntil.Add(time.Second))
	if err != nil || len(twoWakes) != 1 || twoWakes[0].PersonaID != p2.ID {
		t.Fatalf("expected wake for p2 after departed waiter: %+v err=%v", twoWakes, err)
	}
	// Invalid UUID returns ErrCardNotFound (not DB error).
	if _, err := st.GetCardForPersona(ctx, p2.ID, "nonsense"); !errors.Is(err, ErrCardNotFound) {
		t.Fatalf("invalid UUID get: got %v want ErrCardNotFound", err)
	}
}
