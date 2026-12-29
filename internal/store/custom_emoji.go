package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

const (
	// CustomEmojiPolicyMembers lets any human member add custom emoji and remove their own.
	CustomEmojiPolicyMembers = "members"
	// CustomEmojiPolicyOwnerAdmin restricts adding and removing to server owners and admins.
	CustomEmojiPolicyOwnerAdmin = "owner_admin"
	// DefaultCustomEmojiMaxPerServer caps active custom emoji per server.
	DefaultCustomEmojiMaxPerServer = 100
)

var (
	// ErrCustomEmojiNotFound indicates the emoji does not exist on the requested server.
	ErrCustomEmojiNotFound = errors.New("custom emoji not found")
	// ErrCustomEmojiNameTaken indicates an active emoji with that name already exists.
	ErrCustomEmojiNameTaken = errors.New("custom emoji name already taken")
	// ErrCustomEmojiLimitReached indicates the server already reached its active custom emoji cap.
	ErrCustomEmojiLimitReached = errors.New("custom emoji limit reached")
)

// CustomEmoji is one server-scoped custom emoji record.
type CustomEmoji struct {
	ID         string     `json:"id"`
	ServerID   string     `json:"serverId"`
	Name       string     `json:"name"`
	MIME       string     `json:"mime"`
	SizeBytes  int        `json:"sizeBytes"`
	Width      int        `json:"width"`
	Height     int        `json:"height"`
	Animated   bool       `json:"animated"`
	StorageKey string     `json:"-"`
	StillKey   string     `json:"-"`
	CreatedBy  *string    `json:"createdBy,omitempty"`
	CreatedAt  time.Time  `json:"createdAt"`
	RemovedAt  *time.Time `json:"-"`
	URL        string     `json:"url,omitempty"`
	StillURL   string     `json:"stillUrl,omitempty"`
}

// CustomEmojiInsertInput supplies the already-cleaned, already-stored custom emoji metadata.
type CustomEmojiInsertInput struct {
	ServerID   string
	Name       string
	MIME       string
	SizeBytes  int
	Width      int
	Height     int
	Animated   bool
	StorageKey string
	StillKey   string
	CreatedBy  string
}

// CustomEmojiLimits configures transactional limits when inserting a custom emoji.
type CustomEmojiLimits struct {
	MaxPerServer     int
	UserHourlyLimit  int
	ServerQuotaBytes int64
}

func populateCustomEmojiURLs(e *CustomEmoji) {
	if e.RemovedAt != nil {
		e.URL = ""
		e.StillURL = ""
		return
	}
	base := "/api/servers/" + e.ServerID + "/emoji/" + e.ID + "/file"
	e.URL = base
	if e.StillKey != "" {
		e.StillURL = base + "?still=1"
	}
}

// ServerRoleForUser returns the user's role in serverID (owner, admin, member)
// and whether they are a member.
func (s *Store) ServerRoleForUser(ctx context.Context, serverID, userID string) (string, bool, error) {
	if !isValidUUID(serverID) || !isValidUUID(userID) {
		return "", false, nil
	}
	var role string
	err := s.pool.QueryRow(ctx, `
		SELECT role FROM server_members WHERE server_id = $1 AND user_id = $2
	`, serverID, userID).Scan(&role)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("server role: %w", err)
	}
	return role, true, nil
}

// GetCustomEmojiPolicy returns the server's custom emoji policy ("members" or "owner_admin").
func (s *Store) GetCustomEmojiPolicy(ctx context.Context, serverID string) (string, error) {
	if !isValidUUID(serverID) {
		return "", ErrCustomEmojiNotFound
	}
	var policy string
	err := s.pool.QueryRow(ctx, `SELECT custom_emoji_policy FROM servers WHERE id = $1`, serverID).Scan(&policy)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrCustomEmojiNotFound
	}
	if err != nil {
		return "", fmt.Errorf("get custom emoji policy: %w", err)
	}
	return policy, nil
}

// SetCustomEmojiPolicy updates the server's custom emoji policy.
func (s *Store) SetCustomEmojiPolicy(ctx context.Context, serverID, policy string) error {
	if policy != CustomEmojiPolicyMembers && policy != CustomEmojiPolicyOwnerAdmin {
		return fmt.Errorf("invalid custom emoji policy %q", policy)
	}
	if !isValidUUID(serverID) {
		return ErrCustomEmojiNotFound
	}
	tag, err := s.pool.Exec(ctx, `UPDATE servers SET custom_emoji_policy = $2 WHERE id = $1`, serverID, policy)
	if err != nil {
		return fmt.Errorf("set custom emoji policy: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrCustomEmojiNotFound
	}
	return nil
}

// ListCustomEmoji returns all active custom emoji for serverID ordered by name.
func (s *Store) ListCustomEmoji(ctx context.Context, serverID string) ([]CustomEmoji, error) {
	if !isValidUUID(serverID) {
		return nil, nil
	}
	rows, err := s.pool.Query(ctx, `
		SELECT id::text, server_id::text, name, mime, size_bytes, width, height,
		       animated, storage_key, still_key, created_by::text, created_at, removed_at
		FROM custom_emoji
		WHERE server_id = $1 AND removed_at IS NULL
		ORDER BY name ASC
	`, serverID)
	if err != nil {
		return nil, fmt.Errorf("list custom emoji: %w", err)
	}
	defer rows.Close()
	out := []CustomEmoji{}
	for rows.Next() {
		var e CustomEmoji
		if err := rows.Scan(&e.ID, &e.ServerID, &e.Name, &e.MIME, &e.SizeBytes, &e.Width, &e.Height,
			&e.Animated, &e.StorageKey, &e.StillKey, &e.CreatedBy, &e.CreatedAt, &e.RemovedAt); err != nil {
			return nil, err
		}
		populateCustomEmojiURLs(&e)
		out = append(out, e)
	}
	return out, rows.Err()
}

// GetCustomEmoji fetches a custom emoji scoped to serverID (including removed rows).
func (s *Store) GetCustomEmoji(ctx context.Context, serverID, emojiID string) (CustomEmoji, error) {
	if !isValidUUID(serverID) || !isValidUUID(emojiID) {
		return CustomEmoji{}, ErrCustomEmojiNotFound
	}
	var e CustomEmoji
	err := s.pool.QueryRow(ctx, `
		SELECT id::text, server_id::text, name, mime, size_bytes, width, height,
		       animated, storage_key, still_key, created_by::text, created_at, removed_at
		FROM custom_emoji
		WHERE server_id = $1 AND id = $2
	`, serverID, emojiID).Scan(&e.ID, &e.ServerID, &e.Name, &e.MIME, &e.SizeBytes, &e.Width, &e.Height,
		&e.Animated, &e.StorageKey, &e.StillKey, &e.CreatedBy, &e.CreatedAt, &e.RemovedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return CustomEmoji{}, ErrCustomEmojiNotFound
	}
	if err != nil {
		return CustomEmoji{}, fmt.Errorf("get custom emoji: %w", err)
	}
	populateCustomEmojiURLs(&e)
	return e, nil
}

// InsertCustomEmoji checks the per-server active count, the uploader's combined
// hourly upload count (including removed files and emoji), and the combined 5 GB
// server storage cap inside one short transaction using FOR NO KEY UPDATE on the
// server row. Blobs must already be written before calling this (never write files
// while holding the database lock).
func (s *Store) InsertCustomEmoji(ctx context.Context, in CustomEmojiInsertInput, limits CustomEmojiLimits) (CustomEmoji, error) {
	if !isValidUUID(in.ServerID) || !isValidUUID(in.CreatedBy) {
		return CustomEmoji{}, ErrCustomEmojiNotFound
	}
	if limits.MaxPerServer <= 0 {
		limits.MaxPerServer = DefaultCustomEmojiMaxPerServer
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return CustomEmoji{}, fmt.Errorf("begin custom emoji tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// Serialize per-server count without blocking FK checks against servers(id).
	var lockedID string
	err = tx.QueryRow(ctx, `SELECT id::text FROM servers WHERE id = $1 FOR NO KEY UPDATE`, in.ServerID).Scan(&lockedID)
	if errors.Is(err, pgx.ErrNoRows) {
		return CustomEmoji{}, ErrCustomEmojiNotFound
	}
	if err != nil {
		return CustomEmoji{}, fmt.Errorf("lock server row: %w", err)
	}
	// Match attachment global quota lock order for total bytes / hourly count.
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, uploadQuotaLockKey); err != nil {
		return CustomEmoji{}, fmt.Errorf("lock upload quotas: %w", err)
	}

	var activeCount int
	if err := tx.QueryRow(ctx, `
		SELECT COUNT(*) FROM custom_emoji WHERE server_id = $1 AND removed_at IS NULL
	`, in.ServerID).Scan(&activeCount); err != nil {
		return CustomEmoji{}, fmt.Errorf("count custom emoji: %w", err)
	}
	if activeCount >= limits.MaxPerServer {
		return CustomEmoji{}, ErrCustomEmojiLimitReached
	}

	since := time.Now().Add(-time.Hour)
	var userBytes, serverBytes int64
	var userHourlyCount int
	if err := tx.QueryRow(ctx, attachmentUsage, &in.CreatedBy, (*string)(nil), since).Scan(&userBytes, &userHourlyCount, &serverBytes); err != nil {
		return CustomEmoji{}, fmt.Errorf("check upload quotas: %w", err)
	}
	_ = userBytes
	if limits.UserHourlyLimit > 0 && userHourlyCount+1 > limits.UserHourlyLimit {
		return CustomEmoji{}, ErrHourlyLimitReached
	}
	if limits.ServerQuotaBytes > 0 && serverBytes+int64(in.SizeBytes) > limits.ServerQuotaBytes {
		return CustomEmoji{}, ErrServerQuotaReached
	}

	var e CustomEmoji
	err = tx.QueryRow(ctx, `
		INSERT INTO custom_emoji (
			server_id, name, mime, size_bytes, width, height, animated, storage_key, still_key, created_by
		) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)
		RETURNING id::text, server_id::text, name, mime, size_bytes, width, height,
		          animated, storage_key, still_key, created_by::text, created_at, removed_at
	`,
		in.ServerID, in.Name, in.MIME, in.SizeBytes, in.Width, in.Height,
		in.Animated, in.StorageKey, in.StillKey, in.CreatedBy,
	).Scan(&e.ID, &e.ServerID, &e.Name, &e.MIME, &e.SizeBytes, &e.Width, &e.Height,
		&e.Animated, &e.StorageKey, &e.StillKey, &e.CreatedBy, &e.CreatedAt, &e.RemovedAt)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return CustomEmoji{}, ErrCustomEmojiNameTaken
		}
		return CustomEmoji{}, fmt.Errorf("insert custom emoji: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return CustomEmoji{}, fmt.Errorf("commit custom emoji tx: %w", err)
	}
	populateCustomEmojiURLs(&e)
	return e, nil
}

// MarkCustomEmojiRemoved marks the emoji removed while keeping its storage keys
// until the backing file store confirms deletion (so the sweeper can retry).
func (s *Store) MarkCustomEmojiRemoved(ctx context.Context, serverID, emojiID string) (CustomEmoji, error) {
	if !isValidUUID(serverID) || !isValidUUID(emojiID) {
		return CustomEmoji{}, ErrCustomEmojiNotFound
	}
	var e CustomEmoji
	err := s.pool.QueryRow(ctx, `
		UPDATE custom_emoji
		SET removed_at = COALESCE(removed_at, now())
		WHERE server_id = $1 AND id = $2
		RETURNING id::text, server_id::text, name, mime, size_bytes, width, height,
		          animated, storage_key, still_key, created_by::text, created_at, removed_at
	`, serverID, emojiID).Scan(&e.ID, &e.ServerID, &e.Name, &e.MIME, &e.SizeBytes, &e.Width, &e.Height,
		&e.Animated, &e.StorageKey, &e.StillKey, &e.CreatedBy, &e.CreatedAt, &e.RemovedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return CustomEmoji{}, ErrCustomEmojiNotFound
	}
	if err != nil {
		return CustomEmoji{}, fmt.Errorf("mark custom emoji removed: %w", err)
	}
	populateCustomEmojiURLs(&e)
	return e, nil
}

// ClearCustomEmojiStorageKeys clears object keys only after blob deletion succeeds.
func (s *Store) ClearCustomEmojiStorageKeys(ctx context.Context, emojiID string) error {
	_, err := s.pool.Exec(ctx, `
		UPDATE custom_emoji SET storage_key = '', still_key = '' WHERE id = $1
	`, emojiID)
	return err
}

const customEmojiReactionPrefix = "custom:"

// ParseCustomEmojiReaction extracts the UUID from a "custom:<uuid>" reaction string.
func ParseCustomEmojiReaction(emoji string) (string, bool) {
	if !strings.HasPrefix(emoji, customEmojiReactionPrefix) {
		return "", false
	}
	id := strings.TrimPrefix(emoji, customEmojiReactionPrefix)
	if !isValidUUID(id) {
		return "", false
	}
	return id, true
}

// LookupCustomEmojiForRoom reports whether emojiID belongs to roomID's server,
// whether it is still active (not removed), and its shortcode name when active.
func (s *Store) LookupCustomEmojiForRoom(ctx context.Context, emojiID, roomID string) (name string, active bool, exists bool, err error) {
	if !isValidUUID(emojiID) || !isValidUUID(roomID) {
		return "", false, false, nil
	}
	var removedAt *time.Time
	qerr := s.pool.QueryRow(ctx, `
		SELECT ce.name, ce.removed_at
		FROM custom_emoji ce
		JOIN rooms rm ON rm.server_id = ce.server_id
		WHERE ce.id = $1 AND rm.id = $2
	`, emojiID, roomID).Scan(&name, &removedAt)
	if errors.Is(qerr, pgx.ErrNoRows) {
		return "", false, false, nil
	}
	if qerr != nil {
		return "", false, false, fmt.Errorf("lookup custom emoji for room: %w", qerr)
	}
	if removedAt != nil {
		return "", false, true, nil
	}
	return name, true, true, nil
}

// SweepRemovedCustomEmoji returns removed emoji rows whose storage blobs still need deletion.
func (s *Store) SweepRemovedCustomEmoji(ctx context.Context, limit int) ([]CustomEmoji, error) {
	if limit <= 0 {
		limit = 100
	}
	rows, err := s.pool.Query(ctx, `
		SELECT id::text, server_id::text, name, mime, size_bytes, width, height,
		       animated, storage_key, still_key, created_by::text, created_at, removed_at
		FROM custom_emoji
		WHERE removed_at IS NOT NULL AND (storage_key <> '' OR still_key <> '')
		ORDER BY removed_at ASC
		LIMIT $1
	`, limit)
	if err != nil {
		return nil, fmt.Errorf("sweep removed custom emoji: %w", err)
	}
	defer rows.Close()
	var out []CustomEmoji
	for rows.Next() {
		var e CustomEmoji
		if err := rows.Scan(&e.ID, &e.ServerID, &e.Name, &e.MIME, &e.SizeBytes, &e.Width, &e.Height,
			&e.Animated, &e.StorageKey, &e.StillKey, &e.CreatedBy, &e.CreatedAt, &e.RemovedAt); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}
