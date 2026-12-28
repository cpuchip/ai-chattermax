package store

import (
	"errors"
	"sync"
	"testing"
	"time"
)

func TestMessageEditDeletePinsAndAround(t *testing.T) {
	st, ctx := testStore(t)

	owner, err := st.UpsertUserBySubject(ctx, uniq("dev:owner"), "Owner", "", "")
	if err != nil {
		t.Fatalf("owner: %v", err)
	}
	alice, err := st.UpsertUserBySubject(ctx, uniq("dev:alice"), "Alice", "", "")
	if err != nil {
		t.Fatalf("alice: %v", err)
	}
	bob, err := st.UpsertUserBySubject(ctx, uniq("dev:bob"), "Bob", "", "")
	if err != nil {
		t.Fatalf("bob: %v", err)
	}
	outsider, err := st.UpsertUserBySubject(ctx, uniq("dev:out"), "Outsider", "", "")
	if err != nil {
		t.Fatalf("outsider: %v", err)
	}

	sv, err := st.CreateServer(ctx, uniq("srv-msg-actions"), "Msg Actions Ship", owner.ID)
	if err != nil {
		t.Fatalf("server: %v", err)
	}
	if err := st.AddServerMember(ctx, sv.ID, alice.ID, "member"); err != nil {
		t.Fatalf("add alice: %v", err)
	}
	if err := st.AddServerMember(ctx, sv.ID, bob.ID, "member"); err != nil {
		t.Fatalf("add bob: %v", err)
	}
	pubRoom, err := st.CreateRoom(ctx, sv.ID, uniq("pub"), "general", "public", "", owner.ID)
	if err != nil {
		t.Fatalf("pub room: %v", err)
	}
	privRoom, err := st.CreateRoom(ctx, sv.ID, uniq("priv"), "secret", "private", "", owner.ID)
	if err != nil {
		t.Fatalf("priv room: %v", err)
	}
	_ = st.AddRoomMember(ctx, privRoom.ID, owner.ID, "moderator")
	_ = st.AddRoomMember(ctx, privRoom.ID, alice.ID, "member")

	persona, err := st.CreatePersona(ctx, sv.ID, owner.ID, uniq("bot"), "Quill", "", "bot")
	if err != nil {
		t.Fatalf("persona: %v", err)
	}
	if err := st.GrantPersonaRoom(ctx, persona.ID, pubRoom.ID, owner.ID); err != nil {
		t.Fatalf("grant persona: %v", err)
	}

	// 1. Author edits own message; old text gone from DB + search; non-author & outsider blocked.
	msg1, err := st.InsertRoomUserMessage(ctx, pubRoom.ID, alice.ID, "original alpha zebra")
	if err != nil {
		t.Fatalf("insert msg1: %v", err)
	}
	if _, err := st.EditRoomMessageByUser(ctx, pubRoom.ID, msg1.ID, bob.ID, "hijack"); !errors.Is(err, ErrMessageForbidden) {
		t.Fatalf("expected ErrMessageForbidden for non-author edit, got %v", err)
	}
	if _, err := st.EditRoomMessageByUser(ctx, pubRoom.ID, msg1.ID, outsider.ID, "outsider"); !errors.Is(err, ErrMessageNotFound) {
		t.Fatalf("expected ErrMessageNotFound for outsider edit, got %v", err)
	}
	if _, err := st.EditRoomMessageByUser(ctx, pubRoom.ID, "not-a-uuid", alice.ID, "bad"); !errors.Is(err, ErrMessageNotFound) {
		t.Fatalf("expected ErrMessageNotFound for bad uuid, got %v", err)
	}
	editRes, err := st.EditRoomMessageByUser(ctx, pubRoom.ID, msg1.ID, alice.ID, "updated beta giraffe")
	if err != nil {
		t.Fatalf("alice edit: %v", err)
	}
	if editRes.Message.Body != "updated beta giraffe" || editRes.Message.EditedAt == nil || editRes.Message.ChangeSeq <= 0 {
		t.Fatalf("unexpected edit result: %+v", editRes.Message)
	}
	if editRes.PrevBody != "original alpha zebra" {
		t.Fatalf("expected PrevBody captured in memory, got %q", editRes.PrevBody)
	}
	// Old text must not match search; new text must match.
	oldHits, err := st.SearchRoomMessages(ctx, pubRoom.ID, "zebra", 10)
	if err != nil || len(oldHits) != 0 {
		t.Fatalf("expected 0 search hits for old text, got %d err=%v", len(oldHits), err)
	}
	newHits, err := st.SearchRoomMessages(ctx, pubRoom.ID, "giraffe", 10)
	if err != nil || len(newHits) != 1 || newHits[0].ID != msg1.ID {
		t.Fatalf("expected 1 search hit for new text, got %d err=%v", len(newHits), err)
	}

	// 2. System message (cards' server message) CANNOT be edited even by owner or persona.
	sysMsg, err := st.InsertRoomUserMessage(ctx, pubRoom.ID, owner.ID, "Card answered")
	if err != nil {
		t.Fatalf("insert sysMsg: %v", err)
	}
	if _, err := st.pool.Exec(ctx, `UPDATE messages SET sender_system = true WHERE id = $1`, sysMsg.ID); err != nil {
		t.Fatalf("mark sender_system: %v", err)
	}
	if _, err := st.EditRoomMessageByUser(ctx, pubRoom.ID, sysMsg.ID, owner.ID, "tamper"); !errors.Is(err, ErrSystemMessageLocked) {
		t.Fatalf("expected ErrSystemMessageLocked, got %v", err)
	}

	// 3. Member who leaves a private room can no longer edit their old message there.
	privMsg, err := st.InsertRoomUserMessage(ctx, privRoom.ID, alice.ID, "private secret")
	if err != nil {
		t.Fatalf("insert privMsg: %v", err)
	}
	if _, err := st.pool.Exec(ctx, `DELETE FROM room_members WHERE room_id = $1 AND user_id = $2`, privRoom.ID, alice.ID); err != nil {
		t.Fatalf("remove alice from privRoom: %v", err)
	}
	if _, err := st.EditRoomMessageByUser(ctx, privRoom.ID, privMsg.ID, alice.ID, "after leaving"); !errors.Is(err, ErrMessageNotFound) {
		t.Fatalf("expected ErrMessageNotFound after leaving private room, got %v", err)
	}

	// 4. Picture attachment + picture notes (by author AND by Bob) + reply quote + mention notification + pin:
	//    editing the picture-note message updates picture_notes.body;
	//    deleting the picture message empties body, removes attachment, deletes all picture notes, clears quote & alert snippet, removes pin, and hides from search & by-num.
	att, err := st.CreatePendingAttachment(ctx, PendingAttachmentInput{
		RoomID:         pubRoom.ID,
		UploaderUserID: &alice.ID,
		Kind:           "image",
		Name:           "blueprint.png",
		MIME:           "image/png",
		SizeBytes:      1024,
		StorageKey:     "k/main",
		ThumbKey:       "k/thumb",
		SHA256:         "deadbeef",
		Width:          100,
		Height:         100,
	})
	if err != nil {
		t.Fatalf("pending att: %v", err)
	}
	picMsg, err := st.InsertRoomMessageWithAttachments(ctx, pubRoom.ID, &alice.ID, nil, nil, "check @Bob blueprint unicorn", []string{att.ID}, nil)
	if err != nil {
		t.Fatalf("picMsg: %v", err)
	}
	if _, _, err := st.CreateMentionNotification(ctx, bob.ID, picMsg.ID, pubRoom.ID); err != nil {
		t.Fatalf("mention notif: %v", err)
	}
	// Bob leaves a spot note on Alice's picture, and edits his own note reply.
	noteByBob, noteMsg, err := st.CreatePictureNoteForUser(ctx, bob.ID, bob.DisplayName, pubRoom.ID, att.ID, 40, 60, "warm lantern here")
	if err != nil {
		t.Fatalf("create note: %v", err)
	}
	noteEdit, err := st.EditRoomMessageByUser(ctx, pubRoom.ID, noteMsg.ID, bob.ID, "cooler lantern here")
	if err != nil {
		t.Fatalf("edit note reply: %v", err)
	}
	if noteEdit.UpdatedPictureNote == nil || noteEdit.UpdatedPictureNote.Body != "cooler lantern here" {
		t.Fatalf("expected picture_notes.body updated in same tx, got %+v", noteEdit.UpdatedPictureNote)
	}
	_, notesAfterEdit, err := st.ListPictureNotesForUser(ctx, alice.ID, pubRoom.ID, att.ID)
	if err != nil || len(notesAfterEdit) != 1 || notesAfterEdit[0].Body != "cooler lantern here" {
		t.Fatalf("expected updated note body, got %+v err=%v", notesAfterEdit, err)
	}
	// Bob replies to picMsg.
	replyToPic, err := st.InsertRoomUserMessageReply(ctx, pubRoom.ID, bob.ID, "looks nice", &picMsg.ID)
	if err != nil {
		t.Fatalf("replyToPic: %v", err)
	}
	// Pin picMsg.
	if _, err := st.PinMessage(ctx, pubRoom.ID, picMsg.ID, alice.ID); err != nil {
		t.Fatalf("pin picMsg: %v", err)
	}

	// Bob (non-author, non-owner) cannot delete picMsg.
	if _, err := st.DeleteRoomMessageByUser(ctx, pubRoom.ID, picMsg.ID, bob.ID); !errors.Is(err, ErrMessageForbidden) {
		t.Fatalf("expected ErrMessageForbidden for bob delete, got %v", err)
	}
	// Server owner CAN delete Alice's picMsg.
	delRes, err := st.DeleteRoomMessageByUser(ctx, pubRoom.ID, picMsg.ID, owner.ID)
	if err != nil {
		t.Fatalf("owner delete picMsg: %v", err)
	}
	if delRes.Message.Body != "" || delRes.Message.DeletedAt == nil || len(delRes.RemovedAttachments) != 1 {
		t.Fatalf("unexpected delete result: %+v", delRes)
	}
	if len(delRes.RemovedPictureNotes) != 1 || delRes.RemovedPictureNotes[0].NoteID != noteByBob.ID {
		t.Fatalf("expected Bob's picture note removed on picture message delete, got %+v", delRes.RemovedPictureNotes)
	}
	// Verify raw DB body is empty (for Release 12 rollback safety!).
	var rawBody string
	if err := st.pool.QueryRow(ctx, `SELECT body FROM messages WHERE id = $1`, picMsg.ID).Scan(&rawBody); err != nil || rawBody != "" {
		t.Fatalf("raw messages.body must be empty string on delete, got %q err=%v", rawBody, err)
	}
	// Verify picture_notes row AND its paired chat message body are empty in DB & search!
	var noteCount int
	if err := st.pool.QueryRow(ctx, `SELECT COUNT(*) FROM picture_notes WHERE attachment_id = $1`, att.ID).Scan(&noteCount); err != nil || noteCount != 0 {
		t.Fatalf("expected 0 picture_notes rows after picture message delete, got %d err=%v", noteCount, err)
	}
	if hits, err := st.SearchRoomMessages(ctx, pubRoom.ID, "lantern", 10); err != nil || len(hits) != 0 {
		t.Fatalf("expected 0 search hits for Bob's picture note on deleted picture, got %d err=%v", len(hits), err)
	}
	// Verify search returns 0 hits.
	if hits, err := st.SearchRoomMessages(ctx, pubRoom.ID, "unicorn", 10); err != nil || len(hits) != 0 {
		t.Fatalf("expected 0 search hits after delete, got %d err=%v", len(hits), err)
	}
	// Verify by-num returns empty body & nil attachments.
	byNum, err := st.GetMessageByNum(ctx, picMsg.Num)
	if err != nil || byNum.Body != "" || len(byNum.Attachments) != 0 || byNum.DeletedAt == nil {
		t.Fatalf("GetMessageByNum leaked deleted data: %+v err=%v", byNum, err)
	}
	// Verify reply quoting picMsg has empty quote & deleted=true.
	repLoaded, err := st.GetMessageByNum(ctx, replyToPic.Num)
	if err != nil || repLoaded.ReplyTo == nil || repLoaded.ReplyTo.Quote != "" || !repLoaded.ReplyTo.Deleted {
		t.Fatalf("reply quote leaked deleted text: %+v err=%v", repLoaded.ReplyTo, err)
	}
	// Verify notification snippet is empty.
	notifs, err := st.ListNotifications(ctx, bob.ID, 20)
	if err != nil {
		t.Fatalf("ListNotifications: %v", err)
	}
	for _, n := range notifs {
		if n.MessageID == picMsg.ID && n.Snippet != "" {
			t.Fatalf("notification leaked deleted snippet: %q", n.Snippet)
		}
	}
	// Verify pin was removed automatically.
	pins, err := st.ListRoomPins(ctx, pubRoom.ID)
	if err != nil || len(pins) != 0 {
		t.Fatalf("expected 0 pins after deleting pinned message, got %d err=%v", len(pins), err)
	}
	// Editing a deleted message must fail with ErrMessageDeleted.
	if _, err := st.EditRoomMessageByUser(ctx, pubRoom.ID, picMsg.ID, alice.ID, "revive"); !errors.Is(err, ErrMessageDeleted) {
		t.Fatalf("expected ErrMessageDeleted when editing deleted msg, got %v", err)
	}

	// 5. Concurrent edit + delete: delete ALWAYS wins.
	raceMsg, err := st.InsertRoomUserMessage(ctx, pubRoom.ID, alice.ID, "race start")
	if err != nil {
		t.Fatalf("raceMsg: %v", err)
	}
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		_, _ = st.EditRoomMessageByUser(ctx, pubRoom.ID, raceMsg.ID, alice.ID, "race edit")
	}()
	go func() {
		defer wg.Done()
		_, _ = st.DeleteRoomMessageByUser(ctx, pubRoom.ID, raceMsg.ID, alice.ID)
	}()
	wg.Wait()
	var raceBody string
	var raceDel *time.Time
	if err := st.pool.QueryRow(ctx, `SELECT body, deleted_at FROM messages WHERE id = $1`, raceMsg.ID).Scan(&raceBody, &raceDel); err != nil {
		t.Fatalf("scan raceMsg: %v", err)
	}
	if raceBody != "" || raceDel == nil {
		t.Fatalf("delete must always win over concurrent edit: body=%q deleted_at=%v", raceBody, raceDel)
	}

	// 6. Pins: max 25 per channel (enforced atomically), 26th fails, pinning deleted fails.
	if _, err := st.PinMessage(ctx, pubRoom.ID, picMsg.ID, alice.ID); !errors.Is(err, ErrMessageDeleted) {
		t.Fatalf("expected ErrMessageDeleted pinning deleted msg, got %v", err)
	}
	pinRoom, err := st.CreateRoom(ctx, sv.ID, uniq("pinroom"), "pins", "public", "", owner.ID)
	if err != nil {
		t.Fatalf("pinRoom: %v", err)
	}
	var pinMsgs []Message
	for i := 0; i < 28; i++ {
		m, err := st.InsertRoomUserMessage(ctx, pinRoom.ID, alice.ID, uniq("p"))
		if err != nil {
			t.Fatalf("insert pin msg %d: %v", i, err)
		}
		pinMsgs = append(pinMsgs, m)
	}
	// Race 28 concurrent pins -> strictly <= 25 succeed!
	var pinWG sync.WaitGroup
	for _, m := range pinMsgs {
		pinWG.Add(1)
		go func(mid string) {
			defer pinWG.Done()
			_, _ = st.PinMessage(ctx, pinRoom.ID, mid, alice.ID)
		}(m.ID)
	}
	pinWG.Wait()
	gotPins, err := st.ListRoomPins(ctx, pinRoom.ID)
	if err != nil || len(gotPins) != MaxPinsPerRoom {
		t.Fatalf("expected exactly %d pins after concurrent race, got %d err=%v", MaxPinsPerRoom, len(gotPins), err)
	}
	// One more unpinned message must fail with ErrPinLimitReached.
	extraPinMsg, err := st.InsertRoomUserMessage(ctx, pinRoom.ID, alice.ID, "26th")
	if err != nil {
		t.Fatalf("extraPinMsg: %v", err)
	}
	if _, err := st.PinMessage(ctx, pinRoom.ID, extraPinMsg.ID, alice.ID); !errors.Is(err, ErrPinLimitReached) {
		t.Fatalf("expected ErrPinLimitReached on 26th pin, got %v", err)
	}

	// 7. Permalink window outside last 50 & non-member identical ErrMessageNotFound.
	bigRoom, err := st.CreateRoom(ctx, sv.ID, uniq("bigroom"), "big", "public", "", owner.ID)
	if err != nil {
		t.Fatalf("bigRoom: %v", err)
	}
	var bigMsgs []Message
	for i := 0; i < 70; i++ {
		m, err := st.InsertRoomUserMessage(ctx, bigRoom.ID, alice.ID, uniq("line"))
		if err != nil {
			t.Fatalf("insert big msg %d: %v", i, err)
		}
		bigMsgs = append(bigMsgs, m)
	}
	target := bigMsgs[19] // 20th of 70 (outside last 50, with 19 older > halfWindow=15)
	around, err := st.ListRoomMessagesAround(ctx, alice.ID, bigRoom.ID, target.ID, 15)
	if err != nil {
		t.Fatalf("ListRoomMessagesAround: %v", err)
	}
	foundTarget := false
	for _, m := range around.Messages {
		if m.ID == target.ID {
			foundTarget = true
			break
		}
	}
	if !foundTarget || !around.HasOlder || !around.HasNewer {
		t.Fatalf("expected target in window with hasOlder & hasNewer: found=%v hasOlder=%v hasNewer=%v len=%d", foundTarget, around.HasOlder, around.HasNewer, len(around.Messages))
	}
	// Outsider, wrong room, nonexistent room, bad UUID all return ErrMessageNotFound.
	if _, err := st.ListRoomMessagesAround(ctx, outsider.ID, bigRoom.ID, target.ID, 15); !errors.Is(err, ErrMessageNotFound) {
		t.Fatalf("outsider must get ErrMessageNotFound, got %v", err)
	}
	if _, err := st.ListRoomMessagesAround(ctx, alice.ID, pubRoom.ID, target.ID, 15); !errors.Is(err, ErrMessageNotFound) {
		t.Fatalf("wrong room must get ErrMessageNotFound, got %v", err)
	}
	if _, err := st.ListRoomMessagesAround(ctx, alice.ID, "not-a-uuid", target.ID, 15); !errors.Is(err, ErrMessageNotFound) {
		t.Fatalf("bad uuid must get ErrMessageNotFound, got %v", err)
	}

	// 8. Persona edit & delete own message; revoked grant blocks edit.
	pMsg, err := st.InsertRoomPersonaMessage(ctx, pubRoom.ID, persona.ID, nil, "persona v1")
	if err != nil {
		t.Fatalf("insert persona msg: %v", err)
	}
	pEdit, err := st.EditMessageByPersona(ctx, pMsg.ID, persona.ID, "persona v2")
	if err != nil || pEdit.Message.Body != "persona v2" {
		t.Fatalf("persona edit: %+v err=%v", pEdit, err)
	}
	if _, err := st.EditMessageByPersona(ctx, msg1.ID, persona.ID, "steal"); !errors.Is(err, ErrMessageForbidden) {
		t.Fatalf("persona must not edit human msg, got %v", err)
	}
	if _, err := st.DeleteMessageByPersona(ctx, pMsg.ID, persona.ID); err != nil {
		t.Fatalf("persona delete own msg: %v", err)
	}

	// 9. Reconnect change cursor returns edited & deleted messages after seq 0.
	changes, err := st.ListChannelChangesAfterSeq(ctx, pubRoom.ID, "room", 0, 100)
	if err != nil || len(changes) < 3 {
		t.Fatalf("expected >=3 changed messages after seq 0, got %d err=%v", len(changes), err)
	}
}
