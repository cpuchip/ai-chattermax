package store

import (
	"context"
	"fmt"
	"strconv"
	"strings"
)

const messageReturningCols = `id, num, room_id, dm_id, sender_user_id, sender_persona_id, sub_persona_id, reply_to_id, body, created_at, edited_at, deleted_at, change_seq, system_notice, suppressed_addressing, suppressed_persona_ids, sender_system, system_target_persona_id, thread_root_id, spoken, about_card_id`

// resolvedCols is the SELECT list that resolves a message's sender (human or
// persona, with an optional sub-persona display override) and any replied-to
// message's short quote for rendering.
const resolvedCols = `
	m.id,
	COALESCE(m.num, 0),
	COALESCE(m.room_id::text, ''),
	COALESCE(m.dm_id::text, ''),
	CASE WHEN m.sender_system THEN 'system' ELSE COALESCE(m.sender_persona_id::text, m.sender_user_id::text) END AS sender_id,
	CASE WHEN m.system_notice OR m.sender_system THEN 'Chattermax' ELSE COALESCE(sp.display_name, p.display_name, u.display_name) END AS sender_name,
	CASE WHEN m.system_notice OR m.sender_system THEN 'system' WHEN m.sender_persona_id IS NOT NULL THEN 'persona' ELSE 'human' END AS sender_kind,
	CASE WHEN m.system_notice OR m.sender_system THEN '' ELSE COALESCE(p.avatar_url, u.avatar_url, '') END AS sender_avatar,
	CASE WHEN m.deleted_at IS NOT NULL THEN '' ELSE m.body END AS body,
	m.created_at,
	m.edited_at,
	m.deleted_at,
	COALESCE(m.change_seq, 0) AS change_seq,
	m.system_notice, m.suppressed_addressing,
	COALESCE(m.suppressed_persona_ids, '{}'),
	COALESCE(rm.id::text, '') AS reply_id,
	COALESCE(rm.num, 0) AS reply_num,
	CASE WHEN rm.sender_system THEN 'system' ELSE COALESCE(rm.sender_persona_id::text, rm.sender_user_id::text, '') END AS reply_sender_id,
	CASE WHEN rm.system_notice OR rm.sender_system THEN 'Chattermax' ELSE COALESCE(rsp.display_name, rp.display_name, ru.display_name, '') END AS reply_sender_name,
	CASE WHEN rm.id IS NULL THEN '' WHEN rm.system_notice OR rm.sender_system THEN 'system' WHEN rm.sender_persona_id IS NOT NULL THEN 'persona' ELSE 'human' END AS reply_sender_kind,
	CASE WHEN rm.deleted_at IS NOT NULL THEN '' ELSE COALESCE(rm.body, '') END AS reply_body,
	(rm.deleted_at IS NOT NULL) AS reply_deleted,
	COALESCE(m.system_target_persona_id::text, '') AS system_target_persona_id,
	COALESCE(m.thread_root_id::text, '') AS thread_root_id,
	COALESCE(m.spoken, false) AS spoken,
	COALESCE(ac.id::text, '') AS about_card_id,
	COALESCE(ac.title, '') AS about_card_title,
	COALESCE(ac.owner_persona_id::text, '') AS about_card_owner_persona_id,
	COALESCE(ac.owner_persona_name, '') AS about_card_owner_name`

const resolvedJoins = `
	LEFT JOIN users u           ON u.id   = m.sender_user_id
	LEFT JOIN personas p        ON p.id   = m.sender_persona_id
	LEFT JOIN sub_personas sp   ON sp.id  = m.sub_persona_id
	LEFT JOIN messages rm       ON rm.id  = m.reply_to_id
	LEFT JOIN users ru          ON ru.id  = rm.sender_user_id
	LEFT JOIN personas rp       ON rp.id  = rm.sender_persona_id
	LEFT JOIN sub_personas rsp  ON rsp.id = rm.sub_persona_id
	LEFT JOIN cards ac          ON ac.id  = m.about_card_id`

func shortQuote(body string) string {
	s := strings.Join(strings.Fields(body), " ")
	runes := []rune(s)
	if len(runes) > 120 {
		return string(runes[:117]) + "..."
	}
	return s
}

func scanMessage(row interface {
	Scan(...any) error
}) (Message, error) {
	var m Message
	var repID, repSenderID, repSenderName, repSenderKind, repBody string
	var repNum int64
	var repDeleted bool
	var aboutCardID, aboutCardTitle, aboutCardOwnerPersonaID, aboutCardOwnerName string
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
	return m, err
}

// InsertRoomUserMessage stores a human's room message and returns it resolved.
func (s *Store) InsertRoomUserMessage(ctx context.Context, roomID, userID, body string) (Message, error) {
	return s.insertRoomMessage(ctx, roomID, &userID, nil, nil, nil, nil, body, false)
}

// InsertRoomUserMessageReply stores a human's room reply and returns it resolved.
func (s *Store) InsertRoomUserMessageReply(ctx context.Context, roomID, userID, body string, replyToID *string) (Message, error) {
	return s.insertRoomMessage(ctx, roomID, &userID, nil, nil, replyToID, nil, body, false)
}

// InsertRoomPersonaMessage stores a persona's room message (optionally under a
// sub-persona) and returns it resolved.
func (s *Store) InsertRoomPersonaMessage(ctx context.Context, roomID, personaID string, subPersonaID *string, body string) (Message, error) {
	return s.insertRoomMessage(ctx, roomID, nil, &personaID, subPersonaID, nil, nil, body, false)
}

// InsertRoomPersonaMessageReply stores a persona's room reply and returns it resolved.
func (s *Store) InsertRoomPersonaMessageReply(ctx context.Context, roomID, personaID string, subPersonaID, replyToID *string, body string) (Message, error) {
	return s.insertRoomMessage(ctx, roomID, nil, &personaID, subPersonaID, replyToID, nil, body, false)
}

// InsertRoomSystemNotice stores a server-authored room state line.
// It keeps sender_user_id non-null (for backward compatibility with older
// binaries) while marking system_notice=true and suppressed_addressing=true.
func (s *Store) InsertRoomSystemNotice(ctx context.Context, roomID, actorUserID, body string) (Message, error) {
	q := `
		WITH ins AS (
			INSERT INTO messages (room_id, sender_user_id, body, system_notice, suppressed_addressing)
			VALUES ($1, $2, $3, true, true)
			RETURNING ` + messageReturningCols + `
		)
		SELECT ` + resolvedCols + `
		FROM ins m ` + resolvedJoins
	m, err := scanMessage(s.pool.QueryRow(ctx, q, roomID, actorUserID, body))
	if err != nil {
		return Message{}, fmt.Errorf("insert room system notice: %w", err)
	}
	return m, nil
}

// MarkMessageAddressingSuppressed marks a message as having had its persona
// addressing suppressed at send time (e.g. sent by an agent during a room STOP)
// so later reconnect catch-up after Resume never floods or wakes agents for it.
func (s *Store) MarkMessageAddressingSuppressed(ctx context.Context, messageID string) error {
	_, err := s.pool.Exec(ctx, `UPDATE messages SET suppressed_addressing = true WHERE id = $1`, messageID)
	return err
}

// MarkMessageSuppressedPersonas records specific persona IDs whose addressing
// was suppressed at send time (e.g. a paused persona on a multi-mention message)
// so a later unpause + reconnect catch-up never wakes those personas for it.
func (s *Store) MarkMessageSuppressedPersonas(ctx context.Context, messageID string, personaIDs []string) error {
	if len(personaIDs) == 0 {
		return nil
	}
	_, err := s.pool.Exec(ctx, `UPDATE messages SET suppressed_persona_ids = $2 WHERE id = $1`, messageID, personaIDs)
	return err
}

// AddMessageSuppressedPersonas atomically appends persona IDs into
// suppressed_persona_ids without overwriting IDs already recorded.
func (s *Store) AddMessageSuppressedPersonas(ctx context.Context, messageID string, personaIDs []string) error {
	if len(personaIDs) == 0 {
		return nil
	}
	_, err := s.pool.Exec(ctx, `
		UPDATE messages
		SET suppressed_persona_ids = (
			SELECT COALESCE(array_agg(DISTINCT id), '{}'::text[])
			FROM unnest(COALESCE(suppressed_persona_ids, '{}'::text[]) || $2::text[]) AS id
		)
		WHERE id = $1`, messageID, personaIDs)
	return err
}

func (s *Store) insertRoomMessage(ctx context.Context, roomID string, userID, personaID, subPersonaID, replyToID, threadRootID *string, body string, spoken bool) (Message, error) {
	return s.insertRoomMessageAboutCard(ctx, roomID, userID, personaID, subPersonaID, replyToID, threadRootID, body, spoken, nil)
}

func (s *Store) insertRoomMessageAboutCard(ctx context.Context, roomID string, userID, personaID, subPersonaID, replyToID, threadRootID *string, body string, spoken bool, aboutCardID *string) (Message, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Message{}, fmt.Errorf("begin room message: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if personaID != nil && *personaID != "" {
		if err := CheckPersonaCanWriteRoomTx(ctx, tx, roomID, *personaID); err != nil {
			return Message{}, err
		}
	}
	q := `
		WITH ins AS (
			INSERT INTO messages (room_id, sender_user_id, sender_persona_id, sub_persona_id, reply_to_id, thread_root_id, body, spoken, about_card_id)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
			RETURNING ` + messageReturningCols + `
		)
		SELECT ` + resolvedCols + `
		FROM ins m ` + resolvedJoins
	m, err := scanMessage(tx.QueryRow(ctx, q, roomID, userID, personaID, subPersonaID, replyToID, threadRootID, body, spoken, aboutCardID))
	if err != nil {
		return Message{}, fmt.Errorf("insert room message: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return Message{}, fmt.Errorf("commit room message: %w", err)
	}
	return m, nil
}

// GetMessageByNum loads one message by its monotonic #num, with reactions attached.
func (s *Store) GetMessageByNum(ctx context.Context, num int64) (Message, error) {
	q := `SELECT ` + resolvedCols + ` FROM messages m ` + resolvedJoins + ` WHERE m.num = $1`
	m, err := scanMessage(s.pool.QueryRow(ctx, q, num))
	if err != nil {
		return Message{}, err
	}
	msgs := []Message{m}
	if err := s.attachReactions(ctx, msgs); err != nil {
		return Message{}, err
	}
	if err := s.attachAttachments(ctx, msgs); err != nil {
		return Message{}, err
	}
	if err := s.attachPictureSpots(ctx, msgs); err != nil {
		return Message{}, err
	}
	if err := s.attachThreadSummaries(ctx, msgs); err != nil {
		return Message{}, err
	}
	if err := s.attachCardAnsweredHumanBody(ctx, msgs); err != nil {
		return Message{}, err
	}
	return msgs[0], nil
}

// ResolveMessageIDInChannel resolves either a message UUID or a "#num"/"num"
// string to a message UUID belonging to channelID.
func (s *Store) ResolveMessageIDInChannel(ctx context.Context, channelID, ref string) (string, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return "", nil
	}
	numStr := strings.TrimPrefix(ref, "#")
	if n, err := strconv.ParseInt(numStr, 10, 64); err == nil && n > 0 {
		var id string
		err := s.pool.QueryRow(ctx, `
			SELECT id::text FROM messages
			WHERE num = $1 AND (room_id::text = $2 OR dm_id::text = $2)`, n, channelID).Scan(&id)
		return id, err
	}
	var id string
	err := s.pool.QueryRow(ctx, `
		SELECT id::text FROM messages
		WHERE id::text = $1 AND (room_id::text = $2 OR dm_id::text = $2)`, ref, channelID).Scan(&id)
	return id, err
}

// ListRoomMessages returns the most recent messages in a room, oldest-first.
func (s *Store) ListRoomMessages(ctx context.Context, roomID string, limit int) ([]Message, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	q := `
		SELECT * FROM (
			SELECT ` + resolvedCols + `
			FROM messages m ` + resolvedJoins + `
			WHERE m.room_id = $1
			ORDER BY m.created_at DESC
			LIMIT $2
		) t ORDER BY t.created_at ASC`
	rows, err := s.pool.Query(ctx, q, roomID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Message
	for rows.Next() {
		m, err := scanMessage(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := s.attachReactions(ctx, out); err != nil {
		return nil, err
	}
	if err := s.attachAttachments(ctx, out); err != nil {
		return nil, err
	}
	if err := s.attachPictureSpots(ctx, out); err != nil {
		return nil, err
	}
	if err := s.attachThreadSummaries(ctx, out); err != nil {
		return nil, err
	}
	if err := s.attachCardAnsweredHumanBody(ctx, out); err != nil {
		return nil, err
	}
	return out, nil
}

// ListRoomMessagesAfter returns messages in roomID strictly newer than afterID,
// oldest-first. If afterID is not found in this room, returns the latest limit
// messages as a safe fallback.
func (s *Store) ListRoomMessagesAfter(ctx context.Context, roomID, afterID string, limit int) ([]Message, error) {
	if afterID == "" {
		return s.ListRoomMessages(ctx, roomID, limit)
	}
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	var anchorCreated any
	if err := s.pool.QueryRow(ctx,
		`SELECT created_at FROM messages WHERE id = $1 AND room_id = $2`, afterID, roomID,
	).Scan(&anchorCreated); err != nil {
		return s.ListRoomMessages(ctx, roomID, limit)
	}
	q := `
		SELECT ` + resolvedCols + `
		FROM messages m ` + resolvedJoins + `
		WHERE m.room_id = $1
		  AND (m.created_at > $2 OR (m.created_at = $2 AND m.id::text > $3))
		ORDER BY m.created_at ASC, m.id ASC
		LIMIT $4`
	rows, err := s.pool.Query(ctx, q, roomID, anchorCreated, afterID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Message
	for rows.Next() {
		m, err := scanMessage(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := s.attachReactions(ctx, out); err != nil {
		return nil, err
	}
	if err := s.attachAttachments(ctx, out); err != nil {
		return nil, err
	}
	if err := s.attachPictureSpots(ctx, out); err != nil {
		return nil, err
	}
	if err := s.attachThreadSummaries(ctx, out); err != nil {
		return nil, err
	}
	if err := s.attachCardAnsweredHumanBody(ctx, out); err != nil {
		return nil, err
	}
	return out, nil
}

// ListRoomMessagesAfterNum returns messages in roomID with num > afterNum,
// ordered oldest-first (by monotonic num).
func (s *Store) ListRoomMessagesAfterNum(ctx context.Context, roomID string, afterNum int64, limit int) ([]Message, error) {
	if afterNum <= 0 {
		return s.ListRoomMessages(ctx, roomID, limit)
	}
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	q := `
		SELECT ` + resolvedCols + `
		FROM messages m ` + resolvedJoins + `
		WHERE m.room_id = $1 AND m.num > $2
		ORDER BY m.num ASC
		LIMIT $3`
	rows, err := s.pool.Query(ctx, q, roomID, afterNum, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Message
	for rows.Next() {
		m, err := scanMessage(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := s.attachReactions(ctx, out); err != nil {
		return nil, err
	}
	if err := s.attachAttachments(ctx, out); err != nil {
		return nil, err
	}
	if err := s.attachPictureSpots(ctx, out); err != nil {
		return nil, err
	}
	if err := s.attachThreadSummaries(ctx, out); err != nil {
		return nil, err
	}
	if err := s.attachCardAnsweredHumanBody(ctx, out); err != nil {
		return nil, err
	}
	return out, nil
}

// SearchRoomMessages runs a full-text search over a room's messages.
func (s *Store) SearchRoomMessages(ctx context.Context, roomID, query string, limit int) ([]Message, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	q := `
		SELECT ` + resolvedCols + `
		FROM messages m ` + resolvedJoins + `
		WHERE m.room_id = $1 AND m.deleted_at IS NULL AND m.tsv @@ websearch_to_tsquery('english', $2)
		ORDER BY m.created_at DESC
		LIMIT $3`
	rows, err := s.pool.Query(ctx, q, roomID, query, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Message
	for rows.Next() {
		m, err := scanMessage(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}
