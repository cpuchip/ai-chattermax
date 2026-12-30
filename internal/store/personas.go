package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// ErrPersonaPauseAdminOnly is returned when a non-admin attempts to resume an
// agent that was paused by a server owner or admin.
var ErrPersonaPauseAdminOnly = errors.New("only somebody who runs this server can switch this agent on again")

// CreatePersona registers a member-owned persona in a server.
func (s *Store) CreatePersona(ctx context.Context, serverID, ownerUserID, slug, displayName, avatarURL, hostRef string) (Persona, error) {
	var p Persona
	err := s.q(ctx).QueryRow(ctx, `
		INSERT INTO personas (server_id, owner_user_id, slug, display_name, avatar_url, host_ref)
		VALUES ($1, $2, $3, $4, $5, $6)
		RETURNING id, server_id, owner_user_id, slug, display_name, COALESCE(avatar_url,''), host_kind, COALESCE(host_ref,''), status, dm_enabled, paused, respond_policy, created_at`,
		serverID, ownerUserID, slug, displayName, nullIfEmpty(SanitizeAvatarURL(avatarURL)), nullIfEmpty(hostRef),
	).Scan(&p.ID, &p.ServerID, &p.OwnerUserID, &p.Slug, &p.DisplayName, &p.AvatarURL, &p.HostKind, &p.HostRef, &p.Status, &p.DMEnabled, &p.Paused, &p.RespondPolicy, &p.CreatedAt)
	if err != nil {
		return Persona{}, fmt.Errorf("insert persona: %w", err)
	}
	p.AvatarURL = SanitizeAvatarURL(p.AvatarURL)
	return p, nil
}

// ListPersonasForServer returns a server's ACTIVE personas (disabled ones are
// soft-deleted and hidden). Each persona's RoomIDs are filtered to rooms
// visible to viewerUserID (public rooms plus private rooms they belong to) so
// private channels are never disclosed to non-members.
func (s *Store) ListPersonasForServer(ctx context.Context, serverID, viewerUserID string) ([]Persona, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT p.id, p.server_id, p.owner_user_id, p.slug, p.display_name, COALESCE(p.avatar_url,''), p.host_kind, COALESCE(p.host_ref,''), p.status, p.dm_enabled, p.paused,
		       CASE WHEN p.paused THEN COALESCE(p.paused_by_user_id::text,'') ELSE '' END,
		       CASE WHEN p.paused THEN COALESCE(NULLIF(pu.display_name,''), NULLIF(p.paused_by_name,''), '') ELSE '' END,
		       CASE WHEN p.paused THEN p.paused_by_admin ELSE false END,
		       CASE WHEN p.paused THEN p.paused_at ELSE NULL END,
		       p.respond_policy, p.created_at
		FROM personas p
		LEFT JOIN users pu ON pu.id = p.paused_by_user_id
		WHERE p.server_id = $1 AND p.status = 'active'
		ORDER BY p.display_name`, serverID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Persona
	for rows.Next() {
		var p Persona
		if err := rows.Scan(&p.ID, &p.ServerID, &p.OwnerUserID, &p.Slug, &p.DisplayName, &p.AvatarURL, &p.HostKind, &p.HostRef, &p.Status, &p.DMEnabled, &p.Paused, &p.PausedByUserID, &p.PausedByName, &p.PausedByAdmin, &p.PausedAt, &p.RespondPolicy, &p.CreatedAt); err != nil {
			return nil, err
		}
		p.AvatarURL = SanitizeAvatarURL(p.AvatarURL)
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(out) == 0 {
		return out, nil
	}
	// Attach granted room IDs visible to the viewer so clients can list offline
	// room agents without leaking private channels the viewer cannot see.
	var (
		grantQuery string
		grantArgs  []any
	)
	if viewerUserID != "" {
		grantQuery = `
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
			JOIN rooms r ON r.id = g.room_id
			LEFT JOIN users wu ON wu.id = g.write_mode_by_user_id
			LEFT JOIN users ru ON ru.id = g.respond_policy_by_user_id
			WHERE p.server_id = $1 AND p.status = 'active'
			  AND (r.visibility = 'public'
			       OR EXISTS (SELECT 1 FROM room_members rm WHERE rm.room_id = r.id AND rm.user_id = $2))
			ORDER BY g.granted_at`
		grantArgs = []any{serverID, viewerUserID}
	} else {
		grantQuery = `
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
			JOIN rooms r ON r.id = g.room_id
			LEFT JOIN users wu ON wu.id = g.write_mode_by_user_id
			LEFT JOIN users ru ON ru.id = g.respond_policy_by_user_id
			WHERE p.server_id = $1 AND p.status = 'active'
			  AND r.visibility = 'public'
			ORDER BY g.granted_at`
		grantArgs = []any{serverID}
	}
	grows, err := s.pool.Query(ctx, grantQuery, grantArgs...)
	if err != nil {
		return nil, err
	}
	defer grows.Close()
	byPersona := map[string][]string{}
	grantsByPersona := map[string]map[string]PersonaRoomGrant{}
	for grows.Next() {
		var pid, personaPolicy string
		var g PersonaRoomGrant
		if err := grows.Scan(
			&pid, &g.RoomID, &g.WriteMode,
			&g.WriteModeByUserID, &g.WriteModeByName, &g.WriteModeByAdmin, &g.WriteModeAt,
			&personaPolicy, &g.RespondPolicy,
			&g.RespondPolicyByUserID, &g.RespondPolicyByName, &g.RespondPolicyByAdmin, &g.RespondPolicyAt,
		); err != nil {
			return nil, err
		}
		g.EffectiveRespondPolicy = EffectiveRespondPolicy(personaPolicy, g.RespondPolicy)
		byPersona[pid] = append(byPersona[pid], g.RoomID)
		if grantsByPersona[pid] == nil {
			grantsByPersona[pid] = map[string]PersonaRoomGrant{}
		}
		grantsByPersona[pid][g.RoomID] = g
	}
	if err := grows.Err(); err != nil {
		return nil, err
	}
	for i := range out {
		out[i].RoomIDs = byPersona[out[i].ID]
		out[i].RoomGrants = grantsByPersona[out[i].ID]
	}
	return out, nil
}

// GetPersona loads a persona by id.
func (s *Store) GetPersona(ctx context.Context, id string) (Persona, error) {
	var p Persona
	err := s.pool.QueryRow(ctx, `
		SELECT p.id, p.server_id, p.owner_user_id, p.slug, p.display_name, COALESCE(p.avatar_url,''), p.host_kind, COALESCE(p.host_ref,''), p.status, p.dm_enabled, p.paused,
		       CASE WHEN p.paused THEN COALESCE(p.paused_by_user_id::text,'') ELSE '' END,
		       CASE WHEN p.paused THEN COALESCE(NULLIF(pu.display_name,''), NULLIF(p.paused_by_name,''), '') ELSE '' END,
		       CASE WHEN p.paused THEN p.paused_by_admin ELSE false END,
		       CASE WHEN p.paused THEN p.paused_at ELSE NULL END,
		       p.respond_policy, p.created_at
		FROM personas p
		LEFT JOIN users pu ON pu.id = p.paused_by_user_id
		WHERE p.id = $1`, id,
	).Scan(&p.ID, &p.ServerID, &p.OwnerUserID, &p.Slug, &p.DisplayName, &p.AvatarURL, &p.HostKind, &p.HostRef, &p.Status, &p.DMEnabled, &p.Paused, &p.PausedByUserID, &p.PausedByName, &p.PausedByAdmin, &p.PausedAt, &p.RespondPolicy, &p.CreatedAt)
	if err != nil {
		return Persona{}, err
	}
	p.AvatarURL = SanitizeAvatarURL(p.AvatarURL)
	return p, nil
}

// PersonaByServerSlug loads a persona by (server, slug).
func (s *Store) PersonaByServerSlug(ctx context.Context, serverID, slug string) (Persona, error) {
	var p Persona
	err := s.pool.QueryRow(ctx, `
		SELECT p.id, p.server_id, p.owner_user_id, p.slug, p.display_name, COALESCE(p.avatar_url,''), p.host_kind, COALESCE(p.host_ref,''), p.status, p.dm_enabled, p.paused,
		       CASE WHEN p.paused THEN COALESCE(p.paused_by_user_id::text,'') ELSE '' END,
		       CASE WHEN p.paused THEN COALESCE(NULLIF(pu.display_name,''), NULLIF(p.paused_by_name,''), '') ELSE '' END,
		       CASE WHEN p.paused THEN p.paused_by_admin ELSE false END,
		       CASE WHEN p.paused THEN p.paused_at ELSE NULL END,
		       p.respond_policy, p.created_at
		FROM personas p
		LEFT JOIN users pu ON pu.id = p.paused_by_user_id
		WHERE p.server_id = $1 AND p.slug = $2`, serverID, slug,
	).Scan(&p.ID, &p.ServerID, &p.OwnerUserID, &p.Slug, &p.DisplayName, &p.AvatarURL, &p.HostKind, &p.HostRef, &p.Status, &p.DMEnabled, &p.Paused, &p.PausedByUserID, &p.PausedByName, &p.PausedByAdmin, &p.PausedAt, &p.RespondPolicy, &p.CreatedAt)
	if err != nil {
		return Persona{}, err
	}
	p.AvatarURL = SanitizeAvatarURL(p.AvatarURL)
	return p, nil
}

// hashKey returns the hex SHA-256 of a raw persona key (only the hash is stored).
func hashKey(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

// MintPersonaKey creates a new key for a persona and returns the RAW key (shown
// once — only its hash is persisted). Raw format: "cmk_<hex>".
func (s *Store) MintPersonaKey(ctx context.Context, personaID, label string) (string, error) {
	tok, err := randomToken(24)
	if err != nil {
		return "", err
	}
	raw := "cmk_" + tok
	if _, err := s.pool.Exec(ctx, `
		INSERT INTO persona_keys (persona_id, key_hash, label) VALUES ($1, $2, $3)`,
		personaID, hashKey(raw), nullIfEmpty(label)); err != nil {
		return "", fmt.Errorf("mint persona key: %w", err)
	}
	return raw, nil
}

// EnsureDevKey idempotently registers a fixed raw key for a persona (seed/dev
// convenience — a stable key the persona-host can be configured with). Real
// keys are random + UI-minted via MintPersonaKey.
func (s *Store) EnsureDevKey(ctx context.Context, personaID, raw string) error {
	_, err := s.pool.Exec(ctx, `
		INSERT INTO persona_keys (persona_id, key_hash, label) VALUES ($1, $2, 'dev-seed')
		ON CONFLICT (key_hash) DO NOTHING`, personaID, hashKey(raw))
	return err
}

// ListPersonaKeys returns a persona's keys (metadata only — never the hash),
// newest first, so an owner can review and revoke them.
func (s *Store) ListPersonaKeys(ctx context.Context, personaID string) ([]PersonaKey, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id, COALESCE(label,''), created_at, last_used_at, revoked_at
		FROM persona_keys WHERE persona_id = $1 ORDER BY created_at DESC`, personaID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PersonaKey
	for rows.Next() {
		var k PersonaKey
		if err := rows.Scan(&k.ID, &k.Label, &k.CreatedAt, &k.LastUsedAt, &k.RevokedAt); err != nil {
			return nil, err
		}
		out = append(out, k)
	}
	return out, rows.Err()
}

// RevokePersonaKey marks a key revoked (soft — the row stays for audit, but the
// key stops validating). Scoped to the persona so one persona can't revoke
// another's key. No-op if already revoked or not found.
func (s *Store) RevokePersonaKey(ctx context.Context, personaID, keyID string) error {
	_, err := s.pool.Exec(ctx, `
		UPDATE persona_keys SET revoked_at = now()
		WHERE id = $1 AND persona_id = $2 AND revoked_at IS NULL`, keyID, personaID)
	return err
}

// DisablePersona soft-deletes a persona: status='disabled' hides it from every
// listing and stops its keys validating (ValidatePersonaKey requires 'active'),
// while preserving its past messages' attribution. Reversible.
func (s *Store) DisablePersona(ctx context.Context, personaID string) error {
	_, err := s.pool.Exec(ctx, `UPDATE personas SET status = 'disabled' WHERE id = $1`, personaID)
	return err
}

// SetPersonaDMEnabled toggles whether a persona accepts direct messages.
func (s *Store) SetPersonaDMEnabled(ctx context.Context, personaID string, enabled bool) error {
	_, err := s.pool.Exec(ctx, `UPDATE personas SET dm_enabled = $2 WHERE id = $1`, personaID, enabled)
	return err
}

// SetPersonaPaused toggles whether a persona is stopped by its owner or admin.
// Prefer SetPersonaPausedByUser from HTTP handlers so the pauser is recorded.
func (s *Store) SetPersonaPaused(ctx context.Context, personaID string, paused bool) error {
	if !paused {
		_, err := s.pool.Exec(ctx, `
			UPDATE personas
			SET paused = false, paused_by_user_id = NULL, paused_by_name = NULL, paused_by_admin = false, paused_at = NULL
			WHERE id = $1`, personaID)
		return err
	}
	_, err := s.pool.Exec(ctx, `UPDATE personas SET paused = true, paused_at = COALESCE(paused_at, now()) WHERE id = $1`, personaID)
	return err
}

// SetPersonaPausedByUser sets or lifts a persona's pause atomically under a row
// lock while enforcing the admin-pause rule:
//   - A pause by a server owner/admin on somebody else's agent marks
//     paused_by_admin = true and can only be lifted by a current server
//     owner/admin (even if the admin who set it has since left).
//   - One's own pause (paused_by_admin = false) can be lifted by oneself or
//     by any server owner/admin.
//   - A non-admin calling pause on an already admin-paused agent never
//     overwrites the existing admin pause metadata.
func (s *Store) SetPersonaPausedByUser(ctx context.Context, personaID, actorUserID, actorDisplayName string, isServerAdmin, paused bool) (Persona, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Persona{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var (
		ownerUserID      string
		curPaused        bool
		curPausedByAdmin bool
	)
	err = tx.QueryRow(ctx, `
		SELECT owner_user_id::text, paused, paused_by_admin
		FROM personas
		WHERE id = $1
		FOR UPDATE`, personaID,
	).Scan(&ownerUserID, &curPaused, &curPausedByAdmin)
	if err != nil {
		return Persona{}, err
	}

	if paused {
		// Never let a non-admin downgrade an active admin pause, and keep the
		// original pausing admin recorded if another admin re-posts paused=true.
		if curPaused && curPausedByAdmin {
			if err := tx.Commit(ctx); err != nil {
				return Persona{}, err
			}
			return s.GetPersona(ctx, personaID)
		}
		adminPause := isServerAdmin && ownerUserID != actorUserID
		if _, err := tx.Exec(ctx, `
			UPDATE personas
			SET paused = true,
			    paused_by_user_id = $2,
			    paused_by_name = $3,
			    paused_by_admin = $4,
			    paused_at = now()
			WHERE id = $1`,
			personaID, nullIfEmpty(actorUserID), nullIfEmpty(actorDisplayName), adminPause,
		); err != nil {
			return Persona{}, err
		}
	} else {
		if curPaused && curPausedByAdmin && !isServerAdmin {
			return Persona{}, ErrPersonaPauseAdminOnly
		}
		if _, err := tx.Exec(ctx, `
			UPDATE personas
			SET paused = false,
			    paused_by_user_id = NULL,
			    paused_by_name = NULL,
			    paused_by_admin = false,
			    paused_at = NULL
			WHERE id = $1`, personaID,
		); err != nil {
			return Persona{}, err
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return Persona{}, err
	}
	return s.GetPersona(ctx, personaID)
}

// SetPersonaRespondPolicy sets how the persona's host decides to take a turn.
// The CHECK constraint rejects anything outside all|mentioned|judgment.
func (s *Store) SetPersonaRespondPolicy(ctx context.Context, personaID, policy string) error {
	_, err := s.pool.Exec(ctx, `UPDATE personas SET respond_policy = $2 WHERE id = $1`, personaID, policy)
	return err
}

// SetPersonaDisplayName renames a persona's visible name. Driven by the
// persona's HOST (key-authed): the host's registry is the source of truth for
// who a persona is, and host↔platform name drift makes personas miss their own
// addressing (the Codewright/Chattercode silence bug).
func (s *Store) SetPersonaDisplayName(ctx context.Context, personaID, name string) error {
	_, err := s.pool.Exec(ctx, `UPDATE personas SET display_name = $2 WHERE id = $1`, personaID, name)
	return err
}

// ValidatePersonaKey resolves a raw key to its persona (active, key not revoked),
// touching last_used_at. ok=false when the key is unknown or revoked.
func (s *Store) ValidatePersonaKey(ctx context.Context, raw string) (Persona, bool, error) {
	p, _, ok, err := s.ValidatePersonaKeyWithID(ctx, raw)
	return p, ok, err
}

// ValidatePersonaKeyWithID resolves a raw key to its persona and key row ID
// (active persona, non-revoked key, owner still a member of the persona's server),
// touching last_used_at. Unknown/revoked/non-member returns (Persona{}, "", false, nil);
// database faults return a non-nil error so callers never confuse outages with bad keys.
func (s *Store) ValidatePersonaKeyWithID(ctx context.Context, raw string) (Persona, string, bool, error) {
	var p Persona
	var keyID string
	h := hashKey(raw)
	err := s.pool.QueryRow(ctx, `
		SELECT k.id, p.id, p.server_id, p.owner_user_id, p.slug, p.display_name, COALESCE(p.avatar_url,''), p.host_kind, COALESCE(p.host_ref,''), p.status, p.dm_enabled, p.paused,
		       CASE WHEN p.paused THEN COALESCE(p.paused_by_user_id::text,'') ELSE '' END,
		       CASE WHEN p.paused THEN COALESCE(NULLIF(pu.display_name,''), NULLIF(p.paused_by_name,''), '') ELSE '' END,
		       CASE WHEN p.paused THEN p.paused_by_admin ELSE false END,
		       CASE WHEN p.paused THEN p.paused_at ELSE NULL END,
		       p.respond_policy, p.created_at
		FROM persona_keys k
		JOIN personas p ON p.id = k.persona_id
		JOIN server_members sm ON sm.server_id = p.server_id AND sm.user_id = p.owner_user_id
		LEFT JOIN users pu ON pu.id = p.paused_by_user_id
		WHERE k.key_hash = $1 AND k.revoked_at IS NULL AND p.status = 'active'`, h,
	).Scan(&keyID, &p.ID, &p.ServerID, &p.OwnerUserID, &p.Slug, &p.DisplayName, &p.AvatarURL, &p.HostKind, &p.HostRef, &p.Status, &p.DMEnabled, &p.Paused, &p.PausedByUserID, &p.PausedByName, &p.PausedByAdmin, &p.PausedAt, &p.RespondPolicy, &p.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Persona{}, "", false, nil
	}
	if err != nil {
		return Persona{}, "", false, fmt.Errorf("validate persona key: %w", err)
	}
	_, _ = s.pool.Exec(ctx, `UPDATE persona_keys SET last_used_at = now() WHERE id = $1`, keyID)
	p.AvatarURL = SanitizeAvatarURL(p.AvatarURL)
	return p, keyID, true, nil
}

// IsPersonaKeyActive reports whether keyID still belongs to an active persona
// whose owner is still a member of its server and has not been revoked.
func (s *Store) IsPersonaKeyActive(ctx context.Context, personaID, keyID string) (bool, error) {
	if personaID == "" || keyID == "" {
		return false, nil
	}
	var ok bool
	err := s.pool.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1
			FROM persona_keys k
			JOIN personas p ON p.id = k.persona_id
			JOIN server_members sm ON sm.server_id = p.server_id AND sm.user_id = p.owner_user_id
			WHERE k.id = $1 AND k.persona_id = $2 AND k.revoked_at IS NULL AND p.status = 'active'
		)`, keyID, personaID).Scan(&ok)
	return ok, err
}

// GrantPersonaRoom grants a persona into a room (idempotent).
func (s *Store) GrantPersonaRoom(ctx context.Context, personaID, roomID, grantedBy string) error {
	// Route through GrantPersonaRoomWithOptions with ActorIsAdmin=false so any
	// surviving admin lock in persona_room_grant_locks is always preserved.
	_, err := s.GrantPersonaRoomWithOptions(ctx, RoomGrantPatch{
		PersonaID:    personaID,
		RoomID:       roomID,
		ActorUserID:  grantedBy,
		ActorIsAdmin: false,
	})
	return err
}

// PersonaGrantedRooms returns the room ids a persona is granted into.
func (s *Store) PersonaGrantedRooms(ctx context.Context, personaID string) ([]string, error) {
	rows, err := s.pool.Query(ctx, `SELECT room_id FROM persona_room_grants WHERE persona_id = $1`, personaID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// PersonaRooms returns the rooms a persona is granted into, with details and
// effective per-grant permissions — so a persona-host can subscribe to all of
// them and know where it may write or must pull on request.
func (s *Store) PersonaRooms(ctx context.Context, personaID string) ([]Room, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT r.id, r.server_id, r.slug, r.name, r.visibility, COALESCE(r.topic,''), r.room_kind, r.working_until, r.working_paused, r.people_only, r.created_at,
		       g.write_mode, p.respond_policy, g.respond_policy
		FROM persona_room_grants g
		JOIN rooms r ON r.id = g.room_id
		JOIN personas p ON p.id = g.persona_id
		WHERE g.persona_id = $1
		ORDER BY r.created_at`, personaID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Room
	for rows.Next() {
		var r Room
		var grantMode, personaPolicy string
		var grantPolicy *string
		if err := rows.Scan(
			&r.ID, &r.ServerID, &r.Slug, &r.Name, &r.Visibility, &r.Topic, &r.RoomKind, &r.WorkingUntil, &r.WorkingPaused, &r.PeopleOnly, &r.CreatedAt,
			&grantMode, &personaPolicy, &grantPolicy,
		); err != nil {
			return nil, err
		}
		effMode := EffectiveWriteMode(r.PeopleOnly, grantMode)
		effWrite := effMode == "write"
		effReact := effMode == "write" || effMode == "react"
		effPolicy := EffectiveRespondPolicy(personaPolicy, grantPolicy)
		r.WriteMode = effMode
		r.GrantWriteMode = grantMode
		r.CanWrite = &effWrite
		r.CanReact = &effReact
		if effMode == "react" {
			r.ReactionNote = ReactionNoteReactOnly
		}
		r.RoomRespondPolicy = grantPolicy
		r.EffectiveRespondPolicy = effPolicy
		r.RespondPolicy = WireRespondPolicy(effPolicy)
		out = append(out, r)
	}
	return out, rows.Err()
}

// PersonaRoomsForUser returns the rooms a persona is granted into that
// viewerUserID is allowed to know about:
//   - public rooms and private rooms viewerUserID belongs to (full details);
//   - private rooms viewerUserID does NOT belong to ONLY when viewerUserID owns
//     the persona, masked as "a room you can't see" (empty slug and topic) so
//     the owner can withdraw their own agent. A non-owner server owner/admin
//     outside a locked room does not learn of the locked room at all.
func (s *Store) PersonaRoomsForUser(ctx context.Context, personaID, viewerUserID string) ([]Room, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT r.id, r.server_id,
		       CASE WHEN r.visibility = 'public'
		                 OR EXISTS (SELECT 1 FROM room_members rm WHERE rm.room_id = r.id AND rm.user_id = $2)
		            THEN r.slug ELSE '' END,
		       CASE WHEN r.visibility = 'public'
		                 OR EXISTS (SELECT 1 FROM room_members rm WHERE rm.room_id = r.id AND rm.user_id = $2)
		            THEN r.name ELSE 'a room you can''t see' END,
		       r.visibility,
		       CASE WHEN r.visibility = 'public'
		                 OR EXISTS (SELECT 1 FROM room_members rm WHERE rm.room_id = r.id AND rm.user_id = $2)
		            THEN COALESCE(r.topic,'') ELSE '' END,
		       r.room_kind, r.working_until, r.working_paused,
		       CASE WHEN r.visibility = 'public'
		                 OR EXISTS (SELECT 1 FROM room_members rm WHERE rm.room_id = r.id AND rm.user_id = $2)
		            THEN r.people_only ELSE false END,
		       r.created_at,
		       g.write_mode,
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
		JOIN rooms r ON r.id = g.room_id
		JOIN personas p ON p.id = g.persona_id
		LEFT JOIN users wu ON wu.id = g.write_mode_by_user_id
		LEFT JOIN users ru ON ru.id = g.respond_policy_by_user_id
		LEFT JOIN persona_room_grant_locks l ON l.persona_id = g.persona_id AND l.room_id = g.room_id
		LEFT JOIN users lwu ON lwu.id = l.write_mode_by_user_id
		LEFT JOIN users lru ON lru.id = l.respond_policy_by_user_id
		WHERE g.persona_id = $1
		  AND (
		        r.visibility = 'public'
		        OR EXISTS (SELECT 1 FROM room_members rm WHERE rm.room_id = r.id AND rm.user_id = $2)
		        OR p.owner_user_id = $2
		      )
		ORDER BY r.created_at`, personaID, viewerUserID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Room
	for rows.Next() {
		var r Room
		var grantMode, personaPolicy string
		var grantPolicy *string
		if err := rows.Scan(
			&r.ID, &r.ServerID, &r.Slug, &r.Name, &r.Visibility, &r.Topic, &r.RoomKind, &r.WorkingUntil, &r.WorkingPaused, &r.PeopleOnly, &r.CreatedAt,
			&grantMode, &r.WriteModeByUserID, &r.WriteModeByName, &r.WriteModeByAdmin, &r.WriteModeAt,
			&personaPolicy, &grantPolicy, &r.RespondPolicyByUserID, &r.RespondPolicyByName, &r.RespondPolicyByAdmin, &r.RespondPolicyAt,
			&r.AdminWriteModeLock, &r.AdminWriteModeByName, &r.AdminRespondPolicyLock, &r.AdminRespondPolicyByName,
		); err != nil {
			return nil, err
		}
		effMode := EffectiveWriteMode(r.PeopleOnly, grantMode)
		effWrite := effMode == "write"
		effReact := effMode == "write" || effMode == "react"
		effPolicy := EffectiveRespondPolicy(personaPolicy, grantPolicy)
		r.WriteMode = effMode
		r.GrantWriteMode = grantMode
		r.CanWrite = &effWrite
		r.CanReact = &effReact
		r.RoomRespondPolicy = grantPolicy
		r.EffectiveRespondPolicy = effPolicy
		r.RespondPolicy = WireRespondPolicy(effPolicy)
		out = append(out, r)
	}
	return out, rows.Err()
}

// RevokePersonaRoom removes a persona's grant to a room.
func (s *Store) RevokePersonaRoom(ctx context.Context, personaID, roomID string) error {
	_, err := s.pool.Exec(ctx, `DELETE FROM persona_room_grants WHERE persona_id = $1 AND room_id = $2`, personaID, roomID)
	return err
}

// PersonaCanAccessRoom reports whether a persona is granted into a room.
func (s *Store) PersonaCanAccessRoom(ctx context.Context, personaID, roomID string) (bool, error) {
	var ok bool
	err := s.q(ctx).QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM persona_room_grants WHERE persona_id = $1 AND room_id = $2)`,
		personaID, roomID).Scan(&ok)
	return ok, err
}

// PersonasForRoom returns the active personas granted into a room.
func (s *Store) PersonasForRoom(ctx context.Context, roomID string) ([]Persona, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT p.id, p.server_id, p.owner_user_id, p.slug, p.display_name, COALESCE(p.avatar_url,''),
		       p.host_kind, COALESCE(p.host_ref,''), p.status, p.dm_enabled, p.paused,
		       CASE WHEN p.paused THEN COALESCE(p.paused_by_user_id::text,'') ELSE '' END,
		       CASE WHEN p.paused THEN COALESCE(NULLIF(pu.display_name,''), NULLIF(p.paused_by_name,''), '') ELSE '' END,
		       CASE WHEN p.paused THEN p.paused_by_admin ELSE false END,
		       CASE WHEN p.paused THEN p.paused_at ELSE NULL END,
		       p.respond_policy, p.created_at,
		       COALESCE(u.display_name, ''),
		       (r.visibility = 'public'
		        OR EXISTS (SELECT 1 FROM room_members rm WHERE rm.room_id = r.id AND rm.user_id = p.owner_user_id))
		FROM persona_room_grants g
		JOIN personas p ON p.id = g.persona_id
		JOIN rooms r ON r.id = g.room_id
		LEFT JOIN users u ON u.id = p.owner_user_id
		LEFT JOIN users pu ON pu.id = p.paused_by_user_id
		WHERE g.room_id = $1 AND p.status = 'active'
		ORDER BY p.display_name`, roomID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Persona
	for rows.Next() {
		var p Persona
		var ownerInRoom bool
		if err := rows.Scan(&p.ID, &p.ServerID, &p.OwnerUserID, &p.Slug, &p.DisplayName, &p.AvatarURL, &p.HostKind, &p.HostRef, &p.Status, &p.DMEnabled, &p.Paused, &p.PausedByUserID, &p.PausedByName, &p.PausedByAdmin, &p.PausedAt, &p.RespondPolicy, &p.CreatedAt, &p.OwnerName, &ownerInRoom); err != nil {
			return nil, err
		}
		p.AvatarURL = SanitizeAvatarURL(p.AvatarURL)
		v := ownerInRoom
		p.OwnerInRoom = &v
		out = append(out, p)
	}
	return out, rows.Err()
}
