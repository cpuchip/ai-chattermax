package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/cpuchip/ai-chattermax/internal/giphy"
	"github.com/jackc/pgx/v5"
)

// CreateServer creates a server and adds the owner as a member with role=owner,
// in one transaction.
func (s *Store) CreateServer(ctx context.Context, slug, name, ownerUserID string) (Server, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Server{}, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	var sv Server
	err = tx.QueryRow(ctx, `
		INSERT INTO servers (slug, name, owner_user_id)
		VALUES ($1, $2, $3)
		RETURNING id, slug, name, owner_user_id, join_token, created_at`,
		slug, name, ownerUserID,
	).Scan(&sv.ID, &sv.Slug, &sv.Name, &sv.OwnerUserID, &sv.JoinToken, &sv.CreatedAt)
	if err != nil {
		return Server{}, fmt.Errorf("insert server: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO server_members (server_id, user_id, role) VALUES ($1, $2, 'owner')`,
		sv.ID, ownerUserID); err != nil {
		return Server{}, fmt.Errorf("add owner member: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return Server{}, err
	}
	return sv, nil
}

// ListServersForUser returns the servers a user is a member of.
func (s *Store) ListServersForUser(ctx context.Context, userID string) ([]Server, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT sv.id, sv.slug, sv.name, sv.owner_user_id, sv.created_at
		FROM servers sv JOIN server_members m ON m.server_id = sv.id
		WHERE m.user_id = $1
		ORDER BY sv.created_at`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Server
	for rows.Next() {
		var sv Server
		if err := rows.Scan(&sv.ID, &sv.Slug, &sv.Name, &sv.OwnerUserID, &sv.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, sv)
	}
	return out, rows.Err()
}

// GetServer loads a server by id.
func (s *Store) GetServer(ctx context.Context, id string) (Server, error) {
	var sv Server
	err := s.pool.QueryRow(ctx, `
		SELECT id, slug, name, owner_user_id, join_token, created_at FROM servers WHERE id = $1`, id,
	).Scan(&sv.ID, &sv.Slug, &sv.Name, &sv.OwnerUserID, &sv.JoinToken, &sv.CreatedAt)
	if err != nil {
		return Server{}, err
	}
	return sv, nil
}

// ServerBySlug loads a server by slug.
func (s *Store) ServerBySlug(ctx context.Context, slug string) (Server, error) {
	var sv Server
	err := s.pool.QueryRow(ctx, `
		SELECT id, slug, name, owner_user_id, join_token, created_at FROM servers WHERE slug = $1`, slug,
	).Scan(&sv.ID, &sv.Slug, &sv.Name, &sv.OwnerUserID, &sv.JoinToken, &sv.CreatedAt)
	if err != nil {
		return Server{}, err
	}
	return sv, nil
}

// ServerByJoinToken resolves a join link token to its server (for invites).
func (s *Store) ServerByJoinToken(ctx context.Context, token string) (Server, error) {
	var sv Server
	err := s.pool.QueryRow(ctx, `
		SELECT id, slug, name, owner_user_id, join_token, created_at FROM servers WHERE join_token = $1`, token,
	).Scan(&sv.ID, &sv.Slug, &sv.Name, &sv.OwnerUserID, &sv.JoinToken, &sv.CreatedAt)
	if err != nil {
		return Server{}, err
	}
	return sv, nil
}

// AddServerMember adds (or keeps) a membership; idempotent.
func (s *Store) AddServerMember(ctx context.Context, serverID, userID, role string) error {
	_, err := s.pool.Exec(ctx, `
		INSERT INTO server_members (server_id, user_id, role) VALUES ($1, $2, $3)
		ON CONFLICT (server_id, user_id) DO NOTHING`, serverID, userID, role)
	return err
}

// ServerRole returns a user's role in a server and whether they are a member.
func (s *Store) ServerRole(ctx context.Context, serverID, userID string) (string, bool, error) {
	var role string
	err := s.pool.QueryRow(ctx, `
		SELECT role FROM server_members WHERE server_id = $1 AND user_id = $2`, serverID, userID).Scan(&role)
	if err != nil {
		return "", false, nil //nolint:nilerr // non-member is not an error
	}
	return role, true, nil
}

func filterValidUUIDs(ids []string) []string {
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		if IsValidUUID(id) {
			out = append(out, id)
		}
	}
	return out
}

// UserIsMemberOfAnyServer reports whether userID is a member of at least one
// server in serverIDs.
func (s *Store) UserIsMemberOfAnyServer(ctx context.Context, userID string, serverIDs []string) (bool, error) {
	valid := filterValidUUIDs(serverIDs)
	if !IsValidUUID(userID) || len(valid) == 0 {
		return false, nil
	}
	var ok bool
	err := s.pool.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM server_members
			WHERE user_id = $1::uuid AND server_id = ANY($2::uuid[])
		)`, userID, valid).Scan(&ok)
	return ok, err
}

// UserIsAdminOfAnyServer reports whether userID is owner or admin of at least
// one server in serverIDs.
func (s *Store) UserIsAdminOfAnyServer(ctx context.Context, userID string, serverIDs []string) (bool, error) {
	valid := filterValidUUIDs(serverIDs)
	if !IsValidUUID(userID) || len(valid) == 0 {
		return false, nil
	}
	var ok bool
	err := s.pool.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM server_members
			WHERE user_id = $1::uuid AND server_id = ANY($2::uuid[])
			  AND role IN ('owner', 'admin')
		)`, userID, valid).Scan(&ok)
	return ok, err
}

// ListServerMembers returns a server's members (the registry's human rows).
func (s *Store) ListServerMembers(ctx context.Context, serverID string) ([]Member, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT u.id, u.display_name, COALESCE(u.avatar_url,''), m.role
		FROM server_members m JOIN users u ON u.id = m.user_id
		WHERE m.server_id = $1
		ORDER BY CASE m.role WHEN 'owner' THEN 0 WHEN 'admin' THEN 1 WHEN 'moderator' THEN 2 ELSE 3 END, u.display_name`, serverID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Member
	for rows.Next() {
		var mb Member
		if err := rows.Scan(&mb.UserID, &mb.DisplayName, &mb.AvatarURL, &mb.Role); err != nil {
			return nil, err
		}
		mb.AvatarURL = SanitizeAvatarURL(mb.AvatarURL)
		out = append(out, mb)
	}
	return out, rows.Err()
}

// UpdateServerMemberRole changes a server member's role to admin, moderator, or
// member. Only the server owner may call it; nobody may change their own role,
// and nobody may alter the server owner's role or assign the owner role.
func (s *Store) UpdateServerMemberRole(ctx context.Context, serverID, actorUserID, targetUserID, newRole string) (Member, error) {
	switch newRole {
	case "admin", "moderator", "member":
	default:
		return Member{}, ErrInvalidRole
	}
	if !IsValidUUID(serverID) || !IsValidUUID(actorUserID) || !IsValidUUID(targetUserID) {
		return Member{}, ErrMemberNotFound
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Member{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var ownerUserID string
	err = tx.QueryRow(ctx, `SELECT owner_user_id::text FROM servers WHERE id = $1::uuid FOR UPDATE`, serverID).Scan(&ownerUserID)
	if errors.Is(err, pgx.ErrNoRows) {
		return Member{}, ErrMemberNotFound
	}
	if err != nil {
		return Member{}, err
	}

	var actorRole string
	err = tx.QueryRow(ctx, `SELECT role FROM server_members WHERE server_id = $1::uuid AND user_id = $2::uuid`, serverID, actorUserID).Scan(&actorRole)
	if errors.Is(err, pgx.ErrNoRows) {
		return Member{}, ErrRoomForbidden
	}
	if err != nil {
		return Member{}, err
	}
	if actorRole != "owner" || ownerUserID != actorUserID {
		return Member{}, ErrRoomForbidden
	}

	if actorUserID == targetUserID {
		return Member{}, ErrCannotChangeOwnRole
	}

	var targetRole string
	err = tx.QueryRow(ctx, `
		SELECT role FROM server_members
		WHERE server_id = $1::uuid AND user_id = $2::uuid
		FOR UPDATE`, serverID, targetUserID).Scan(&targetRole)
	if errors.Is(err, pgx.ErrNoRows) {
		return Member{}, ErrMemberNotFound
	}
	if err != nil {
		return Member{}, err
	}
	if targetRole == "owner" || targetUserID == ownerUserID {
		return Member{}, ErrCannotTouchOwner
	}

	if targetRole == "admin" && newRole != "admin" {
		rows, err := tx.Query(ctx, `
			SELECT r.id::text
			FROM rooms r
			JOIN room_members rm ON rm.room_id = r.id
			WHERE r.server_id = $1::uuid
			  AND r.visibility = 'private'
			  AND rm.user_id = $2::uuid
			ORDER BY r.id
			FOR UPDATE OF r`, serverID, targetUserID)
		if err != nil {
			return Member{}, err
		}
		var privateRoomIDs []string
		for rows.Next() {
			var rid string
			if err := rows.Scan(&rid); err != nil {
				rows.Close()
				return Member{}, err
			}
			privateRoomIDs = append(privateRoomIDs, rid)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return Member{}, err
		}
		rows.Close()
		for _, rid := range privateRoomIDs {
			var otherManagers int
			if err := tx.QueryRow(ctx, `
				SELECT COUNT(*)
				FROM room_members rm
				JOIN server_members sm ON sm.server_id = $1::uuid AND sm.user_id = rm.user_id
				WHERE rm.room_id = $2::uuid
				  AND rm.user_id <> $3::uuid
				  AND sm.role IN ('owner', 'admin')`, serverID, rid, targetUserID).Scan(&otherManagers); err != nil {
				return Member{}, err
			}
			if otherManagers == 0 {
				return Member{}, ErrLastRoomManager
			}
		}
	}

	var updated Member
	err = tx.QueryRow(ctx, `
		UPDATE server_members m
		SET role = $3
		FROM users u
		WHERE m.server_id = $1::uuid AND m.user_id = $2::uuid AND m.role <> 'owner' AND u.id = m.user_id
		RETURNING u.id::text, u.display_name, COALESCE(u.avatar_url,''), m.role`,
		serverID, targetUserID, newRole,
	).Scan(&updated.UserID, &updated.DisplayName, &updated.AvatarURL, &updated.Role)
	if errors.Is(err, pgx.ErrNoRows) {
		return Member{}, ErrCannotTouchOwner
	}
	if err != nil {
		return Member{}, err
	}
	updated.AvatarURL = SanitizeAvatarURL(updated.AvatarURL)
	if err := tx.Commit(ctx); err != nil {
		return Member{}, err
	}
	return updated, nil
}

// GetServerGiphy reads a server's GIPHY settings from servers.settings jsonb.
// Requests and media go straight from browsers to GIPHY; the server stores only
// the optional key and rating cap ("g" by default, or "pg").
func (s *Store) GetServerGiphy(ctx context.Context, serverID string) (giphy.Config, error) {
	var raw []byte
	err := s.pool.QueryRow(ctx, `SELECT settings FROM servers WHERE id = $1`, serverID).Scan(&raw)
	if err != nil {
		return giphy.Config{}, err
	}
	var obj struct {
		GiphyAPIKey string `json:"giphyApiKey"`
		GiphyRating string `json:"giphyRating"`
	}
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &obj)
	}
	return giphy.Config{
		Enabled: obj.GiphyAPIKey != "",
		APIKey:  obj.GiphyAPIKey,
		Rating:  giphy.ValidRating(obj.GiphyRating),
	}, nil
}

// SetServerGiphy updates the server's GIPHY API key and rating inside
// servers.settings without clobbering unrelated keys.
func (s *Store) SetServerGiphy(ctx context.Context, serverID, apiKey, rating string) (giphy.Config, error) {
	cleanRating := giphy.ValidRating(rating)
	patch, err := json.Marshal(map[string]string{
		"giphyApiKey": apiKey,
		"giphyRating": cleanRating,
	})
	if err != nil {
		return giphy.Config{}, err
	}
	tag, err := s.pool.Exec(ctx, `
		UPDATE servers
		SET settings = COALESCE(settings, '{}'::jsonb) || $2::jsonb
		WHERE id = $1`, serverID, patch)
	if err != nil {
		return giphy.Config{}, err
	}
	if tag.RowsAffected() == 0 {
		return giphy.Config{}, fmt.Errorf("server not found")
	}
	return giphy.Config{
		Enabled: apiKey != "",
		APIKey:  apiKey,
		Rating:  cleanRating,
	}, nil
}
