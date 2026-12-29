package store

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"time"

	"github.com/cpuchip/ai-chattermax/internal/giphy"
	"github.com/jackc/pgx/v5"
)

var (
	// ErrAttachmentNotFound is returned when an attachment ID does not exist or is malformed.
	ErrAttachmentNotFound = errors.New("attachment not found")
	// ErrHourlyLimitReached is returned when a sender exceeds the hourly upload cap.
	ErrHourlyLimitReached = errors.New("hourly upload limit reached")
	// ErrUserQuotaReached is returned when a sender exceeds their storage quota.
	ErrUserQuotaReached = errors.New("personal storage limit reached")
	// ErrServerQuotaReached is returned when the server exceeds its total storage quota.
	ErrServerQuotaReached = errors.New("server storage limit reached")
	// ErrNoValidAttachments is returned when an empty-body message had no valid attachments to bind.
	ErrNoValidAttachments = errors.New("no valid attachments to bind")
)

var uuidRe = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

func isValidUUID(s string) bool { return uuidRe.MatchString(s) }

// AttachmentReserveLimits configures transactional upload quota checks.
type AttachmentReserveLimits struct {
	UserHourlyLimit  int
	UserQuotaBytes   int64
	ServerQuotaBytes int64
}

const uploadQuotaLockKey int64 = 738462601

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

// attachmentUsage counts one uploader's active attachment bytes, their uploads
// since $3 (files and custom emoji, including removed ones so uploading and
// removing in turns cannot bypass the hourly cap), and the active bytes of the
// whole server (files and custom emoji).
const attachmentUsage = `
	SELECT
		COALESCE(SUM(size_bytes) FILTER (WHERE mine AND is_att AND removed_at IS NULL), 0),
		COUNT(*) FILTER (WHERE mine AND created_at >= $3),
		COALESCE(SUM(size_bytes) FILTER (WHERE removed_at IS NULL), 0)
	FROM (
		SELECT size_bytes::bigint, created_at, removed_at, true AS is_att,
			COALESCE(uploader_user_id = $1::uuid, false) OR COALESCE(uploader_persona_id = $2::uuid, false) AS mine
		FROM message_attachments
		WHERE kind IN ('image', 'file')
		UNION ALL
		SELECT size_bytes::bigint, created_at, removed_at, false AS is_att,
			COALESCE(created_by = $1::uuid, false) AS mine
		FROM custom_emoji
	) a`

// ReservePendingAttachment checks hourly/storage quotas and inserts a pending
// attachment row atomically inside a single transaction so concurrent uploads
// cannot overshoot limits.
func (s *Store) ReservePendingAttachment(ctx context.Context, in PendingAttachmentInput, limits AttachmentReserveLimits) (Attachment, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Attachment{}, fmt.Errorf("begin reserve tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, uploadQuotaLockKey); err != nil {
		return Attachment{}, fmt.Errorf("lock upload quotas: %w", err)
	}

	var userBytes, serverBytes int64
	var userHourlyCount int
	since := time.Now().Add(-time.Hour)
	err = tx.QueryRow(ctx, attachmentUsage, in.UploaderUserID, in.UploaderPersonaID, since).Scan(&userBytes, &userHourlyCount, &serverBytes)
	if err != nil {
		return Attachment{}, fmt.Errorf("check upload quotas: %w", err)
	}
	if limits.UserHourlyLimit > 0 && userHourlyCount+1 > limits.UserHourlyLimit {
		return Attachment{}, ErrHourlyLimitReached
	}
	if limits.UserQuotaBytes > 0 && userBytes+in.SizeBytes > limits.UserQuotaBytes {
		return Attachment{}, ErrUserQuotaReached
	}
	if limits.ServerQuotaBytes > 0 && serverBytes+in.SizeBytes > limits.ServerQuotaBytes {
		return Attachment{}, ErrServerQuotaReached
	}

	var a Attachment
	var thumbKey string
	err = tx.QueryRow(ctx, `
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
	if err := tx.Commit(ctx); err != nil {
		return Attachment{}, fmt.Errorf("commit reserve tx: %w", err)
	}
	populateAttachmentURLs(&a, thumbKey)
	return a, nil
}

// SetAttachmentThumbKey records a stored thumbnail key after upload succeeds.
func (s *Store) SetAttachmentThumbKey(ctx context.Context, id, thumbKey, thumbMIME string) error {
	_, err := s.pool.Exec(ctx, `
		UPDATE message_attachments SET thumb_key = $2, thumb_mime = $3 WHERE id = $1
	`, id, thumbKey, thumbMIME)
	return err
}

// DeleteAttachmentRow removes an attachment DB row (used when storage upload
// fails or after the sweeper has deleted the backing objects from storage).
func (s *Store) DeleteAttachmentRow(ctx context.Context, id string) error {
	_, err := s.pool.Exec(ctx, `DELETE FROM message_attachments WHERE id = $1`, id)
	return err
}

// InsertRoomMessageWithAttachments persists a room message, binds valid pending
// attachment IDs, and inserts validated GIF references in one transaction.
func (s *Store) InsertRoomMessageWithAttachments(
	ctx context.Context,
	roomID string,
	userID, personaID, subPersonaID *string,
	body string,
	attachmentIDs []string,
	gifs []giphy.GIF,
) (Message, error) {
	return s.InsertRoomMessageWithAttachmentsReply(ctx, roomID, userID, personaID, subPersonaID, nil, body, attachmentIDs, gifs)
}

// InsertRoomMessageWithAttachmentsReply persists a room message (optionally
// replying to another message), binds valid pending attachment IDs, and
// inserts validated GIF references in one transaction. If body is empty and
// nothing binds/saves, the transaction rolls back and ErrNoValidAttachments is
// returned so empty messages never enter a channel.
func (s *Store) InsertRoomMessageWithAttachmentsReply(
	ctx context.Context,
	roomID string,
	userID, personaID, subPersonaID, replyToID *string,
	body string,
	attachmentIDs []string,
	gifs []giphy.GIF,
) (Message, error) {
	return s.InsertRoomMessageWithAttachmentsThread(ctx, roomID, userID, personaID, subPersonaID, replyToID, nil, body, attachmentIDs, gifs)
}

// InsertRoomMessageWithAttachmentsThread persists a room message (optionally
// replying to another message and/or belonging to a thread), binds valid pending
// attachment IDs, and inserts validated GIF references in one transaction.
func (s *Store) InsertRoomMessageWithAttachmentsThread(
	ctx context.Context,
	roomID string,
	userID, personaID, subPersonaID, replyToID, threadRootID *string,
	body string,
	attachmentIDs []string,
	gifs []giphy.GIF,
) (Message, error) {
	return s.insertRoomMessageWithAttachmentsThread(ctx, roomID, userID, personaID, subPersonaID, replyToID, threadRootID, body, attachmentIDs, gifs, false, nil)
}

// InsertRoomMessageWithAttachmentsThreadSpoken persists a human's room message
// with attachments/GIFs and the spoken hint.
func (s *Store) InsertRoomMessageWithAttachmentsThreadSpoken(
	ctx context.Context,
	roomID string,
	userID, replyToID, threadRootID *string,
	body string,
	attachmentIDs []string,
	gifs []giphy.GIF,
	spoken bool,
) (Message, error) {
	return s.insertRoomMessageWithAttachmentsThread(ctx, roomID, userID, nil, nil, replyToID, threadRootID, body, attachmentIDs, gifs, spoken, nil)
}

// InsertRoomMessageWithAttachmentsThreadSpokenAboutCard persists a room message
// with attachments/GIFs, optional spoken hint, and optional linked decision card.
func (s *Store) InsertRoomMessageWithAttachmentsThreadSpokenAboutCard(
	ctx context.Context,
	roomID string,
	userID, personaID, subPersonaID, replyToID, threadRootID *string,
	body string,
	attachmentIDs []string,
	gifs []giphy.GIF,
	spoken bool,
	aboutCardID *string,
) (Message, error) {
	return s.insertRoomMessageWithAttachmentsThread(ctx, roomID, userID, personaID, subPersonaID, replyToID, threadRootID, body, attachmentIDs, gifs, spoken, aboutCardID)
}

func (s *Store) insertRoomMessageWithAttachmentsThread(
	ctx context.Context,
	roomID string,
	userID, personaID, subPersonaID, replyToID, threadRootID *string,
	body string,
	attachmentIDs []string,
	gifs []giphy.GIF,
	spoken bool,
	aboutCardID *string,
) (Message, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Message{}, fmt.Errorf("begin message tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if personaID != nil && *personaID != "" {
		if err := CheckPersonaCanWriteRoomTx(ctx, tx, roomID, *personaID); err != nil {
			return Message{}, err
		}
	}

	// Filter attachment IDs to valid UUID syntax before touching Postgres.
	validIDs := make([]string, 0, len(attachmentIDs))
	for _, id := range attachmentIDs {
		if isValidUUID(id) {
			validIDs = append(validIDs, id)
		}
	}

	// Validate every GIF reference upfront before inserting anything.
	cleanGIFs := make([]giphy.GIF, 0, len(gifs))
	for _, raw := range gifs {
		g, verr := giphy.ValidateGIF(raw)
		if verr != nil {
			return Message{}, fmt.Errorf("invalid gif attachment: %w", verr)
		}
		cleanGIFs = append(cleanGIFs, g)
	}

	q := `
		WITH ins AS (
			INSERT INTO messages (room_id, sender_user_id, sender_persona_id, sub_persona_id, reply_to_id, thread_root_id, body, spoken, about_card_id)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
			RETURNING ` + messageReturningCols + `
		)
		SELECT ` + resolvedCols + `
		FROM ins m ` + resolvedJoins
	msg, err := scanMessage(tx.QueryRow(ctx, q, roomID, userID, personaID, subPersonaID, replyToID, threadRootID, body, spoken, aboutCardID))
	if err != nil {
		return Message{}, fmt.Errorf("insert room message: %w", err)
	}

	if len(validIDs) > 0 {
		rows, berr := tx.Query(ctx, `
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
		`, msg.ID, validIDs, roomID, userID, personaID)
		if berr != nil {
			return Message{}, fmt.Errorf("bind attachments: %w", berr)
		}
		byID := make(map[string]Attachment, len(validIDs))
		for rows.Next() {
			var a Attachment
			var thumbKey string
			if serr := rows.Scan(&a.ID, &a.Kind, &a.Name, &a.MIME, &a.Size, &thumbKey, &a.Width, &a.Height, &a.RemovedAt, &a.Provider, &a.ExternalID, &a.Title); serr != nil {
				rows.Close()
				return Message{}, serr
			}
			populateAttachmentURLs(&a, thumbKey)
			byID[a.ID] = a
		}
		rows.Close()
		if rerr := rows.Err(); rerr != nil {
			return Message{}, rerr
		}
		for _, id := range validIDs {
			if a, ok := byID[id]; ok {
				msg.Attachments = append(msg.Attachments, a)
			}
		}
	}

	for _, g := range cleanGIFs {
		var a Attachment
		gerr := tx.QueryRow(ctx, `
			INSERT INTO message_attachments (
				room_id, message_id, uploader_user_id, uploader_persona_id,
				kind, provider, external_id, title
			) VALUES ($1, $2, $3, $4, 'gif', $5, $6, $7)
			RETURNING id::text, kind, provider, external_id, title, removed_at
		`, roomID, msg.ID, userID, personaID, g.Provider, g.ExternalID, g.Title).
			Scan(&a.ID, &a.Kind, &a.Provider, &a.ExternalID, &a.Title, &a.RemovedAt)
		if gerr != nil {
			return Message{}, fmt.Errorf("insert gif attachment: %w", gerr)
		}
		msg.Attachments = append(msg.Attachments, a)
	}

	if body == "" && len(msg.Attachments) == 0 {
		return Message{}, ErrNoValidAttachments
	}

	if err := tx.Commit(ctx); err != nil {
		return Message{}, fmt.Errorf("commit message tx: %w", err)
	}
	return msg, nil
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
	if !isValidUUID(id) {
		return StoredAttachment{}, ErrAttachmentNotFound
	}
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

// MarkAttachmentRemoved marks an attachment removed immediately (stopping
// downloads) while keeping its storage keys until the backing store confirms
// deletion via ClearAttachmentStorageKeys.
func (s *Store) MarkAttachmentRemoved(ctx context.Context, id string) (StoredAttachment, error) {
	prev, err := s.GetAttachment(ctx, id)
	if err != nil {
		return StoredAttachment{}, err
	}
	var removedAt time.Time
	err = s.pool.QueryRow(ctx, `
		UPDATE message_attachments
		SET removed_at = COALESCE(removed_at, now())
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

// ClearAttachmentStorageKeys forgets an attachment's object keys only after the
// backing store has confirmed deletion.
func (s *Store) ClearAttachmentStorageKeys(ctx context.Context, id string) error {
	_, err := s.pool.Exec(ctx, `
		UPDATE message_attachments
		SET storage_key = '', thumb_key = ''
		WHERE id = $1
	`, id)
	return err
}

// CanRemoveAttachment reports whether the given user or persona is the sender
// of the attachment, or the user is the owner of the attachment's server.
func (s *Store) CanRemoveAttachment(ctx context.Context, userID, personaID *string, att StoredAttachment) (bool, error) {
	if userID != nil && att.UploaderUserID != nil && *att.UploaderUserID == *userID {
		return true, nil
	}
	if personaID != nil && att.UploaderPersonaID != nil && *att.UploaderPersonaID == *personaID {
		return true, nil
	}
	if userID == nil {
		return false, nil
	}
	return s.CanUserRemoveAttachment(ctx, *userID, att)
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

// AttachmentUsageTotals returns active bytes for the uploader, uploader's upload
// count since the given timestamp (including removed items), and total active
// bytes across the server (including custom emoji).
func (s *Store) AttachmentUsageTotals(ctx context.Context, uploaderUserID, uploaderPersonaID *string, since time.Time) (userBytes int64, userHourlyCount int, serverBytes int64, err error) {
	err = s.pool.QueryRow(ctx, attachmentUsage, uploaderUserID, uploaderPersonaID, since).Scan(&userBytes, &userHourlyCount, &serverBytes)
	return
}

// SweepExpiredPendingAttachments lists unattached uploads older than olderThan
// (plus any removed rows whose storage keys were not yet cleared) so the caller
// can delete backing objects first and then remove/clear the rows.
func (s *Store) SweepExpiredPendingAttachments(ctx context.Context, olderThan time.Time) ([]StoredAttachment, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id::text, storage_key, thumb_key, removed_at
		FROM message_attachments
		WHERE (message_id IS NULL AND removed_at IS NULL AND created_at < $1)
		   OR (removed_at IS NOT NULL AND (storage_key <> '' OR thumb_key <> ''))
		ORDER BY created_at ASC
		LIMIT 200
	`, olderThan)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []StoredAttachment
	for rows.Next() {
		var sa StoredAttachment
		if err := rows.Scan(&sa.ID, &sa.StorageKey, &sa.ThumbKey, &sa.RemovedAt); err != nil {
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
	ids := make([]string, 0, len(msgs))
	idx := make(map[string]int, len(msgs))
	for i, m := range msgs {
		if m.DeletedAt != nil {
			continue
		}
		ids = append(ids, m.ID)
		idx[m.ID] = i
	}
	if len(ids) == 0 {
		return nil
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
