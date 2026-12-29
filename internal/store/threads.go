package store

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// ErrThreadNotFound indicates a missing or inaccessible thread root in a room.
var ErrThreadNotFound = errors.New("thread not found")

// ThreadSummary is computed live from messages (never a stored counter) so
// deletions automatically update the count and last responder.
type ThreadSummary struct {
	Count          int       `json:"count"`
	LastAt         time.Time `json:"lastAt"`
	LastSender     string    `json:"lastSender"`
	LastSenderKind string    `json:"lastSenderKind"`
}

// ResolveThreadRootInChannel resolves a message UUID or #num in roomID to its
// canonical top-level thread root ID (one level only: if the target is itself a
// thread reply, returns its thread_root_id). Refuses cross-room references.
func (s *Store) ResolveThreadRootInChannel(ctx context.Context, roomID, ref string) (string, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" || !IsValidUUID(roomID) {
		return "", ErrThreadNotFound
	}
	var id, existingRoot string
	var err error
	numStr := strings.TrimPrefix(ref, "#")
	if n, nerr := strconv.ParseInt(numStr, 10, 64); nerr == nil && n > 0 {
		err = s.pool.QueryRow(ctx, `
			SELECT id::text, COALESCE(thread_root_id::text, '')
			FROM messages
			WHERE num = $1 AND room_id = $2::uuid`, n, roomID).Scan(&id, &existingRoot)
	} else {
		if !IsValidUUID(ref) {
			return "", ErrThreadNotFound
		}
		err = s.pool.QueryRow(ctx, `
			SELECT id::text, COALESCE(thread_root_id::text, '')
			FROM messages
			WHERE id = $1::uuid AND room_id = $2::uuid`, ref, roomID).Scan(&id, &existingRoot)
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrThreadNotFound
	}
	if err != nil {
		return "", err
	}
	if existingRoot != "" {
		return existingRoot, nil
	}
	return id, nil
}

// ThreadRootForMessageInChannel returns the existing thread_root_id of a
// message in roomID, or "" if the message is top-level (not inside a thread).
// Used so older clients (e.g. attached agents) that only pass replyTo on a
// thread message automatically land in that same thread.
func (s *Store) ThreadRootForMessageInChannel(ctx context.Context, roomID, messageID string) (string, error) {
	if !IsValidUUID(roomID) || !IsValidUUID(messageID) {
		return "", nil
	}
	var existingRoot string
	err := s.pool.QueryRow(ctx, `
		SELECT COALESCE(thread_root_id::text, '')
		FROM messages
		WHERE id = $1::uuid AND room_id = $2::uuid`, messageID, roomID).Scan(&existingRoot)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return existingRoot, err
}

// InsertRoomUserMessageInThread stores a human's room message inside a thread.
func (s *Store) InsertRoomUserMessageInThread(ctx context.Context, roomID, userID, body string, replyToID, threadRootID *string) (Message, error) {
	return s.insertRoomMessage(ctx, roomID, &userID, nil, nil, replyToID, threadRootID, body, false)
}

// InsertRoomUserMessageInThreadSpoken stores a human's room message (optionally
// inside a thread) with the spoken hint.
func (s *Store) InsertRoomUserMessageInThreadSpoken(ctx context.Context, roomID, userID, body string, replyToID, threadRootID *string, spoken bool) (Message, error) {
	return s.insertRoomMessage(ctx, roomID, &userID, nil, nil, replyToID, threadRootID, body, spoken)
}

// InsertRoomUserMessageInThreadSpokenAboutCard stores a human's room message
// with optional spoken hint and linked decision card id.
func (s *Store) InsertRoomUserMessageInThreadSpokenAboutCard(ctx context.Context, roomID, userID, body string, replyToID, threadRootID *string, spoken bool, aboutCardID *string) (Message, error) {
	return s.insertRoomMessageAboutCard(ctx, roomID, &userID, nil, nil, replyToID, threadRootID, body, spoken, aboutCardID)
}

// InsertRoomPersonaMessageInThread stores a persona's room message inside a thread.
func (s *Store) InsertRoomPersonaMessageInThread(ctx context.Context, roomID, personaID string, subPersonaID, replyToID, threadRootID *string, body string) (Message, error) {
	return s.insertRoomMessage(ctx, roomID, nil, &personaID, subPersonaID, replyToID, threadRootID, body, false)
}

// InsertRoomPersonaMessageInThreadAboutCard stores a persona's room message
// with an optional linked decision card id.
func (s *Store) InsertRoomPersonaMessageInThreadAboutCard(ctx context.Context, roomID, personaID string, subPersonaID, replyToID, threadRootID *string, body string, aboutCardID *string) (Message, error) {
	return s.insertRoomMessageAboutCard(ctx, roomID, nil, &personaID, subPersonaID, replyToID, threadRootID, body, false, aboutCardID)
}

// ListRoomMessagesTopLevel returns the most recent top-level messages
// (thread_root_id IS NULL) in a room, oldest-first, with live thread summaries.
func (s *Store) ListRoomMessagesTopLevel(ctx context.Context, roomID string, limit int) ([]Message, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	q := `
		SELECT * FROM (
			SELECT ` + resolvedCols + `
			FROM messages m ` + resolvedJoins + `
			WHERE m.room_id = $1 AND m.thread_root_id IS NULL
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

// ListThreadMessages loads the canonical root message and the most recent
// live replies in that thread (oldest-first), plus total live reply count.
// Even if the root message body was cleared by delete, the root shell and
// all live replies below it remain readable.
func (s *Store) ListThreadMessages(ctx context.Context, roomID, messageRef string, limit int) (Message, []Message, int, error) {
	if limit <= 0 || limit > 200 {
		limit = 100
	}
	rootID, err := s.ResolveThreadRootInChannel(ctx, roomID, messageRef)
	if err != nil {
		return Message{}, nil, 0, err
	}
	rootQ := `SELECT ` + resolvedCols + ` FROM messages m ` + resolvedJoins + ` WHERE m.id = $1::uuid AND m.room_id = $2::uuid`
	root, err := scanMessage(s.pool.QueryRow(ctx, rootQ, rootID, roomID))
	if errors.Is(err, pgx.ErrNoRows) {
		return Message{}, nil, 0, ErrThreadNotFound
	}
	if err != nil {
		return Message{}, nil, 0, fmt.Errorf("load thread root: %w", err)
	}
	rootSlice := []Message{root}
	if err := s.attachReactions(ctx, rootSlice); err != nil {
		return Message{}, nil, 0, err
	}
	if err := s.attachAttachments(ctx, rootSlice); err != nil {
		return Message{}, nil, 0, err
	}
	if err := s.attachPictureSpots(ctx, rootSlice); err != nil {
		return Message{}, nil, 0, err
	}
	if err := s.attachThreadSummaries(ctx, rootSlice); err != nil {
		return Message{}, nil, 0, err
	}
	if err := s.attachCardAnsweredHumanBody(ctx, rootSlice); err != nil {
		return Message{}, nil, 0, err
	}
	root = rootSlice[0]

	var total int
	if err := s.pool.QueryRow(ctx, `
		SELECT COUNT(*)
		FROM messages m
		WHERE m.room_id = $1::uuid
		  AND m.thread_root_id = $2::uuid
		  AND m.deleted_at IS NULL
		  AND (m.body <> '' OR EXISTS (
		      SELECT 1 FROM message_attachments ma
		      WHERE ma.message_id = m.id AND ma.removed_at IS NULL
		  ))
	`, roomID, rootID).Scan(&total); err != nil {
		return Message{}, nil, 0, fmt.Errorf("count thread messages: %w", err)
	}

	q := `
		SELECT * FROM (
			SELECT ` + resolvedCols + `
			FROM messages m ` + resolvedJoins + `
			WHERE m.room_id = $1::uuid
			  AND m.thread_root_id = $2::uuid
			  AND m.deleted_at IS NULL
			  AND (m.body <> '' OR EXISTS (
			      SELECT 1 FROM message_attachments ma
			      WHERE ma.message_id = m.id AND ma.removed_at IS NULL
			  ))
			ORDER BY m.created_at DESC, m.id DESC
			LIMIT $3
		) t ORDER BY t.created_at ASC, t.id ASC`
	rows, err := s.pool.Query(ctx, q, roomID, rootID, limit)
	if err != nil {
		return Message{}, nil, 0, fmt.Errorf("list thread messages: %w", err)
	}
	defer rows.Close()
	replies := make([]Message, 0)
	for rows.Next() {
		m, err := scanMessage(rows)
		if err != nil {
			return Message{}, nil, 0, err
		}
		replies = append(replies, m)
	}
	if err := rows.Err(); err != nil {
		return Message{}, nil, 0, err
	}
	if err := s.attachReactions(ctx, replies); err != nil {
		return Message{}, nil, 0, err
	}
	if err := s.attachAttachments(ctx, replies); err != nil {
		return Message{}, nil, 0, err
	}
	if err := s.attachPictureSpots(ctx, replies); err != nil {
		return Message{}, nil, 0, err
	}
	return root, replies, total, nil
}

// attachThreadSummaries populates m.Thread on top-level messages by counting
// live (non-deleted) replies dynamically.
func (s *Store) attachThreadSummaries(ctx context.Context, msgs []Message) error {
	if len(msgs) == 0 {
		return nil
	}
	rootIDs := make([]string, 0, len(msgs))
	byID := make(map[string]int, len(msgs))
	for i, m := range msgs {
		if m.ThreadRootID == "" && IsValidUUID(m.ID) {
			rootIDs = append(rootIDs, m.ID)
			byID[m.ID] = i
		}
	}
	if len(rootIDs) == 0 {
		return nil
	}
	rows, err := s.pool.Query(ctx, `
		WITH live AS (
			SELECT m.thread_root_id,
			       m.created_at,
			       m.id,
			       CASE WHEN m.sender_system THEN 'Chattermax' ELSE COALESCE(sp.display_name, p.display_name, u.display_name, '') END AS sender_name,
			       CASE WHEN m.sender_system THEN 'system' WHEN m.sender_persona_id IS NOT NULL THEN 'persona' ELSE 'human' END AS sender_kind,
			       COUNT(*) OVER (PARTITION BY m.thread_root_id) AS cnt,
			       ROW_NUMBER() OVER (PARTITION BY m.thread_root_id ORDER BY m.created_at DESC, m.id DESC) AS rn
			FROM messages m
			LEFT JOIN users u          ON u.id = m.sender_user_id
			LEFT JOIN personas p       ON p.id = m.sender_persona_id
			LEFT JOIN sub_personas sp  ON sp.id = m.sub_persona_id
			WHERE m.thread_root_id = ANY($1::uuid[])
			  AND m.deleted_at IS NULL
			  AND (m.body <> '' OR EXISTS (
			      SELECT 1 FROM message_attachments ma
			      WHERE ma.message_id = m.id AND ma.removed_at IS NULL
			  ))
		)
		SELECT thread_root_id::text, cnt, created_at, sender_name, sender_kind
		FROM live
		WHERE rn = 1
	`, rootIDs)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var rid string
		var sum ThreadSummary
		if err := rows.Scan(&rid, &sum.Count, &sum.LastAt, &sum.LastSender, &sum.LastSenderKind); err != nil {
			return err
		}
		if idx, ok := byID[rid]; ok {
			cp := sum
			msgs[idx].Thread = &cp
		}
	}
	return rows.Err()
}

// ThreadParticipantUserIDs returns distinct human user IDs who wrote either the
// root message or a live reply in the thread AND are still current members of
// the room's server, excluding excludeUserID.
func (s *Store) ThreadParticipantUserIDs(ctx context.Context, roomID, threadRootID, excludeUserID string) ([]string, error) {
	if !IsValidUUID(roomID) || !IsValidUUID(threadRootID) {
		return nil, nil
	}
	rows, err := s.pool.Query(ctx, `
		SELECT DISTINCT m.sender_user_id::text
		FROM messages m
		JOIN rooms r          ON r.id = m.room_id
		JOIN server_members sm ON sm.server_id = r.server_id AND sm.user_id = m.sender_user_id
		WHERE m.room_id = $1::uuid
		  AND (m.id = $2::uuid OR m.thread_root_id = $2::uuid)
		  AND m.sender_user_id IS NOT NULL
		  AND m.sender_user_id::text <> $3
		  AND (r.visibility = 'public' OR EXISTS (
		      SELECT 1 FROM room_members rm
		      WHERE rm.room_id = r.id AND rm.user_id = m.sender_user_id
		  ))
		  AND (m.id = $2::uuid OR (m.deleted_at IS NULL AND (m.body <> '' OR EXISTS (
		      SELECT 1 FROM message_attachments ma
		      WHERE ma.message_id = m.id AND ma.removed_at IS NULL
		  ))))
	`, roomID, threadRootID, excludeUserID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var uid string
		if err := rows.Scan(&uid); err != nil {
			return nil, err
		}
		out = append(out, uid)
	}
	return out, rows.Err()
}

// ThreadSummaryForRoot computes the current live ThreadSummary for rootID
// (or nil when zero live replies remain).
func (s *Store) ThreadSummaryForRoot(ctx context.Context, rootID string) (*ThreadSummary, error) {
	if !IsValidUUID(rootID) {
		return nil, nil
	}
	msgs := []Message{{ID: rootID}}
	if err := s.attachThreadSummaries(ctx, msgs); err != nil {
		return nil, err
	}
	return msgs[0].Thread, nil
}
