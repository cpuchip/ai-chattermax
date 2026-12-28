package store

import (
	"context"
	"fmt"
	"strconv"
	"strings"
)

// resolvedCols is the SELECT list that resolves a message's sender (human or
// persona, with an optional sub-persona display override) and any replied-to
// message's short quote for rendering.
const resolvedCols = `
	m.id,
	COALESCE(m.num, 0),
	COALESCE(m.room_id::text, ''),
	COALESCE(m.dm_id::text, ''),
	CASE WHEN m.sender_system THEN 'system' ELSE COALESCE(m.sender_persona_id::text, m.sender_user_id::text) END AS sender_id,
	CASE WHEN m.sender_system THEN 'Chattermax' ELSE COALESCE(sp.display_name, p.display_name, u.display_name) END AS sender_name,
	CASE WHEN m.sender_system THEN 'system' WHEN m.sender_persona_id IS NOT NULL THEN 'persona' ELSE 'human' END AS sender_kind,
	COALESCE(p.avatar_url, u.avatar_url, '') AS sender_avatar,
	m.body, m.created_at,
	COALESCE(rm.id::text, '') AS reply_id,
	COALESCE(rm.num, 0) AS reply_num,
	CASE WHEN rm.sender_system THEN 'system' ELSE COALESCE(rm.sender_persona_id::text, rm.sender_user_id::text, '') END AS reply_sender_id,
	CASE WHEN rm.sender_system THEN 'Chattermax' ELSE COALESCE(rsp.display_name, rp.display_name, ru.display_name, '') END AS reply_sender_name,
	CASE WHEN rm.id IS NULL THEN '' WHEN rm.sender_system THEN 'system' WHEN rm.sender_persona_id IS NOT NULL THEN 'persona' ELSE 'human' END AS reply_sender_kind,
	COALESCE(rm.body, '') AS reply_body,
	COALESCE(m.system_target_persona_id::text, '') AS system_target_persona_id`

const resolvedJoins = `
	LEFT JOIN users u           ON u.id   = m.sender_user_id
	LEFT JOIN personas p        ON p.id   = m.sender_persona_id
	LEFT JOIN sub_personas sp   ON sp.id  = m.sub_persona_id
	LEFT JOIN messages rm       ON rm.id  = m.reply_to_id
	LEFT JOIN users ru          ON ru.id  = rm.sender_user_id
	LEFT JOIN personas rp       ON rp.id  = rm.sender_persona_id
	LEFT JOIN sub_personas rsp  ON rsp.id = rm.sub_persona_id`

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
	err := row.Scan(
		&m.ID, &m.Num, &m.RoomID, &m.DMID,
		&m.SenderID, &m.SenderName, &m.SenderKind, &m.SenderAvatar,
		&m.Body, &m.CreatedAt,
		&repID, &repNum, &repSenderID, &repSenderName, &repSenderKind, &repBody,
		&m.SystemTargetPersonaID,
	)
	if err == nil && repID != "" {
		m.ReplyTo = &ReplyQuote{
			ID:         repID,
			Num:        repNum,
			SenderID:   repSenderID,
			SenderName: repSenderName,
			SenderKind: repSenderKind,
			Quote:      shortQuote(repBody),
		}
	}
	return m, err
}

// InsertRoomUserMessage stores a human's room message and returns it resolved.
func (s *Store) InsertRoomUserMessage(ctx context.Context, roomID, userID, body string) (Message, error) {
	return s.insertRoomMessage(ctx, roomID, &userID, nil, nil, nil, body)
}

// InsertRoomUserMessageReply stores a human's room reply and returns it resolved.
func (s *Store) InsertRoomUserMessageReply(ctx context.Context, roomID, userID, body string, replyToID *string) (Message, error) {
	return s.insertRoomMessage(ctx, roomID, &userID, nil, nil, replyToID, body)
}

// InsertRoomPersonaMessage stores a persona's room message (optionally under a
// sub-persona) and returns it resolved.
func (s *Store) InsertRoomPersonaMessage(ctx context.Context, roomID, personaID string, subPersonaID *string, body string) (Message, error) {
	return s.insertRoomMessage(ctx, roomID, nil, &personaID, subPersonaID, nil, body)
}

// InsertRoomPersonaMessageReply stores a persona's room reply and returns it resolved.
func (s *Store) InsertRoomPersonaMessageReply(ctx context.Context, roomID, personaID string, subPersonaID, replyToID *string, body string) (Message, error) {
	return s.insertRoomMessage(ctx, roomID, nil, &personaID, subPersonaID, replyToID, body)
}

func (s *Store) insertRoomMessage(ctx context.Context, roomID string, userID, personaID, subPersonaID, replyToID *string, body string) (Message, error) {
	q := `
		WITH ins AS (
			INSERT INTO messages (room_id, sender_user_id, sender_persona_id, sub_persona_id, reply_to_id, body)
			VALUES ($1, $2, $3, $4, $5, $6)
			RETURNING id, num, room_id, dm_id, sender_user_id, sender_persona_id, sub_persona_id, reply_to_id, body, created_at, sender_system, system_target_persona_id
		)
		SELECT ` + resolvedCols + `
		FROM ins m ` + resolvedJoins
	m, err := scanMessage(s.pool.QueryRow(ctx, q, roomID, userID, personaID, subPersonaID, replyToID, body))
	if err != nil {
		return Message{}, fmt.Errorf("insert room message: %w", err)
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
		WHERE m.room_id = $1 AND m.tsv @@ websearch_to_tsquery('english', $2)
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
