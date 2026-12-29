package store

import (
	"fmt"
	"testing"
	"time"
)

func TestTaskFaceRequiresSentMessage(t *testing.T) {
	st, ctx := testStore(t)

	suf := fmt.Sprintf("tf%d", time.Now().UnixNano())
	alice, err := st.UpsertUserBySubject(ctx, suf+"-alice", "Alice", suf+"-alice@example.test", "")
	if err != nil {
		t.Fatalf("alice: %v", err)
	}
	cora, err := st.UpsertUserBySubject(ctx, suf+"-cora", "Cora", suf+"-cora@example.test", "")
	if err != nil {
		t.Fatalf("cora: %v", err)
	}
	sv, err := st.CreateServer(ctx, suf+"-sv", "Barn", alice.ID)
	if err != nil {
		t.Fatalf("server: %v", err)
	}
	_ = st.AddServerMember(ctx, sv.ID, cora.ID, "member")
	room, err := st.CreateRoom(ctx, sv.ID, "general", "General", "public", "", alice.ID)
	if err != nil {
		t.Fatalf("room: %v", err)
	}

	// Pending (unsent) image uploaded by Alice.
	pendingAtt, err := st.CreatePendingAttachment(ctx, PendingAttachmentInput{
		RoomID:         room.ID,
		UploaderUserID: &alice.ID,
		Kind:           "image",
		Name:           "draft.png",
		MIME:           "image/png",
		SizeBytes:      100,
		StorageKey:     "k-pending-" + suf,
		SHA256:         "0000",
	})
	if err != nil {
		t.Fatalf("pending att: %v", err)
	}

	// Sent image uploaded and bound to a message by Alice.
	sentAtt, err := st.CreatePendingAttachment(ctx, PendingAttachmentInput{
		RoomID:         room.ID,
		UploaderUserID: &alice.ID,
		Kind:           "image",
		Name:           "sent.png",
		MIME:           "image/png",
		SizeBytes:      100,
		StorageKey:     "k-sent-" + suf,
		SHA256:         "1111",
	})
	if err != nil {
		t.Fatalf("sent att: %v", err)
	}
	if _, err := st.InsertRoomMessageWithAttachments(ctx, room.ID, &alice.ID, nil, nil, "Sent pic", []string{sentAtt.ID}, nil); err != nil {
		t.Fatalf("bind sent att: %v", err)
	}

	coraActor := UserTaskActor(cora)
	// Creating a task with an unsent pending upload must fail.
	if _, err := st.CreateTask(ctx, coraActor, CreateTaskInput{
		RoomID:           room.ID,
		Title:            "Pending face",
		FaceAttachmentID: pendingAtt.ID,
	}); err == nil {
		t.Errorf("CreateTask accepted pending (unsent) attachment as face, want error")
	}

	// Creating a task with a sent image succeeds.
	task, err := st.CreateTask(ctx, coraActor, CreateTaskInput{
		RoomID:           room.ID,
		Title:            "Sent face",
		FaceAttachmentID: sentAtt.ID,
	})
	if err != nil {
		t.Fatalf("CreateTask with sent attachment failed: %v", err)
	}

	// Updating task face to a pending attachment must also fail.
	if _, err := st.UpdateTaskFace(ctx, coraActor, task.ID, pendingAtt.ID, ""); err == nil {
		t.Errorf("UpdateTaskFace accepted pending (unsent) attachment as face, want error")
	}
}
