package store

import (
	"context"
	"fmt"
)

// DMSummary is a direct-message thread as seen by one participant: the thread id
// plus who the OTHER party is (a user or a persona), for the DM list.
type DMSummary struct {
	ID                 string `json:"id"`
	Kind               string `json:"kind"` // user_user | user_persona
	OtherID            string `json:"otherId"`
	OtherName          string `json:"otherName"`
	OtherKind          string `json:"otherKind"` // human | persona
	LastMessageID      string `json:"lastMessageId"`
	LastMessageNum     int64  `json:"lastMessageNum"`
	LastMessageByOther bool   `json:"lastMessageByOther"`
}

// DMUserSummary pairs a human participant's user ID with their perspective of
// the DM thread (naming the other party).
type DMUserSummary struct {
	UserID  string
	Summary DMSummary
}

// DMHumanSummaries returns each human participant in dmID along with their
// DMSummary view (naming the other party and latest non-deleted message).
func (s *Store) DMHumanSummaries(ctx context.Context, dmID string) ([]DMUserSummary, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT me.user_id::text, d.id, d.kind,
		       COALESCE(op.id::text, ou.id::text)                        AS other_id,
		       COALESCE(op.display_name, ou.display_name, '(unknown)')   AS other_name,
		       CASE WHEN op.id IS NOT NULL THEN 'persona' ELSE 'human' END AS other_kind,
		       COALESCE(lm.last_message_id, '')                          AS last_message_id,
		       COALESCE(lm.last_message_num, 0)                          AS last_message_num,
		       COALESCE(lm.last_message_by_other, false)                 AS last_message_by_other
		FROM dms d
		JOIN dm_participants me    ON me.dm_id = d.id AND me.user_id IS NOT NULL
		JOIN dm_participants other ON other.dm_id = d.id
		                          AND (other.user_id IS DISTINCT FROM me.user_id)
		LEFT JOIN users    ou ON ou.id = other.user_id
		LEFT JOIN personas op ON op.id = other.persona_id
		LEFT JOIN LATERAL (
			SELECT m.id::text AS last_message_id,
			       m.num      AS last_message_num,
			       (m.sender_user_id IS DISTINCT FROM me.user_id) AS last_message_by_other
			FROM messages m
			WHERE m.dm_id = d.id AND m.deleted_at IS NULL
			ORDER BY m.num DESC
			LIMIT 1
		) lm ON true
		WHERE d.id = $1`, dmID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []DMUserSummary
	for rows.Next() {
		var item DMUserSummary
		if err := rows.Scan(
			&item.UserID,
			&item.Summary.ID,
			&item.Summary.Kind,
			&item.Summary.OtherID,
			&item.Summary.OtherName,
			&item.Summary.OtherKind,
			&item.Summary.LastMessageID,
			&item.Summary.LastMessageNum,
			&item.Summary.LastMessageByOther,
		); err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

// DMOtherPersonaID returns the persona participant id in a DM thread other than
// senderID, or "" if the DM has no other persona participant.
func (s *Store) DMOtherPersonaID(ctx context.Context, dmID, senderID string) (string, error) {
	var pid string
	err := s.pool.QueryRow(ctx, `
		SELECT persona_id::text FROM dm_participants
		WHERE dm_id = $1 AND persona_id IS NOT NULL AND persona_id::text <> $2
		LIMIT 1`, dmID, senderID).Scan(&pid)
	if err != nil {
		return "", nil //nolint:nilerr // no persona participant in user_user DM
	}
	return pid, nil
}

// OpenDMWithPersona finds (or creates) the 1:1 DM between a user and a persona on
// the persona's server. The persona must have dm_enabled. Idempotent — repeated
// calls return the same thread.
func (s *Store) OpenDMWithPersona(ctx context.Context, userID, personaID string) (DMSummary, error) {
	var serverID string
	var dmEnabled bool
	var displayName string
	if err := s.pool.QueryRow(ctx,
		`SELECT server_id, dm_enabled, display_name FROM personas WHERE id = $1 AND status = 'active'`, personaID,
	).Scan(&serverID, &dmEnabled, &displayName); err != nil {
		return DMSummary{}, fmt.Errorf("load persona: %w", err)
	}
	if !dmEnabled {
		return DMSummary{}, fmt.Errorf("this persona does not accept direct messages")
	}

	var dmID string
	err := s.pool.QueryRow(ctx, `
		SELECT d.id FROM dms d
		WHERE d.kind = 'user_persona'
		  AND EXISTS (SELECT 1 FROM dm_participants WHERE dm_id = d.id AND user_id = $1)
		  AND EXISTS (SELECT 1 FROM dm_participants WHERE dm_id = d.id AND persona_id = $2)
		LIMIT 1`, userID, personaID).Scan(&dmID)
	if err != nil {
		// Not found — create it.
		tx, terr := s.pool.Begin(ctx)
		if terr != nil {
			return DMSummary{}, terr
		}
		defer tx.Rollback(ctx) //nolint:errcheck
		if err := tx.QueryRow(ctx,
			`INSERT INTO dms (server_id, kind) VALUES ($1, 'user_persona') RETURNING id`, serverID,
		).Scan(&dmID); err != nil {
			return DMSummary{}, fmt.Errorf("create dm: %w", err)
		}
		if _, err := tx.Exec(ctx,
			`INSERT INTO dm_participants (dm_id, user_id) VALUES ($1, $2)`, dmID, userID); err != nil {
			return DMSummary{}, fmt.Errorf("add user participant: %w", err)
		}
		if _, err := tx.Exec(ctx,
			`INSERT INTO dm_participants (dm_id, persona_id) VALUES ($1, $2)`, dmID, personaID); err != nil {
			return DMSummary{}, fmt.Errorf("add persona participant: %w", err)
		}
		if err := tx.Commit(ctx); err != nil {
			return DMSummary{}, err
		}
	}
	return DMSummary{ID: dmID, Kind: "user_persona", OtherID: personaID, OtherName: displayName, OtherKind: "persona"}, nil
}

// OpenDMWithUser finds (or creates) the 1:1 DM between two users who share a
// server. Idempotent.
func (s *Store) OpenDMWithUser(ctx context.Context, serverID, userID, otherUserID string) (DMSummary, error) {
	if userID == otherUserID {
		return DMSummary{}, fmt.Errorf("cannot DM yourself")
	}
	var otherName string
	if err := s.pool.QueryRow(ctx, `SELECT display_name FROM users WHERE id = $1`, otherUserID).Scan(&otherName); err != nil {
		return DMSummary{}, fmt.Errorf("load other user: %w", err)
	}
	var dmID string
	err := s.pool.QueryRow(ctx, `
		SELECT d.id FROM dms d
		WHERE d.kind = 'user_user'
		  AND EXISTS (SELECT 1 FROM dm_participants WHERE dm_id = d.id AND user_id = $1)
		  AND EXISTS (SELECT 1 FROM dm_participants WHERE dm_id = d.id AND user_id = $2)
		LIMIT 1`, userID, otherUserID).Scan(&dmID)
	if err != nil {
		tx, terr := s.pool.Begin(ctx)
		if terr != nil {
			return DMSummary{}, terr
		}
		defer tx.Rollback(ctx) //nolint:errcheck
		if err := tx.QueryRow(ctx,
			`INSERT INTO dms (server_id, kind) VALUES ($1, 'user_user') RETURNING id`, serverID,
		).Scan(&dmID); err != nil {
			return DMSummary{}, fmt.Errorf("create dm: %w", err)
		}
		for _, uid := range []string{userID, otherUserID} {
			if _, err := tx.Exec(ctx,
				`INSERT INTO dm_participants (dm_id, user_id) VALUES ($1, $2)`, dmID, uid); err != nil {
				return DMSummary{}, fmt.Errorf("add participant: %w", err)
			}
		}
		if err := tx.Commit(ctx); err != nil {
			return DMSummary{}, err
		}
	}
	return DMSummary{ID: dmID, Kind: "user_user", OtherID: otherUserID, OtherName: otherName, OtherKind: "human"}, nil
}

// ListDMsForUser returns the user's DM threads, each summarized by the OTHER
// participant plus the latest non-deleted message id and whether the other
// party sent it. Newest thread first.
func (s *Store) ListDMsForUser(ctx context.Context, userID string) ([]DMSummary, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT d.id, d.kind,
		       COALESCE(op.id::text, ou.id::text)                        AS other_id,
		       COALESCE(op.display_name, ou.display_name, '(unknown)')   AS other_name,
		       CASE WHEN op.id IS NOT NULL THEN 'persona' ELSE 'human' END AS other_kind,
		       COALESCE(lm.last_message_id, '')                          AS last_message_id,
		       COALESCE(lm.last_message_num, 0)                          AS last_message_num,
		       COALESCE(lm.last_message_by_other, false)                 AS last_message_by_other
		FROM dms d
		JOIN dm_participants me    ON me.dm_id = d.id AND me.user_id = $1
		JOIN dm_participants other ON other.dm_id = d.id
		                          AND (other.user_id IS DISTINCT FROM $1)
		LEFT JOIN users    ou ON ou.id = other.user_id
		LEFT JOIN personas op ON op.id = other.persona_id
		LEFT JOIN LATERAL (
			SELECT m.id::text AS last_message_id,
			       m.num      AS last_message_num,
			       (m.sender_user_id IS DISTINCT FROM me.user_id) AS last_message_by_other
			FROM messages m
			WHERE m.dm_id = d.id AND m.deleted_at IS NULL
			ORDER BY m.num DESC
			LIMIT 1
		) lm ON true
		ORDER BY d.created_at DESC`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []DMSummary
	for rows.Next() {
		var d DMSummary
		if err := rows.Scan(&d.ID, &d.Kind, &d.OtherID, &d.OtherName, &d.OtherKind, &d.LastMessageID, &d.LastMessageNum, &d.LastMessageByOther); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// UserCanAccessDM reports whether a user participates in a DM.
func (s *Store) UserCanAccessDM(ctx context.Context, dmID, userID string) (bool, error) {
	var ok bool
	err := s.pool.QueryRow(ctx,
		`SELECT EXISTS (SELECT 1 FROM dm_participants WHERE dm_id = $1 AND user_id = $2)`,
		dmID, userID).Scan(&ok)
	return ok, err
}

// PersonaCanAccessDM reports whether a persona participates in a DM.
func (s *Store) PersonaCanAccessDM(ctx context.Context, dmID, personaID string) (bool, error) {
	var ok bool
	err := s.pool.QueryRow(ctx,
		`SELECT EXISTS (SELECT 1 FROM dm_participants WHERE dm_id = $1 AND persona_id = $2)`,
		dmID, personaID).Scan(&ok)
	return ok, err
}

// PersonaDMs returns the DM thread ids a persona participates in, with the human
// counterpart's name — so a persona-host can subscribe to its DMs.
func (s *Store) PersonaDMs(ctx context.Context, personaID string) ([]DMSummary, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT d.id, d.kind,
		       ou.id::text, COALESCE(ou.display_name, '(unknown)'), 'human'
		FROM dms d
		JOIN dm_participants me    ON me.dm_id = d.id AND me.persona_id = $1
		JOIN dm_participants other ON other.dm_id = d.id AND other.user_id IS NOT NULL
		JOIN users ou ON ou.id = other.user_id
		ORDER BY d.created_at`, personaID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []DMSummary
	for rows.Next() {
		var d DMSummary
		if err := rows.Scan(&d.ID, &d.Kind, &d.OtherID, &d.OtherName, &d.OtherKind); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// DMHumanUserIDs returns the user IDs of all human participants in dmID.
func (s *Store) DMHumanUserIDs(ctx context.Context, dmID string) ([]string, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT user_id::text
		FROM dm_participants
		WHERE dm_id = $1 AND user_id IS NOT NULL`, dmID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var uid string
		if err := rows.Scan(&uid); err != nil {
			return nil, err
		}
		ids = append(ids, uid)
	}
	return ids, rows.Err()
}

// DeleteDM removes a DM thread and all its messages (ON DELETE CASCADE drops
// participants + messages). Caller must verify the requester is a participant.
func (s *Store) DeleteDM(ctx context.Context, dmID string) error {
	_, err := s.pool.Exec(ctx, `DELETE FROM dms WHERE id = $1`, dmID)
	return err
}

// InsertDMUserMessage stores a human's DM message and returns it resolved.
func (s *Store) InsertDMUserMessage(ctx context.Context, dmID, userID, body string) (Message, error) {
	return s.insertDMMessage(ctx, dmID, &userID, nil, nil, body, false)
}

// InsertDMUserMessageReply stores a human's DM reply and returns it resolved.
func (s *Store) InsertDMUserMessageReply(ctx context.Context, dmID, userID, body string, replyToID *string) (Message, error) {
	return s.insertDMMessage(ctx, dmID, &userID, nil, replyToID, body, false)
}

// InsertDMUserMessageReplySpoken stores a human's DM reply with the spoken hint.
func (s *Store) InsertDMUserMessageReplySpoken(ctx context.Context, dmID, userID, body string, replyToID *string, spoken bool) (Message, error) {
	return s.insertDMMessage(ctx, dmID, &userID, nil, replyToID, body, spoken)
}

// InsertDMPersonaMessage stores a persona's DM message and returns it resolved.
func (s *Store) InsertDMPersonaMessage(ctx context.Context, dmID, personaID, body string) (Message, error) {
	return s.insertDMMessage(ctx, dmID, nil, &personaID, nil, body, false)
}

// InsertDMPersonaMessageReply stores a persona's DM reply and returns it resolved.
func (s *Store) InsertDMPersonaMessageReply(ctx context.Context, dmID, personaID, body string, replyToID *string) (Message, error) {
	return s.insertDMMessage(ctx, dmID, nil, &personaID, replyToID, body, false)
}

func (s *Store) insertDMMessage(ctx context.Context, dmID string, userID, personaID, replyToID *string, body string, spoken bool) (Message, error) {
	q := `
		WITH ins AS (
			INSERT INTO messages (dm_id, sender_user_id, sender_persona_id, reply_to_id, body, spoken)
			VALUES ($1, $2, $3, $4, $5, $6)
			RETURNING ` + messageReturningCols + `
		)
		SELECT ` + resolvedCols + `
		FROM ins m ` + resolvedJoins
	m, err := scanMessage(s.pool.QueryRow(ctx, q, dmID, userID, personaID, replyToID, body, spoken))
	if err != nil {
		return Message{}, fmt.Errorf("insert dm message: %w", err)
	}
	return m, nil
}

// ListDMMessages returns the most recent messages in a DM, oldest-first.
func (s *Store) ListDMMessages(ctx context.Context, dmID string, limit int) ([]Message, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	q := `
		SELECT * FROM (
			SELECT ` + resolvedCols + `
			FROM messages m ` + resolvedJoins + `
			WHERE m.dm_id = $1
			ORDER BY m.created_at DESC
			LIMIT $2
		) t ORDER BY t.created_at ASC`
	rows, err := s.pool.Query(ctx, q, dmID, limit)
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
	return out, nil
}

// ListDMMessagesAfter returns messages in dmID strictly newer than afterID,
// oldest-first. Falls back to ListDMMessages if afterID is not found.
func (s *Store) ListDMMessagesAfter(ctx context.Context, dmID, afterID string, limit int) ([]Message, error) {
	if afterID == "" {
		return s.ListDMMessages(ctx, dmID, limit)
	}
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	var anchorCreated any
	if err := s.pool.QueryRow(ctx,
		`SELECT created_at FROM messages WHERE id = $1 AND dm_id = $2`, afterID, dmID,
	).Scan(&anchorCreated); err != nil {
		return s.ListDMMessages(ctx, dmID, limit)
	}
	q := `
		SELECT ` + resolvedCols + `
		FROM messages m ` + resolvedJoins + `
		WHERE m.dm_id = $1
		  AND (m.created_at > $2 OR (m.created_at = $2 AND m.id::text > $3))
		ORDER BY m.created_at ASC, m.id ASC
		LIMIT $4`
	rows, err := s.pool.Query(ctx, q, dmID, anchorCreated, afterID, limit)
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
	return out, nil
}

// ListDMMessagesAfterNum returns messages in dmID with num > afterNum,
// ordered oldest-first (by monotonic num).
func (s *Store) ListDMMessagesAfterNum(ctx context.Context, dmID string, afterNum int64, limit int) ([]Message, error) {
	if afterNum <= 0 {
		return s.ListDMMessages(ctx, dmID, limit)
	}
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	q := `
		SELECT ` + resolvedCols + `
		FROM messages m ` + resolvedJoins + `
		WHERE m.dm_id = $1 AND m.num > $2
		ORDER BY m.num ASC
		LIMIT $3`
	rows, err := s.pool.Query(ctx, q, dmID, afterNum, limit)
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
	return out, nil
}
