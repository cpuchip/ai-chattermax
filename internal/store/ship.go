package store

import (
	"context"
	"errors"
	"time"

	"github.com/cpuchip/ai-chattermax/internal/ship"
	"github.com/jackc/pgx/v5"
)

// ShipTableState holds the single persisted table item for a server's ship.
// Only what, who placed it (id + display name), and when are persisted (no
// history, no viewer logs).
type ShipTableState struct {
	What   string `json:"what"`
	By     string `json:"by"`
	ByName string `json:"byName"`
	When   int64  `json:"when"` // Unix milliseconds
}

// GetShipTable loads the current table item for serverID, or nil if empty.
func (s *Store) GetShipTable(ctx context.Context, serverID string) (*ShipTableState, error) {
	if !IsValidUUID(serverID) {
		return nil, nil
	}
	var what, by, byName string
	var at time.Time
	err := s.pool.QueryRow(ctx, `
		SELECT what, COALESCE(by_user::text, ''), COALESCE(by_name, ''), at
		FROM ship_table
		WHERE server_id = $1::uuid`, serverID).Scan(&what, &by, &byName, &at)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !ship.IsAllowedTableWhat(what) || what == "" {
		return nil, nil
	}
	return &ShipTableState{
		What:   what,
		By:     by,
		ByName: byName,
		When:   at.UTC().UnixMilli(),
	}, nil
}

// SetShipTable upserts (or clears when what == "") the single persisted table
// item for serverID. Validates what against the canonical ship.AllowedTableWhat.
func (s *Store) SetShipTable(ctx context.Context, serverID, what, byUserID, byName string) (*ShipTableState, error) {
	if !IsValidUUID(serverID) || !IsValidUUID(byUserID) {
		return nil, ErrRoomNotFound
	}
	if !ship.IsAllowedTableWhat(what) {
		return nil, errors.New("invalid table item")
	}
	if what == "" {
		if _, err := s.pool.Exec(ctx, `DELETE FROM ship_table WHERE server_id = $1::uuid`, serverID); err != nil {
			return nil, err
		}
		return nil, nil
	}
	var at time.Time
	if err := s.pool.QueryRow(ctx, `
		INSERT INTO ship_table (server_id, what, by_user, by_name, at)
		VALUES ($1::uuid, $2, $3::uuid, $4, now())
		ON CONFLICT (server_id) DO UPDATE SET
			what = EXCLUDED.what,
			by_user = EXCLUDED.by_user,
			by_name = EXCLUDED.by_name,
			at = now()
		RETURNING at`, serverID, what, byUserID, byName).Scan(&at); err != nil {
		return nil, err
	}
	return &ShipTableState{
		What:   what,
		By:     byUserID,
		ByName: byName,
		When:   at.UTC().UnixMilli(),
	}, nil
}

// FilterServerMembers returns the subset of userIDs who are currently members
// of serverID, in ONE query. Used for periodic ship membership re-checks.
func (s *Store) FilterServerMembers(ctx context.Context, serverID string, userIDs []string) ([]string, error) {
	if !IsValidUUID(serverID) || len(userIDs) == 0 {
		return nil, nil
	}
	valid := make([]string, 0, len(userIDs))
	for _, uid := range userIDs {
		if IsValidUUID(uid) {
			valid = append(valid, uid)
		}
	}
	if len(valid) == 0 {
		return nil, nil
	}
	rows, err := s.pool.Query(ctx, `
		SELECT user_id::text
		FROM server_members
		WHERE server_id = $1::uuid AND user_id = ANY($2::uuid[])`,
		serverID, valid)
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

// FilterActiveServerPersonasWithKeys returns the subset of personaIDs that are
// active personas belonging to serverID and currently hold at least one
// unrevoked API key, in ONE query. Invalid UUIDs are ignored silently.
func (s *Store) FilterActiveServerPersonasWithKeys(ctx context.Context, serverID string, personaIDs []string) ([]string, error) {
	if !IsValidUUID(serverID) || len(personaIDs) == 0 {
		return nil, nil
	}
	valid := make([]string, 0, len(personaIDs))
	for _, pid := range personaIDs {
		if IsValidUUID(pid) {
			valid = append(valid, pid)
		}
	}
	if len(valid) == 0 {
		return nil, nil
	}
	rows, err := s.pool.Query(ctx, `
		SELECT p.id::text
		FROM personas p
		WHERE p.server_id = $1::uuid
		  AND p.status = 'active'
		  AND p.id = ANY($2::uuid[])
		  AND EXISTS (
		      SELECT 1
		      FROM persona_keys k
		      WHERE k.persona_id = p.id
		        AND k.revoked_at IS NULL
		  )`,
		serverID, valid)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var pid string
		if err := rows.Scan(&pid); err != nil {
			return nil, err
		}
		out = append(out, pid)
	}
	return out, rows.Err()
}
