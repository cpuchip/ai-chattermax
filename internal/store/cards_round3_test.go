package store

import (
	"errors"
	"fmt"
	"testing"
	"time"
)

func TestCardsUndoWithdrawnAndMissingWaiterNoStarvation(t *testing.T) {
	st, ctx := testStore(t)

	alice, err := st.UpsertUserBySubject(ctx, uniq("r3-a"), "Alice", "", "")
	if err != nil {
		t.Fatal(err)
	}
	bob, err := st.UpsertUserBySubject(ctx, uniq("r3-b"), "Bob", "", "")
	if err != nil {
		t.Fatal(err)
	}
	sv, err := st.CreateServer(ctx, uniq("r3-sv"), "R3", alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.AddServerMember(ctx, sv.ID, bob.ID, "member"); err != nil {
		t.Fatal(err)
	}
	room, err := st.CreateRoom(ctx, sv.ID, uniq("r3-rm"), "ops", "private", "", alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.AddRoomMember(ctx, room.ID, alice.ID, "moderator"); err != nil {
		t.Fatal(err)
	}
	if err := st.AddRoomMember(ctx, room.ID, bob.ID, "member"); err != nil {
		t.Fatal(err)
	}
	p, err := st.CreatePersona(ctx, sv.ID, alice.ID, uniq("r3-p"), "Bot", "", "host")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.GrantPersonaRoom(ctx, p.ID, room.ID, alice.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := st.MintPersonaKey(ctx, p.ID, "k"); err != nil {
		t.Fatal(err)
	}

	// (1) Agent withdraws a half-answered card; human taps "take it back" -> MUST stay withdrawn!
	cW, _, err := st.CreateCard(ctx, p, CreateCardInput{
		RoomID: room.ID, Title: "Withdrawn test", Choices: []string{"Yes"}, WaitingOn: []string{"Alice", "Bob"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.AnswerCard(ctx, alice.ID, cW.ID, 1, "Yes", ""); err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.UpdateCard(ctx, p.ID, cW.ID, UpdateCardInput{Withdraw: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.UndoCardAnswer(ctx, alice.ID, cW.ID); !errors.Is(err, ErrCardLocked) {
		t.Fatalf("undo on withdrawn card: got %v want ErrCardLocked", err)
	}
	gotW, err := st.GetCardForUser(ctx, alice.ID, cW.ID)
	if err != nil || gotW.State != "withdrawn" {
		t.Fatalf("withdrawn card reopened! state=%s err=%v", gotW.State, err)
	}

	// (2) 25 healthy older half-answered cards must NOT starve the 26th card whose waiter left!
	carol, err := st.UpsertUserBySubject(ctx, uniq("r3-c"), "Carol", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.AddServerMember(ctx, sv.ID, carol.ID, "member"); err != nil {
		t.Fatal(err)
	}
	if err := st.AddRoomMember(ctx, room.ID, carol.ID, "member"); err != nil {
		t.Fatal(err)
	}
	// Seed 25 healthy half-answered cards on a separate persona with older updated_at.
	pOther, err := st.CreatePersona(ctx, sv.ID, alice.ID, uniq("r3-po"), "OtherBot", "", "host")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.GrantPersonaRoom(ctx, pOther.ID, room.ID, alice.ID); err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 25; i++ {
		var cid string
		err := st.pool.QueryRow(ctx, `
			INSERT INTO cards (
				server_id, room_id, kind, title, body, choices,
				owner_persona_id, owner_persona_name, waiting_on_ids,
				level, stopped, state, created_by_kind, created_by_id,
				created_at, updated_at, persona_updated_at
			) VALUES ($1,$2,'question',$3,'',ARRAY['Yes'],$4,'OtherBot',ARRAY[$5::uuid,$6::uuid],'needs_answer','','open','persona',$4,
				now() - interval '2 hours', now() - interval '2 hours', now() - interval '2 hours')
			RETURNING id`, sv.ID, room.ID, fmt.Sprintf("Healthy %d", i), pOther.ID, alice.ID, bob.ID).Scan(&cid)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := st.pool.Exec(ctx, `
			INSERT INTO card_answers (card_id, user_id, choice, note) VALUES ($1, $2, 'Yes', '')`, cid, alice.ID); err != nil {
			t.Fatal(err)
		}
	}
	// Now create the 26th card (asking Alice + Carol) with newer updated_at; Alice taps; Carol leaves.
	c26, _, err := st.CreateCard(ctx, p, CreateCardInput{
		RoomID: room.ID, Title: "Card 26", Choices: []string{"Yes"}, WaitingOn: []string{"Alice", "Carol"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.AnswerCard(ctx, alice.ID, c26.ID, 1, "Yes", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := st.pool.Exec(ctx, `DELETE FROM room_members WHERE room_id = $1 AND user_id = $2`, room.ID, carol.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := st.RunCardWakePass(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	got26, err := st.GetCardForUser(ctx, alice.ID, c26.ID)
	if err != nil || got26.State != "answered" || got26.PendingUntil == nil {
		t.Fatalf("26th card starved behind 25 healthy half-answered cards: state=%s pending=%v err=%v", got26.State, got26.PendingUntil, err)
	}
	// Drain c26's wake so subsequent tests against the same DB start clean.
	if _, err := st.RunCardWakePass(ctx, got26.PendingUntil.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
}
