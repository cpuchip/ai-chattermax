package store

import (
	"fmt"
	"testing"
	"time"
)

func TestThreads_EndToEndStoreRules(t *testing.T) {
	s, ctx := testStore(t)
	suf := fmt.Sprintf("t653-%d", time.Now().UnixNano())

	alice, err := s.UpsertUserBySubject(ctx, "sub-alice-"+suf, "Alice "+suf, "alice-"+suf+"@example.com", "")
	if err != nil {
		t.Fatalf("alice: %v", err)
	}
	bob, err := s.UpsertUserBySubject(ctx, "sub-bob-"+suf, "Bob "+suf, "bob-"+suf+"@example.com", "")
	if err != nil {
		t.Fatalf("bob: %v", err)
	}
	charlie, err := s.UpsertUserBySubject(ctx, "sub-charlie-"+suf, "Charlie "+suf, "charlie-"+suf+"@example.com", "")
	if err != nil {
		t.Fatalf("charlie: %v", err)
	}
	sv, err := s.CreateServer(ctx, "sv-"+suf, "Threads Test "+suf, alice.ID)
	if err != nil {
		t.Fatalf("server: %v", err)
	}
	if err := s.AddServerMember(ctx, sv.ID, bob.ID, "member"); err != nil {
		t.Fatalf("join bob: %v", err)
	}
	if err := s.AddServerMember(ctx, sv.ID, charlie.ID, "member"); err != nil {
		t.Fatalf("join charlie: %v", err)
	}
	r1, err := s.CreateRoom(ctx, sv.ID, "r1-"+suf, "General", "public", "", alice.ID)
	if err != nil {
		t.Fatalf("room 1: %v", err)
	}
	r2, err := s.CreateRoom(ctx, sv.ID, "r2-"+suf, "Other", "public", "", alice.ID)
	if err != nil {
		t.Fatalf("room 2: %v", err)
	}

	// 1. Root message in r1
	root, err := s.InsertRoomUserMessage(ctx, r1.ID, alice.ID, "Let's discuss the launch")
	if err != nil {
		t.Fatalf("root: %v", err)
	}

	// 2. Explicit thread reply by Bob
	resolvedRoot, err := s.ResolveThreadRootInChannel(ctx, r1.ID, root.ID)
	if err != nil || resolvedRoot != root.ID {
		t.Fatalf("ResolveThreadRootInChannel(root) = %q, %v; want %q", resolvedRoot, err, root.ID)
	}
	rep1, err := s.InsertRoomUserMessageInThread(ctx, r1.ID, bob.ID, "First thread answer", &root.ID, &resolvedRoot)
	if err != nil {
		t.Fatalf("rep1: %v", err)
	}
	if rep1.ThreadRootID != root.ID {
		t.Fatalf("rep1.ThreadRootID = %q, want %q", rep1.ThreadRootID, root.ID)
	}
	if rep1.ReplyTo == nil || rep1.ReplyTo.ID != root.ID {
		t.Fatalf("rep1.ReplyTo = %+v, want root %q (old client compatibility)", rep1.ReplyTo, root.ID)
	}

	// 3. One level only: trying to thread under rep1 flattens to root
	flatRoot, err := s.ResolveThreadRootInChannel(ctx, r1.ID, rep1.ID)
	if err != nil || flatRoot != root.ID {
		t.Fatalf("ResolveThreadRootInChannel(rep1) = %q, %v; want %q (one level only)", flatRoot, err, root.ID)
	}

	// 4. Older client compatibility (lepton point 1): replying to rep1 with NO threadRootID
	// still resolves rep1's thread_root_id via ResolveReplyThreadRootInChannel.
	inheritedRoot, err := s.ThreadRootForMessageInChannel(ctx, r1.ID, rep1.ID)
	if err != nil || inheritedRoot != root.ID {
		t.Fatalf("ThreadRootForMessageInChannel(rep1) = %q, %v; want %q", inheritedRoot, err, root.ID)
	}
	rep2, err := s.InsertRoomUserMessageInThread(ctx, r1.ID, charlie.ID, "Second thread answer", &rep1.ID, &inheritedRoot)
	if err != nil {
		t.Fatalf("rep2: %v", err)
	}

	// 5. Cross-room attempt refused
	if _, err := s.ResolveThreadRootInChannel(ctx, r2.ID, root.ID); err == nil {
		t.Fatalf("expected error resolving r1 root in r2")
	}

	// 6. Top-level listing hides thread replies and attaches live ThreadSummary
	top, err := s.ListRoomMessagesTopLevel(ctx, r1.ID, 50)
	if err != nil {
		t.Fatalf("ListRoomMessagesTopLevel: %v", err)
	}
	if len(top) != 1 || top[0].ID != root.ID {
		t.Fatalf("ListRoomMessagesTopLevel returned %d msgs, want 1 root", len(top))
	}
	if top[0].Thread == nil || top[0].Thread.Count != 2 || top[0].Thread.LastSender != charlie.DisplayName {
		t.Fatalf("root.Thread = %+v, want count=2 last=%q", top[0].Thread, charlie.DisplayName)
	}

	// 7. Old client listing (ListRoomMessages) returns ALL 3 messages as replies
	flat, err := s.ListRoomMessages(ctx, r1.ID, 50)
	if err != nil {
		t.Fatalf("ListRoomMessages: %v", err)
	}
	if len(flat) != 3 {
		t.Fatalf("old-client ListRoomMessages returned %d msgs, want 3", len(flat))
	}

	// 8. Thread participants: Alice, Bob, Charlie; remove Charlie from server -> only Alice & Bob
	if _, err := s.pool.Exec(ctx, `DELETE FROM server_members WHERE server_id = $1 AND user_id = $2`, sv.ID, charlie.ID); err != nil {
		t.Fatalf("remove charlie: %v", err)
	}
	participants, err := s.ThreadParticipantUserIDs(ctx, r1.ID, root.ID, bob.ID)
	if err != nil {
		t.Fatalf("ThreadParticipantUserIDs: %v", err)
	}
	if len(participants) != 1 || participants[0] != alice.ID {
		t.Fatalf("participants excluding bob (after charlie left) = %v, want [%s]", participants, alice.ID)
	}

	// 9. T652 + T653 real delete pair (lepton point 6):
	// Deleting rep2 via T652's DeleteRoomMessageByUser lowers count to 1 and updates lastSender to Bob!
	if _, err := s.DeleteRoomMessageByUser(ctx, r1.ID, rep2.ID, alice.ID); err != nil {
		t.Fatalf("DeleteRoomMessageByUser(rep2): %v", err)
	}
	topAfterDel, err := s.ListRoomMessagesTopLevel(ctx, r1.ID, 50)
	if err != nil {
		t.Fatalf("ListRoomMessagesTopLevel after delete: %v", err)
	}
	if topAfterDel[0].Thread == nil || topAfterDel[0].Thread.Count != 1 || topAfterDel[0].Thread.LastSender != bob.DisplayName {
		t.Fatalf("after deleting rep2: Thread = %+v, want count=1 last=%q", topAfterDel[0].Thread, bob.DisplayName)
	}

	// Deleting root via T652's DeleteRoomMessageByUser leaves the short line and keeps thread readable below it!
	if _, err := s.DeleteRoomMessageByUser(ctx, r1.ID, root.ID, alice.ID); err != nil {
		t.Fatalf("DeleteRoomMessageByUser(root): %v", err)
	}
	gotRoot, replies, total, err := s.ListThreadMessages(ctx, r1.ID, root.ID, 50)
	if err != nil {
		t.Fatalf("ListThreadMessages after root delete: %v", err)
	}
	if gotRoot.ID != root.ID || gotRoot.DeletedAt == nil || gotRoot.Body != "" || total != 1 || len(replies) != 1 || replies[0].ID != rep1.ID {
		t.Fatalf("ListThreadMessages = root:%s deleted:%v body:%q total:%d replies:%d, want deleted root + 1 live reply", gotRoot.ID, gotRoot.DeletedAt, gotRoot.Body, total, len(replies))
	}

	// 10. Private room bell isolation: user removed from room_members (while still in server_members)
	// must NOT receive thread notifications.
	priv, err := s.CreateRoom(ctx, sv.ID, "priv-"+suf, "Private", "private", "", alice.ID)
	if err != nil {
		t.Fatalf("private room: %v", err)
	}
	if _, err := s.pool.Exec(ctx, `INSERT INTO room_members (room_id, user_id) VALUES ($1, $2) ON CONFLICT DO NOTHING`, priv.ID, bob.ID); err != nil {
		t.Fatalf("add bob to private room: %v", err)
	}
	pRoot, err := s.InsertRoomUserMessage(ctx, priv.ID, alice.ID, "Private root")
	if err != nil {
		t.Fatalf("pRoot: %v", err)
	}
	if _, err := s.InsertRoomUserMessageInThread(ctx, priv.ID, bob.ID, "Bob in private thread", &pRoot.ID, &pRoot.ID); err != nil {
		t.Fatalf("bob priv reply: %v", err)
	}
	// Remove Bob from private room_members (still in server_members!)
	if _, err := s.pool.Exec(ctx, `DELETE FROM room_members WHERE room_id = $1 AND user_id = $2`, priv.ID, bob.ID); err != nil {
		t.Fatalf("remove bob from room_members: %v", err)
	}
	privParticipants, err := s.ThreadParticipantUserIDs(ctx, priv.ID, pRoot.ID, alice.ID)
	if err != nil {
		t.Fatalf("ThreadParticipantUserIDs(private): %v", err)
	}
	if len(privParticipants) != 0 {
		t.Fatalf("removed private-room member Bob must not get thread bells; got %v", privParticipants)
	}
}
