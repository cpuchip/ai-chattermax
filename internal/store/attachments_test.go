package store

import (
	"errors"
	"testing"
	"time"
)

// uploader is a person with a room to put files into.
func uploader(t *testing.T) (s *Store, put func(AttachmentReserveLimits) (string, error), exec func(string, ...any)) {
	t.Helper()
	s, ctx := testStore(t)
	u, err := s.UpsertUserBySubject(ctx, uniq("upl"), "Uploader", "", "")
	if err != nil {
		t.Fatal(err)
	}
	sv, err := s.CreateServer(ctx, uniq("upl"), "Uploads", u.ID)
	if err != nil {
		t.Fatal(err)
	}
	room, err := s.CreateRoom(ctx, sv.ID, uniq("room"), "Room", "public", "", u.ID)
	if err != nil {
		t.Fatal(err)
	}
	put = func(l AttachmentReserveLimits) (string, error) {
		a, err := s.ReservePendingAttachment(ctx, PendingAttachmentInput{
			RoomID: room.ID, UploaderUserID: &u.ID, Kind: "file", Name: "a.txt", MIME: "text/plain", SizeBytes: 10, StorageKey: uniq("f"),
		}, l)
		return a.ID, err
	}
	exec = func(q string, args ...any) {
		t.Helper()
		if _, err := s.pool.Exec(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	return s, put, exec
}

// Uploading and removing in turns must not go on for ever; only the space of a
// removed file is free again.
func TestHourlyLimitCountsRemovedFiles(t *testing.T) {
	s, put, exec := uploader(t)
	ctx := t.Context()
	limits := AttachmentReserveLimits{UserHourlyLimit: 3, UserQuotaBytes: 10}
	var last string
	for i := range 3 {
		id, err := put(limits)
		if err != nil {
			t.Fatalf("file %d: %v (the one before is removed, so there is room)", i+1, err)
		}
		if _, err := s.MarkAttachmentRemoved(ctx, id); err != nil {
			t.Fatal(err)
		}
		last = id
	}
	if _, err := put(limits); !errors.Is(err, ErrHourlyLimitReached) {
		t.Fatalf("a fourth file after three removed ones: got %v, want the hourly limit", err)
	}
	att, err := s.GetAttachment(ctx, last)
	if err != nil {
		t.Fatal(err)
	}
	bytes, count, _, err := s.AttachmentUsageTotals(ctx, att.UploaderUserID, nil, time.Now().Add(-time.Hour))
	if err != nil || bytes != 0 || count != 3 {
		t.Fatalf("usage: %d bytes, %d files (%v), want 0 bytes, 3 files", bytes, count, err)
	}
	exec(`UPDATE message_attachments SET created_at = now() - interval '61 minutes' WHERE uploader_user_id = $1`, *att.UploaderUserID)
	if _, err := put(limits); err != nil {
		t.Fatalf("an hour later: %v", err)
	}
}

// Files removed before they were sent keep their row. They must not fill the
// sweeper's list, or it never gets to the files that still lie in the store.
func TestSweepSkipsWhatIsAlreadyGone(t *testing.T) {
	s, put, exec := uploader(t)
	ctx := t.Context()
	first, err := put(AttachmentReserveLimits{})
	if err != nil {
		t.Fatal(err)
	}
	exec(`INSERT INTO message_attachments (room_id, uploader_user_id, kind, name, mime, size_bytes, storage_key, thumb_key, thumb_mime, sha256, created_at, removed_at)
		SELECT room_id, uploader_user_id, kind, name, mime, size_bytes, '', '', '', '', now() - interval '9 days', now() - interval '9 days'
		FROM message_attachments, generate_series(1, 200) WHERE id = $1`, first)
	exec(`UPDATE message_attachments SET created_at = now() - interval '2 hours' WHERE id = $1`, first)
	list, err := s.SweepExpiredPendingAttachments(ctx, time.Now().Add(-time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range list {
		if a.ID == first {
			return
		}
	}
	t.Fatalf("an unsent file is missing from the sweeper's list of %d", len(list))
}
