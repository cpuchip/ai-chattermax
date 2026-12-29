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
	WriteModeAt            *time.Time `json:"writeModeAt,omitempty"`
	RespondPolicy          *string    `json:"respondPolicy,omitempty"`
	EffectiveRespondPolicy string     `json:"effectiveRespondPolicy"`
	RespondPolicyByUserID  string     `json:"respondPolicyByUserId,omitempty"`
	RespondPolicyByName    string     `json:"respondPolicyByName,omitempty"`
	RespondPolicyByAdmin   bool       `json:"respondPolicyByAdmin,omitempty"`
	RespondPolicyAt        *time.Time `json:"respondPolicyAt,omitempty"`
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
		       CASE WHEN g.respond_policy IS NOT NULL THEN g.respond_policy_at ELSE NULL END
		FROM persona_room_grants g
		JOIN personas p ON p.id = g.persona_id
		LEFT JOIN users wu ON wu.id = g.write_mode_by_user_id
		LEFT JOIN users ru ON ru.id = g.respond_policy_by_user_id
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

	var ownerUserID, personaPolicy string
	err = tx.QueryRow(ctx, `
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

	// Validate locks BEFORE mutating any field.
	if patch.WriteMode != nil {
		nextMode := *patch.WriteMode
		if writeModeByAdmin && writeMode != "write" && !patch.ActorIsAdmin && WriteModeRank(nextMode) > WriteModeRank(writeMode) {
			return PersonaRoomGrant{}, fmt.Errorf("%w: only an owner or admin can widen what this agent may do here", ErrGrantAdminLocked)
		}
	}
	if patch.RespondPolicySet {
		if policyByAdmin && curPolicy != nil && !patch.ActorIsAdmin {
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
	if patch.WriteMode != nil {
		nextMode := *patch.WriteMode
		if nextMode == "write" {
			writeMode = "write"
			writeModeByUserID = nil
			writeModeByName = nil
			writeModeByAdmin = false
			writeModeAt = nil
		} else if writeModeByAdmin && writeMode != "write" && !patch.ActorIsAdmin {
			// Non-admin narrowing further (e.g. react -> read) preserves the admin lock and attribution.
			writeMode = nextMode
		} else if effectiveAdminLock {
			writeMode = nextMode
			writeModeByUserID = actorIDPtr
			writeModeByName = actorNamePtr
			writeModeByAdmin = true
			writeModeAt = &now
		} else if nextMode != writeMode {
			writeMode = nextMode
			writeModeByUserID = actorIDPtr
			writeModeByName = actorNamePtr
			writeModeByAdmin = false
			writeModeAt = &now
		}
	}

	// Apply respond_policy changes.
	if patch.RespondPolicySet {
		if patch.RespondPolicy == nil {
			curPolicy = nil
			policyByUserID = nil
			policyByName = nil
			policyByAdmin = false
			policyAt = nil
		} else {
			np := *patch.RespondPolicy
			if policyByAdmin && curPolicy != nil && !patch.ActorIsAdmin {
				curPolicy = &np
			} else if effectiveAdminLock {
				curPolicy = &np
				policyByUserID = actorIDPtr
				policyByName = actorNamePtr
				policyByAdmin = true
				policyAt = &now
			} else {
				curPolicy = &np
				policyByUserID = actorIDPtr
				policyByName = actorNamePtr
				policyByAdmin = false
				policyAt = &now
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

	var out PersonaRoomGrant
	err = tx.QueryRow(ctx, `
		SELECT g.room_id::text, g.write_mode,
		       CASE WHEN g.write_mode <> 'write' THEN COALESCE(g.write_mode_by_user_id::text, '') ELSE '' END,
		       CASE WHEN g.write_mode <> 'write' THEN COALESCE(NULLIF(wu.display_name, ''), NULLIF(g.write_mode_by_name, ''), '') ELSE '' END,
		       CASE WHEN g.write_mode <> 'write' THEN g.write_mode_by_admin ELSE false END,
		       CASE WHEN g.write_mode <> 'write' THEN g.write_mode_at ELSE NULL END,
		       p.respond_policy, g.respond_policy,
		       CASE WHEN g.respond_policy IS NOT NULL THEN COALESCE(g.respond_policy_by_user_id::text, '') ELSE '' END,
		       CASE WHEN g.respond_policy IS NOT NULL THEN COALESCE(NULLIF(ru.display_name, ''), NULLIF(g.respond_policy_by_name, ''), '') ELSE '' END,
		       CASE WHEN g.respond_policy IS NOT NULL THEN g.respond_policy_by_admin ELSE false END,
		       CASE WHEN g.respond_policy IS NOT NULL THEN g.respond_policy_at ELSE NULL END
		FROM persona_room_grants g
		JOIN personas p ON p.id = g.persona_id
		LEFT JOIN users wu ON wu.id = g.write_mode_by_user_id
		LEFT JOIN users ru ON ru.id = g.respond_policy_by_user_id
		WHERE g.persona_id = $1 AND g.room_id = $2`, patch.PersonaID, patch.RoomID,
	).Scan(
		&out.RoomID, &out.WriteMode,
		&out.WriteModeByUserID, &out.WriteModeByName, &out.WriteModeByAdmin, &out.WriteModeAt,
		&personaPolicy, &out.RespondPolicy,
		&out.RespondPolicyByUserID, &out.RespondPolicyByName, &out.RespondPolicyByAdmin, &out.RespondPolicyAt,
	)
	if err != nil {
		return PersonaRoomGrant{}, err
	}
	out.EffectiveRespondPolicy = EffectiveRespondPolicy(personaPolicy, out.RespondPolicy)
	if err := tx.Commit(ctx); err != nil {
		return PersonaRoomGrant{}, err
	}
	return out, nil
}
