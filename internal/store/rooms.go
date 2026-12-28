package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// ErrRoomWorkInvalid indicates a bad working-room update request.
var ErrRoomWorkInvalid = errors.New("invalid working-room update")

// RoomWorkPatch carries only the fields explicitly supplied by the caller.
type RoomWorkPatch struct {
	ActorUserID   string
	RoomKind      *string
	DurationHours *int
	ExtendHours   *int
	WorkingUntil  *string
	WorkingPaused *bool
}

// CreateRoom creates a channel in a server.
func (s *Store) CreateRoom(ctx context.Context, serverID, slug, name, visibility, topic, createdBy string) (Room, error) {
	var r Room
	err := s.pool.QueryRow(ctx, `
		INSERT INTO rooms (server_id, slug, name, visibility, topic, created_by)
		VALUES ($1, $2, $3, $4, $5, $6)
		RETURNING id, server_id, slug, name, visibility, COALESCE(topic,''), room_kind, working_until, working_paused, working_paused_orphan, work_rev, created_at`,
		serverID, slug, name, visibility, nullIfEmpty(topic), nullIfEmpty(createdBy),
	).Scan(&r.ID, &r.ServerID, &r.Slug, &r.Name, &r.Visibility, &r.Topic, &r.RoomKind, &r.WorkingUntil, &r.WorkingPaused, &r.WorkingPausedOrphan, &r.WorkRev, &r.CreatedAt)
	if err != nil {
		return Room{}, fmt.Errorf("insert room: %w", err)
	}
	return r, nil
}

// ListRoomsForUser returns the rooms in a server the user may see: all public
// rooms plus the private rooms they belong to.
func (s *Store) ListRoomsForUser(ctx context.Context, serverID, userID string) ([]Room, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT r.id, r.server_id, r.slug, r.name, r.visibility, COALESCE(r.topic,''), r.room_kind, r.working_until, r.working_paused, r.working_paused_orphan, r.work_rev, r.created_at
		FROM rooms r
		WHERE r.server_id = $1
		  AND (r.visibility = 'public'
		       OR EXISTS (SELECT 1 FROM room_members rm WHERE rm.room_id = r.id AND rm.user_id = $2))
		ORDER BY r.created_at`, serverID, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Room
	for rows.Next() {
		var r Room
		if err := rows.Scan(&r.ID, &r.ServerID, &r.Slug, &r.Name, &r.Visibility, &r.Topic, &r.RoomKind, &r.WorkingUntil, &r.WorkingPaused, &r.WorkingPausedOrphan, &r.WorkRev, &r.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := s.attachRoomStops(ctx, out); err != nil {
		return nil, err
	}
	return out, nil
}

// ListRoomsInServer returns every room in a server (no per-user filter) — used
// by the seed and admin views.
func (s *Store) ListRoomsInServer(ctx context.Context, serverID string) ([]Room, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id, server_id, slug, name, visibility, COALESCE(topic,''), room_kind, working_until, working_paused, working_paused_orphan, work_rev, created_at
		FROM rooms WHERE server_id = $1 ORDER BY created_at`, serverID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Room
	for rows.Next() {
		var r Room
		if err := rows.Scan(&r.ID, &r.ServerID, &r.Slug, &r.Name, &r.Visibility, &r.Topic, &r.RoomKind, &r.WorkingUntil, &r.WorkingPaused, &r.WorkingPausedOrphan, &r.WorkRev, &r.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := s.attachRoomStops(ctx, out); err != nil {
		return nil, err
	}
	return out, nil
}

// GetRoom loads a room by id.
func (s *Store) GetRoom(ctx context.Context, id string) (Room, error) {
	var r Room
	err := s.pool.QueryRow(ctx, `
		SELECT id, server_id, slug, name, visibility, COALESCE(topic,''), room_kind, working_until, working_paused, working_paused_orphan, work_rev, created_at
		FROM rooms WHERE id = $1`, id,
	).Scan(&r.ID, &r.ServerID, &r.Slug, &r.Name, &r.Visibility, &r.Topic, &r.RoomKind, &r.WorkingUntil, &r.WorkingPaused, &r.WorkingPausedOrphan, &r.WorkRev, &r.CreatedAt)
	if err != nil {
		return Room{}, err
	}
	r.Stops, err = loadRoomStopsTx(ctx, s.pool, r.ID)
	if err != nil {
		return Room{}, err
	}
	return r, nil
}

// SetRoomWorkState updates a room's kind ('people'|'working'), expiry, and stop flag.
// Keeps room_stops synchronized when workingPaused is toggled directly by tests.
func (s *Store) SetRoomWorkState(ctx context.Context, roomID, roomKind string, workingUntil *time.Time, workingPaused bool) (Room, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Room{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var r Room
	err = tx.QueryRow(ctx, `
		UPDATE rooms
		SET room_kind = $2, working_until = $3, working_paused = $4, working_paused_orphan = false, work_rev = work_rev + 1, working_resting_at = NULL
		WHERE id = $1
		RETURNING id, server_id, slug, name, visibility, COALESCE(topic,''), room_kind, working_until, working_paused, working_paused_orphan, work_rev, created_at`,
		roomID, roomKind, workingUntil, workingPaused,
	).Scan(&r.ID, &r.ServerID, &r.Slug, &r.Name, &r.Visibility, &r.Topic, &r.RoomKind, &r.WorkingUntil, &r.WorkingPaused, &r.WorkingPausedOrphan, &r.WorkRev, &r.CreatedAt)
	if err != nil {
		return Room{}, fmt.Errorf("update room work state: %w", err)
	}
	if !workingPaused {
		if _, err := tx.Exec(ctx, `DELETE FROM room_stops WHERE room_id = $1`, roomID); err != nil {
			return Room{}, err
		}
	} else {
		if _, err := tx.Exec(ctx, `
			INSERT INTO room_stops (room_id, user_id, stopped_at)
			SELECT r.id, COALESCE(sv.owner_user_id, r.created_by), now()
			FROM rooms r
			JOIN servers sv ON sv.id = r.server_id
			WHERE r.id = $1
			  AND COALESCE(sv.owner_user_id, r.created_by) IS NOT NULL
			  AND NOT EXISTS (SELECT 1 FROM room_stops rs WHERE rs.room_id = r.id)
			ON CONFLICT (room_id, user_id) DO NOTHING`, roomID); err != nil {
			return Room{}, err
		}
	}
	r.Stops, err = loadRoomStopsTx(ctx, tx, roomID)
	if err != nil {
		return Room{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Room{}, err
	}
	return r, nil
}

// UpdateRoomWork atomically reads the room row FOR UPDATE, applies ONLY the
// fields present in patch, and writes them back in one UPDATE. A person-set
// STOP (working_paused=true) is never cleared unless patch.WorkingPaused is
// explicitly provided.
func (s *Store) UpdateRoomWork(ctx context.Context, roomID string, patch RoomWorkPatch, now time.Time) (prev Room, updated Room, err error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Room{}, Room{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	err = tx.QueryRow(ctx, `
		SELECT id, server_id, slug, name, visibility, COALESCE(topic,''), room_kind, working_until, working_paused, working_paused_orphan, work_rev, created_at
		FROM rooms WHERE id = $1
		FOR UPDATE`, roomID,
	).Scan(&prev.ID, &prev.ServerID, &prev.Slug, &prev.Name, &prev.Visibility, &prev.Topic, &prev.RoomKind, &prev.WorkingUntil, &prev.WorkingPaused, &prev.WorkingPausedOrphan, &prev.WorkRev, &prev.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Room{}, Room{}, pgx.ErrNoRows
	}
	if err != nil {
		return Room{}, Room{}, err
	}
	prev.Stops, err = loadRoomStopsTx(ctx, tx, roomID)
	if err != nil {
		return Room{}, Room{}, err
	}

	nextKind := prev.RoomKind
	if nextKind == "" {
		nextKind = "people"
	}
	if patch.RoomKind != nil {
		if *patch.RoomKind != "people" && *patch.RoomKind != "working" {
			return Room{}, Room{}, fmt.Errorf("%w: roomKind must be people or working", ErrRoomWorkInvalid)
		}
		nextKind = *patch.RoomKind
	}

	nextUntil := prev.WorkingUntil
	nextPaused := prev.WorkingPaused
	nextOrphan := prev.WorkingPausedOrphan
	nextStops := prev.Stops
	if patch.WorkingPaused != nil {
		if patch.ActorUserID == "" {
			return Room{}, Room{}, fmt.Errorf("%w: actor required to update stop", ErrRoomWorkInvalid)
		}
		_, updatedOrphan, updatedStops, serr := applyRoomStopTx(ctx, tx, roomID, patch.ActorUserID, *patch.WorkingPaused, prev.WorkingPaused, prev.WorkingPausedOrphan, len(prev.Stops), true)
		if serr != nil {
			return prev, prev, serr
		}
		nextStops = updatedStops
		nextOrphan = updatedOrphan
		nextPaused = len(updatedStops) > 0 || updatedOrphan
	}

	if nextKind == "people" {
		nextUntil = nil
	} else {
		switch {
		case patch.WorkingUntil != nil:
			t, perr := time.Parse(time.RFC3339, strings.TrimSpace(*patch.WorkingUntil))
			if perr != nil || !t.After(now) || t.After(now.Add(24*time.Hour+time.Minute)) {
				return Room{}, Room{}, fmt.Errorf("%w: workingUntil must be an RFC3339 time between now and 24 hours ahead", ErrRoomWorkInvalid)
			}
			tu := t.UTC()
			nextUntil = &tu
		case patch.DurationHours != nil:
			if *patch.DurationHours < 1 || *patch.DurationHours > 24 {
				return Room{}, Room{}, fmt.Errorf("%w: durationHours must be between 1 and 24", ErrRoomWorkInvalid)
			}
			tu := now.Add(time.Duration(*patch.DurationHours) * time.Hour)
			nextUntil = &tu
		case patch.ExtendHours != nil:
			if *patch.ExtendHours < 1 || *patch.ExtendHours > 12 {
				return Room{}, Room{}, fmt.Errorf("%w: extendHours must be between 1 and 12", ErrRoomWorkInvalid)
			}
			base := now
			if nextUntil != nil && nextUntil.After(base) {
				base = *nextUntil
			}
			tu := base.Add(time.Duration(*patch.ExtendHours) * time.Hour)
			maxUntil := now.Add(24 * time.Hour)
			if tu.After(maxUntil) {
				tu = maxUntil
			}
			nextUntil = &tu
		case nextUntil == nil || !nextUntil.After(now):
			tu := now.Add(8 * time.Hour)
			nextUntil = &tu
		}
	}

	err = tx.QueryRow(ctx, `
		UPDATE rooms
		SET room_kind = $2, working_until = $3, working_paused = $4, working_paused_orphan = $5, work_rev = work_rev + 1, working_resting_at = NULL
		WHERE id = $1
		RETURNING id, server_id, slug, name, visibility, COALESCE(topic,''), room_kind, working_until, working_paused, working_paused_orphan, work_rev, created_at`,
		roomID, nextKind, nextUntil, nextPaused, nextOrphan,
	).Scan(&updated.ID, &updated.ServerID, &updated.Slug, &updated.Name, &updated.Visibility, &updated.Topic, &updated.RoomKind, &updated.WorkingUntil, &updated.WorkingPaused, &updated.WorkingPausedOrphan, &updated.WorkRev, &updated.CreatedAt)
	if err != nil {
		return Room{}, Room{}, fmt.Errorf("update room work state: %w", err)
	}
	updated.Stops = nextStops
	if err := tx.Commit(ctx); err != nil {
		return Room{}, Room{}, err
	}
	return prev, updated, nil
}

// ExpireWorkingRooms reverts any working room whose working_until is past (or missing)
// back to 'people' and returns the rooms that transitioned. A person-set STOP
// (working_paused) survives expiry until a person explicitly lifts it.
func (s *Store) ExpireWorkingRooms(ctx context.Context, now time.Time) ([]Room, error) {
	rows, err := s.pool.Query(ctx, `
		UPDATE rooms
		SET room_kind = 'people', working_until = NULL, work_rev = work_rev + 1, working_resting_at = NULL
		WHERE room_kind = 'working' AND (working_until IS NULL OR working_until <= $1)
		RETURNING id, server_id, slug, name, visibility, COALESCE(topic,''), room_kind, working_until, working_paused, working_paused_orphan, work_rev, created_at`,
		now,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Room
	for rows.Next() {
		var r Room
		if err := rows.Scan(&r.ID, &r.ServerID, &r.Slug, &r.Name, &r.Visibility, &r.Topic, &r.RoomKind, &r.WorkingUntil, &r.WorkingPaused, &r.WorkingPausedOrphan, &r.WorkRev, &r.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := s.attachRoomStops(ctx, out); err != nil {
		return nil, err
	}
	return out, nil
}

// MarkRoomRestingIfNew marks an active, unpaused, unexpired working room as
// (or after a 10-minute cooldown), deduplicating concurrent client reports.
func (s *Store) MarkRoomRestingIfNew(ctx context.Context, roomID string, now time.Time) (Room, bool, error) {
	var r Room
	err := s.pool.QueryRow(ctx, `
		UPDATE rooms
		SET working_resting_at = $2
		WHERE id = $1
		  AND room_kind = 'working'
		  AND working_paused = false
		  AND working_until IS NOT NULL
		  AND working_until > $2
		  AND (working_resting_at IS NULL OR working_resting_at < $2 - interval '10 minutes')
		RETURNING id, server_id, slug, name, visibility, COALESCE(topic,''), room_kind, working_until, working_paused, working_paused_orphan, work_rev, created_at`,
		roomID, now,
	).Scan(&r.ID, &r.ServerID, &r.Slug, &r.Name, &r.Visibility, &r.Topic, &r.RoomKind, &r.WorkingUntil, &r.WorkingPaused, &r.WorkingPausedOrphan, &r.WorkRev, &r.CreatedAt)
	if err != nil {
		return Room{}, false, nil //nolint:nilerr // no row updated means already resting or not an active working room
	}
	return r, true, nil
}

// ClearRoomResting resets a room's resting marker so a future loop episode can notify again.
func (s *Store) ClearRoomResting(ctx context.Context, roomID string) error {
	_, err := s.pool.Exec(ctx, `
		UPDATE rooms SET working_resting_at = NULL
		WHERE id = $1 AND working_resting_at IS NOT NULL`, roomID)
	return err
}

// RoomOwnerUserID returns the server owner's user ID for a room (used for
// server-authored expiry notices and owner-list rest notifications).
func (s *Store) RoomOwnerUserID(ctx context.Context, roomID string) (string, error) {
	var uid string
	err := s.pool.QueryRow(ctx, `
		SELECT COALESCE(sv.owner_user_id::text, r.created_by::text, '')
		FROM rooms r
		JOIN servers sv ON sv.id = r.server_id
		WHERE r.id = $1`, roomID).Scan(&uid)
	return uid, err
}

// AddRoomMember adds a user to a (private) room; idempotent.
func (s *Store) AddRoomMember(ctx context.Context, roomID, userID, role string) error {
	_, err := s.pool.Exec(ctx, `
		INSERT INTO room_members (room_id, user_id, role) VALUES ($1, $2, $3)
		ON CONFLICT (room_id, user_id) DO NOTHING`, roomID, userID, role)
	return err
}

// UserCanAccessRoom reports whether a user may read/post in a room: a server
// member for a public room, or a room member for a private room.
func (s *Store) UserCanAccessRoom(ctx context.Context, roomID, userID string) (bool, error) {
	var ok bool
	err := s.pool.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM rooms r
			JOIN server_members sm ON sm.server_id = r.server_id AND sm.user_id = $2
			WHERE r.id = $1
			  AND (r.visibility = 'public'
			       OR EXISTS (SELECT 1 FROM room_members rm WHERE rm.room_id = r.id AND rm.user_id = $2)))`,
		roomID, userID).Scan(&ok)
	return ok, err
}
