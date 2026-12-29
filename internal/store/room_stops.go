package store

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
)

// ErrStopNotOwner is returned when someone tries to lift a stop they did not set.
var ErrStopNotOwner = errors.New("only the person who set this stop can lift it")

// DepartedStop reports a room stop lifted automatically when its owner left the
// server or private room.
type DepartedStop struct {
	Room   Room
	UserID string
	Name   string
}

type stopQueryer interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

func loadRoomStopsTx(ctx context.Context, q stopQueryer, roomID string) ([]RoomStop, error) {
	rows, err := q.Query(ctx, `
		SELECT rs.user_id::text, COALESCE(u.display_name, ''), rs.stopped_at
		FROM room_stops rs
		JOIN users u ON u.id = rs.user_id
		WHERE rs.room_id = $1
		ORDER BY rs.stopped_at ASC, u.display_name ASC`, roomID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []RoomStop
	for rows.Next() {
		var rs RoomStop
		if err := rows.Scan(&rs.UserID, &rs.Name, &rs.StoppedAt); err != nil {
			return nil, err
		}
		out = append(out, rs)
	}
	return out, rows.Err()
}

func (s *Store) attachRoomStops(ctx context.Context, rooms []Room) error {
	if len(rooms) == 0 {
		return nil
	}
	ids := make([]string, 0, len(rooms))
	byID := make(map[string]int, len(rooms))
	for i := range rooms {
		ids = append(ids, rooms[i].ID)
		byID[rooms[i].ID] = i
	}
	rows, err := s.pool.Query(ctx, `
		SELECT rs.room_id::text, rs.user_id::text, COALESCE(u.display_name, ''), rs.stopped_at
		FROM room_stops rs
		JOIN users u ON u.id = rs.user_id
		WHERE rs.room_id = ANY($1::uuid[])
		ORDER BY rs.stopped_at ASC, u.display_name ASC`, ids)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var rid string
		var rs RoomStop
		if err := rows.Scan(&rid, &rs.UserID, &rs.Name, &rs.StoppedAt); err != nil {
			return err
		}
		if idx, ok := byID[rid]; ok {
			rooms[idx].Stops = append(rooms[idx].Stops, rs)
		}
	}
	return rows.Err()
}

// ReconcileRoomStops synchronizes room_stops and working_paused_orphan with
// rooms.working_paused after a restart or rollback round-trip:
//   - working_paused=false: clear stale room_stops AND clear working_paused_orphan.
//   - working_paused=true with zero room_stops: mark working_paused_orphan=true
//     (never invents a stop in the owner's name).
func (s *Store) ReconcileRoomStops(ctx context.Context) error {
	if _, err := s.pool.Exec(ctx, `
		DELETE FROM room_stops rs
		USING rooms r
		WHERE rs.room_id = r.id AND r.working_paused = false`); err != nil {
		return fmt.Errorf("clear stale room stops: %w", err)
	}
	if _, err := s.pool.Exec(ctx, `
		UPDATE rooms
		SET working_paused_orphan = false
		WHERE working_paused = false AND working_paused_orphan = true`); err != nil {
		return fmt.Errorf("clear stale orphan stop flag: %w", err)
	}
	if _, err := s.pool.Exec(ctx, `
		UPDATE rooms r
		SET working_paused_orphan = true
		WHERE r.working_paused = true
		  AND r.working_paused_orphan = false
		  AND NOT EXISTS (SELECT 1 FROM room_stops rs WHERE rs.room_id = r.id)`); err != nil {
		return fmt.Errorf("mark unnamed stops as orphan: %w", err)
	}
	return nil
}

// StopHolderNames returns a comma-separated list of display names holding stops.
func StopHolderNames(stops []RoomStop) string {
	names := make([]string, 0, len(stops))
	for _, st := range stops {
		n := strings.TrimSpace(st.Name)
		if n == "" {
			n = "someone"
		}
		names = append(names, n)
	}
	return strings.Join(names, ", ")
}

func applyRoomStopTx(ctx context.Context, tx pgx.Tx, roomID, userID string, stopped, prevPaused, prevOrphan bool, prevStopCount int, canLiftOrphan bool) (changed bool, nextOrphan bool, stops []RoomStop, err error) {
	effectiveOrphan := prevOrphan || (prevPaused && prevStopCount == 0)
	if stopped {
		tag, err := tx.Exec(ctx, `
			INSERT INTO room_stops (room_id, user_id, stopped_at)
			VALUES ($1, $2, now())
			ON CONFLICT (room_id, user_id) DO NOTHING`, roomID, userID)
		if err != nil {
			return false, effectiveOrphan, nil, err
		}
		stops, err = loadRoomStopsTx(ctx, tx, roomID)
		if err != nil {
			return false, effectiveOrphan, nil, err
		}
		changed = tag.RowsAffected() > 0 || !prevPaused || (effectiveOrphan && !prevOrphan)
		return changed, effectiveOrphan, stops, nil
	}

	tag, err := tx.Exec(ctx, `
		DELETE FROM room_stops
		WHERE room_id = $1 AND user_id = $2`, roomID, userID)
	if err != nil {
		return false, effectiveOrphan, nil, err
	}
	stops, err = loadRoomStopsTx(ctx, tx, roomID)
	if err != nil {
		return false, effectiveOrphan, nil, err
	}
	if tag.RowsAffected() == 0 {
		if len(stops) > 0 {
			return false, effectiveOrphan, stops, fmt.Errorf("%w: only %s can lift it", ErrStopNotOwner, StopHolderNames(stops))
		}
		if effectiveOrphan || prevPaused {
			if canLiftOrphan {
				return true, false, stops, nil
			}
			return false, effectiveOrphan, stops, fmt.Errorf("%w: only an owner or admin can resume this room", ErrStopNotOwner)
		}
		return false, false, stops, nil
	}
	// Caller lifted ONLY their own stop; a nameless stop stays until owner/admin explicitly resumes.
	return true, effectiveOrphan, stops, nil
}

// SetRoomStopByUser adds or lifts only userID's own stop on roomID, keeping
// rooms.working_paused synchronized inside the same transaction under a room
// row lock. Non-members receive pgx.ErrNoRows (mapped to 404).
// If working_paused=true with zero remaining room_stops rows (e.g. the last
// holder left or was removed), an owner/admin (canLiftOrphan=true) may resume.
func (s *Store) SetRoomStopByUser(ctx context.Context, roomID, userID string, stopped bool, canLiftOrphan bool) (prev Room, updated Room, changed bool, err error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Room{}, Room{}, false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var canAccess bool
	err = tx.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM rooms r
			JOIN server_members sm ON sm.server_id = r.server_id AND sm.user_id = $2
			WHERE r.id = $1
			  AND (r.visibility = 'public'
			       OR EXISTS (SELECT 1 FROM room_members rm WHERE rm.room_id = r.id AND rm.user_id = $2)))`,
		roomID, userID).Scan(&canAccess)
	if err != nil {
		return Room{}, Room{}, false, err
	}
	if !canAccess {
		return Room{}, Room{}, false, pgx.ErrNoRows
	}

	err = tx.QueryRow(ctx, `
		SELECT id, server_id, slug, name, visibility, COALESCE(topic,''), room_kind, working_until, working_paused, working_paused_orphan, people_only, work_rev, created_at
		FROM rooms WHERE id = $1
		FOR UPDATE`, roomID,
	).Scan(&prev.ID, &prev.ServerID, &prev.Slug, &prev.Name, &prev.Visibility, &prev.Topic, &prev.RoomKind, &prev.WorkingUntil, &prev.WorkingPaused, &prev.WorkingPausedOrphan, &prev.PeopleOnly, &prev.WorkRev, &prev.CreatedAt)
	if err != nil {
		return Room{}, Room{}, false, err
	}
	prev.Stops, err = loadRoomStopsTx(ctx, tx, roomID)
	if err != nil {
		return Room{}, Room{}, false, err
	}

	changed, nextOrphan, stops, err := applyRoomStopTx(ctx, tx, roomID, userID, stopped, prev.WorkingPaused, prev.WorkingPausedOrphan, len(prev.Stops), canLiftOrphan)
	if err != nil {
		return prev, prev, false, err
	}
	nextPaused := len(stops) > 0 || nextOrphan
	if !changed && nextPaused == prev.WorkingPaused && nextOrphan == prev.WorkingPausedOrphan {
		updated = prev
		updated.Stops = stops
		return prev, updated, false, nil
	}

	if stopped {
		err = tx.QueryRow(ctx, `
			UPDATE rooms
			SET working_paused = $2, working_paused_orphan = $3, work_rev = work_rev + 1, working_resting_at = NULL
			WHERE id = $1
			RETURNING id, server_id, slug, name, visibility, COALESCE(topic,''), room_kind, working_until, working_paused, working_paused_orphan, people_only, work_rev, created_at`,
			roomID, nextPaused, nextOrphan,
		).Scan(&updated.ID, &updated.ServerID, &updated.Slug, &updated.Name, &updated.Visibility, &updated.Topic, &updated.RoomKind, &updated.WorkingUntil, &updated.WorkingPaused, &updated.WorkingPausedOrphan, &updated.PeopleOnly, &updated.WorkRev, &updated.CreatedAt)
	} else {
		err = tx.QueryRow(ctx, `
			UPDATE rooms
			SET working_paused = $2, working_paused_orphan = $3, work_rev = work_rev + 1
			WHERE id = $1
			RETURNING id, server_id, slug, name, visibility, COALESCE(topic,''), room_kind, working_until, working_paused, working_paused_orphan, people_only, work_rev, created_at`,
			roomID, nextPaused, nextOrphan,
		).Scan(&updated.ID, &updated.ServerID, &updated.Slug, &updated.Name, &updated.Visibility, &updated.Topic, &updated.RoomKind, &updated.WorkingUntil, &updated.WorkingPaused, &updated.WorkingPausedOrphan, &updated.PeopleOnly, &updated.WorkRev, &updated.CreatedAt)
	}
	if err != nil {
		return Room{}, Room{}, false, err
	}
	updated.Stops = stops
	if err := tx.Commit(ctx); err != nil {
		return Room{}, Room{}, false, err
	}
	return prev, updated, changed, nil
}

// PruneDepartedRoomStops removes any room_stops rows held by users who are no
// longer members of the server (or, for private rooms, no longer room members),
// recomputes rooms.working_paused under FOR UPDATE, and returns each lifted
// stop with its updated room state so callers can announce it.
func (s *Store) PruneDepartedRoomStops(ctx context.Context) ([]DepartedStop, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT DISTINCT rs.room_id::text
		FROM room_stops rs
		JOIN rooms r ON r.id = rs.room_id
		WHERE NOT EXISTS (
			SELECT 1 FROM server_members sm
			WHERE sm.server_id = r.server_id AND sm.user_id = rs.user_id
		) OR (
			r.visibility = 'private' AND NOT EXISTS (
				SELECT 1 FROM room_members rm
				WHERE rm.room_id = r.id AND rm.user_id = rs.user_id
			)
		)`)
	if err != nil {
		return nil, err
	}
	var roomIDs []string
	for rows.Next() {
		var rid string
		if err := rows.Scan(&rid); err == nil {
			roomIDs = append(roomIDs, rid)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	var departed []DepartedStop
	for _, roomID := range roomIDs {
		tx, berr := s.pool.Begin(ctx)
		if berr != nil {
			return departed, berr
		}
		var rm Room
		if qerr := tx.QueryRow(ctx, `
			SELECT id, server_id, slug, name, visibility, COALESCE(topic,''), room_kind, working_until, working_paused, working_paused_orphan, people_only, work_rev, created_at
			FROM rooms WHERE id = $1
			FOR UPDATE`, roomID,
		).Scan(&rm.ID, &rm.ServerID, &rm.Slug, &rm.Name, &rm.Visibility, &rm.Topic, &rm.RoomKind, &rm.WorkingUntil, &rm.WorkingPaused, &rm.WorkingPausedOrphan, &rm.PeopleOnly, &rm.WorkRev, &rm.CreatedAt); qerr != nil {
			_ = tx.Rollback(ctx)
			continue
		}
		dRows, derr := tx.Query(ctx, `
			DELETE FROM room_stops rs
			USING users u, rooms r
			WHERE rs.room_id = $1
			  AND r.id = rs.room_id
			  AND u.id = rs.user_id
			  AND (
			    NOT EXISTS (SELECT 1 FROM server_members sm WHERE sm.server_id = r.server_id AND sm.user_id = rs.user_id)
			    OR (r.visibility = 'private' AND NOT EXISTS (SELECT 1 FROM room_members rm WHERE rm.room_id = r.id AND rm.user_id = rs.user_id))
			  )
			RETURNING rs.user_id::text, COALESCE(u.display_name, '')`, roomID)
		if derr != nil {
			_ = tx.Rollback(ctx)
			continue
		}
		type goneUser struct{ id, name string }
		var gone []goneUser
		for dRows.Next() {
			var g goneUser
			if serr := dRows.Scan(&g.id, &g.name); serr == nil {
				gone = append(gone, g)
			}
		}
		dRows.Close()
		if len(gone) == 0 {
			_ = tx.Rollback(ctx)
			continue
		}
		stops, serr := loadRoomStopsTx(ctx, tx, roomID)
		if serr != nil {
			_ = tx.Rollback(ctx)
			continue
		}
		// Never auto-resume when a departed member's stop is removed: keep
		// working_paused true, and mark working_paused_orphan if no holder remains.
		rm.Stops = stops
		nextOrphan := rm.WorkingPausedOrphan || len(stops) == 0
		if uerr := tx.QueryRow(ctx, `
			UPDATE rooms
			SET working_paused = true, working_paused_orphan = $2, work_rev = work_rev + 1
			WHERE id = $1
			RETURNING working_paused_orphan, work_rev`, roomID, nextOrphan,
		).Scan(&rm.WorkingPausedOrphan, &rm.WorkRev); uerr != nil {
			_ = tx.Rollback(ctx)
			continue
		}
		rm.WorkingPaused = true
		if cerr := tx.Commit(ctx); cerr != nil {
			continue
		}
		for _, g := range gone {
			departed = append(departed, DepartedStop{Room: rm, UserID: g.id, Name: g.name})
		}
	}
	return departed, nil
}
