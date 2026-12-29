package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// ErrGrantAdminLocked is returned when a non-admin agent owner attempts to
// widen a per-room write mode or respond-policy setting narrowed by a server admin.
var ErrGrantAdminLocked = errors.New("only an owner or admin can widen this setting")

// ReactionNoteReactOnly explains emoji-only reaction etiquette to agents.
const ReactionNoteReactOnly = "👀 for seen, 👍 for understood. A mark means exactly that and never \"I agree\" or \"I'm doing it\"; for that a person asks where you can answer."

// PersonaRoomGrant captures the effective per-room settings for a granted
// persona, including admin-lock attribution matching the pause convention.
type PersonaRoomGrant struct {
	RoomID                 string     `json:"roomId"`
	WriteMode              string     `json:"writeMode"`
	WriteModeByUserID      string     `json:"writeModeByUserId,omitempty"`
	WriteModeByName        string     `json:"writeModeByName,omitempty"`
	WriteModeByAdmin       bool       `json:"writeModeByAdmin,omitempty"`
	WriteModeAt              *time.Time `json:"writeModeAt,omitempty"`
	AdminWriteModeLock       string     `json:"adminWriteModeLock,omitempty"`
	AdminWriteModeByName     string     `json:"adminWriteModeByName,omitempty"`
	RespondPolicy            *string    `json:"respondPolicy,omitempty"`
	EffectiveRespondPolicy   string     `json:"effectiveRespondPolicy"`
	RespondPolicyByUserID    string     `json:"respondPolicyByUserId,omitempty"`
	RespondPolicyByName      string     `json:"respondPolicyByName,omitempty"`
	RespondPolicyByAdmin     bool       `json:"respondPolicyByAdmin,omitempty"`
	RespondPolicyAt          *time.Time `json:"respondPolicyAt,omitempty"`
	AdminRespondPolicyLock   *string    `json:"adminRespondPolicyLock,omitempty"`
	AdminRespondPolicyByName string     `json:"adminRespondPolicyByName,omitempty"`
}

// RoomGrantOptions is used when creating initial grants (e.g. attach flow).
type RoomGrantOptions struct {
	WriteMode     *string `json:"writeMode,omitempty"`
	RespondPolicy *string `json:"respondPolicy,omitempty"`
}

// RoomGrantPatch carries an update to one persona's grant in one room.
type RoomGrantPatch struct {
	PersonaID        string
	RoomID           string
	ActorUserID      string
	ActorName        string
	ActorIsAdmin     bool
	WriteMode        *string // "write" | "react" | "read"
	RespondPolicySet bool
	RespondPolicy    *string // nil means "same as the agent's own setting"
}

// IsValidWriteMode reports whether mode is one of the three grant write modes.
func IsValidWriteMode(mode string) bool {
	switch mode {
	case "write", "react", "read":
		return true
	default:
		return false
	}
}

// WriteModeRank orders write modes from widest (2) to narrowest (0).
func WriteModeRank(mode string) int {
	switch mode {
	case "write":
		return 2
	case "react":
		return 1
	case "read":
		return 0
	default:
		return 2
	}
}

// EffectiveWriteMode combines the room's people_only flag and the grant's
// write_mode; the stricter one wins. In a people_only room, writing is capped
// at "react" so agents can still mark messages seen/understood.
func EffectiveWriteMode(peopleOnly bool, grantMode string) string {
	if !IsValidWriteMode(grantMode) {
		grantMode = "write"
	}
	if peopleOnly && grantMode == "write" {
		return "react"
	}
	return grantMode
}

// IsValidRespondPolicy reports whether policy is a recognized respond policy.
func IsValidRespondPolicy(policy string) bool {
	switch policy {
	case "all", "judgment", "mentioned", "passive":
		return true
	default:
		return false
	}
}

// RespondPolicyRank orders policies from widest (3) to narrowest (0).
func RespondPolicyRank(policy string) int {
	switch policy {
	case "all":
		return 3
	case "judgment":
		return 2
	case "mentioned":
		return 1
	case "passive":
		return 0
	default:
		return 1
	}
}

// EffectiveRespondPolicy is the single answer to "what does this agent respond
// to in this room?": the room grant override when set, otherwise the agent's
// own respond_policy.
func EffectiveRespondPolicy(personaPolicy string, grantPolicy *string) string {
	if grantPolicy != nil && IsValidRespondPolicy(*grantPolicy) {
		return *grantPolicy
	}
	if IsValidRespondPolicy(personaPolicy) {
		return personaPolicy
	}
	return "mentioned"
}

// WireRespondPolicy maps server-only policies ("passive") to a value older
// clients recognize ("mentioned"). Passive enforcement stays strictly on the server.
func WireRespondPolicy(policy string) string {
	if policy == "passive" {
		return "mentioned"
	}
	if IsValidRespondPolicy(policy) {
		return policy
	}
	return "mentioned"
}

// EffectiveGrantForPersonaRoom returns the live grant write mode and effective
// respond policy for one (persona, room) grant.
func (s *Store) EffectiveGrantForPersonaRoom(ctx context.Context, personaID, roomID string) (writeMode, effectivePolicy string, err error) {
	if !isValidUUID(personaID) || !isValidUUID(roomID) {
		return "write", "mentioned", nil
	}
	var personaPolicy string
	var grantPolicy *string
	err = s.pool.QueryRow(ctx, `
		SELECT g.write_mode, p.respond_policy, g.respond_policy
		FROM persona_room_grants g
		JOIN personas p ON p.id = g.persona_id
		WHERE g.persona_id = $1 AND g.room_id = $2`,
		personaID, roomID,
	).Scan(&writeMode, &personaPolicy, &grantPolicy)
	if errors.Is(err, pgx.ErrNoRows) {
		return "write", "mentioned", nil
	}
	if err != nil {
		return "write", "mentioned", err
	}
	return writeMode, EffectiveRespondPolicy(personaPolicy, grantPolicy), nil
}

// EffectiveGrantsForRoom loads every granted persona's effective write mode and
// respond-policy settings for roomID in one query.
func (s *Store) EffectiveGrantsForRoom(ctx context.Context, roomID string) (map[string]PersonaRoomGrant, error) {
	if !isValidUUID(roomID) {
		return nil, nil
	}
	rows, err := s.pool.Query(ctx, `
		SELECT g.persona_id::text, g.room_id::text, g.write_mode,
		       CASE WHEN g.write_mode <> 'write' THEN COALESCE(g.write_mode_by_user_id::text, '') ELSE '' END,
		       CASE WHEN g.write_mode <> 'write' THEN COALESCE(NULLIF(wu.display_name, ''), NULLIF(g.write_mode_by_name, ''), '') ELSE '' END,
		       CASE WHEN g.write_mode <> 'write' THEN g.write_mode_by_admin ELSE false END,
		       CASE WHEN g.write_mode <> 'write' THEN g.write_mode_at ELSE NULL END,
		       p.respond_policy, g.respond_policy,
		       CASE WHEN g.respond_policy IS NOT NULL THEN COALESCE(g.respond_policy_by_user_id::text, '') ELSE '' END,
		       CASE WHEN g.respond_policy IS NOT NULL THEN COALESCE(NULLIF(ru.display_name, ''), NULLIF(g.respond_policy_by_name, ''), '') ELSE '' END,
		       CASE WHEN g.respond_policy IS NOT NULL THEN g.respond_policy_by_admin ELSE false END,
		       CASE WHEN g.respond_policy IS NOT NULL THEN g.respond_policy_at ELSE NULL END,
		       COALESCE(l.write_mode, ''),
		       CASE WHEN l.write_mode IS NOT NULL THEN COALESCE(NULLIF(lwu.display_name, ''), NULLIF(l.write_mode_by_name, ''), '') ELSE '' END,
		       l.respond_policy,
		       CASE WHEN l.respond_policy IS NOT NULL THEN COALESCE(NULLIF(lru.display_name, ''), NULLIF(l.respond_policy_by_name, ''), '') ELSE '' END
		FROM persona_room_grants g
		JOIN personas p ON p.id = g.persona_id
		LEFT JOIN users wu ON wu.id = g.write_mode_by_user_id
		LEFT JOIN users ru ON ru.id = g.respond_policy_by_user_id
		LEFT JOIN persona_room_grant_locks l ON l.persona_id = g.persona_id AND l.room_id = g.room_id
		LEFT JOIN users lwu ON lwu.id = l.write_mode_by_user_id
		LEFT JOIN users lru ON lru.id = l.respond_policy_by_user_id
		WHERE g.room_id = $1 AND p.status = 'active'`, roomID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]PersonaRoomGrant{}
	for rows.Next() {
		var pid, personaPolicy string
		var g PersonaRoomGrant
		if err := rows.Scan(
			&pid, &g.RoomID, &g.WriteMode,
			&g.WriteModeByUserID, &g.WriteModeByName, &g.WriteModeByAdmin, &g.WriteModeAt,
			&personaPolicy, &g.RespondPolicy,
			&g.RespondPolicyByUserID, &g.RespondPolicyByName, &g.RespondPolicyByAdmin, &g.RespondPolicyAt,
			&g.AdminWriteModeLock, &g.AdminWriteModeByName, &g.AdminRespondPolicyLock, &g.AdminRespondPolicyByName,
		); err != nil {
			return nil, err
		}
		g.EffectiveRespondPolicy = EffectiveRespondPolicy(personaPolicy, g.RespondPolicy)
		out[pid] = g
	}
	return out, rows.Err()
}

// PassiveRoomsForPersona returns the set of room IDs where personaID's
// effective respond policy is "passive".
func (s *Store) PassiveRoomsForPersona(ctx context.Context, personaID string) (map[string]bool, error) {
	if !isValidUUID(personaID) {
		return nil, nil
	}
	rows, err := s.pool.Query(ctx, `
		SELECT g.room_id::text, p.respond_policy, g.respond_policy
		FROM persona_room_grants g
		JOIN personas p ON p.id = g.persona_id
		WHERE g.persona_id = $1`, personaID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var rid, personaPolicy string
		var grantPolicy *string
		if err := rows.Scan(&rid, &personaPolicy, &grantPolicy); err != nil {
			return nil, err
		}
		if EffectiveRespondPolicy(personaPolicy, grantPolicy) == "passive" {
			out[rid] = true
		}
	}
	return out, rows.Err()
}

// UpdatePersonaRoomGrant updates write_mode and/or respond_policy on one grant
// inside a FOR UPDATE transaction. Follows the same admin-lock rule as pause:
// what a server owner/admin narrowed on someone else's agent, only a server
// owner/admin can widen again.
func (s *Store) UpdatePersonaRoomGrant(ctx context.Context, patch RoomGrantPatch) (PersonaRoomGrant, error) {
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

	out, err := updatePersonaRoomGrantTx(ctx, tx, patch)
	if err != nil {
		return PersonaRoomGrant{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return PersonaRoomGrant{}, err
	}
	return out, nil
}

// GrantPersonaRoomWithOptions grants personaID into an open room and applies
// any initial writeMode/respondPolicy in one transaction, so there is never an
// intermediate moment where the agent can write with default settings.
func (s *Store) GrantPersonaRoomWithOptions(ctx context.Context, patch RoomGrantPatch) (PersonaRoomGrant, error) {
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

	out, err := grantPersonaRoomTx(ctx, tx, patch)
	if err != nil {
		return PersonaRoomGrant{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return PersonaRoomGrant{}, err
	}
	return out, nil
}

type grantLockRow struct {
	exists            bool
	writeMode         *string
	writeModeByUserID *string
	writeModeByName   *string
	writeModeAt       *time.Time
	policy            *string
	policyByUserID    *string
	policyByName      *string
	policyAt          *time.Time
}

func loadGrantLockTx(ctx context.Context, tx pgx.Tx, personaID, roomID string) (grantLockRow, error) {
	var l grantLockRow
	err := tx.QueryRow(ctx, `
		SELECT write_mode, write_mode_by_user_id::text, write_mode_by_name, write_mode_at,
		       respond_policy, respond_policy_by_user_id::text, respond_policy_by_name, respond_policy_at
		FROM persona_room_grant_locks
		WHERE persona_id = $1::uuid AND room_id = $2::uuid
		FOR UPDATE`, personaID, roomID,
	).Scan(
		&l.writeMode, &l.writeModeByUserID, &l.writeModeByName, &l.writeModeAt,
		&l.policy, &l.policyByUserID, &l.policyByName, &l.policyAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return grantLockRow{}, nil
	}
	if err != nil {
		return grantLockRow{}, err
	}
	l.exists = true
	return l, nil
}

// syncGrantLockTx / saveGrantLockTx persist admin-narrowed floors on the
// (persona, room) pair so they survive grant deletion and re-addition without
// being overwritten by a non-admin choosing something stricter.
func saveGrantLockTx(ctx context.Context, tx pgx.Tx, personaID, roomID string, l grantLockRow) error {
	if l.writeMode == nil && l.policy == nil {
		_, err := tx.Exec(ctx, `DELETE FROM persona_room_grant_locks WHERE persona_id = $1::uuid AND room_id = $2::uuid`, personaID, roomID)
		return err
	}
	_, err := tx.Exec(ctx, `
		INSERT INTO persona_room_grant_locks (
			persona_id, room_id,
			write_mode, write_mode_by_user_id, write_mode_by_name, write_mode_at,
			respond_policy, respond_policy_by_user_id, respond_policy_by_name, respond_policy_at
		) VALUES ($1::uuid, $2::uuid, $3, $4, $5, $6, $7, $8, $9, $10)
		ON CONFLICT (persona_id, room_id) DO UPDATE SET
			write_mode = EXCLUDED.write_mode,
			write_mode_by_user_id = EXCLUDED.write_mode_by_user_id,
			write_mode_by_name = EXCLUDED.write_mode_by_name,
			write_mode_at = EXCLUDED.write_mode_at,
			respond_policy = EXCLUDED.respond_policy,
			respond_policy_by_user_id = EXCLUDED.respond_policy_by_user_id,
			respond_policy_by_name = EXCLUDED.respond_policy_by_name,
			respond_policy_at = EXCLUDED.respond_policy_at`,
		personaID, roomID,
		l.writeMode, l.writeModeByUserID, l.writeModeByName, l.writeModeAt,
		l.policy, l.policyByUserID, l.policyByName, l.policyAt,
	)
	return err
}

// grantPersonaRoomTx inserts a new persona_room_grants row carrying the
// requested write_mode and respond_policy in the same INSERT (honoring any
// persistent admin lock on the (persona, room) pair), or updates an existing
// row via updatePersonaRoomGrantTx. Any error rolls back the caller's tx.
func grantPersonaRoomTx(ctx context.Context, tx pgx.Tx, patch RoomGrantPatch) (PersonaRoomGrant, error) {
	if patch.WriteMode != nil && !IsValidWriteMode(*patch.WriteMode) {
		return PersonaRoomGrant{}, fmt.Errorf("%w: writeMode must be write, react, or read", ErrRoomWorkInvalid)
	}
	if patch.RespondPolicySet && patch.RespondPolicy != nil && !IsValidRespondPolicy(*patch.RespondPolicy) {
		return PersonaRoomGrant{}, fmt.Errorf("%w: respondPolicy must be all, mentioned, judgment, passive, or null", ErrRoomWorkInvalid)
	}

	var ownerUserID, personaPolicy string
	if err := tx.QueryRow(ctx, `
		SELECT owner_user_id::text, respond_policy
		FROM personas
		WHERE id = $1 AND status = 'active'
		FOR SHARE`, patch.PersonaID,
	).Scan(&ownerUserID, &personaPolicy); err != nil {
		return PersonaRoomGrant{}, err
	}

	lock, err := loadGrantLockTx(ctx, tx, patch.PersonaID, patch.RoomID)
	if err != nil {
		return PersonaRoomGrant{}, err
	}

	isOwn := ownerUserID == patch.ActorUserID
	effectiveAdminLock := patch.ActorIsAdmin && !isOwn
	now := time.Now().UTC()
	var actorIDPtr *string
	if patch.ActorUserID != "" {
		aid := patch.ActorUserID
		actorIDPtr = &aid
	}
	var actorNamePtr *string
	if patch.ActorName != "" {
		an := patch.ActorName
		actorNamePtr = &an
	}

	// Validate explicit requests against any surviving admin lock BEFORE insert.
	if lock.writeMode != nil && !patch.ActorIsAdmin && patch.WriteMode != nil {
		if WriteModeRank(*patch.WriteMode) > WriteModeRank(*lock.writeMode) {
			return PersonaRoomGrant{}, fmt.Errorf("%w: only an owner or admin can widen what this agent may do here", ErrGrantAdminLocked)
		}
	}
	if lock.policy != nil && !patch.ActorIsAdmin && patch.RespondPolicySet {
		if patch.RespondPolicy == nil {
			return PersonaRoomGrant{}, fmt.Errorf("%w: only an owner or admin can widen what this agent responds to here", ErrGrantAdminLocked)
		}
		curEff := EffectiveRespondPolicy(personaPolicy, lock.policy)
		nextEff := EffectiveRespondPolicy(personaPolicy, patch.RespondPolicy)
		if RespondPolicyRank(nextEff) > RespondPolicyRank(curEff) {
			return PersonaRoomGrant{}, fmt.Errorf("%w: only an owner or admin can widen what this agent responds to here", ErrGrantAdminLocked)
		}
	}

	initMode := "write"
	var wmByID, wmByName *string
	var wmByAdmin bool
	var wmAt *time.Time
	updateLockWM := false
	if patch.WriteMode != nil {
		initMode = *patch.WriteMode
		if initMode == "write" {
			// Only admins reach here when lock.writeMode != nil; lifts the lock.
			wmByID, wmByName, wmByAdmin, wmAt = nil, nil, false, nil
			updateLockWM = patch.ActorIsAdmin
		} else if lock.writeMode != nil && !patch.ActorIsAdmin {
			if initMode == *lock.writeMode {
				wmByID, wmByName, wmByAdmin, wmAt = lock.writeModeByUserID, lock.writeModeByName, true, lock.writeModeAt
			} else {
				// Stricter than the admin's floor: record the owner's own attribution; leave admin floor untouched.
				wmByID, wmByName, wmByAdmin, wmAt = actorIDPtr, actorNamePtr, false, &now
			}
		} else {
			wmByID, wmByName, wmByAdmin, wmAt = actorIDPtr, actorNamePtr, effectiveAdminLock, &now
			updateLockWM = patch.ActorIsAdmin
		}
	} else if lock.writeMode != nil {
		// Default re-add preserves the surviving admin lock.
		initMode = *lock.writeMode
		wmByID, wmByName, wmByAdmin, wmAt = lock.writeModeByUserID, lock.writeModeByName, true, lock.writeModeAt
	}

	var initPol *string
	var rpByID, rpByName *string
	var rpByAdmin bool
	var rpAt *time.Time
	updateLockPol := false
	if patch.RespondPolicySet {
		if patch.RespondPolicy == nil {
			initPol, rpByID, rpByName, rpByAdmin, rpAt = nil, nil, nil, false, nil
			updateLockPol = patch.ActorIsAdmin
		} else {
			np := *patch.RespondPolicy
			initPol = &np
			if lock.policy != nil && !patch.ActorIsAdmin {
				if np == *lock.policy {
					rpByID, rpByName, rpByAdmin, rpAt = lock.policyByUserID, lock.policyByName, true, lock.policyAt
				} else {
					rpByID, rpByName, rpByAdmin, rpAt = actorIDPtr, actorNamePtr, false, &now
				}
			} else {
				rpByID, rpByName, rpByAdmin, rpAt = actorIDPtr, actorNamePtr, effectiveAdminLock, &now
				updateLockPol = patch.ActorIsAdmin
			}
		}
	} else if lock.policy != nil {
		np := *lock.policy
		initPol = &np
		rpByID, rpByName, rpByAdmin, rpAt = lock.policyByUserID, lock.policyByName, true, lock.policyAt
	}

	var insertedRoom string
	err = tx.QueryRow(ctx, `
		INSERT INTO persona_room_grants (
			persona_id, room_id, granted_by,
			write_mode, write_mode_by_user_id, write_mode_by_name, write_mode_by_admin, write_mode_at,
			respond_policy, respond_policy_by_user_id, respond_policy_by_name, respond_policy_by_admin, respond_policy_at
		) VALUES ($1::uuid, $2::uuid, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13)
		ON CONFLICT (persona_id, room_id) DO NOTHING
		RETURNING room_id::text`,
		patch.PersonaID, patch.RoomID, nullIfEmpty(patch.ActorUserID),
		initMode, wmByID, wmByName, wmByAdmin, wmAt,
		initPol, rpByID, rpByName, rpByAdmin, rpAt,
	).Scan(&insertedRoom)
	if err == nil {
		if updateLockWM || updateLockPol {
			nextLock := lock
			if updateLockWM {
				if wmByAdmin && initMode != "write" {
					m := initMode
					nextLock.writeMode, nextLock.writeModeByUserID, nextLock.writeModeByName, nextLock.writeModeAt = &m, wmByID, wmByName, wmAt
				} else {
					nextLock.writeMode, nextLock.writeModeByUserID, nextLock.writeModeByName, nextLock.writeModeAt = nil, nil, nil, nil
				}
			}
			if updateLockPol {
				if rpByAdmin && initPol != nil {
					p := *initPol
					nextLock.policy, nextLock.policyByUserID, nextLock.policyByName, nextLock.policyAt = &p, rpByID, rpByName, rpAt
				} else {
					nextLock.policy, nextLock.policyByUserID, nextLock.policyByName, nextLock.policyAt = nil, nil, nil, nil
				}
			}
			if err := saveGrantLockTx(ctx, tx, patch.PersonaID, patch.RoomID, nextLock); err != nil {
				return PersonaRoomGrant{}, fmt.Errorf("sync persona room grant lock: %w", err)
			}
		}
		return loadPersonaRoomGrantTx(ctx, tx, patch.PersonaID, patch.RoomID)
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return PersonaRoomGrant{}, fmt.Errorf("grant persona room: %w", err)
	}

	// Row already existed: apply requested patch inside the same transaction so
	// an error preserves the existing grant untouched.
	if patch.WriteMode != nil || patch.RespondPolicySet {
		return updatePersonaRoomGrantTx(ctx, tx, patch)
	}
	return loadPersonaRoomGrantTx(ctx, tx, patch.PersonaID, patch.RoomID)
}

func loadPersonaRoomGrantTx(ctx context.Context, tx pgx.Tx, personaID, roomID string) (PersonaRoomGrant, error) {
	var out PersonaRoomGrant
	var personaPolicy string
	err := tx.QueryRow(ctx, `
		SELECT g.room_id::text, g.write_mode,
		       CASE WHEN g.write_mode <> 'write' THEN COALESCE(g.write_mode_by_user_id::text, '') ELSE '' END,
		       CASE WHEN g.write_mode <> 'write' THEN COALESCE(NULLIF(wu.display_name, ''), NULLIF(g.write_mode_by_name, ''), '') ELSE '' END,
		       CASE WHEN g.write_mode <> 'write' THEN g.write_mode_by_admin ELSE false END,
		       CASE WHEN g.write_mode <> 'write' THEN g.write_mode_at ELSE NULL END,
		       p.respond_policy, g.respond_policy,
		       CASE WHEN g.respond_policy IS NOT NULL THEN COALESCE(g.respond_policy_by_user_id::text, '') ELSE '' END,
		       CASE WHEN g.respond_policy IS NOT NULL THEN COALESCE(NULLIF(ru.display_name, ''), NULLIF(g.respond_policy_by_name, ''), '') ELSE '' END,
		       CASE WHEN g.respond_policy IS NOT NULL THEN g.respond_policy_by_admin ELSE false END,
		       CASE WHEN g.respond_policy IS NOT NULL THEN g.respond_policy_at ELSE NULL END,
		       COALESCE(l.write_mode, ''),
		       CASE WHEN l.write_mode IS NOT NULL THEN COALESCE(NULLIF(lwu.display_name, ''), NULLIF(l.write_mode_by_name, ''), '') ELSE '' END,
		       l.respond_policy,
		       CASE WHEN l.respond_policy IS NOT NULL THEN COALESCE(NULLIF(lru.display_name, ''), NULLIF(l.respond_policy_by_name, ''), '') ELSE '' END
		FROM persona_room_grants g
		JOIN personas p ON p.id = g.persona_id
		LEFT JOIN users wu ON wu.id = g.write_mode_by_user_id
		LEFT JOIN users ru ON ru.id = g.respond_policy_by_user_id
		LEFT JOIN persona_room_grant_locks l ON l.persona_id = g.persona_id AND l.room_id = g.room_id
		LEFT JOIN users lwu ON lwu.id = l.write_mode_by_user_id
		LEFT JOIN users lru ON lru.id = l.respond_policy_by_user_id
		WHERE g.persona_id = $1 AND g.room_id = $2`, personaID, roomID,
	).Scan(
		&out.RoomID, &out.WriteMode,
		&out.WriteModeByUserID, &out.WriteModeByName, &out.WriteModeByAdmin, &out.WriteModeAt,
		&personaPolicy, &out.RespondPolicy,
		&out.RespondPolicyByUserID, &out.RespondPolicyByName, &out.RespondPolicyByAdmin, &out.RespondPolicyAt,
		&out.AdminWriteModeLock, &out.AdminWriteModeByName, &out.AdminRespondPolicyLock, &out.AdminRespondPolicyByName,
	)
	if err != nil {
		return PersonaRoomGrant{}, err
	}
	out.EffectiveRespondPolicy = EffectiveRespondPolicy(personaPolicy, out.RespondPolicy)
	return out, nil
}

func updatePersonaRoomGrantTx(ctx context.Context, tx pgx.Tx, patch RoomGrantPatch) (PersonaRoomGrant, error) {
	var ownerUserID, personaPolicy string
	err := tx.QueryRow(ctx, `
		SELECT owner_user_id::text, respond_policy
		FROM personas
		WHERE id = $1 AND status = 'active'
		FOR SHARE`, patch.PersonaID,
	).Scan(&ownerUserID, &personaPolicy)
	if err != nil {
		return PersonaRoomGrant{}, err
	}

	var (
		writeMode         string
		writeModeByUserID *string
		writeModeByName   *string
		writeModeByAdmin  bool
		writeModeAt       *time.Time
		curPolicy         *string
		policyByUserID    *string
		policyByName      *string
		policyByAdmin     bool
		policyAt          *time.Time
	)
	err = tx.QueryRow(ctx, `
		SELECT write_mode, write_mode_by_user_id::text, write_mode_by_name, write_mode_by_admin, write_mode_at,
		       respond_policy, respond_policy_by_user_id::text, respond_policy_by_name, respond_policy_by_admin, respond_policy_at
		FROM persona_room_grants
		WHERE persona_id = $1 AND room_id = $2
		FOR UPDATE`, patch.PersonaID, patch.RoomID,
	).Scan(
		&writeMode, &writeModeByUserID, &writeModeByName, &writeModeByAdmin, &writeModeAt,
		&curPolicy, &policyByUserID, &policyByName, &policyByAdmin, &policyAt,
	)
	if err != nil {
		return PersonaRoomGrant{}, err
	}

	isOwn := ownerUserID == patch.ActorUserID
	effectiveAdminLock := patch.ActorIsAdmin && !isOwn
	now := time.Now().UTC()
	var actorIDPtr *string
	if patch.ActorUserID != "" {
		aid := patch.ActorUserID
		actorIDPtr = &aid
	}
	var actorNamePtr *string
	if patch.ActorName != "" {
		an := patch.ActorName
		actorNamePtr = &an
	}

	lock, err := loadGrantLockTx(ctx, tx, patch.PersonaID, patch.RoomID)
	if err != nil {
		return PersonaRoomGrant{}, err
	}

	// Validate against the admin's floor (not a non-admin's stricter value).
	if patch.WriteMode != nil {
		nextMode := *patch.WriteMode
		if lock.writeMode != nil && !patch.ActorIsAdmin && WriteModeRank(nextMode) > WriteModeRank(*lock.writeMode) {
			return PersonaRoomGrant{}, fmt.Errorf("%w: only an owner or admin can widen what this agent may do here", ErrGrantAdminLocked)
		}
		if lock.writeMode == nil && writeModeByAdmin && writeMode != "write" && !patch.ActorIsAdmin && WriteModeRank(nextMode) > WriteModeRank(writeMode) {
			return PersonaRoomGrant{}, fmt.Errorf("%w: only an owner or admin can widen what this agent may do here", ErrGrantAdminLocked)
		}
	}
	if patch.RespondPolicySet {
		if lock.policy != nil && !patch.ActorIsAdmin {
			if patch.RespondPolicy == nil {
				return PersonaRoomGrant{}, fmt.Errorf("%w: only an owner or admin can widen what this agent responds to here", ErrGrantAdminLocked)
			}
			curEff := EffectiveRespondPolicy(personaPolicy, lock.policy)
			nextEff := EffectiveRespondPolicy(personaPolicy, patch.RespondPolicy)
			if RespondPolicyRank(nextEff) > RespondPolicyRank(curEff) {
				return PersonaRoomGrant{}, fmt.Errorf("%w: only an owner or admin can widen what this agent responds to here", ErrGrantAdminLocked)
			}
		} else if lock.policy == nil && policyByAdmin && curPolicy != nil && !patch.ActorIsAdmin {
			if patch.RespondPolicy == nil {
				return PersonaRoomGrant{}, fmt.Errorf("%w: only an owner or admin can widen what this agent responds to here", ErrGrantAdminLocked)
			}
			curEff := EffectiveRespondPolicy(personaPolicy, curPolicy)
			nextEff := EffectiveRespondPolicy(personaPolicy, patch.RespondPolicy)
			if RespondPolicyRank(nextEff) > RespondPolicyRank(curEff) {
				return PersonaRoomGrant{}, fmt.Errorf("%w: only an owner or admin can widen what this agent responds to here", ErrGrantAdminLocked)
			}
		}
	}

	// Apply write_mode changes.
	updateLockWM := false
	if patch.WriteMode != nil {
		nextMode := *patch.WriteMode
		if nextMode == "write" {
			writeMode = "write"
			writeModeByUserID = nil
			writeModeByName = nil
			writeModeByAdmin = false
			writeModeAt = nil
			updateLockWM = patch.ActorIsAdmin
		} else if effectiveAdminLock {
			writeMode = nextMode
			writeModeByUserID = actorIDPtr
			writeModeByName = actorNamePtr
			writeModeByAdmin = true
			writeModeAt = &now
			updateLockWM = true
		} else if lock.writeMode != nil && !patch.ActorIsAdmin {
			writeMode = nextMode
			if nextMode == *lock.writeMode {
				// Returning to the admin's own floor restores the admin's attribution.
				writeModeByUserID = lock.writeModeByUserID
				writeModeByName = lock.writeModeByName
				writeModeByAdmin = true
				writeModeAt = lock.writeModeAt
			} else {
				// Going stricter than the admin's floor records the owner's own attribution.
				writeModeByUserID = actorIDPtr
				writeModeByName = actorNamePtr
				writeModeByAdmin = false
				writeModeAt = &now
			}
		} else if nextMode != writeMode {
			writeMode = nextMode
			writeModeByUserID = actorIDPtr
			writeModeByName = actorNamePtr
			writeModeByAdmin = false
			writeModeAt = &now
			updateLockWM = patch.ActorIsAdmin
		}
	}

	// Apply respond_policy changes.
	updateLockPol := false
	if patch.RespondPolicySet {
		if patch.RespondPolicy == nil {
			curPolicy = nil
			policyByUserID = nil
			policyByName = nil
			policyByAdmin = false
			policyAt = nil
			updateLockPol = patch.ActorIsAdmin
		} else {
			np := *patch.RespondPolicy
			curPolicy = &np
			if effectiveAdminLock {
				policyByUserID = actorIDPtr
				policyByName = actorNamePtr
				policyByAdmin = true
				policyAt = &now
				updateLockPol = true
			} else if lock.policy != nil && !patch.ActorIsAdmin {
				if np == *lock.policy {
					policyByUserID = lock.policyByUserID
					policyByName = lock.policyByName
					policyByAdmin = true
					policyAt = lock.policyAt
				} else {
					policyByUserID = actorIDPtr
					policyByName = actorNamePtr
					policyByAdmin = false
					policyAt = &now
				}
			} else {
				policyByUserID = actorIDPtr
				policyByName = actorNamePtr
				policyByAdmin = false
				policyAt = &now
				updateLockPol = patch.ActorIsAdmin
			}
		}
	}

	_, err = tx.Exec(ctx, `
		UPDATE persona_room_grants
		SET write_mode = $3,
		    write_mode_by_user_id = $4,
		    write_mode_by_name = $5,
		    write_mode_by_admin = $6,
		    write_mode_at = $7,
		    respond_policy = $8,
		    respond_policy_by_user_id = $9,
		    respond_policy_by_name = $10,
		    respond_policy_by_admin = $11,
		    respond_policy_at = $12
		WHERE persona_id = $1 AND room_id = $2`,
		patch.PersonaID, patch.RoomID,
		writeMode, writeModeByUserID, writeModeByName, writeModeByAdmin, writeModeAt,
		curPolicy, policyByUserID, policyByName, policyByAdmin, policyAt,
	)
	if err != nil {
		return PersonaRoomGrant{}, fmt.Errorf("update persona room grant: %w", err)
	}
	if updateLockWM || updateLockPol {
		nextLock := lock
		if updateLockWM {
			if writeModeByAdmin && writeMode != "write" {
				m := writeMode
				nextLock.writeMode, nextLock.writeModeByUserID, nextLock.writeModeByName, nextLock.writeModeAt = &m, writeModeByUserID, writeModeByName, writeModeAt
			} else {
				nextLock.writeMode, nextLock.writeModeByUserID, nextLock.writeModeByName, nextLock.writeModeAt = nil, nil, nil, nil
			}
		}
		if updateLockPol {
			if policyByAdmin && curPolicy != nil {
				p := *curPolicy
				nextLock.policy, nextLock.policyByUserID, nextLock.policyByName, nextLock.policyAt = &p, policyByUserID, policyByName, policyAt
			} else {
				nextLock.policy, nextLock.policyByUserID, nextLock.policyByName, nextLock.policyAt = nil, nil, nil, nil
			}
		}
		if err := saveGrantLockTx(ctx, tx, patch.PersonaID, patch.RoomID, nextLock); err != nil {
			return PersonaRoomGrant{}, fmt.Errorf("sync persona room grant lock: %w", err)
		}
	}

	return loadPersonaRoomGrantTx(ctx, tx, patch.PersonaID, patch.RoomID)
}
