package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	MaxPinsPerRoom      = 25
	maxMessageEditRunes = 8000
)

var (
	ErrMessageNotFound     = errors.New("message not found")
	ErrMessageForbidden    = errors.New("not allowed to modify this message")
	ErrSystemMessageLocked = errors.New("system messages cannot be edited")
	ErrMessageDeleted      = errors.New("message has been deleted")
	ErrMessageInvalid      = errors.New("message text is required and must be at most 8000 characters")
	ErrPinLimitReached     = errors.New("this channel already has 25 pinned messages")
	ErrMessageEditConflict = errors.New("this message was edited on another device")
)

// MessageEditConflictError wraps ErrMessageEditConflict with the newest saved
// version of the message so the client can show both versions side by side.
type MessageEditConflictError struct {
	Latest Message
}

func (e *MessageEditConflictError) Error() string { return ErrMessageEditConflict.Error() }
func (e *MessageEditConflictError) Unwrap() error { return ErrMessageEditConflict }

func matchesExpectedEditedAt(actual *time.Time, expected string) bool {
	want := strings.TrimSpace(expected)
	if want == "" {
		return actual == nil
	}
	if actual == nil {
		return false
	}
	wantTime, err := time.Parse(time.RFC3339Nano, want)
	if err != nil {
		return false
	}
	return actual.UTC().Truncate(time.Microsecond).Equal(wantTime.UTC().Truncate(time.Microsecond))
}

// RoomPin is a pinned message in a room, resolved with its current message state.
type RoomPin struct {
	RoomID       string    `json:"roomId"`
	MessageID    string    `json:"messageId"`
	PinnedBy     string    `json:"pinnedBy,omitempty"`
	PinnedByName string    `json:"pinnedByName,omitempty"`
	PinnedAt     time.Time `json:"pinnedAt"`
	Message      Message   `json:"message"`
}

// RemovedPictureNoteRef identifies a picture note deleted alongside a message.
type RemovedPictureNoteRef struct {
	NoteID       string `json:"noteId"`
	AttachmentID string `json:"attachmentId"`
}

// EditMessageResult carries the updated message plus in-memory metadata used by
// the gateway (PrevBody is never stored or returned to any client).
type EditMessageResult struct {
	Message            Message
	PrevBody           string
	UpdatedPictureNote *PictureNote
}

// DeleteMessageResult carries the scrubbed message plus cleanup metadata from
// the same transaction so backing files and live panels update immediately.
type DeleteMessageResult struct {
	Message             Message
	PrevBody            string
	RemovedAttachments  []StoredAttachment
	RemovedPictureNotes []RemovedPictureNoteRef
	DeletedNoteMessages []Message
	UpdatedTasks        []TaskView
	Unpinned            bool
}

// AroundMessagesResult is a chronological window centered on one target message.
type AroundMessagesResult struct {
	Room      *Room     `json:"room,omitempty"`
	TargetID  string    `json:"targetId"`
	Messages  []Message `json:"messages"`
	HasOlder  bool      `json:"hasOlder"`
	HasNewer  bool      `json:"hasNewer"`
	ChangeSeq int64     `json:"changeSeq"`
}

func validateMessageBody(body string) (string, error) {
	trimmed := strings.TrimSpace(body)
	if trimmed == "" || len([]rune(body)) > maxMessageEditRunes {
		return "", ErrMessageInvalid
	}
	return body, nil
}

func scanMessageWithPrev(row interface{ Scan(...any) error }) (Message, string, error) {
	var m Message
	var repID, repSenderID, repSenderName, repSenderKind, repBody string
	var repNum int64
	var repDeleted bool
	var aboutCardID, aboutCardTitle, aboutCardOwnerPersonaID, aboutCardOwnerName string
	var prevBody string
	err := row.Scan(
		&m.ID, &m.Num, &m.RoomID, &m.DMID,
		&m.SenderID, &m.SenderName, &m.SenderKind, &m.SenderAvatar,
		&m.Body, &m.CreatedAt, &m.EditedAt, &m.DeletedAt, &m.ChangeSeq,
		&m.SystemNotice, &m.SuppressedAddressing, &m.SuppressedPersonaIDs,
		&repID, &repNum, &repSenderID, &repSenderName, &repSenderKind, &repBody, &repDeleted,
		&m.SystemTargetPersonaID,
		&m.ThreadRootID,
		&m.Spoken,
		&aboutCardID, &aboutCardTitle, &aboutCardOwnerPersonaID, &aboutCardOwnerName,
		&prevBody,
	)
	if err == nil {
		m.SenderAvatar = SanitizeAvatarURL(m.SenderAvatar)
		if m.DeletedAt != nil {
			m.Body = ""
			m.EditedAt = nil
		} else if aboutCardID != "" {
			m.AboutCard = &AboutCardRef{
				ID:             aboutCardID,
				Title:          aboutCardTitle,
				OwnerPersonaID: aboutCardOwnerPersonaID,
				OwnerName:      aboutCardOwnerName,
			}
		}
		if repID != "" {
			q := shortQuote(repBody)
			if repDeleted {
				q = ""
			}
			m.ReplyTo = &ReplyQuote{
				ID:         repID,
				Num:        repNum,
				SenderID:   repSenderID,
				SenderName: repSenderName,
				SenderKind: repSenderKind,
				Quote:      q,
				Deleted:    repDeleted,
			}
		}
	}
	return m, prevBody, err
}

func (s *Store) hydrateMessages(ctx context.Context, msgs []Message, includeRoomExtras bool) error {
	if len(msgs) == 0 {
		return nil
	}
	if err := s.attachReactions(ctx, msgs); err != nil {
		return err
	}
	if includeRoomExtras {
		if err := s.attachAttachments(ctx, msgs); err != nil {
			return err
		}
		if err := s.attachPictureSpots(ctx, msgs); err != nil {
			return err
		}
		if err := s.attachThreadSummaries(ctx, msgs); err != nil {
			return err
		}
		if err := s.attachCardAnsweredHumanBody(ctx, msgs); err != nil {
			return err
		}
	}
	return nil
}

// classifyRoomMutationFailure inspects why an atomic room UPDATE matched 0 rows.
// Only called on the failure path; non-members always receive ErrMessageNotFound.
func (s *Store) classifyRoomMutationFailure(ctx context.Context, roomID, messageID, userID string, forEdit bool) error {
	ok, err := s.UserCanAccessRoom(ctx, roomID, userID)
	if err != nil {
		return err
	}
	if !ok {
		return ErrMessageNotFound
	}
	var senderSystem bool
	var deletedAt *time.Time
	err = s.pool.QueryRow(ctx, `
		SELECT sender_system, deleted_at
		FROM messages
		WHERE id = $1 AND room_id = $2
	`, messageID, roomID).Scan(&senderSystem, &deletedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrMessageNotFound
	}
	if err != nil {
		return err
	}
	if deletedAt != nil {
		return ErrMessageDeleted
	}
	if forEdit && senderSystem {
		return ErrSystemMessageLocked
	}
	return ErrMessageForbidden
}

func (s *Store) classifyDMMutationFailure(ctx context.Context, dmID, messageID, userID string, forEdit bool) error {
	ok, err := s.UserCanAccessDM(ctx, dmID, userID)
	if err != nil {
		return err
	}
	if !ok {
		return ErrMessageNotFound
	}
	var senderSystem bool
	var deletedAt *time.Time
	err = s.pool.QueryRow(ctx, `
		SELECT sender_system, deleted_at
		FROM messages
		WHERE id = $1 AND dm_id = $2
	`, messageID, dmID).Scan(&senderSystem, &deletedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrMessageNotFound
	}
	if err != nil {
		return err
	}
	if deletedAt != nil {
		return ErrMessageDeleted
	}
	if forEdit && senderSystem {
		return ErrSystemMessageLocked
	}
	return ErrMessageForbidden
}

func (s *Store) classifyPersonaMutationFailure(ctx context.Context, messageID, personaID string, forEdit bool) error {
	var roomID, dmID *string
	var senderSystem bool
	var deletedAt *time.Time
	err := s.pool.QueryRow(ctx, `
		SELECT room_id::text, dm_id::text, sender_system, deleted_at
		FROM messages
		WHERE id = $1
	`, messageID).Scan(&roomID, &dmID, &senderSystem, &deletedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrMessageNotFound
	}
	if err != nil {
		return err
	}
	allowed := false
	if roomID != nil && *roomID != "" {
		allowed, _ = s.PersonaCanAccessRoom(ctx, personaID, *roomID)
	} else if dmID != nil && *dmID != "" {
		allowed, _ = s.PersonaCanAccessDM(ctx, *dmID, personaID)
	}
	if !allowed {
		return ErrMessageNotFound
	}
	if deletedAt != nil {
		return ErrMessageDeleted
	}
	if forEdit && senderSystem {
		return ErrSystemMessageLocked
	}
	return ErrMessageForbidden
}

// EditRoomMessageByUser atomically updates a human author's own non-deleted,
// non-system message in roomID (verifying live membership in the UPDATE WHERE)
// and updates any paired picture_notes.body copy in the same transaction.
func (s *Store) EditRoomMessageByUser(ctx context.Context, roomID, messageID, userID, body string) (EditMessageResult, error) {
	return s.EditRoomMessageByUserChecked(ctx, roomID, messageID, userID, body, nil)
}

// EditRoomMessageByUserChecked is EditRoomMessageByUser with an optional
// optimistic concurrency guard on edited_at. When expectedEditedAt is non-nil
// and differs from the locked row's current edited_at, it returns
// *MessageEditConflictError carrying the newest saved message.
func (s *Store) EditRoomMessageByUserChecked(ctx context.Context, roomID, messageID, userID, body string, expectedEditedAt *string) (EditMessageResult, error) {
	cleanBody, err := validateMessageBody(body)
	if err != nil {
		return EditMessageResult{}, err
	}
	if !IsValidUUID(roomID) || !IsValidUUID(messageID) || !IsValidUUID(userID) {
		return EditMessageResult{}, ErrMessageNotFound
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return EditMessageResult{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if expectedEditedAt != nil {
		checkQ := `
			WITH locked AS (
				SELECT m.id, m.num, m.room_id, m.dm_id, m.sender_user_id, m.sender_persona_id,
				       m.sub_persona_id, m.reply_to_id, m.body, m.created_at, m.edited_at,
				       m.deleted_at, m.change_seq, m.system_notice, m.suppressed_addressing,
				       m.suppressed_persona_ids, m.sender_system, m.system_target_persona_id,
				       m.thread_root_id, m.spoken, m.about_card_id
				FROM messages m
				WHERE m.id = $1 AND m.room_id = $2
				FOR UPDATE
			)
			SELECT ` + resolvedCols + `, m.body AS prev_body
			FROM locked m ` + resolvedJoins + `
			WHERE m.sender_user_id = $3
			  AND m.sender_system = false
			  AND m.system_notice = false
			  AND m.deleted_at IS NULL
			  AND EXISTS (
			      SELECT 1 FROM rooms r
			      JOIN server_members sm ON sm.server_id = r.server_id AND sm.user_id = $3
			      WHERE r.id = $2
			        AND (r.visibility = 'public'
			             OR EXISTS (SELECT 1 FROM room_members rm WHERE rm.room_id = r.id AND rm.user_id = $3))
			  )`
		cur, _, cerr := scanMessageWithPrev(tx.QueryRow(ctx, checkQ, messageID, roomID, userID))
		if errors.Is(cerr, pgx.ErrNoRows) {
			_ = tx.Rollback(ctx)
			return EditMessageResult{}, s.classifyRoomMutationFailure(ctx, roomID, messageID, userID, true)
		}
		if cerr != nil {
			return EditMessageResult{}, fmt.Errorf("check room message edit conflict: %w", cerr)
		}
		if !matchesExpectedEditedAt(cur.EditedAt, *expectedEditedAt) {
			_ = tx.Rollback(ctx)
			msgs := []Message{cur}
			if err := s.hydrateMessages(ctx, msgs, true); err != nil {
				return EditMessageResult{}, err
			}
			return EditMessageResult{}, &MessageEditConflictError{Latest: msgs[0]}
		}
	}

	q := `
		WITH old AS (
			SELECT id, body AS prev_body
			FROM messages
			WHERE id = $2 AND room_id = $3
			FOR UPDATE
		),
		upd AS (
			UPDATE messages m
			SET body = $1,
			    edited_at = now(),
			    change_seq = nextval('message_change_seq')
			FROM old
			WHERE m.id = old.id
			  AND m.room_id = $3
			  AND m.sender_user_id = $4
			  AND m.sender_system = false
			  AND m.system_notice = false
			  AND m.deleted_at IS NULL
			  AND EXISTS (
			      SELECT 1 FROM rooms r
			      JOIN server_members sm ON sm.server_id = r.server_id AND sm.user_id = $4
			      WHERE r.id = $3
			        AND (r.visibility = 'public'
			             OR EXISTS (SELECT 1 FROM room_members rm WHERE rm.room_id = r.id AND rm.user_id = $4))
			  )
			RETURNING m.id, m.num, m.room_id, m.dm_id, m.sender_user_id, m.sender_persona_id,
			          m.sub_persona_id, m.reply_to_id, m.body, m.created_at, m.edited_at,
			          m.deleted_at, m.change_seq, m.system_notice, m.suppressed_addressing,
			          m.suppressed_persona_ids, m.sender_system, m.system_target_persona_id,
			          m.thread_root_id, m.spoken, m.about_card_id, old.prev_body
		)
		SELECT ` + resolvedCols + `, m.prev_body
		FROM upd m ` + resolvedJoins

	msg, prevBody, err := scanMessageWithPrev(tx.QueryRow(ctx, q, cleanBody, messageID, roomID, userID))
	if errors.Is(err, pgx.ErrNoRows) {
		_ = tx.Rollback(ctx)
		return EditMessageResult{}, s.classifyRoomMutationFailure(ctx, roomID, messageID, userID, true)
	}
	if err != nil {
		return EditMessageResult{}, fmt.Errorf("edit room message: %w", err)
	}

	// Keep picture_notes.body in sync in the same transaction.
	var updatedNote *PictureNote
	var pn PictureNote
	pnErr := tx.QueryRow(ctx, `
		UPDATE picture_notes
		SET body = $1
		WHERE message_id = $2
		RETURNING id::text, room_id::text, attachment_id::text, message_id::text,
		          author_id::text, author_name, spot_num, x_pct, y_pct, body, created_at
	`, strings.TrimSpace(cleanBody), messageID).Scan(
		&pn.ID, &pn.RoomID, &pn.AttachmentID, &pn.MessageID,
		&pn.AuthorID, &pn.AuthorName, &pn.SpotNum, &pn.XPct, &pn.YPct, &pn.Body, &pn.CreatedAt,
	)
	if pnErr == nil {
		pn.MessageNum = msg.Num
		updatedNote = &pn
	} else if !errors.Is(pnErr, pgx.ErrNoRows) {
		return EditMessageResult{}, fmt.Errorf("sync picture note on edit: %w", pnErr)
	}

	if err := tx.Commit(ctx); err != nil {
		return EditMessageResult{}, err
	}
	msgs := []Message{msg}
	if err := s.hydrateMessages(ctx, msgs, true); err != nil {
		return EditMessageResult{}, err
	}
	return EditMessageResult{
		Message:            msgs[0],
		PrevBody:           prevBody,
		UpdatedPictureNote: updatedNote,
	}, nil
}

// EditDMMessageByUser atomically edits a human's own message in a DM.
func (s *Store) EditDMMessageByUser(ctx context.Context, dmID, messageID, userID, body string) (EditMessageResult, error) {
	return s.EditDMMessageByUserChecked(ctx, dmID, messageID, userID, body, nil)
}

// EditDMMessageByUserChecked is EditDMMessageByUser with an optional optimistic
// concurrency guard on edited_at.
func (s *Store) EditDMMessageByUserChecked(ctx context.Context, dmID, messageID, userID, body string, expectedEditedAt *string) (EditMessageResult, error) {
	cleanBody, err := validateMessageBody(body)
	if err != nil {
		return EditMessageResult{}, err
	}
	if !IsValidUUID(dmID) || !IsValidUUID(messageID) || !IsValidUUID(userID) {
		return EditMessageResult{}, ErrMessageNotFound
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return EditMessageResult{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if expectedEditedAt != nil {
		checkQ := `
			WITH locked AS (
				SELECT m.id, m.num, m.room_id, m.dm_id, m.sender_user_id, m.sender_persona_id,
				       m.sub_persona_id, m.reply_to_id, m.body, m.created_at, m.edited_at,
				       m.deleted_at, m.change_seq, m.system_notice, m.suppressed_addressing,
				       m.suppressed_persona_ids, m.sender_system, m.system_target_persona_id,
				       m.thread_root_id, m.spoken, m.about_card_id
				FROM messages m
				WHERE m.id = $1 AND m.dm_id = $2
				FOR UPDATE
			)
			SELECT ` + resolvedCols + `, m.body AS prev_body
			FROM locked m ` + resolvedJoins + `
			WHERE m.sender_user_id = $3
			  AND m.sender_system = false
			  AND m.system_notice = false
			  AND m.deleted_at IS NULL
			  AND EXISTS (SELECT 1 FROM dm_participants dp WHERE dp.dm_id = $2 AND dp.user_id = $3)`
		cur, _, cerr := scanMessageWithPrev(tx.QueryRow(ctx, checkQ, messageID, dmID, userID))
		if errors.Is(cerr, pgx.ErrNoRows) {
			_ = tx.Rollback(ctx)
			return EditMessageResult{}, s.classifyDMMutationFailure(ctx, dmID, messageID, userID, true)
		}
		if cerr != nil {
			return EditMessageResult{}, fmt.Errorf("check dm message edit conflict: %w", cerr)
		}
		if !matchesExpectedEditedAt(cur.EditedAt, *expectedEditedAt) {
			_ = tx.Rollback(ctx)
			msgs := []Message{cur}
			if err := s.hydrateMessages(ctx, msgs, false); err != nil {
				return EditMessageResult{}, err
			}
			return EditMessageResult{}, &MessageEditConflictError{Latest: msgs[0]}
		}
	}

	q := `
		WITH old AS (
			SELECT id, body AS prev_body
			FROM messages
			WHERE id = $2 AND dm_id = $3
			FOR UPDATE
		),
		upd AS (
			UPDATE messages m
			SET body = $1,
			    edited_at = now(),
			    change_seq = nextval('message_change_seq')
			FROM old
			WHERE m.id = old.id
			  AND m.dm_id = $3
			  AND m.sender_user_id = $4
			  AND m.sender_system = false
			  AND m.system_notice = false
			  AND m.deleted_at IS NULL
			  AND EXISTS (SELECT 1 FROM dm_participants dp WHERE dp.dm_id = $3 AND dp.user_id = $4)
			RETURNING m.id, m.num, m.room_id, m.dm_id, m.sender_user_id, m.sender_persona_id,
			          m.sub_persona_id, m.reply_to_id, m.body, m.created_at, m.edited_at,
			          m.deleted_at, m.change_seq, m.system_notice, m.suppressed_addressing,
			          m.suppressed_persona_ids, m.sender_system, m.system_target_persona_id,
			          m.thread_root_id, m.spoken, m.about_card_id, old.prev_body
		)
		SELECT ` + resolvedCols + `, m.prev_body
		FROM upd m ` + resolvedJoins

	msg, prevBody, err := scanMessageWithPrev(tx.QueryRow(ctx, q, cleanBody, messageID, dmID, userID))
	if errors.Is(err, pgx.ErrNoRows) {
		_ = tx.Rollback(ctx)
		return EditMessageResult{}, s.classifyDMMutationFailure(ctx, dmID, messageID, userID, true)
	}
	if err != nil {
		return EditMessageResult{}, fmt.Errorf("edit dm message: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return EditMessageResult{}, err
	}
	msgs := []Message{msg}
	if err := s.hydrateMessages(ctx, msgs, false); err != nil {
		return EditMessageResult{}, err
	}
	return EditMessageResult{Message: msgs[0], PrevBody: prevBody}, nil
}

// EditMessageByPersona atomically edits a persona's own message in a room or DM
// it still has access to.
func (s *Store) EditMessageByPersona(ctx context.Context, messageID, personaID, body string) (EditMessageResult, error) {
	cleanBody, err := validateMessageBody(body)
	if err != nil {
		return EditMessageResult{}, err
	}
	if !IsValidUUID(messageID) || !IsValidUUID(personaID) {
		return EditMessageResult{}, ErrMessageNotFound
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return EditMessageResult{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// Serialize against toggling people_only on the message's room.
	var targetRoomID *string
	rerr := tx.QueryRow(ctx, `SELECT room_id::text FROM messages WHERE id = $1`, messageID).Scan(&targetRoomID)
	if rerr != nil && !errors.Is(rerr, pgx.ErrNoRows) {
		return EditMessageResult{}, fmt.Errorf("lookup message room: %w", rerr)
	}
	if rerr == nil && targetRoomID != nil && *targetRoomID != "" {
		if cerr := CheckPersonaCanWriteRoomTx(ctx, tx, *targetRoomID, personaID); cerr != nil {
			return EditMessageResult{}, cerr
		}
	}

	q := `
		WITH old AS (
			SELECT id, body AS prev_body
			FROM messages
			WHERE id = $2
			FOR UPDATE
		),
		upd AS (
			UPDATE messages m
			SET body = $1,
			    edited_at = now(),
			    change_seq = nextval('message_change_seq')
			FROM old
			WHERE m.id = old.id
			  AND m.sender_persona_id = $3
			  AND m.sender_system = false
			  AND m.deleted_at IS NULL
			  AND (
			      (m.room_id IS NOT NULL AND EXISTS (SELECT 1 FROM persona_room_grants g WHERE g.room_id = m.room_id AND g.persona_id = $3))
			      OR
			      (m.dm_id IS NOT NULL AND EXISTS (SELECT 1 FROM dm_participants dp WHERE dp.dm_id = m.dm_id AND dp.persona_id = $3))
			  )
			RETURNING m.id, m.num, m.room_id, m.dm_id, m.sender_user_id, m.sender_persona_id,
			          m.sub_persona_id, m.reply_to_id, m.body, m.created_at, m.edited_at,
			          m.deleted_at, m.change_seq, m.system_notice, m.suppressed_addressing,
			          m.suppressed_persona_ids, m.sender_system, m.system_target_persona_id,
			          m.thread_root_id, m.spoken, m.about_card_id, old.prev_body
		)
		SELECT ` + resolvedCols + `, m.prev_body
		FROM upd m ` + resolvedJoins

	msg, prevBody, err := scanMessageWithPrev(tx.QueryRow(ctx, q, cleanBody, messageID, personaID))
	if errors.Is(err, pgx.ErrNoRows) {
		_ = tx.Rollback(ctx)
		return EditMessageResult{}, s.classifyPersonaMutationFailure(ctx, messageID, personaID, true)
	}
	if err != nil {
		return EditMessageResult{}, fmt.Errorf("edit persona message: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return EditMessageResult{}, err
	}
	msgs := []Message{msg}
	if err := s.hydrateMessages(ctx, msgs, msg.RoomID != ""); err != nil {
		return EditMessageResult{}, err
	}
	return EditMessageResult{Message: msgs[0], PrevBody: prevBody}, nil
}

// deleteMessageSideEffects runs inside the same transaction as the message
// deletion: removes any room pin, deletes all picture notes on or backed by
// this message (also emptying paired note messages on deleted pictures so
// search/history/agents never leak picture notes of a deleted picture), and
// marks all attachments on this message removed.
func deleteMessageSideEffects(ctx context.Context, tx pgx.Tx, messageID string) ([]StoredAttachment, []RemovedPictureNoteRef, []Message, bool, error) {
	tag, err := tx.Exec(ctx, `DELETE FROM room_pins WHERE message_id = $1`, messageID)
	if err != nil {
		return nil, nil, nil, false, fmt.Errorf("delete pin on message delete: %w", err)
	}
	unpinned := tag.RowsAffected() > 0

	noteRows, err := tx.Query(ctx, `
		DELETE FROM picture_notes
		WHERE message_id = $1
		   OR attachment_id IN (SELECT id FROM message_attachments WHERE message_id = $1)
		RETURNING id::text, attachment_id::text, message_id::text
	`, messageID)
	if err != nil {
		return nil, nil, nil, false, fmt.Errorf("delete picture notes on message delete: %w", err)
	}
	var removedNotes []RemovedPictureNoteRef
	var dependentMsgIDs []string
	seenDep := map[string]bool{messageID: true}
	for noteRows.Next() {
		var r RemovedPictureNoteRef
		var noteMsgID string
		if serr := noteRows.Scan(&r.NoteID, &r.AttachmentID, &noteMsgID); serr != nil {
			noteRows.Close()
			return nil, nil, nil, false, serr
		}
		removedNotes = append(removedNotes, r)
		if noteMsgID != "" && !seenDep[noteMsgID] {
			seenDep[noteMsgID] = true
			dependentMsgIDs = append(dependentMsgIDs, noteMsgID)
		}
	}
	noteRows.Close()
	if err := noteRows.Err(); err != nil {
		return nil, nil, nil, false, err
	}

	// Empty the paired chat messages of any picture notes on this deleted
	// picture's attachments so search, history, by-num, and Release 12 rollback
	// never expose notes belonging to a deleted picture.
	var deletedNoteMsgs []Message
	if len(dependentMsgIDs) > 0 {
		if pinTag, perr := tx.Exec(ctx, `DELETE FROM room_pins WHERE message_id = ANY($1::uuid[])`, dependentMsgIDs); perr != nil {
			return nil, nil, nil, false, fmt.Errorf("delete pins on dependent picture note messages: %w", perr)
		} else if pinTag.RowsAffected() > 0 {
			unpinned = true
		}
		depQ := `
			WITH upd AS (
				UPDATE messages
				SET body = '',
				    deleted_at = COALESCE(deleted_at, now()),
				    change_seq = nextval('message_change_seq')
				WHERE id = ANY($1::uuid[]) AND deleted_at IS NULL
				RETURNING ` + messageReturningCols + `
			)
			SELECT ` + resolvedCols + `
			FROM upd m ` + resolvedJoins
		depRows, derr := tx.Query(ctx, depQ, dependentMsgIDs)
		if derr != nil {
			return nil, nil, nil, false, fmt.Errorf("empty dependent picture note messages: %w", derr)
		}
		for depRows.Next() {
			dm, serr := scanMessage(depRows)
			if serr != nil {
				depRows.Close()
				return nil, nil, nil, false, serr
			}
			deletedNoteMsgs = append(deletedNoteMsgs, dm)
		}
		depRows.Close()
		if err := depRows.Err(); err != nil {
			return nil, nil, nil, false, err
		}
	}

	attRows, err := tx.Query(ctx, `
		UPDATE message_attachments
		SET removed_at = COALESCE(removed_at, now()),
		    name = '',
		    title = ''
		WHERE message_id = $1
		RETURNING id::text, storage_key, thumb_key, removed_at
	`, messageID)
	if err != nil {
		return nil, nil, nil, false, fmt.Errorf("mark attachments removed on message delete: %w", err)
	}
	var removedAtts []StoredAttachment
	for attRows.Next() {
		var sa StoredAttachment
		if serr := attRows.Scan(&sa.ID, &sa.StorageKey, &sa.ThumbKey, &sa.RemovedAt); serr != nil {
			attRows.Close()
			return nil, nil, nil, false, serr
		}
		removedAtts = append(removedAtts, sa)
	}
	attRows.Close()
	if err := attRows.Err(); err != nil {
		return nil, nil, nil, false, err
	}
	return removedAtts, removedNotes, deletedNoteMsgs, unpinned, nil
}

// DeleteRoomMessageByUser atomically empties a message's body, sets deleted_at,
// removes any pin, deletes paired/dependent picture notes, and marks attachments
// removed in one transaction. Allowed for the author or the server owner.
func (s *Store) DeleteRoomMessageByUser(ctx context.Context, roomID, messageID, userID string) (DeleteMessageResult, error) {
	if !IsValidUUID(roomID) || !IsValidUUID(messageID) || !IsValidUUID(userID) {
		return DeleteMessageResult{}, ErrMessageNotFound
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return DeleteMessageResult{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	q := `
		WITH old AS (
			SELECT id, body AS prev_body
			FROM messages
			WHERE id = $1 AND room_id = $2
			FOR UPDATE
		),
		upd AS (
			UPDATE messages m
			SET body = '',
			    deleted_at = now(),
			    deleted_by_user_id = $3,
			    change_seq = nextval('message_change_seq')
			FROM old
			WHERE m.id = old.id
			  AND m.room_id = $2
			  AND m.deleted_at IS NULL
			  AND EXISTS (
			      SELECT 1 FROM rooms r
			      JOIN server_members sm ON sm.server_id = r.server_id AND sm.user_id = $3
			      WHERE r.id = $2
			        AND (r.visibility = 'public'
			             OR EXISTS (SELECT 1 FROM room_members rm WHERE rm.room_id = r.id AND rm.user_id = $3))
			  )
			  AND (
			      m.sender_user_id = $3
			      OR EXISTS (
			          SELECT 1 FROM rooms r
			          JOIN servers sv ON sv.id = r.server_id
			          WHERE r.id = $2 AND sv.owner_user_id = $3
			      )
			  )
			RETURNING m.id, m.num, m.room_id, m.dm_id, m.sender_user_id, m.sender_persona_id,
			          m.sub_persona_id, m.reply_to_id, m.body, m.created_at, m.edited_at,
			          m.deleted_at, m.change_seq, m.system_notice, m.suppressed_addressing,
			          m.suppressed_persona_ids, m.sender_system, m.system_target_persona_id,
			          m.thread_root_id, m.spoken, m.about_card_id, old.prev_body
		)
		SELECT ` + resolvedCols + `, m.prev_body
		FROM upd m ` + resolvedJoins

	msg, prevBody, err := scanMessageWithPrev(tx.QueryRow(ctx, q, messageID, roomID, userID))
	if errors.Is(err, pgx.ErrNoRows) {
		_ = tx.Rollback(ctx)
		return DeleteMessageResult{}, s.classifyRoomMutationFailure(ctx, roomID, messageID, userID, false)
	}
	if err != nil {
		return DeleteMessageResult{}, fmt.Errorf("delete room message: %w", err)
	}

	atts, notes, delNoteMsgs, unpinned, err := deleteMessageSideEffects(ctx, tx, messageID)
	if err != nil {
		return DeleteMessageResult{}, err
	}
	updatedTasks, err := scrubTasksForDeletedMessageTx(ctx, tx, roomID, messageID, prevBody)
	if err != nil {
		return DeleteMessageResult{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return DeleteMessageResult{}, err
	}
	return DeleteMessageResult{
		Message:             msg,
		PrevBody:            prevBody,
		RemovedAttachments:  atts,
		RemovedPictureNotes: notes,
		DeletedNoteMessages: delNoteMsgs,
		UpdatedTasks:        updatedTasks,
		Unpinned:            unpinned,
	}, nil
}

// DeleteDMMessageByUser atomically empties a human author's own message in a DM.
func (s *Store) DeleteDMMessageByUser(ctx context.Context, dmID, messageID, userID string) (DeleteMessageResult, error) {
	if !IsValidUUID(dmID) || !IsValidUUID(messageID) || !IsValidUUID(userID) {
		return DeleteMessageResult{}, ErrMessageNotFound
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return DeleteMessageResult{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	q := `
		WITH old AS (
			SELECT id, body AS prev_body
			FROM messages
			WHERE id = $1 AND dm_id = $2
			FOR UPDATE
		),
		upd AS (
			UPDATE messages m
			SET body = '',
			    deleted_at = now(),
			    deleted_by_user_id = $3,
			    change_seq = nextval('message_change_seq')
			FROM old
			WHERE m.id = old.id
			  AND m.dm_id = $2
			  AND m.sender_user_id = $3
			  AND m.deleted_at IS NULL
			  AND EXISTS (SELECT 1 FROM dm_participants dp WHERE dp.dm_id = $2 AND dp.user_id = $3)
			RETURNING m.id, m.num, m.room_id, m.dm_id, m.sender_user_id, m.sender_persona_id,
			          m.sub_persona_id, m.reply_to_id, m.body, m.created_at, m.edited_at,
			          m.deleted_at, m.change_seq, m.system_notice, m.suppressed_addressing,
			          m.suppressed_persona_ids, m.sender_system, m.system_target_persona_id,
			          m.thread_root_id, m.spoken, m.about_card_id, old.prev_body
		)
		SELECT ` + resolvedCols + `, m.prev_body
		FROM upd m ` + resolvedJoins

	msg, prevBody, err := scanMessageWithPrev(tx.QueryRow(ctx, q, messageID, dmID, userID))
	if errors.Is(err, pgx.ErrNoRows) {
		_ = tx.Rollback(ctx)
		return DeleteMessageResult{}, s.classifyDMMutationFailure(ctx, dmID, messageID, userID, false)
	}
	if err != nil {
		return DeleteMessageResult{}, fmt.Errorf("delete dm message: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return DeleteMessageResult{}, err
	}
	return DeleteMessageResult{Message: msg, PrevBody: prevBody}, nil
}

// DeleteMessageByPersona atomically empties a persona's own message (and its
// attachments, pins, and picture notes) in a room or DM it still has access to.
func (s *Store) DeleteMessageByPersona(ctx context.Context, messageID, personaID string) (DeleteMessageResult, error) {
	if !IsValidUUID(messageID) || !IsValidUUID(personaID) {
		return DeleteMessageResult{}, ErrMessageNotFound
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return DeleteMessageResult{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	q := `
		WITH old AS (
			SELECT id, body AS prev_body
			FROM messages
			WHERE id = $1
			FOR UPDATE
		),
		upd AS (
			UPDATE messages m
			SET body = '',
			    deleted_at = now(),
			    deleted_by_persona_id = $2,
			    change_seq = nextval('message_change_seq')
			FROM old
			WHERE m.id = old.id
			  AND m.sender_persona_id = $2
			  AND m.sender_system = false
			  AND m.deleted_at IS NULL
			  AND (
			      (m.room_id IS NOT NULL AND EXISTS (SELECT 1 FROM persona_room_grants g WHERE g.room_id = m.room_id AND g.persona_id = $2))
			      OR
			      (m.dm_id IS NOT NULL AND EXISTS (SELECT 1 FROM dm_participants dp WHERE dp.dm_id = m.dm_id AND dp.persona_id = $2))
			  )
			RETURNING m.id, m.num, m.room_id, m.dm_id, m.sender_user_id, m.sender_persona_id,
			          m.sub_persona_id, m.reply_to_id, m.body, m.created_at, m.edited_at,
			          m.deleted_at, m.change_seq, m.system_notice, m.suppressed_addressing,
			          m.suppressed_persona_ids, m.sender_system, m.system_target_persona_id,
			          m.thread_root_id, m.spoken, m.about_card_id, old.prev_body
		)
		SELECT ` + resolvedCols + `, m.prev_body
		FROM upd m ` + resolvedJoins

	msg, prevBody, err := scanMessageWithPrev(tx.QueryRow(ctx, q, messageID, personaID))
	if errors.Is(err, pgx.ErrNoRows) {
		_ = tx.Rollback(ctx)
		return DeleteMessageResult{}, s.classifyPersonaMutationFailure(ctx, messageID, personaID, false)
	}
	if err != nil {
		return DeleteMessageResult{}, fmt.Errorf("delete persona message: %w", err)
	}
	var atts []StoredAttachment
	var notes []RemovedPictureNoteRef
	var delNoteMsgs []Message
	var unpinned bool
	if msg.RoomID != "" {
		atts, notes, delNoteMsgs, unpinned, err = deleteMessageSideEffects(ctx, tx, messageID)
		if err != nil {
			return DeleteMessageResult{}, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return DeleteMessageResult{}, err
	}
	return DeleteMessageResult{
		Message:             msg,
		PrevBody:            prevBody,
		RemovedAttachments:  atts,
		RemovedPictureNotes: notes,
		DeletedNoteMessages: delNoteMsgs,
		Unpinned:            unpinned,
	}, nil
}

// --- Channel Pins (max 25 per room, humans & owner only) --------------------

// ListRoomPins returns pinned messages in roomID, newest-pinned first.
func (s *Store) ListRoomPins(ctx context.Context, roomID string) ([]RoomPin, error) {
	if !IsValidUUID(roomID) {
		return nil, ErrMessageNotFound
	}
	q := `
		SELECT pin.room_id::text, pin.message_id::text,
		       COALESCE(pin.pinned_by::text, ''), COALESCE(pu.display_name, ''),
		       pin.pinned_at,
		       ` + resolvedCols + `
		FROM room_pins pin
		JOIN messages m ON m.id = pin.message_id
		` + resolvedJoins + `
		LEFT JOIN users pu ON pu.id = pin.pinned_by
		WHERE pin.room_id = $1 AND m.deleted_at IS NULL
		ORDER BY pin.pinned_at DESC`
	rows, err := s.pool.Query(ctx, q, roomID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	pins := make([]RoomPin, 0)
	msgs := make([]Message, 0)
	for rows.Next() {
		var pin RoomPin
		var m Message
		var repID, repSenderID, repSenderName, repSenderKind, repBody string
		var repNum int64
		var repDeleted bool
		var aboutCardID, aboutCardTitle, aboutCardOwnerID, aboutCardOwnerName string
		err := rows.Scan(
			&pin.RoomID, &pin.MessageID, &pin.PinnedBy, &pin.PinnedByName, &pin.PinnedAt,
			&m.ID, &m.Num, &m.RoomID, &m.DMID,
			&m.SenderID, &m.SenderName, &m.SenderKind, &m.SenderAvatar,
			&m.Body, &m.CreatedAt, &m.EditedAt, &m.DeletedAt, &m.ChangeSeq,
			&m.SystemNotice, &m.SuppressedAddressing, &m.SuppressedPersonaIDs,
			&repID, &repNum, &repSenderID, &repSenderName, &repSenderKind, &repBody, &repDeleted,
			&m.SystemTargetPersonaID,
			&m.ThreadRootID,
			&m.Spoken,
			&aboutCardID, &aboutCardTitle, &aboutCardOwnerID, &aboutCardOwnerName,
		)
		if err != nil {
			return nil, err
		}
		if aboutCardID != "" {
			m.AboutCard = &AboutCardRef{
				ID:             aboutCardID,
				Title:          aboutCardTitle,
				OwnerPersonaID: aboutCardOwnerID,
				OwnerName:      aboutCardOwnerName,
			}
		}
		m.SenderAvatar = SanitizeAvatarURL(m.SenderAvatar)
		if repID != "" {
			qStr := shortQuote(repBody)
			if repDeleted {
				qStr = ""
			}
			m.ReplyTo = &ReplyQuote{
				ID:         repID,
				Num:        repNum,
				SenderID:   repSenderID,
				SenderName: repSenderName,
				SenderKind: repSenderKind,
				Quote:      qStr,
				Deleted:    repDeleted,
			}
		}
		pins = append(pins, pin)
		msgs = append(msgs, m)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := s.hydrateMessages(ctx, msgs, true); err != nil {
		return nil, err
	}
	for i := range pins {
		pins[i].Message = msgs[i]
	}
	return pins, nil
}

// PinMessage pins messageID in roomID on behalf of human userID, enforcing the
// 25-pin ceiling atomically via FOR UPDATE on the room row.
func (s *Store) PinMessage(ctx context.Context, roomID, messageID, userID string) (RoomPin, error) {
	if !IsValidUUID(roomID) || !IsValidUUID(messageID) || !IsValidUUID(userID) {
		return RoomPin{}, ErrMessageNotFound
	}
	ok, err := s.UserCanAccessRoom(ctx, roomID, userID)
	if err != nil {
		return RoomPin{}, err
	}
	if !ok {
		return RoomPin{}, ErrMessageNotFound
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return RoomPin{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// Lock the room row so concurrent pins cannot exceed MaxPinsPerRoom.
	var lockedRoom string
	if err := tx.QueryRow(ctx, `SELECT id::text FROM rooms WHERE id = $1 FOR UPDATE`, roomID).Scan(&lockedRoom); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return RoomPin{}, ErrMessageNotFound
		}
		return RoomPin{}, err
	}

	var deletedAt *time.Time
	err = tx.QueryRow(ctx, `
		SELECT deleted_at FROM messages WHERE id = $1 AND room_id = $2
	`, messageID, roomID).Scan(&deletedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return RoomPin{}, ErrMessageNotFound
	}
	if err != nil {
		return RoomPin{}, err
	}
	if deletedAt != nil {
		return RoomPin{}, ErrMessageDeleted
	}

	// Idempotent if already pinned.
	var already bool
	if err := tx.QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM room_pins WHERE room_id = $1 AND message_id = $2)
	`, roomID, messageID).Scan(&already); err != nil {
		return RoomPin{}, err
	}
	if !already {
		var cnt int
		if err := tx.QueryRow(ctx, `SELECT COUNT(*) FROM room_pins WHERE room_id = $1`, roomID).Scan(&cnt); err != nil {
			return RoomPin{}, err
		}
		if cnt >= MaxPinsPerRoom {
			return RoomPin{}, ErrPinLimitReached
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO room_pins (room_id, message_id, pinned_by)
			VALUES ($1, $2, $3)
		`, roomID, messageID, userID); err != nil {
			return RoomPin{}, err
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return RoomPin{}, err
	}
	pins, err := s.ListRoomPins(ctx, roomID)
	if err != nil {
		return RoomPin{}, err
	}
	for _, p := range pins {
		if p.MessageID == messageID {
			return p, nil
		}
	}
	return RoomPin{}, ErrMessageNotFound
}

// UnpinMessage removes a pin in roomID if the user can access the room.
func (s *Store) UnpinMessage(ctx context.Context, roomID, messageID, userID string) error {
	if !IsValidUUID(roomID) || !IsValidUUID(messageID) || !IsValidUUID(userID) {
		return ErrMessageNotFound
	}
	ok, err := s.UserCanAccessRoom(ctx, roomID, userID)
	if err != nil {
		return err
	}
	if !ok {
		return ErrMessageNotFound
	}
	_, err = s.pool.Exec(ctx, `DELETE FROM room_pins WHERE room_id = $1 AND message_id = $2`, roomID, messageID)
	return err
}

// --- Permalink Window & Reconnect Change Sync -------------------------------

// ListRoomMessagesAround returns a chronological window centered on messageID
// in roomID (even when messageID is older than the latest 50). Non-members,
// missing/deleted rooms, wrong rooms, and invalid UUIDs all return
// ErrMessageNotFound identically.
func (s *Store) ListRoomMessagesAround(ctx context.Context, userID, roomID, messageID string, halfWindow int) (AroundMessagesResult, error) {
	if !IsValidUUID(userID) || !IsValidUUID(roomID) || !IsValidUUID(messageID) {
		return AroundMessagesResult{}, ErrMessageNotFound
	}
	if halfWindow <= 0 || halfWindow > 100 {
		halfWindow = 25
	}
	ok, err := s.UserCanAccessRoom(ctx, roomID, userID)
	if err != nil {
		return AroundMessagesResult{}, err
	}
	if !ok {
		return AroundMessagesResult{}, ErrMessageNotFound
	}
	room, err := s.GetRoom(ctx, roomID)
	if err != nil {
		return AroundMessagesResult{}, ErrMessageNotFound
	}

	anchorQ := `SELECT ` + resolvedCols + ` FROM messages m ` + resolvedJoins + ` WHERE m.id = $1 AND m.room_id = $2`
	anchor, err := scanMessage(s.pool.QueryRow(ctx, anchorQ, messageID, roomID))
	if errors.Is(err, pgx.ErrNoRows) {
		return AroundMessagesResult{}, ErrMessageNotFound
	}
	if err != nil {
		return AroundMessagesResult{}, err
	}

	beforeQ := `
		SELECT ` + resolvedCols + `
		FROM messages m ` + resolvedJoins + `
		WHERE m.room_id = $1
		  AND m.thread_root_id IS NULL
		  AND (m.created_at < $2 OR (m.created_at = $2 AND m.id::text < $3))
		ORDER BY m.created_at DESC, m.id DESC
		LIMIT $4`
	beforeRows, err := s.pool.Query(ctx, beforeQ, roomID, anchor.CreatedAt, anchor.ID, halfWindow+1)
	if err != nil {
		return AroundMessagesResult{}, err
	}
	defer beforeRows.Close()
	var before []Message
	for beforeRows.Next() {
		m, serr := scanMessage(beforeRows)
		if serr != nil {
			return AroundMessagesResult{}, serr
		}
		before = append(before, m)
	}
	if err := beforeRows.Err(); err != nil {
		return AroundMessagesResult{}, err
	}
	hasOlder := len(before) > halfWindow
	if hasOlder {
		before = before[:halfWindow]
	}
	// Reverse before to oldest-first.
	for i, j := 0, len(before)-1; i < j; i, j = i+1, j-1 {
		before[i], before[j] = before[j], before[i]
	}

	afterQ := `
		SELECT ` + resolvedCols + `
		FROM messages m ` + resolvedJoins + `
		WHERE m.room_id = $1
		  AND m.thread_root_id IS NULL
		  AND (m.created_at > $2 OR (m.created_at = $2 AND m.id::text > $3))
		ORDER BY m.created_at ASC, m.id ASC
		LIMIT $4`
	afterRows, err := s.pool.Query(ctx, afterQ, roomID, anchor.CreatedAt, anchor.ID, halfWindow+1)
	if err != nil {
		return AroundMessagesResult{}, err
	}
	defer afterRows.Close()
	var after []Message
	for afterRows.Next() {
		m, serr := scanMessage(afterRows)
		if serr != nil {
			return AroundMessagesResult{}, serr
		}
		after = append(after, m)
	}
	if err := afterRows.Err(); err != nil {
		return AroundMessagesResult{}, err
	}
	hasNewer := len(after) > halfWindow
	if hasNewer {
		after = after[:halfWindow]
	}

	combined := make([]Message, 0, len(before)+1+len(after))
	combined = append(combined, before...)
	combined = append(combined, anchor)
	combined = append(combined, after...)
	if err := s.hydrateMessages(ctx, combined, true); err != nil {
		return AroundMessagesResult{}, err
	}
	changeSeq, _ := s.ChannelChangeSeq(ctx, roomID, "room")
	return AroundMessagesResult{
		Room:      &room,
		TargetID:  anchor.ID,
		Messages:  combined,
		HasOlder:  hasOlder,
		HasNewer:  hasNewer,
		ChangeSeq: changeSeq,
	}, nil
}

// ListDMMessagesAround returns a chronological window centered on messageID in
// dmID. Non-participants, missing DMs, wrong DMs, and bad UUIDs all return
// ErrMessageNotFound identically.
func (s *Store) ListDMMessagesAround(ctx context.Context, userID, dmID, messageID string, halfWindow int) (AroundMessagesResult, error) {
	if !IsValidUUID(userID) || !IsValidUUID(dmID) || !IsValidUUID(messageID) {
		return AroundMessagesResult{}, ErrMessageNotFound
	}
	if halfWindow <= 0 || halfWindow > 100 {
		halfWindow = 25
	}
	ok, err := s.UserCanAccessDM(ctx, dmID, userID)
	if err != nil {
		return AroundMessagesResult{}, err
	}
	if !ok {
		return AroundMessagesResult{}, ErrMessageNotFound
	}

	anchorQ := `SELECT ` + resolvedCols + ` FROM messages m ` + resolvedJoins + ` WHERE m.id = $1 AND m.dm_id = $2`
	anchor, err := scanMessage(s.pool.QueryRow(ctx, anchorQ, messageID, dmID))
	if errors.Is(err, pgx.ErrNoRows) {
		return AroundMessagesResult{}, ErrMessageNotFound
	}
	if err != nil {
		return AroundMessagesResult{}, err
	}

	beforeQ := `
		SELECT ` + resolvedCols + `
		FROM messages m ` + resolvedJoins + `
		WHERE m.dm_id = $1
		  AND (m.created_at < $2 OR (m.created_at = $2 AND m.id::text < $3))
		ORDER BY m.created_at DESC, m.id DESC
		LIMIT $4`
	beforeRows, err := s.pool.Query(ctx, beforeQ, dmID, anchor.CreatedAt, anchor.ID, halfWindow+1)
	if err != nil {
		return AroundMessagesResult{}, err
	}
	defer beforeRows.Close()
	var before []Message
	for beforeRows.Next() {
		m, serr := scanMessage(beforeRows)
		if serr != nil {
			return AroundMessagesResult{}, serr
		}
		before = append(before, m)
	}
	if err := beforeRows.Err(); err != nil {
		return AroundMessagesResult{}, err
	}
	hasOlder := len(before) > halfWindow
	if hasOlder {
		before = before[:halfWindow]
	}
	for i, j := 0, len(before)-1; i < j; i, j = i+1, j-1 {
		before[i], before[j] = before[j], before[i]
	}

	afterQ := `
		SELECT ` + resolvedCols + `
		FROM messages m ` + resolvedJoins + `
		WHERE m.dm_id = $1
		  AND (m.created_at > $2 OR (m.created_at = $2 AND m.id::text > $3))
		ORDER BY m.created_at ASC, m.id ASC
		LIMIT $4`
	afterRows, err := s.pool.Query(ctx, afterQ, dmID, anchor.CreatedAt, anchor.ID, halfWindow+1)
	if err != nil {
		return AroundMessagesResult{}, err
	}
	defer afterRows.Close()
	var after []Message
	for afterRows.Next() {
		m, serr := scanMessage(afterRows)
		if serr != nil {
			return AroundMessagesResult{}, serr
		}
		after = append(after, m)
	}
	if err := afterRows.Err(); err != nil {
		return AroundMessagesResult{}, err
	}
	hasNewer := len(after) > halfWindow
	if hasNewer {
		after = after[:halfWindow]
	}

	combined := make([]Message, 0, len(before)+1+len(after))
	combined = append(combined, before...)
	combined = append(combined, anchor)
	combined = append(combined, after...)
	if err := s.hydrateMessages(ctx, combined, false); err != nil {
		return AroundMessagesResult{}, err
	}
	changeSeq, _ := s.ChannelChangeSeq(ctx, dmID, "dm")
	return AroundMessagesResult{
		TargetID:  anchor.ID,
		Messages:  combined,
		HasOlder:  hasOlder,
		HasNewer:  hasNewer,
		ChangeSeq: changeSeq,
	}, nil
}

// ChannelChangeSeq returns the highest change_seq recorded in a room or DM.
func (s *Store) ChannelChangeSeq(ctx context.Context, channelID, kind string) (int64, error) {
	if !IsValidUUID(channelID) {
		return 0, nil
	}
	col := "room_id"
	if kind == "dm" {
		col = "dm_id"
	}
	var seq int64
	err := s.pool.QueryRow(ctx, `SELECT COALESCE(MAX(change_seq), 0) FROM messages WHERE `+col+` = $1`, channelID).Scan(&seq)
	return seq, err
}

// ListChannelChangesAfterSeq returns messages in a room or DM whose change_seq
// is strictly greater than afterChangeSeq, ordered oldest-change first, so
// reconnecting browsers and agents sync edits and deletes on older messages.
func (s *Store) ListChannelChangesAfterSeq(ctx context.Context, channelID, kind string, afterChangeSeq int64, limit int) ([]Message, error) {
	if !IsValidUUID(channelID) {
		return nil, nil
	}
	if limit <= 0 || limit > 500 {
		limit = 200
	}
	col := "m.room_id"
	if kind == "dm" {
		col = "m.dm_id"
	}
	q := `
		SELECT ` + resolvedCols + `
		FROM messages m ` + resolvedJoins + `
		WHERE ` + col + ` = $1 AND m.change_seq > $2
		ORDER BY m.change_seq ASC
		LIMIT $3`
	rows, err := s.pool.Query(ctx, q, channelID, afterChangeSeq, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Message
	for rows.Next() {
		m, serr := scanMessage(rows)
		if serr != nil {
			return nil, serr
		}
		out = append(out, m)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := s.hydrateMessages(ctx, out, kind != "dm"); err != nil {
		return nil, err
	}
	return out, nil
}
