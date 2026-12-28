package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/cpuchip/ai-chattermax/internal/giphy"
	"github.com/jackc/pgx/v5"
)

// ErrAttachmentNotFound is returned when an attachment ID does not exist.
var ErrAttachmentNotFound = errors.New("attachment not found")

func populateAttachmentURLs(a *Attachment, thumbKey string) {
	if a.RemovedAt != nil {
		a.URL = ""
		a.ThumbURL = ""
		a.Name = ""
		a.MIME = ""
		a.Size = 0
		return
	}
	if a.Kind == "image" || a.Kind == "file" {
		a.URL = "/api/files/" + a.ID
		if thumbKey != "" {
			a.ThumbURL = "/api/files/" + a.ID + "/thumb"
		}
	}
}

// CreatePendingAttachment inserts an uploaded, not-yet-bound attachment row.
func (s *Store) CreatePendingAttachment(ctx context.Context, in PendingAttachmentInput) (Attachment, error) {
	var a Attachment
	var thumbKey string
	err := s.pool.QueryRow(ctx, `
		INSERT INTO message_attachments (
			room_id, uploader_user_id, uploader_persona_id,
			kind, name, mime, size_bytes, storage_key, thumb_key, thumb_mime, sha256, width, height
		) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13)
		RETURNING id::text, kind, name, mime, size_bytes, thumb_key, width, height, removed_at
	`,
		in.RoomID, in.UploaderUserID, in.UploaderPersonaID,
		in.Kind, in.Name, in.MIME, in.SizeBytes, in.StorageKey, in.ThumbKey, in.ThumbMIME, in.SHA256, in.Width, in.Height,
	).Scan(&a.ID, &a.Kind, &a.Name, &a.MIME, &a.Size, &thumbKey, &a.Width, &a.Height, &a.RemovedAt)
	if err != nil {
		return Attachment{}, fmt.Errorf("insert pending attachment: %w", err)
	}
	populateAttachmentURLs(&a, thumbKey)
	return a, nil
}

// BindAttachmentsToMessage binds pending attachments uploaded by the same
// sender in the same room to messageID and returns them in order.
func (s *Store) BindAttachmentsToMessage(ctx context.Context, roomID, messageID string, uploaderUserID, uploaderPersonaID *string, ids []string) ([]Attachment, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	rows, err := s.pool.Query(ctx, `
		UPDATE message_attachments
		SET message_id = $1
		WHERE id = ANY($2::uuid[])
		  AND room_id = $3
		  AND message_id IS NULL
		  AND removed_at IS NULL
		  AND (
		      ($4::uuid IS NOT NULL AND uploader_user_id = $4::uuid) OR
		      ($5::uuid IS NOT NULL AND uploader_persona_id = $5::uuid)
		  )
		RETURNING id::text, kind, name, mime, size_bytes, thumb_key, width, height, removed_at, provider, external_id, title
	`, messageID, ids, roomID, uploaderUserID, uploaderPersonaID)
	if err != nil {
		return nil, fmt.Errorf("bind attachments: %w", err)
	}
	defer rows.Close()
	byID := make(map[string]Attachment, len(ids))
	for rows.Next() {
		var a Attachment
		var thumbKey string
		if err := rows.Scan(&a.ID, &a.Kind, &a.Name, &a.MIME, &a.Size, &thumbKey, &a.Width, &a.Height, &a.RemovedAt, &a.Provider, &a.ExternalID, &a.Title); err != nil {
			return nil, err
		}
		populateAttachmentURLs(&a, thumbKey)
		byID[a.ID] = a
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := make([]Attachment, 0, len(byID))
	for _, id := range ids {
		if a, ok := byID[id]; ok {
			out = append(out, a)
		}
	}
	return out, nil
}

// InsertGIFAttachments persists external GIF references (provider, GIPHY id,
// and optional cleaned sender description) bound to messageID. Media URLs and
// storage keys are never stored.
func (s *Store) InsertGIFAttachments(ctx context.Context, roomID, messageID string, uploaderUserID, uploaderPersonaID *string, gifs []giphy.GIF) ([]Attachment, error) {
	if len(gifs) == 0 {
		return nil, nil
	}
	out := make([]Attachment, 0, len(gifs))
	for _, raw := range gifs {
		g, err := giphy.ValidateGIF(raw)
		if err != nil {
			return nil, fmt.Errorf("invalid gif attachment: %w", err)
		}
		var a Attachment
		err = s.pool.QueryRow(ctx, `
			INSERT INTO message_attachments (
				room_id, message_id, uploader_user_id, uploader_persona_id,
				kind, provider, external_id, title
			) VALUES ($1, $2, $3, $4, 'gif', $5, $6, $7)
			RETURNING id::text, kind, provider, external_id, title, removed_at
		`, roomID, messageID, uploaderUserID, uploaderPersonaID, g.Provider, g.ExternalID, g.Title).
			Scan(&a.ID, &a.Kind, &a.Provider, &a.ExternalID, &a.Title, &a.RemovedAt)
		if err != nil {
			return nil, fmt.Errorf("insert gif attachment: %w", err)
		}
		out = append(out, a)
	}
	return out, nil
}

// GetAttachment fetches a stored attachment with its server-side storage keys.
func (s *Store) GetAttachment(ctx context.Context, id string) (StoredAttachment, error) {
	var sa StoredAttachment
	err := s.pool.QueryRow(ctx, `
		SELECT id::text, room_id::text, message_id::text, uploader_user_id::text, uploader_persona_id::text,
		       kind, name, mime, size_bytes, storage_key, thumb_key, thumb_mime, sha256,
		       width, height, provider, external_id, title, created_at, removed_at
		FROM message_attachments
		WHERE id = $1
	`, id).Scan(
		&sa.ID, &sa.RoomID, &sa.MessageID, &sa.UploaderUserID, &sa.UploaderPersonaID,
		&sa.Kind, &sa.Name, &sa.MIME, &sa.Size, &sa.StorageKey, &sa.ThumbKey, &sa.ThumbMIME, &sa.SHA256,
		&sa.Width, &sa.Height, &sa.Provider, &sa.ExternalID, &sa.Title, &sa.CreatedAt, &sa.RemovedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return StoredAttachment{}, ErrAttachmentNotFound
	}
	if err != nil {
		return StoredAttachment{}, err
	}
	populateAttachmentURLs(&sa.Attachment, sa.ThumbKey)
	return sa, nil
}

// MarkAttachmentRemoved marks an attachment removed and clears its storage key
// references in DB while returning the previous keys so the caller deletes them.
func (s *Store) MarkAttachmentRemoved(ctx context.Context, id string) (StoredAttachment, error) {
	prev, err := s.GetAttachment(ctx, id)
	if err != nil {
		return StoredAttachment{}, err
	}
	if prev.RemovedAt != nil {
		return prev, nil
	}
	var removedAt time.Time
	err = s.pool.QueryRow(ctx, `
		UPDATE message_attachments
		SET removed_at = now(), storage_key = '', thumb_key = ''
		WHERE id = $1
		RETURNING removed_at
	`, id).Scan(&removedAt)
	if err != nil {
		return StoredAttachment{}, err
	}
	prev.RemovedAt = &removedAt
	prev.Attachment.RemovedAt = &removedAt
	return prev, nil
}

// CanUserRemoveAttachment reports whether userID is the uploader or the owner
// of the server containing the attachment's room.
func (s *Store) CanUserRemoveAttachment(ctx context.Context, userID string, att StoredAttachment) (bool, error) {
	if att.UploaderUserID != nil && *att.UploaderUserID == userID {
		return true, nil
	}
	var ownerID string
	err := s.pool.QueryRow(ctx, `
		SELECT sv.owner_user_id::text
		FROM rooms r
		JOIN servers sv ON sv.id = r.server_id
		WHERE r.id = $1
	`, att.RoomID).Scan(&ownerID)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return ownerID == userID, nil
}

// CanUserAccessRoom reports whether userID is a member of the room's server.
func (s *Store) CanUserAccessRoom(ctx context.Context, userID, roomID string) (bool, error) {
	var ok bool
	err := s.pool.QueryRow(ctx, `
		SELECT EXISTS(
			SELECT 1
			FROM rooms r
			JOIN server_members sm ON sm.server_id = r.server_id
			WHERE r.id = $1 AND sm.user_id = $2
		)
	`, roomID, userID).Scan(&ok)
	return ok, err
}

// AttachmentUsageTotals returns active bytes for the uploader, uploader's upload
// count since the given timestamp, and total active bytes across the server.
func (s *Store) AttachmentUsageTotals(ctx context.Context, uploaderUserID, uploaderPersonaID *string, since time.Time) (userBytes int64, userHourlyCount int, serverBytes int64, err error) {
	err = s.pool.QueryRow(ctx, `
		SELECT
			COALESCE(SUM(CASE
				WHEN ($1::uuid IS NOT NULL AND uploader_user_id = $1::uuid)
				  OR ($2::uuid IS NOT NULL AND uploader_persona_id = $2::uuid)
				THEN size_bytes ELSE 0 END), 0),
			COALESCE(COUNT(*) FILTER (WHERE created_at >= $3 AND (
				($1::uuid IS NOT NULL AND uploader_user_id = $1::uuid)
				OR ($2::uuid IS NOT NULL AND uploader_persona_id = $2::uuid)
			)), 0),
			COALESCE(SUM(size_bytes), 0)
		FROM message_attachments
		WHERE removed_at IS NULL AND kind IN ('image', 'file')
	`, uploaderUserID, uploaderPersonaID, since).Scan(&userBytes, &userHourlyCount, &serverBytes)
	return
}

// SweepExpiredPendingAttachments deletes unattached uploads older than olderThan
// and returns their storage keys so the caller can delete them from FileStore.
func (s *Store) SweepExpiredPendingAttachments(ctx context.Context, olderThan time.Time) ([]StoredAttachment, error) {
	rows, err := s.pool.Query(ctx, `
		DELETE FROM message_attachments
		WHERE message_id IS NULL AND removed_at IS NULL AND created_at < $1
		RETURNING id::text, storage_key, thumb_key
	`, olderThan)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []StoredAttachment
	for rows.Next() {
		var sa StoredAttachment
		if err := rows.Scan(&sa.ID, &sa.StorageKey, &sa.ThumbKey); err != nil {
			return nil, err
		}
		out = append(out, sa)
	}
	return out, rows.Err()
}

// attachAttachments batch-loads attachments onto a slice of messages.
func (s *Store) attachAttachments(ctx context.Context, msgs []Message) error {
	if len(msgs) == 0 {
		return nil
	}
	ids := make([]string, len(msgs))
	idx := make(map[string]int, len(msgs))
	for i, m := range msgs {
		ids[i] = m.ID
		idx[m.ID] = i
	}
	rows, err := s.pool.Query(ctx, `
		SELECT id::text, message_id::text, kind, name, mime, size_bytes, thumb_key, width, height, removed_at, provider, external_id, title
		FROM message_attachments
		WHERE message_id = ANY($1::uuid[])
		ORDER BY created_at ASC
	`, ids)
	if err != nil {
		return fmt.Errorf("load attachments: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var a Attachment
		var msgID, thumbKey string
		if err := rows.Scan(&a.ID, &msgID, &a.Kind, &a.Name, &a.MIME, &a.Size, &thumbKey, &a.Width, &a.Height, &a.RemovedAt, &a.Provider, &a.ExternalID, &a.Title); err != nil {
			return err
		}
		populateAttachmentURLs(&a, thumbKey)
		if pos, ok := idx[msgID]; ok {
			msgs[pos].Attachments = append(msgs[pos].Attachments, a)
		}
	}
	return rows.Err()
}
