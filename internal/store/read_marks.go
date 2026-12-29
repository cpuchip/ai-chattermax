package store

import (
	"context"
	"errors"
	"strings"

	"github.com/jackc/pgx/v5"
)

// RoomUnreadCap is the maximum unread count computed per channel by the
// per-server query (displays as "99+" in the UI at 100).
const RoomUnreadCap = 100

// RoomUnread holds one user's private read watermark and capped unread count
// for a single accessible room. Never exposed to other users or agents.
type RoomUnread struct {
	RoomID       string `json:"roomId"`
	HasMark      bool   `json:"hasReadMark"`
	LastReadNum  int64  `json:"lastReadNum"`
	LastReadID   string `json:"lastReadId,omitempty"`
	UnreadCount  int    `json:"unreadCount"`
	CountedToNum int64  `json:"countedToNum"`
}

// ListRoomUnreadsForUser returns the read mark and unread count (stopped at
// 100 per channel) for every room in serverID that userID may access, in ONE
// query using the exact same access check as UserCanAccessRoom.
//
// Rooms with no read mark yet return hasReadMark=false and unreadCount=0 so a
// user never starts with historical unread counts.
func (s *Store) ListRoomUnreadsForUser(ctx context.Context, serverID, userID string) ([]RoomUnread, error) {
	if !IsValidUUID(serverID) || !IsValidUUID(userID) {
		return nil, nil
	}
	rows, err := s.pool.Query(ctx, `
		SELECT
			r.id::text,
			(rrm.last_read_num IS NOT NULL) AS has_mark,
			COALESCE(rrm.last_read_num, 0) AS last_read_num,
			COALESCE(rrm.last_read_id::text, '') AS last_read_id,
			COALESCE(u.unread_count, 0) AS unread_count,
			GREATEST(COALESCE(rrm.last_read_num, 0), COALESCE(u.max_unread_num, 0)) AS counted_to_num
		FROM rooms r
		JOIN server_members sm
		  ON sm.server_id = r.server_id AND sm.user_id = $2::uuid
		LEFT JOIN room_read_marks rrm
		  ON rrm.room_id = r.id AND rrm.user_id = $2::uuid
		LEFT JOIN LATERAL (
			SELECT count(*)::int AS unread_count,
			       COALESCE(MAX(sub.num), 0)::bigint AS max_unread_num
			FROM (
				SELECT m.num
				FROM messages m
				WHERE rrm.last_read_num IS NOT NULL
				  AND m.room_id = r.id
				  AND m.num > rrm.last_read_num
				  AND m.deleted_at IS NULL
				  AND m.thread_root_id IS NULL
				  AND NOT m.system_notice
				  AND NOT m.sender_system
				  AND (m.sender_user_id IS NULL OR m.sender_user_id <> $2::uuid)
				ORDER BY m.num ASC
				LIMIT 100
			) sub
		) u ON true
		WHERE r.server_id = $1::uuid
		  AND (r.visibility = 'public'
		       OR EXISTS (SELECT 1 FROM room_members rm WHERE rm.room_id = r.id AND rm.user_id = $2::uuid))
		ORDER BY r.created_at`, serverID, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []RoomUnread
	for rows.Next() {
		var u RoomUnread
		if err := rows.Scan(&u.RoomID, &u.HasMark, &u.LastReadNum, &u.LastReadID, &u.UnreadCount, &u.CountedToNum); err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// AttachRoomUnreadsForUser populates each room's personal unread fields for
// userID using ONE server query. Must only be called for authenticated human
// user room lists (never admin lists or persona endpoints).
func (s *Store) AttachRoomUnreadsForUser(ctx context.Context, serverID, userID string, rooms []Room) error {
	if len(rooms) == 0 {
		return nil
	}
	unreads, err := s.ListRoomUnreadsForUser(ctx, serverID, userID)
	if err != nil {
		return err
	}
	byID := make(map[string]RoomUnread, len(unreads))
	for _, u := range unreads {
		byID[u.RoomID] = u
	}
	for i := range rooms {
		if u, ok := byID[rooms[i].ID]; ok {
			hasMark := u.HasMark
			lastReadNum := u.LastReadNum
			unreadCount := u.UnreadCount
			countedToNum := u.CountedToNum
			rooms[i].HasReadMark = &hasMark
			rooms[i].LastReadNum = &lastReadNum
			rooms[i].LastReadID = u.LastReadID
			rooms[i].UnreadCount = &unreadCount
			rooms[i].CountedToNum = &countedToNum
		}
	}
	return nil
}

// InitServerReadMarks seeds missing room_read_marks rows for userID across all
// accessible rooms in serverID. If legacyMarks[roomID] names a valid message in
// that room, that message is taken over once (ON CONFLICT DO NOTHING);
// otherwise the room's current latest message is recorded so everything until
// now counts as read. Existing server marks are never overwritten.
func (s *Store) InitServerReadMarks(ctx context.Context, serverID, userID string, legacyMarks map[string]string) ([]RoomUnread, error) {
	if !IsValidUUID(serverID) || !IsValidUUID(userID) {
		return nil, nil
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	rows, err := tx.Query(ctx, `
		SELECT r.id::text
		FROM rooms r
		JOIN server_members sm
		  ON sm.server_id = r.server_id AND sm.user_id = $2::uuid
		LEFT JOIN room_read_marks rrm
		  ON rrm.room_id = r.id AND rrm.user_id = $2::uuid
		WHERE r.server_id = $1::uuid
		  AND rrm.room_id IS NULL
		  AND (r.visibility = 'public'
		       OR EXISTS (SELECT 1 FROM room_members rm WHERE rm.room_id = r.id AND rm.user_id = $2::uuid))`,
		serverID, userID)
	if err != nil {
		return nil, err
	}
	var missingRoomIDs []string
	for rows.Next() {
		var rid string
		if err := rows.Scan(&rid); err != nil {
			rows.Close()
			return nil, err
		}
		missingRoomIDs = append(missingRoomIDs, rid)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()

	for _, roomID := range missingRoomIDs {
		var targetNum int64
		var targetID *string
		if rawLegacy := strings.TrimSpace(legacyMarks[roomID]); IsValidUUID(rawLegacy) {
			var mid string
			var mnum int64
			err := tx.QueryRow(ctx, `
				SELECT id::text, num
				FROM messages
				WHERE id = $1::uuid AND room_id = $2::uuid`,
				rawLegacy, roomID).Scan(&mid, &mnum)
			if err == nil {
				targetNum = mnum
				targetID = &mid
			} else if !errors.Is(err, pgx.ErrNoRows) {
				return nil, err
			}
		}
		if targetID == nil {
			var mid string
			var mnum int64
			err := tx.QueryRow(ctx, `
				SELECT id::text, num
				FROM messages
				WHERE room_id = $1::uuid
				  AND deleted_at IS NULL
				  AND thread_root_id IS NULL
				  AND NOT system_notice
				  AND NOT sender_system
				ORDER BY num DESC
				LIMIT 1`, roomID).Scan(&mid, &mnum)
			if err == nil {
				targetNum = mnum
				targetID = &mid
			} else if !errors.Is(err, pgx.ErrNoRows) {
				return nil, err
			}
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO room_read_marks (user_id, room_id, last_read_num, last_read_id)
			VALUES ($1::uuid, $2::uuid, $3, $4::uuid)
			ON CONFLICT (user_id, room_id) DO NOTHING`,
			userID, roomID, targetNum, targetID); err != nil {
			return nil, err
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return s.ListRoomUnreadsForUser(ctx, serverID, userID)
}

// AdvanceRoomReadMark moves userID's read mark in roomID forward (never
// backward, even under out-of-order multi-device requests) and returns the
// updated RoomUnread plus the room's serverID.
func (s *Store) AdvanceRoomReadMark(ctx context.Context, userID, roomID, messageID string, messageNum int64) (RoomUnread, string, error) {
	if !IsValidUUID(userID) || !IsValidUUID(roomID) {
		return RoomUnread{}, "", ErrRoomNotFound
	}
	ok, err := s.UserCanAccessRoom(ctx, roomID, userID)
	if err != nil {
		return RoomUnread{}, "", err
	}
	if !ok {
		return RoomUnread{}, "", ErrRoomNotFound
	}

	var serverID string
	if err := s.pool.QueryRow(ctx, `SELECT server_id::text FROM rooms WHERE id = $1::uuid`, roomID).Scan(&serverID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return RoomUnread{}, "", ErrRoomNotFound
		}
		return RoomUnread{}, "", err
	}

	var targetNum int64
	var targetID *string
	msgIDTrim := strings.TrimSpace(messageID)
	switch {
	case msgIDTrim != "":
		if !IsValidUUID(msgIDTrim) {
			return RoomUnread{}, "", ErrRoomNotFound
		}
		var mid string
		var mnum int64
		err := s.pool.QueryRow(ctx, `
			SELECT id::text, num
			FROM messages
			WHERE id = $1::uuid AND room_id = $2::uuid`,
			msgIDTrim, roomID).Scan(&mid, &mnum)
		if errors.Is(err, pgx.ErrNoRows) {
			return RoomUnread{}, "", ErrRoomNotFound
		}
		if err != nil {
			return RoomUnread{}, "", err
		}
		targetNum = mnum
		targetID = &mid
	case messageNum > 0:
		var mid string
		var mnum int64
		err := s.pool.QueryRow(ctx, `
			SELECT id::text, num
			FROM messages
			WHERE room_id = $1::uuid AND num <= $2
			ORDER BY num DESC
			LIMIT 1`, roomID, messageNum).Scan(&mid, &mnum)
		if err == nil {
			targetNum = mnum
			targetID = &mid
		} else if !errors.Is(err, pgx.ErrNoRows) {
			return RoomUnread{}, "", err
		}
	default:
		var mid string
		var mnum int64
		err := s.pool.QueryRow(ctx, `
			SELECT id::text, num
			FROM messages
			WHERE room_id = $1::uuid
			  AND deleted_at IS NULL
			  AND thread_root_id IS NULL
			  AND NOT system_notice
			  AND NOT sender_system
			ORDER BY num DESC
			LIMIT 1`, roomID).Scan(&mid, &mnum)
		if err == nil {
			targetNum = mnum
			targetID = &mid
		} else if !errors.Is(err, pgx.ErrNoRows) {
			return RoomUnread{}, "", err
		}
	}

	var out RoomUnread
	out.RoomID = roomID
	out.HasMark = true
	if err := s.pool.QueryRow(ctx, `
		INSERT INTO room_read_marks (user_id, room_id, last_read_num, last_read_id)
		VALUES ($1::uuid, $2::uuid, $3, $4::uuid)
		ON CONFLICT (user_id, room_id) DO UPDATE SET
			last_read_id = CASE
				WHEN EXCLUDED.last_read_num > room_read_marks.last_read_num THEN EXCLUDED.last_read_id
				ELSE room_read_marks.last_read_id
			END,
			last_read_num = GREATEST(room_read_marks.last_read_num, EXCLUDED.last_read_num)
		RETURNING last_read_num, COALESCE(last_read_id::text, '')`,
		userID, roomID, targetNum, targetID).Scan(&out.LastReadNum, &out.LastReadID); err != nil {
		return RoomUnread{}, "", err
	}

	var maxUnreadNum int64
	if err := s.pool.QueryRow(ctx, `
		SELECT count(*)::int, COALESCE(MAX(sub.num), 0)::bigint
		FROM (
			SELECT m.num
			FROM messages m
			WHERE m.room_id = $1::uuid
			  AND m.num > $2
			  AND m.deleted_at IS NULL
			  AND m.thread_root_id IS NULL
			  AND NOT m.system_notice
			  AND NOT m.sender_system
			  AND (m.sender_user_id IS NULL OR m.sender_user_id <> $3::uuid)
			ORDER BY m.num ASC
			LIMIT 100
		) sub`, roomID, out.LastReadNum, userID).Scan(&out.UnreadCount, &maxUnreadNum); err != nil {
		return RoomUnread{}, "", err
	}
	out.CountedToNum = out.LastReadNum
	if maxUnreadNum > out.CountedToNum {
		out.CountedToNum = maxUnreadNum
	}

	return out, serverID, nil
}

// FilterRoomAccessibleUserIDs returns roomID's server_id and the subset of
// candidate human userIDs who currently satisfy UserCanAccessRoom for roomID.
// Fails closed (nil slice) on any error.
func (s *Store) FilterRoomAccessibleUserIDs(ctx context.Context, roomID string, userIDs []string) (string, []string, error) {
	if !IsValidUUID(roomID) || len(userIDs) == 0 {
		return "", nil, nil
	}
	valid := make([]string, 0, len(userIDs))
	for _, uid := range userIDs {
		if IsValidUUID(uid) {
			valid = append(valid, uid)
		}
	}
	if len(valid) == 0 {
		return "", nil, nil
	}
	rows, err := s.pool.Query(ctx, `
		SELECT r.server_id::text, sm.user_id::text
		FROM rooms r
		JOIN server_members sm
		  ON sm.server_id = r.server_id
		 AND sm.user_id = ANY($2::uuid[])
		WHERE r.id = $1::uuid
		  AND (r.visibility = 'public'
		       OR EXISTS (SELECT 1 FROM room_members rm WHERE rm.room_id = r.id AND rm.user_id = sm.user_id))`,
		roomID, valid)
	if err != nil {
		return "", nil, err
	}
	defer rows.Close()
	var serverID string
	var allowed []string
	for rows.Next() {
		var sid, uid string
		if err := rows.Scan(&sid, &uid); err != nil {
			return "", nil, err
		}
		serverID = sid
		allowed = append(allowed, uid)
	}
	if err := rows.Err(); err != nil {
		return "", nil, err
	}
	return serverID, allowed, nil
}
