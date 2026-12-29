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

// Room membership and role management errors.
var (
	ErrRoomNotFound        = errors.New("room not found")
	ErrRoomNotPrivate      = errors.New("only locked rooms have a member list you can edit")
	ErrRoomForbidden       = errors.New("forbidden")
	ErrNotServerMember       = errors.New("that person is not a member of this server")
	ErrPersonaNotInServer    = errors.New("that agent is not active in this server")
	ErrPersonaOwnerNotInRoom = errors.New("agent owner is not in this room")
	ErrMemberNotFound        = errors.New("member not found")
	ErrLastRoomManager       = errors.New("cannot remove the last owner or admin from a locked room")
	ErrCannotRemoveOwner     = errors.New("only the server owner can leave a locked room")
	ErrInvalidRole           = errors.New("role must be admin, moderator, or member")
	ErrCannotChangeOwnRole   = errors.New("you cannot change your own role")
	ErrCannotTouchOwner      = errors.New("the server owner's role cannot be changed")
)

// PersonaOwnerNotInRoomError wraps ErrPersonaOwnerNotInRoom with the owner's
// display name so callers can surface a concrete refusal reason.
type PersonaOwnerNotInRoomError struct {
	OwnerName string
}

func (e *PersonaOwnerNotInRoomError) Error() string {
	name := strings.TrimSpace(e.OwnerName)
	if name == "" {
		name = "Their owner"
	}
	return name + " isn't in this room, so their agents can't join yet."
}

func (e *PersonaOwnerNotInRoomError) Unwrap() error { return ErrPersonaOwnerNotInRoom }

// RemovePrivateRoomMemberResult captures side effects of removing a person from
// a locked room (any pruned active stop, plus all persona IDs owned by that
// person whose room grants were revoked in the same transaction).
type RemovePrivateRoomMemberResult struct {
	DepartedStop      *DepartedStop
	RemovedPersonaIDs []string
}

// ErrPeopleOnlyRoom is returned on every agent write road when a room is set
// to "only people write here".
var ErrPeopleOnlyRoom = errors.New("only people write in this room")

// ErrPersonaReadOnly is returned on every agent write road when a persona's
// grant for the room does not permit that action.
var ErrPersonaReadOnly = errors.New("this agent can only read in this room")

// ErrPersonaReactOnly is returned on write roads when a persona's grant allows
// emoji reactions only (no words, pictures, cards, tasks, edits, or typing).
var ErrPersonaReactOnly = errors.New("this agent can only react in this room")

// IsAgentWriteRefusal reports whether err is a final people-only, react-only,
// or read-only refusal for an agent room action.
func IsAgentWriteRefusal(err error) bool {
	return errors.Is(err, ErrPeopleOnlyRoom) || errors.Is(err, ErrPersonaReadOnly) || errors.Is(err, ErrPersonaReactOnly)
}

// RoomAct names which kind of room action CheckPersonaRoomActTx checks.
type RoomAct string

const (
	RoomActWrite RoomAct = "write"
	RoomActReact RoomAct = "react"
)

// CheckPersonaRoomActTx is the single shared check for every agent write or
// react road into a room. It enforces BOTH rooms.people_only AND
// persona_room_grants.write_mode (the stricter wins), taking FOR SHARE locks so
// toggling either setting mid-flight serializes cleanly.
func CheckPersonaRoomActTx(ctx context.Context, q cardQueryer, roomID, personaID string, act RoomAct) error {
	if !isValidUUID(roomID) {
		return nil
	}
	var peopleOnly bool
	err := q.QueryRow(ctx, `SELECT people_only FROM rooms WHERE id = $1 FOR SHARE`, roomID).Scan(&peopleOnly)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	grantMode := "write"
	if isValidUUID(personaID) {
		gerr := q.QueryRow(ctx, `
			SELECT write_mode FROM persona_room_grants
			WHERE persona_id = $1 AND room_id = $2
			FOR SHARE`, personaID, roomID).Scan(&grantMode)
		if gerr != nil && !errors.Is(gerr, pgx.ErrNoRows) {
			return gerr
		}
		if gerr != nil {
			grantMode = "write"
		}
	}
	eff := EffectiveWriteMode(peopleOnly, grantMode)
	if act == RoomActReact {
		if eff == "read" {
			return ErrPersonaReadOnly
		}
		return nil
	}
	// RoomActWrite:
	if eff == "write" {
		return nil
	}
	if peopleOnly {
		return ErrPeopleOnlyRoom
	}
	if eff == "react" {
		return ErrPersonaReactOnly
	}
	return ErrPersonaReadOnly
}

// CheckPersonaCanWriteRoomTx checks that personaID may write in roomID.
func CheckPersonaCanWriteRoomTx(ctx context.Context, q cardQueryer, roomID, personaID string) error {
	return CheckPersonaRoomActTx(ctx, q, roomID, personaID, RoomActWrite)
}

// CheckPersonaCanReactRoomTx checks that personaID may react in roomID.
func CheckPersonaCanReactRoomTx(ctx context.Context, q cardQueryer, roomID, personaID string) error {
	return CheckPersonaRoomActTx(ctx, q, roomID, personaID, RoomActReact)
}

// CheckPersonaCanWriteRoom checks whether personaID may write in roomID.
func (s *Store) CheckPersonaCanWriteRoom(ctx context.Context, roomID, personaID string) error {
	return CheckPersonaRoomActTx(ctx, s.pool, roomID, personaID, RoomActWrite)
}

// CheckPersonaCanReactRoom checks whether personaID may react in roomID.
func (s *Store) CheckPersonaCanReactRoom(ctx context.Context, roomID, personaID string) error {
	return CheckPersonaRoomActTx(ctx, s.pool, roomID, personaID, RoomActReact)
}

// RoomWorkPatch carries only the fields explicitly supplied by the caller.
type RoomWorkPatch struct {
	ActorUserID   string
	RoomKind      *string
	DurationHours *int
	ExtendHours   *int
	WorkingUntil  *string
	WorkingPaused *bool
	PeopleOnly    *bool
}

// CreateRoom creates a channel in a server and seeds initial read marks in the
// same transaction: every member who can see a new public channel gets a mark
// at 0 (so the first messages count as unread), and the maker gets a mark at
// the newest message (0 for a brand-new room).
func (s *Store) CreateRoom(ctx context.Context, serverID, slug, name, visibility, topic, createdBy string) (Room, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Room{}, fmt.Errorf("begin create room: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var r Room
	err = tx.QueryRow(ctx, `
		INSERT INTO rooms (server_id, slug, name, visibility, topic, created_by)
		VALUES ($1, $2, $3, $4, $5, $6)
		RETURNING id, server_id, slug, name, visibility, COALESCE(topic,''), room_kind, working_until, working_paused, working_paused_orphan, people_only, work_rev, created_at`,
		serverID, slug, name, visibility, nullIfEmpty(topic), nullIfEmpty(createdBy),
	).Scan(&r.ID, &r.ServerID, &r.Slug, &r.Name, &r.Visibility, &r.Topic, &r.RoomKind, &r.WorkingUntil, &r.WorkingPaused, &r.WorkingPausedOrphan, &r.PeopleOnly, &r.WorkRev, &r.CreatedAt)
	if err != nil {
		return Room{}, fmt.Errorf("insert room: %w", err)
	}
	if r.Visibility == "public" {
		if _, err := tx.Exec(ctx, `
			INSERT INTO room_read_marks (user_id, room_id, last_read_num, last_read_id)
			SELECT sm.user_id, $2::uuid, 0, NULL
			FROM server_members sm
			WHERE sm.server_id = $1::uuid
			ON CONFLICT (user_id, room_id) DO NOTHING`,
			r.ServerID, r.ID); err != nil {
			return Room{}, fmt.Errorf("seed public room read marks: %w", err)
		}
	}
	if IsValidUUID(createdBy) {
		if _, err := tx.Exec(ctx, `
			INSERT INTO room_read_marks (user_id, room_id, last_read_num, last_read_id)
			SELECT u.id, $2::uuid, 0, NULL
			FROM users u
			WHERE u.id = $1::uuid
			ON CONFLICT (user_id, room_id) DO NOTHING`,
			createdBy, r.ID); err != nil {
			return Room{}, fmt.Errorf("seed maker room read mark: %w", err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return Room{}, fmt.Errorf("commit create room: %w", err)
	}
	return r, nil
}

// ListRoomsForUser returns the rooms in a server the user may see: all public
// rooms plus the private rooms they belong to.
func (s *Store) ListRoomsForUser(ctx context.Context, serverID, userID string) ([]Room, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT r.id, r.server_id, r.slug, r.name, r.visibility, COALESCE(r.topic,''), r.room_kind, r.working_until, r.working_paused, r.working_paused_orphan, r.people_only, r.work_rev, r.created_at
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
		if err := rows.Scan(&r.ID, &r.ServerID, &r.Slug, &r.Name, &r.Visibility, &r.Topic, &r.RoomKind, &r.WorkingUntil, &r.WorkingPaused, &r.WorkingPausedOrphan, &r.PeopleOnly, &r.WorkRev, &r.CreatedAt); err != nil {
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
	if err := s.attachRoomHasScene(ctx, out); err != nil {
		return nil, err
	}
	return out, nil
}

// ListRoomsInServer returns every room in a server (no per-user filter) — used
// by the seed and admin views.
func (s *Store) ListRoomsInServer(ctx context.Context, serverID string) ([]Room, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id, server_id, slug, name, visibility, COALESCE(topic,''), room_kind, working_until, working_paused, working_paused_orphan, people_only, work_rev, created_at
		FROM rooms WHERE server_id = $1 ORDER BY created_at`, serverID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Room
	for rows.Next() {
		var r Room
		if err := rows.Scan(&r.ID, &r.ServerID, &r.Slug, &r.Name, &r.Visibility, &r.Topic, &r.RoomKind, &r.WorkingUntil, &r.WorkingPaused, &r.WorkingPausedOrphan, &r.PeopleOnly, &r.WorkRev, &r.CreatedAt); err != nil {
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
	if err := s.attachRoomHasScene(ctx, out); err != nil {
		return nil, err
	}
	return out, nil
}

// GetRoom loads a room by id.
func (s *Store) GetRoom(ctx context.Context, id string) (Room, error) {
	var r Room
	err := s.pool.QueryRow(ctx, `
		SELECT id, server_id, slug, name, visibility, COALESCE(topic,''), room_kind, working_until, working_paused, working_paused_orphan, people_only, work_rev, created_at
		FROM rooms WHERE id = $1`, id,
	).Scan(&r.ID, &r.ServerID, &r.Slug, &r.Name, &r.Visibility, &r.Topic, &r.RoomKind, &r.WorkingUntil, &r.WorkingPaused, &r.WorkingPausedOrphan, &r.PeopleOnly, &r.WorkRev, &r.CreatedAt)
	if err != nil {
		return Room{}, err
	}
	r.Stops, err = loadRoomStopsTx(ctx, s.pool, r.ID)
	if err != nil {
		return Room{}, err
	}
	hasScene, err := s.RoomHasScene(ctx, r.ID)
	if err != nil {
		return Room{}, err
	}
	r.HasScene = hasScene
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
		SET room_kind = $2, working_until = $3, working_paused = $4, working_paused_orphan = false, people_only = CASE WHEN $2 = 'working' THEN false ELSE people_only END, work_rev = work_rev + 1, working_resting_at = NULL
		WHERE id = $1
		RETURNING id, server_id, slug, name, visibility, COALESCE(topic,''), room_kind, working_until, working_paused, working_paused_orphan, people_only, work_rev, created_at`,
		roomID, roomKind, workingUntil, workingPaused,
	).Scan(&r.ID, &r.ServerID, &r.Slug, &r.Name, &r.Visibility, &r.Topic, &r.RoomKind, &r.WorkingUntil, &r.WorkingPaused, &r.WorkingPausedOrphan, &r.PeopleOnly, &r.WorkRev, &r.CreatedAt)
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
		SELECT id, server_id, slug, name, visibility, COALESCE(topic,''), room_kind, working_until, working_paused, working_paused_orphan, people_only, work_rev, created_at
		FROM rooms WHERE id = $1
		FOR UPDATE`, roomID,
	).Scan(&prev.ID, &prev.ServerID, &prev.Slug, &prev.Name, &prev.Visibility, &prev.Topic, &prev.RoomKind, &prev.WorkingUntil, &prev.WorkingPaused, &prev.WorkingPausedOrphan, &prev.PeopleOnly, &prev.WorkRev, &prev.CreatedAt)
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
	nextPeopleOnly := prev.PeopleOnly
	if patch.RoomKind != nil && patch.PeopleOnly != nil && *patch.RoomKind == "working" && *patch.PeopleOnly {
		return Room{}, Room{}, fmt.Errorf("%w: a room cannot be both working and people-only", ErrRoomWorkInvalid)
	}
	if patch.RoomKind != nil {
		if *patch.RoomKind != "people" && *patch.RoomKind != "working" {
			return Room{}, Room{}, fmt.Errorf("%w: roomKind must be people or working", ErrRoomWorkInvalid)
		}
		nextKind = *patch.RoomKind
		if nextKind == "working" {
			nextPeopleOnly = false
		}
	}
	if patch.PeopleOnly != nil {
		nextPeopleOnly = *patch.PeopleOnly
		if nextPeopleOnly {
			nextKind = "people"
		}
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
		SET room_kind = $2, working_until = $3, working_paused = $4, working_paused_orphan = $5, people_only = $6, work_rev = work_rev + 1, working_resting_at = NULL
		WHERE id = $1
		RETURNING id, server_id, slug, name, visibility, COALESCE(topic,''), room_kind, working_until, working_paused, working_paused_orphan, people_only, work_rev, created_at`,
		roomID, nextKind, nextUntil, nextPaused, nextOrphan, nextPeopleOnly,
	).Scan(&updated.ID, &updated.ServerID, &updated.Slug, &updated.Name, &updated.Visibility, &updated.Topic, &updated.RoomKind, &updated.WorkingUntil, &updated.WorkingPaused, &updated.WorkingPausedOrphan, &updated.PeopleOnly, &updated.WorkRev, &updated.CreatedAt)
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
		RETURNING id, server_id, slug, name, visibility, COALESCE(topic,''), room_kind, working_until, working_paused, working_paused_orphan, people_only, work_rev, created_at`,
		now,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Room
	for rows.Next() {
		var r Room
		if err := rows.Scan(&r.ID, &r.ServerID, &r.Slug, &r.Name, &r.Visibility, &r.Topic, &r.RoomKind, &r.WorkingUntil, &r.WorkingPaused, &r.WorkingPausedOrphan, &r.PeopleOnly, &r.WorkRev, &r.CreatedAt); err != nil {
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
		RETURNING id, server_id, slug, name, visibility, COALESCE(topic,''), room_kind, working_until, working_paused, working_paused_orphan, people_only, work_rev, created_at`,
		roomID, now,
	).Scan(&r.ID, &r.ServerID, &r.Slug, &r.Name, &r.Visibility, &r.Topic, &r.RoomKind, &r.WorkingUntil, &r.WorkingPaused, &r.WorkingPausedOrphan, &r.PeopleOnly, &r.WorkRev, &r.CreatedAt)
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

// AddPrivateRoomMember lets a server member into a locked (private) room.
// The actor must be a server owner or admin who is already in that room.
func (s *Store) AddPrivateRoomMember(ctx context.Context, roomID, actorUserID, targetUserID string) (Room, error) {
	if !IsValidUUID(roomID) || !IsValidUUID(actorUserID) || !IsValidUUID(targetUserID) {
		return Room{}, ErrRoomNotFound
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Room{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var r Room
	err = tx.QueryRow(ctx, `
		SELECT id, server_id, slug, name, visibility, COALESCE(topic,''), room_kind, working_until, working_paused, working_paused_orphan, work_rev, created_at
		FROM rooms WHERE id = $1::uuid
		FOR UPDATE`, roomID,
	).Scan(&r.ID, &r.ServerID, &r.Slug, &r.Name, &r.Visibility, &r.Topic, &r.RoomKind, &r.WorkingUntil, &r.WorkingPaused, &r.WorkingPausedOrphan, &r.WorkRev, &r.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Room{}, ErrRoomNotFound
	}
	if err != nil {
		return Room{}, err
	}

	var actorRole string
	err = tx.QueryRow(ctx, `SELECT role FROM server_members WHERE server_id = $1 AND user_id = $2`, r.ServerID, actorUserID).Scan(&actorRole)
	if errors.Is(err, pgx.ErrNoRows) {
		return Room{}, ErrRoomNotFound
	}
	if err != nil {
		return Room{}, err
	}
	if r.Visibility != "private" {
		return Room{}, ErrRoomNotPrivate
	}

	var actorInRoom bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM room_members WHERE room_id = $1 AND user_id = $2)`, r.ID, actorUserID).Scan(&actorInRoom); err != nil {
		return Room{}, err
	}
	if !actorInRoom {
		return Room{}, ErrRoomNotFound
	}
	if actorRole != "owner" && actorRole != "admin" {
		return Room{}, ErrRoomForbidden
	}

	var targetInServer bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM server_members WHERE server_id = $1 AND user_id = $2)`, r.ServerID, targetUserID).Scan(&targetInServer); err != nil {
		return Room{}, err
	}
	if !targetInServer {
		return Room{}, ErrNotServerMember
	}

	if _, err := tx.Exec(ctx, `
		INSERT INTO room_members (room_id, user_id, role)
		VALUES ($1, $2, 'member')
		ON CONFLICT (room_id, user_id) DO NOTHING`, r.ID, targetUserID); err != nil {
		return Room{}, err
	}
	// Seed the newly added member's read mark at the newest countable message at
	// the moment of adding, in the same transaction, so prior history counts as
	// read and everything written after they join counts as unread immediately.
	var latestNum int64
	var latestID *string
	var mid string
	var mnum int64
	if merr := tx.QueryRow(ctx, `
		SELECT id::text, num
		FROM messages
		WHERE room_id = $1::uuid
		  AND deleted_at IS NULL
		  AND thread_root_id IS NULL
		  AND NOT system_notice
		  AND NOT sender_system
		ORDER BY num DESC
		LIMIT 1`, r.ID).Scan(&mid, &mnum); merr == nil {
		latestNum = mnum
		latestID = &mid
	} else if !errors.Is(merr, pgx.ErrNoRows) {
		return Room{}, merr
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO room_read_marks (user_id, room_id, last_read_num, last_read_id)
		VALUES ($1::uuid, $2::uuid, $3, $4::uuid)
		ON CONFLICT (user_id, room_id) DO NOTHING`,
		targetUserID, r.ID, latestNum, latestID); err != nil {
		return Room{}, err
	}
	r.Stops, err = loadRoomStopsTx(ctx, tx, r.ID)
	if err != nil {
		return Room{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Room{}, err
	}
	return r, nil
}

// RemovePrivateRoomMember removes a person from a locked (private) room, along
// with all grants in that room for agents they own, in the same transaction.
// The actor must be a server owner or admin who is in that room themselves.
// A non-owner admin cannot remove the server owner, and the last server
// owner/admin in the locked room cannot be removed. If the removed user held
// an active room stop, that stop is pruned immediately while keeping the room
// stopped (consistent with PruneDepartedRoomStops).
func (s *Store) RemovePrivateRoomMember(ctx context.Context, roomID, actorUserID, targetUserID string) (RemovePrivateRoomMemberResult, error) {
	if !IsValidUUID(roomID) || !IsValidUUID(actorUserID) || !IsValidUUID(targetUserID) {
		return RemovePrivateRoomMemberResult{}, ErrRoomNotFound
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return RemovePrivateRoomMemberResult{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var r Room
	err = tx.QueryRow(ctx, `
		SELECT id, server_id, slug, name, visibility, COALESCE(topic,''), room_kind, working_until, working_paused, working_paused_orphan, work_rev, created_at
		FROM rooms WHERE id = $1::uuid
		FOR UPDATE`, roomID,
	).Scan(&r.ID, &r.ServerID, &r.Slug, &r.Name, &r.Visibility, &r.Topic, &r.RoomKind, &r.WorkingUntil, &r.WorkingPaused, &r.WorkingPausedOrphan, &r.WorkRev, &r.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return RemovePrivateRoomMemberResult{}, ErrRoomNotFound
	}
	if err != nil {
		return RemovePrivateRoomMemberResult{}, err
	}

	var actorRole string
	err = tx.QueryRow(ctx, `SELECT role FROM server_members WHERE server_id = $1 AND user_id = $2`, r.ServerID, actorUserID).Scan(&actorRole)
	if errors.Is(err, pgx.ErrNoRows) {
		return RemovePrivateRoomMemberResult{}, ErrRoomNotFound
	}
	if err != nil {
		return RemovePrivateRoomMemberResult{}, err
	}
	if r.Visibility != "private" {
		return RemovePrivateRoomMemberResult{}, ErrRoomNotPrivate
	}

	var actorInRoom bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM room_members WHERE room_id = $1 AND user_id = $2)`, r.ID, actorUserID).Scan(&actorInRoom); err != nil {
		return RemovePrivateRoomMemberResult{}, err
	}
	if !actorInRoom {
		return RemovePrivateRoomMemberResult{}, ErrRoomNotFound
	}
	if actorRole != "owner" && actorRole != "admin" {
		return RemovePrivateRoomMemberResult{}, ErrRoomForbidden
	}

	var targetInRoom bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM room_members WHERE room_id = $1 AND user_id = $2)`, r.ID, targetUserID).Scan(&targetInRoom); err != nil {
		return RemovePrivateRoomMemberResult{}, err
	}
	if !targetInRoom {
		return RemovePrivateRoomMemberResult{}, ErrMemberNotFound
	}

	var targetRole string
	err = tx.QueryRow(ctx, `SELECT role FROM server_members WHERE server_id = $1 AND user_id = $2`, r.ServerID, targetUserID).Scan(&targetRole)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return RemovePrivateRoomMemberResult{}, err
	}
	if targetRole == "owner" && actorUserID != targetUserID {
		return RemovePrivateRoomMemberResult{}, ErrCannotRemoveOwner
	}
	if targetRole == "owner" || targetRole == "admin" {
		var remainingManagers int
		if err := tx.QueryRow(ctx, `
			SELECT COUNT(*)
			FROM room_members rm
			JOIN server_members sm ON sm.server_id = $1 AND sm.user_id = rm.user_id
			WHERE rm.room_id = $2
			  AND rm.user_id <> $3
			  AND sm.role IN ('owner', 'admin')`, r.ServerID, r.ID, targetUserID).Scan(&remainingManagers); err != nil {
			return RemovePrivateRoomMemberResult{}, err
		}
		if remainingManagers == 0 {
			return RemovePrivateRoomMemberResult{}, ErrLastRoomManager
		}
	}

	if _, err := tx.Exec(ctx, `DELETE FROM room_members WHERE room_id = $1 AND user_id = $2`, r.ID, targetUserID); err != nil {
		return RemovePrivateRoomMemberResult{}, err
	}

	// Revoke all grants in this locked room for agents owned by the removed person
	// in the same transaction so they cannot read on through their own agent.
	pRows, err := tx.Query(ctx, `
		DELETE FROM persona_room_grants g
		USING personas p
		WHERE g.room_id = $1
		  AND g.persona_id = p.id
		  AND p.owner_user_id = $2
		RETURNING g.persona_id::text`, r.ID, targetUserID)
	if err != nil {
		return RemovePrivateRoomMemberResult{}, err
	}
	var removedPersonaIDs []string
	for pRows.Next() {
		var pid string
		if err := pRows.Scan(&pid); err != nil {
			pRows.Close()
			return RemovePrivateRoomMemberResult{}, err
		}
		removedPersonaIDs = append(removedPersonaIDs, pid)
	}
	if err := pRows.Err(); err != nil {
		pRows.Close()
		return RemovePrivateRoomMemberResult{}, err
	}
	pRows.Close()

	// If the removed user held an active stop in this room, lift their personal
	// stop immediately while keeping the room stopped (orphan if no holder left).
	var departed *DepartedStop
	var stoppedName string
	err = tx.QueryRow(ctx, `
		DELETE FROM room_stops rs
		USING users u
		WHERE rs.room_id = $1 AND rs.user_id = $2 AND u.id = rs.user_id
		RETURNING COALESCE(u.display_name, '')`, r.ID, targetUserID).Scan(&stoppedName)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return RemovePrivateRoomMemberResult{}, err
	}
	if err == nil {
		stops, serr := loadRoomStopsTx(ctx, tx, r.ID)
		if serr != nil {
			return RemovePrivateRoomMemberResult{}, serr
		}
		r.Stops = stops
		nextOrphan := r.WorkingPausedOrphan || len(stops) == 0
		if uerr := tx.QueryRow(ctx, `
			UPDATE rooms
			SET working_paused = true, working_paused_orphan = $2, work_rev = work_rev + 1
			WHERE id = $1
			RETURNING working_paused_orphan, work_rev`, r.ID, nextOrphan,
		).Scan(&r.WorkingPausedOrphan, &r.WorkRev); uerr != nil {
			return RemovePrivateRoomMemberResult{}, uerr
		}
		r.WorkingPaused = true
		departed = &DepartedStop{Room: r, UserID: targetUserID, Name: stoppedName}
	}

	if _, err := tx.Exec(ctx, `DELETE FROM room_read_marks WHERE room_id = $1 AND user_id = $2`, r.ID, targetUserID); err != nil {
		return RemovePrivateRoomMemberResult{}, err
	}

	if err := tx.Commit(ctx); err != nil {
		return RemovePrivateRoomMemberResult{}, err
	}
	return RemovePrivateRoomMemberResult{
		DepartedStop:      departed,
		RemovedPersonaIDs: removedPersonaIDs,
	}, nil
}

// AddPrivateRoomPersona lets an active server persona into a locked room.
// The actor must be a server owner or admin who is already in that room, and
// the persona's owner must also currently be in that locked room.
func (s *Store) AddPrivateRoomPersona(ctx context.Context, roomID, actorUserID, personaID string) error {
	_, err := s.AddPrivateRoomPersonaWithGrant(ctx, roomID, actorUserID, personaID, RoomGrantPatch{
		PersonaID:    personaID,
		RoomID:       roomID,
		ActorUserID:  actorUserID,
		ActorIsAdmin: true,
	})
	return err
}

// AddPrivateRoomPersonaWithGrant adds a persona to a locked room and applies
// initial writeMode/respondPolicy in one transaction so a failed option never
// leaves a default writable grant behind.
func (s *Store) AddPrivateRoomPersonaWithGrant(ctx context.Context, roomID, actorUserID, personaID string, patch RoomGrantPatch) (PersonaRoomGrant, error) {
	if !IsValidUUID(roomID) || !IsValidUUID(actorUserID) || !IsValidUUID(personaID) {
		return PersonaRoomGrant{}, ErrRoomNotFound
	}
	if patch.WriteMode != nil && !IsValidWriteMode(*patch.WriteMode) {
		return PersonaRoomGrant{}, fmt.Errorf("%w: writeMode must be write, react, or read", ErrRoomWorkInvalid)
	}
	if patch.RespondPolicySet && patch.RespondPolicy != nil && !IsValidRespondPolicy(*patch.RespondPolicy) {
		return PersonaRoomGrant{}, fmt.Errorf("%w: respondPolicy must be all, mentioned, judgment, passive, or null", ErrRoomWorkInvalid)
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return PersonaRoomGrant{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var serverID, visibility string
	err = tx.QueryRow(ctx, `SELECT server_id::text, visibility FROM rooms WHERE id = $1::uuid FOR UPDATE`, roomID).Scan(&serverID, &visibility)
	if errors.Is(err, pgx.ErrNoRows) {
		return PersonaRoomGrant{}, ErrRoomNotFound
	}
	if err != nil {
		return PersonaRoomGrant{}, err
	}
	var actorRole string
	err = tx.QueryRow(ctx, `SELECT role FROM server_members WHERE server_id = $1 AND user_id = $2`, serverID, actorUserID).Scan(&actorRole)
	if errors.Is(err, pgx.ErrNoRows) {
		return PersonaRoomGrant{}, ErrRoomNotFound
	}
	if err != nil {
		return PersonaRoomGrant{}, err
	}
	if visibility != "private" {
		return PersonaRoomGrant{}, ErrRoomNotPrivate
	}
	var actorInRoom bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM room_members WHERE room_id = $1 AND user_id = $2)`, roomID, actorUserID).Scan(&actorInRoom); err != nil {
		return PersonaRoomGrant{}, err
	}
	if !actorInRoom {
		return PersonaRoomGrant{}, ErrRoomNotFound
	}
	if actorRole != "owner" && actorRole != "admin" {
		return PersonaRoomGrant{}, ErrRoomForbidden
	}

	var ownerUserID, ownerName string
	err = tx.QueryRow(ctx, `
		SELECT p.owner_user_id::text, COALESCE(u.display_name, '')
		FROM personas p
		LEFT JOIN users u ON u.id = p.owner_user_id
		WHERE p.id = $1::uuid AND p.server_id = $2::uuid AND p.status = 'active'`, personaID, serverID).Scan(&ownerUserID, &ownerName)
	if errors.Is(err, pgx.ErrNoRows) {
		return PersonaRoomGrant{}, ErrPersonaNotInServer
	}
	if err != nil {
		return PersonaRoomGrant{}, err
	}

	var ownerInRoom bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM room_members WHERE room_id = $1 AND user_id = $2)`, roomID, ownerUserID).Scan(&ownerInRoom); err != nil {
		return PersonaRoomGrant{}, err
	}
	if !ownerInRoom {
		return PersonaRoomGrant{}, &PersonaOwnerNotInRoomError{OwnerName: ownerName}
	}

	patch.PersonaID = personaID
	patch.RoomID = roomID
	patch.ActorUserID = actorUserID
	patch.ActorIsAdmin = true
	grant, err := grantPersonaRoomTx(ctx, tx, patch)
	if err != nil {
		return PersonaRoomGrant{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return PersonaRoomGrant{}, err
	}
	return grant, nil
}

// RemovePrivateRoomPersona removes a persona's grant from a locked room.
// The actor must be a server owner or admin who is in that room themselves.
func (s *Store) RemovePrivateRoomPersona(ctx context.Context, roomID, actorUserID, personaID string) error {
	if !IsValidUUID(roomID) || !IsValidUUID(actorUserID) || !IsValidUUID(personaID) {
		return ErrRoomNotFound
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var serverID, visibility string
	err = tx.QueryRow(ctx, `SELECT server_id::text, visibility FROM rooms WHERE id = $1::uuid FOR UPDATE`, roomID).Scan(&serverID, &visibility)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrRoomNotFound
	}
	if err != nil {
		return err
	}
	var actorRole string
	err = tx.QueryRow(ctx, `SELECT role FROM server_members WHERE server_id = $1 AND user_id = $2`, serverID, actorUserID).Scan(&actorRole)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrRoomNotFound
	}
	if err != nil {
		return err
	}
	if visibility != "private" {
		return ErrRoomNotPrivate
	}
	var actorInRoom bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM room_members WHERE room_id = $1 AND user_id = $2)`, roomID, actorUserID).Scan(&actorInRoom); err != nil {
		return err
	}
	if !actorInRoom {
		return ErrRoomNotFound
	}
	if actorRole != "owner" && actorRole != "admin" {
		return ErrRoomForbidden
	}

	tag, err := tx.Exec(ctx, `DELETE FROM persona_room_grants WHERE persona_id = $1::uuid AND room_id = $2::uuid`, personaID, roomID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrMemberNotFound
	}
	return tx.Commit(ctx)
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
