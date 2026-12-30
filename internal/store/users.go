package store

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"time"
)

const sessionDuration = 30 * 24 * time.Hour

// UpsertUserBySubject finds-or-creates a user keyed by its external auth subject
// (e.g. "becoming:<id>" or "dev:<name>"), updating display/email/avatar on
// re-login. Returns the resolved user.
func (s *Store) UpsertUserBySubject(ctx context.Context, subject, displayName, email, avatar string) (User, error) {
	var u User
	err := s.pool.QueryRow(ctx, `
		INSERT INTO users (external_subject, display_name, email, avatar_url, last_seen_at)
		VALUES ($1, $2, $3, $4, now())
		ON CONFLICT (external_subject) DO UPDATE SET
			display_name = EXCLUDED.display_name,
			email        = COALESCE(EXCLUDED.email, users.email),
			avatar_url   = CASE WHEN users.avatar_url LIKE '/api/avatars/%' THEN users.avatar_url ELSE COALESCE(EXCLUDED.avatar_url, users.avatar_url) END,
			last_seen_at = now()
		RETURNING id, external_subject, display_name, COALESCE(email,''), COALESCE(avatar_url,''), COALESCE(mood,''), created_at, last_seen_at`,
		subject, displayName, nullIfEmpty(email), nullIfEmpty(SanitizeAvatarURL(avatar)),
	).Scan(&u.ID, &u.ExternalSubject, &u.DisplayName, &u.Email, &u.AvatarURL, &u.Mood, &u.CreatedAt, &u.LastSeenAt)
	if err != nil {
		return User{}, fmt.Errorf("upsert user: %w", err)
	}
	u.AvatarURL = SanitizeAvatarURL(u.AvatarURL)
	return u, nil
}

// GetUserByID loads a user by id.
func (s *Store) GetUserByID(ctx context.Context, id string) (User, error) {
	var u User
	err := s.pool.QueryRow(ctx, `
		SELECT id, external_subject, display_name, COALESCE(email,''), COALESCE(avatar_url,''), COALESCE(mood,''), created_at, last_seen_at
		FROM users WHERE id = $1`, id,
	).Scan(&u.ID, &u.ExternalSubject, &u.DisplayName, &u.Email, &u.AvatarURL, &u.Mood, &u.CreatedAt, &u.LastSeenAt)
	if err != nil {
		return User{}, err
	}
	u.AvatarURL = SanitizeAvatarURL(u.AvatarURL)
	return u, nil
}

// CreateSession mints a session token for a user.
func (s *Store) CreateSession(ctx context.Context, userID string) (string, error) {
	token, err := randomToken(32)
	if err != nil {
		return "", err
	}
	_, err = s.pool.Exec(ctx, `
		INSERT INTO sessions (token, user_id, expires_at)
		VALUES ($1, $2, now() + $3::interval)`,
		token, userID, fmt.Sprintf("%d seconds", int(sessionDuration.Seconds())))
	if err != nil {
		return "", fmt.Errorf("create session: %w", err)
	}
	return token, nil
}

// SessionUser resolves a session token to its (non-expired) user, sliding the
// expiry forward. Returns ErrNoRows-equivalent (nil error, ok=false) when absent
// or expired.
func (s *Store) SessionUser(ctx context.Context, token string) (User, bool, error) {
	var u User
	err := s.pool.QueryRow(ctx, `
		SELECT u.id, u.external_subject, u.display_name, COALESCE(u.email,''), COALESCE(u.avatar_url,''), COALESCE(u.mood,''), u.created_at, u.last_seen_at
		FROM sessions se JOIN users u ON u.id = se.user_id
		WHERE se.token = $1 AND se.expires_at > now()`, token,
	).Scan(&u.ID, &u.ExternalSubject, &u.DisplayName, &u.Email, &u.AvatarURL, &u.Mood, &u.CreatedAt, &u.LastSeenAt)
	if err != nil {
		return User{}, false, nil //nolint:nilerr // absent/expired session is not an error
	}
	// Slide expiry + last seen (best-effort).
	_, _ = s.pool.Exec(ctx, `
		UPDATE sessions SET last_active = now(), expires_at = now() + $2::interval WHERE token = $1`,
		token, fmt.Sprintf("%d seconds", int(sessionDuration.Seconds())))
	_, _ = s.pool.Exec(ctx, `UPDATE users SET last_seen_at = now() WHERE id = $1`, u.ID)
	u.AvatarURL = SanitizeAvatarURL(u.AvatarURL)
	return u, true, nil
}

// SetUserMood stores the user's roster mood emoji ("" clears it).
func (s *Store) SetUserMood(ctx context.Context, userID, mood string) error {
	_, err := s.pool.Exec(ctx, `UPDATE users SET mood = $2 WHERE id = $1`, userID, mood)
	return err
}

// SetUserAvatar updates a user's avatar_url ("" clears it), returning the
// previous avatar_url and the updated User row.
func (s *Store) SetUserAvatar(ctx context.Context, userID, avatarURL string) (prevURL string, updated User, err error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return "", User{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if err := tx.QueryRow(ctx, `SELECT COALESCE(avatar_url,'') FROM users WHERE id = $1 FOR UPDATE`, userID).Scan(&prevURL); err != nil {
		return "", User{}, err
	}
	cleanURL := SanitizeAvatarURL(avatarURL)
	err = tx.QueryRow(ctx, `
		UPDATE users
		SET avatar_url = $2
		WHERE id = $1
		RETURNING id, external_subject, display_name, COALESCE(email,''), COALESCE(avatar_url,''), COALESCE(mood,''), created_at, last_seen_at`,
		userID, nullIfEmpty(cleanURL),
	).Scan(&updated.ID, &updated.ExternalSubject, &updated.DisplayName, &updated.Email, &updated.AvatarURL, &updated.Mood, &updated.CreatedAt, &updated.LastSeenAt)
	if err != nil {
		return "", User{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return "", User{}, err
	}
	updated.AvatarURL = SanitizeAvatarURL(updated.AvatarURL)
	return prevURL, updated, nil
}

// ListUserPeerIDs returns distinct user IDs who share at least one server with
// userID (including userID itself), used to broadcast live profile updates.
func (s *Store) ListUserPeerIDs(ctx context.Context, userID string) ([]string, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT DISTINCT sm2.user_id::text
		FROM server_members sm1
		JOIN server_members sm2 ON sm2.server_id = sm1.server_id
		WHERE sm1.user_id = $1::uuid
		UNION
		SELECT $1::uuid::text`, userID)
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

// UserCanViewAvatarURL reports whether viewerID may fetch a server-managed
// avatar URL (their own avatar, the avatar of any user sharing at least one
// server, or the avatar of a persona in one of viewerID's servers).
func (s *Store) UserCanViewAvatarURL(ctx context.Context, viewerID, avatarURL string) (bool, error) {
	if !isValidUUID(viewerID) || avatarURL == "" {
		return false, nil
	}
	var allowed bool
	err := s.pool.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1
			FROM users u
			WHERE u.avatar_url = $2
			  AND (
				  u.id = $1::uuid
				  OR EXISTS (
					  SELECT 1
					  FROM server_members sm1
					  JOIN server_members sm2 ON sm2.server_id = sm1.server_id
					  WHERE sm1.user_id = $1::uuid AND sm2.user_id = u.id
				  )
			  )
		) OR EXISTS (
			SELECT 1
			FROM personas p
			JOIN server_members sm ON sm.server_id = p.server_id
			WHERE p.avatar_url = $2 AND sm.user_id = $1::uuid
		)`, viewerID, avatarURL).Scan(&allowed)
	return allowed, err
}

// DeleteSession removes a session (logout).
func (s *Store) DeleteSession(ctx context.Context, token string) error {
	_, err := s.pool.Exec(ctx, `DELETE FROM sessions WHERE token = $1`, token)
	return err
}

func randomToken(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("random token: %w", err)
	}
	return hex.EncodeToString(b), nil
}

func nullIfEmpty(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}
