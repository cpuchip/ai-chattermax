package store

import (
	"errors"
	"testing"
	"time"
)

func TestSpokenHumanPassesInPeopleOnlyRoom(t *testing.T) {
	st, ctx := testStore(t)

	alice, err := st.UpsertUserBySubject(ctx, uniq("spk-po-a"), "Alice", "", "")
	if err != nil {
		t.Fatal(err)
	}
	sv, err := st.CreateServer(ctx, uniq("spk-po-sv"), "Spoken People Only", alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	room, err := st.CreateRoom(ctx, sv.ID, uniq("spk-po-rm"), "chat", "public", "", alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	on := true
	if _, _, err := st.UpdateRoomWork(ctx, room.ID, RoomWorkPatch{
		ActorUserID: alice.ID,
		PeopleOnly:  &on,
	}, time.Now().UTC()); err != nil {
		t.Fatalf("enable people_only: %v", err)
	}

	root, err := st.InsertRoomUserMessageInThreadSpoken(ctx, room.ID, alice.ID, "spoken in people-only room", nil, nil, true)
	if err != nil {
		t.Fatalf("human spoken room message must pass in people-only room: %v", err)
	}
	if !root.Spoken {
		t.Fatalf("expected root spoken=true, got false")
	}

	reply, err := st.InsertRoomUserMessageInThreadSpoken(ctx, room.ID, alice.ID, "spoken thread reply", &root.ID, &root.ID, true)
	if err != nil {
		t.Fatalf("human spoken thread reply must pass in people-only room: %v", err)
	}
	if !reply.Spoken || reply.ThreadRootID != root.ID {
		t.Fatalf("expected spoken thread reply with root %s, got spoken=%v root=%q", root.ID, reply.Spoken, reply.ThreadRootID)
	}

	msgs, err := st.ListRoomMessages(ctx, room.ID, 10)
	if err != nil {
		t.Fatal(err)
	}
	var sawRoot, sawReply bool
	for _, m := range msgs {
		if m.ID == root.ID && m.Spoken {
			sawRoot = true
		}
		if m.ID == reply.ID && m.Spoken {
			sawReply = true
		}
	}
	if !sawRoot || !sawReply {
		t.Fatalf("reloaded messages missing spoken=true: sawRoot=%v sawReply=%v", sawRoot, sawReply)
	}
}

func TestPersonaWriteBlockedInPeopleOnlyAndRestrictedRoom(t *testing.T) {
	st, ctx := testStore(t)

	alice, err := st.UpsertUserBySubject(ctx, uniq("spk-blk-a"), "Alice", "", "")
	if err != nil {
		t.Fatal(err)
	}
	sv, err := st.CreateServer(ctx, uniq("spk-blk-sv"), "Spoken Agent Block", alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	room, err := st.CreateRoom(ctx, sv.ID, uniq("spk-blk-rm"), "chat", "public", "", alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	cora, err := st.CreatePersona(ctx, sv.ID, alice.ID, uniq("spk-blk-c"), "Cora", "", "host")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.GrantPersonaRoom(ctx, cora.ID, room.ID, alice.ID); err != nil {
		t.Fatal(err)
	}
	seed, err := st.InsertRoomUserMessage(ctx, room.ID, alice.ID, "seed")
	if err != nil {
		t.Fatal(err)
	}

	on := true
	if _, _, err := st.UpdateRoomWork(ctx, room.ID, RoomWorkPatch{
		ActorUserID: alice.ID,
		PeopleOnly:  &on,
	}, time.Now().UTC()); err != nil {
		t.Fatalf("enable people_only: %v", err)
	}

	if _, err := st.InsertRoomPersonaMessage(ctx, room.ID, cora.ID, nil, "agent blocked"); !errors.Is(err, ErrPeopleOnlyRoom) {
		t.Fatalf("persona room message in people-only room: got %v, want ErrPeopleOnlyRoom", err)
	}
	if _, err := st.InsertRoomPersonaMessageInThread(ctx, room.ID, cora.ID, nil, &seed.ID, &seed.ID, "agent thread blocked"); !errors.Is(err, ErrPeopleOnlyRoom) {
		t.Fatalf("persona thread message in people-only room: got %v, want ErrPeopleOnlyRoom", err)
	}
	if _, err := st.insertRoomMessage(ctx, room.ID, nil, &cora.ID, nil, nil, nil, "agent spoken blocked", true); !errors.Is(err, ErrPeopleOnlyRoom) {
		t.Fatalf("persona spoken insertRoomMessage in people-only room: got %v, want ErrPeopleOnlyRoom", err)
	}

	off := false
	if _, _, err := st.UpdateRoomWork(ctx, room.ID, RoomWorkPatch{
		ActorUserID: alice.ID,
		PeopleOnly:  &off,
	}, time.Now().UTC()); err != nil {
		t.Fatalf("disable people_only: %v", err)
	}

	readMode := "read"
	if _, err := st.UpdatePersonaRoomGrant(ctx, RoomGrantPatch{
		PersonaID:   cora.ID,
		RoomID:      room.ID,
		ActorUserID:  alice.ID,
		ActorName:    "Alice",
		ActorIsAdmin: true,
		WriteMode:    &readMode,
	}); err != nil {
		t.Fatalf("set read mode: %v", err)
	}
	if _, err := st.InsertRoomPersonaMessage(ctx, room.ID, cora.ID, nil, "agent read-only blocked"); !errors.Is(err, ErrPersonaReadOnly) {
		t.Fatalf("persona write in read-only grant: got %v, want ErrPersonaReadOnly", err)
	}

	reactMode := "react"
	if _, err := st.UpdatePersonaRoomGrant(ctx, RoomGrantPatch{
		PersonaID:   cora.ID,
		RoomID:      room.ID,
		ActorUserID:  alice.ID,
		ActorName:    "Alice",
		ActorIsAdmin: true,
		WriteMode:    &reactMode,
	}); err != nil {
		t.Fatalf("set react mode: %v", err)
	}
	if _, err := st.InsertRoomPersonaMessage(ctx, room.ID, cora.ID, nil, "agent react-only blocked"); !errors.Is(err, ErrPersonaReactOnly) {
		t.Fatalf("persona write in react-only grant: got %v, want ErrPersonaReactOnly", err)
	}

	// Verify none of the blocked agent writes were stored.
	msgs, err := st.ListRoomMessages(ctx, room.ID, 20)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range msgs {
		if m.SenderKind == "persona" {
			t.Fatalf("blocked persona message unexpectedly persisted: %+v", m)
		}
	}
}
