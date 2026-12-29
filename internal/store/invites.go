package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// DefaultInviteTTL is the lifetime of a single-use server invite (24 hours).
const DefaultInviteTTL = 24 * time.Hour

var (
	// ErrInviteRequired means a new Google user tried to sign in without an invite.
	ErrInviteRequired = errors.New("invite required")
	// ErrInviteInvalid means the invite token does not exist, was already used, was revoked, or expired.
	ErrInviteInvalid = errors.New("invite invalid, used, revoked, or expired")
	// ErrAmbiguousBecomingEmail means more than one unlinked becoming account matched the email.
	ErrAmbiguousBecomingEmail = errors.New("multiple unlinked becoming accounts share this email")
)

// HashInviteToken returns the SHA-256 hex digest of a raw invite token.
func HashInviteToken(raw string) string {
	clean := strings.TrimSpace(raw)
	if clean == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(clean))
	return hex.EncodeToString(sum[:])
}

// CreateInvite creates a single-use invite for a server and returns its metadata
// along with the raw token (shown once to the server owner; only its SHA-256
// hash is stored).
func (s *Store) CreateInvite(ctx context.Context, serverID, createdBy string, ttl time.Duration) (Invite, string, error) {
	if ttl <= 0 {
		ttl = DefaultInviteTTL
	}
	raw, err := randomToken(32)
	if err != nil {
		return Invite{}, "", err
	}
	hash := HashInviteToken(raw)
	var inv Invite
	err = s.pool.QueryRow(ctx, `
		INSERT INTO invites (token_hash, server_id, created_by, expires_at)
		VALUES ($1, $2, $3, now() + $4::interval)
		RETURNING id, server_id, created_by, expires_at, created_at`,
		hash, serverID, createdBy, fmt.Sprintf("%d seconds", int(ttl.Seconds())),
	).Scan(&inv.ID, &inv.ServerID, &inv.CreatedBy, &inv.ExpiresAt, &inv.CreatedAt)
	if err != nil {
		return Invite{}, "", fmt.Errorf("create invite: %w", err)
	}
	return inv, raw, nil
}

// ListOpenInvites lists currently open (unused, unrevoked, unexpired) invites
// for a server without exposing tokens or hashes.
func (s *Store) ListOpenInvites(ctx context.Context, serverID string) ([]Invite, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id, server_id, created_by, expires_at, created_at
		FROM invites
		WHERE server_id = $1
		  AND used_at IS NULL
		  AND revoked_at IS NULL
		  AND expires_at > now()
		ORDER BY created_at DESC`, serverID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Invite
	for rows.Next() {
		var inv Invite
		if err := rows.Scan(&inv.ID, &inv.ServerID, &inv.CreatedBy, &inv.ExpiresAt, &inv.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, inv)
	}
	return out, rows.Err()
}

// RevokeInvite cancels an open invite belonging to serverID. Returns true if an
// open invite was cancelled, false if not found or already used/revoked.
func (s *Store) RevokeInvite(ctx context.Context, serverID, inviteID string) (bool, error) {
	tag, err := s.pool.Exec(ctx, `
		UPDATE invites
		SET revoked_at = now()
		WHERE id = $1
		  AND server_id = $2
		  AND used_at IS NULL
		  AND revoked_at IS NULL`, inviteID, serverID)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() > 0, nil
}

// InviteStatusByHash performs a read-only check on an invite token hash for the
// landing page. It never consumes or mutates the invite.
func (s *Store) InviteStatusByHash(ctx context.Context, tokenHash string) (serverName string, valid bool, err error) {
	if tokenHash == "" {
		return "", false, nil
	}
	err = s.pool.QueryRow(ctx, `
		SELECT sv.name
		FROM invites i
		JOIN servers sv ON sv.id = i.server_id
		WHERE i.token_hash = $1
		  AND i.used_at IS NULL
		  AND i.revoked_at IS NULL
		  AND i.expires_at > now()`, tokenHash,
	).Scan(&serverName)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return serverName, true, nil
}

// GoogleLoginInput carries verified OIDC claims and rollover/invite context
// into ResolveGoogleLogin.
type GoogleLoginInput struct {
	Sub               string
	Email             string          // verified and lowercased
	DisplayName       string
	AvatarURL         string
	InviteTokenHash   string          // optional SHA-256 hex of raw invite token
	AllowBecomingLink map[string]bool // explicit allowlist from GOOGLE_LINK_BECOMING_EMAILS (empty by default)

	// TestBeforeInsertUser is an optional test-only hook invoked inside the
	// transaction after an invite is claimed and before inserting a new user,
	// verifying that a failed insert rolls back the invite claim.
	TestBeforeInsertUser func(ctx context.Context) error
}

// GoogleLoginResult reports how a verified Google login was resolved.
type GoogleLoginResult struct {
	User               User
	Created            bool
	LinkedBecoming     bool
	UnlistedBecomingID string // set when an unlisted becoming:<id> row matched email (log by ID only, never email)
	JoinedServerID     string
	InviteConsumed     bool
}

// ResolveGoogleLogin resolves a verified Google identity inside a single
// PostgreSQL transaction:
//  1. Match by immutable google_sub first (returning Google user). Never
//     overwrite an existing google_sub.
//  2. If unmatched, check unlinked becoming:<id> rows (google_sub IS NULL) by
//     lower(email). Only auto-link if the email is explicitly listed in
//     AllowBecomingLink. Unlisted rows are reported via UnlistedBecomingID and
//     fall through to step 3.
//  3. New user: atomically claim an unused, unrevoked, unexpired invite in the
//     same transaction before inserting the user and server membership. Any
//     failure rolls back the invite claim.
//
// When an existing user (step 1 or 2) presents an invite, it is consumed
// atomically only if they are not already a member of that server; if they are
// already a member, the invite stays unused.
func (s *Store) ResolveGoogleLogin(ctx context.Context, in GoogleLoginInput) (GoogleLoginResult, error) {
	sub := strings.TrimSpace(in.Sub)
	email := strings.ToLower(strings.TrimSpace(in.Email))
	if sub == "" || email == "" {
		return GoogleLoginResult{}, fmt.Errorf("google sub and verified email are required")
	}
	displayName := strings.TrimSpace(in.DisplayName)
	if displayName == "" {
		displayName = strings.Split(email, "@")[0]
	}
	if displayName == "" {
		displayName = "user"
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return GoogleLoginResult{}, fmt.Errorf("begin google login tx: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	var res GoogleLoginResult

	// Helper: for an existing user, consume the invite atomically only if they
	// are not already a member of that invite's server.
	consumeInviteForExisting := func(userID string) error {
		if in.InviteTokenHash == "" {
			return nil
		}
		var serverID string
		err := tx.QueryRow(ctx, `
			UPDATE invites i
			SET used_at = now(), used_by = $2
			WHERE i.token_hash = $1
			  AND i.used_at IS NULL
			  AND i.revoked_at IS NULL
			  AND i.expires_at > now()
			  AND NOT EXISTS (
				SELECT 1 FROM server_members sm
				WHERE sm.server_id = i.server_id AND sm.user_id = $2
			  )
			RETURNING i.server_id`, in.InviteTokenHash, userID,
		).Scan(&serverID)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil // already a member (left unused) or invite already spent/expired
		}
		if err != nil {
			return fmt.Errorf("consume invite for existing user: %w", err)
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO server_members (server_id, user_id, role)
			VALUES ($1, $2, 'member')
			ON CONFLICT (server_id, user_id) DO NOTHING`, serverID, userID); err != nil {
			return fmt.Errorf("add invited server member: %w", err)
		}
		res.JoinedServerID = serverID
		res.InviteConsumed = true
		return nil
	}

	// Step 1: returning Google user matched strictly by immutable google_sub.
	var existing User
	err = tx.QueryRow(ctx, `
		SELECT id, external_subject, display_name, COALESCE(email,''), COALESCE(avatar_url,''), COALESCE(mood,''), created_at, last_seen_at
		FROM users
		WHERE google_sub = $1
		FOR UPDATE`, sub,
	).Scan(&existing.ID, &existing.ExternalSubject, &existing.DisplayName, &existing.Email, &existing.AvatarURL, &existing.Mood, &existing.CreatedAt, &existing.LastSeenAt)
	if err == nil {
		err = tx.QueryRow(ctx, `
			UPDATE users
			SET display_name = $2,
			    email        = $3,
			    avatar_url   = CASE WHEN users.avatar_url LIKE '/api/avatars/%' THEN users.avatar_url ELSE COALESCE($4, users.avatar_url) END,
			    last_seen_at = now()
			WHERE id = $1
			RETURNING id, external_subject, display_name, COALESCE(email,''), COALESCE(avatar_url,''), COALESCE(mood,''), created_at, last_seen_at`,
			existing.ID, displayName, email, nullIfEmpty(SanitizeAvatarURL(in.AvatarURL)),
		).Scan(&res.User.ID, &res.User.ExternalSubject, &res.User.DisplayName, &res.User.Email, &res.User.AvatarURL, &res.User.Mood, &res.User.CreatedAt, &res.User.LastSeenAt)
		if err != nil {
			return GoogleLoginResult{}, fmt.Errorf("update google user: %w", err)
		}
		res.User.AvatarURL = SanitizeAvatarURL(res.User.AvatarURL)
		if err := consumeInviteForExisting(res.User.ID); err != nil {
			return GoogleLoginResult{}, err
		}
		if err := tx.Commit(ctx); err != nil {
			return GoogleLoginResult{}, fmt.Errorf("commit google login: %w", err)
		}
		return res, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return GoogleLoginResult{}, fmt.Errorf("lookup google_sub: %w", err)
	}

	// Step 2: check unlinked becoming:<id> accounts by verified email.
	rows, err := tx.Query(ctx, `
		SELECT id
		FROM users
		WHERE external_subject LIKE 'becoming:%'
		  AND google_sub IS NULL
		  AND lower(email) = $1
		FOR UPDATE`, email)
	if err != nil {
		return GoogleLoginResult{}, fmt.Errorf("lookup becoming user: %w", err)
	}
	var becomingIDs []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return GoogleLoginResult{}, err
		}
		becomingIDs = append(becomingIDs, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return GoogleLoginResult{}, err
	}

	if len(becomingIDs) > 0 {
		if in.AllowBecomingLink != nil && in.AllowBecomingLink[email] {
			if len(becomingIDs) > 1 {
				return GoogleLoginResult{}, ErrAmbiguousBecomingEmail
			}
			err = tx.QueryRow(ctx, `
				UPDATE users
				SET google_sub       = $1,
				    google_linked_at = now(),
				    display_name     = COALESCE(NULLIF($2, ''), users.display_name),
				    email            = $3,
				    avatar_url       = CASE WHEN users.avatar_url LIKE '/api/avatars/%' THEN users.avatar_url ELSE COALESCE($4, users.avatar_url) END,
				    last_seen_at     = now()
				WHERE id = $5
				  AND external_subject LIKE 'becoming:%'
				  AND google_sub IS NULL
				RETURNING id, external_subject, display_name, COALESCE(email,''), COALESCE(avatar_url,''), COALESCE(mood,''), created_at, last_seen_at`,
				sub, displayName, email, nullIfEmpty(SanitizeAvatarURL(in.AvatarURL)), becomingIDs[0],
			).Scan(&res.User.ID, &res.User.ExternalSubject, &res.User.DisplayName, &res.User.Email, &res.User.AvatarURL, &res.User.Mood, &res.User.CreatedAt, &res.User.LastSeenAt)
			if err != nil {
				return GoogleLoginResult{}, fmt.Errorf("link becoming user: %w", err)
			}
			res.User.AvatarURL = SanitizeAvatarURL(res.User.AvatarURL)
			res.LinkedBecoming = true
			if err := consumeInviteForExisting(res.User.ID); err != nil {
				return GoogleLoginResult{}, err
			}
			if err := tx.Commit(ctx); err != nil {
				return GoogleLoginResult{}, fmt.Errorf("commit linked login: %w", err)
			}
			return res, nil
		}
		// Unlisted old becoming account(s): never auto-link and never fail as ambiguous;
		// report ID(s) for audit logging (user ID only, never email) and proceed to invite step.
		res.UnlistedBecomingID = strings.Join(becomingIDs, ",")
	}

	// Step 3: brand-new Google user - requires a valid single-use 24-hour invite.
	if in.InviteTokenHash == "" {
		return res, ErrInviteRequired
	}
	var inviteID, serverID string
	err = tx.QueryRow(ctx, `
		UPDATE invites
		SET used_at = now()
		WHERE token_hash = $1
		  AND used_at IS NULL
		  AND revoked_at IS NULL
		  AND expires_at > now()
		RETURNING id, server_id`, in.InviteTokenHash,
	).Scan(&inviteID, &serverID)
	if errors.Is(err, pgx.ErrNoRows) {
		return res, ErrInviteInvalid
	}
	if err != nil {
		return res, fmt.Errorf("claim invite: %w", err)
	}

	if in.TestBeforeInsertUser != nil {
		if err := in.TestBeforeInsertUser(ctx); err != nil {
			return res, err
		}
	}

	err = tx.QueryRow(ctx, `
		INSERT INTO users (external_subject, google_sub, google_linked_at, display_name, email, avatar_url, last_seen_at)
		VALUES ($1, $2, now(), $3, $4, $5, now())
		RETURNING id, external_subject, display_name, COALESCE(email,''), COALESCE(avatar_url,''), COALESCE(mood,''), created_at, last_seen_at`,
		"google:"+sub, sub, displayName, email, nullIfEmpty(SanitizeAvatarURL(in.AvatarURL)),
	).Scan(&res.User.ID, &res.User.ExternalSubject, &res.User.DisplayName, &res.User.Email, &res.User.AvatarURL, &res.User.Mood, &res.User.CreatedAt, &res.User.LastSeenAt)
	if err != nil {
		return res, fmt.Errorf("insert google user: %w", err)
	}
	res.User.AvatarURL = SanitizeAvatarURL(res.User.AvatarURL)

	if _, err := tx.Exec(ctx, `UPDATE invites SET used_by = $2 WHERE id = $1`, inviteID, res.User.ID); err != nil {
		return res, fmt.Errorf("record invite used_by: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO server_members (server_id, user_id, role)
		VALUES ($1, $2, 'member')
		ON CONFLICT (server_id, user_id) DO NOTHING`, serverID, res.User.ID); err != nil {
		return res, fmt.Errorf("add invited member: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return res, fmt.Errorf("commit invited google login: %w", err)
	}
	res.Created = true
	res.InviteConsumed = true
	res.JoinedServerID = serverID
	return res, nil
}
