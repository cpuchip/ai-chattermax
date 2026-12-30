package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

var (
	// ErrIdempotencyInvalid is returned when an Idempotency-Key header is malformed.
	ErrIdempotencyInvalid = errors.New("invalid Idempotency-Key header")
	// ErrIdempotencyConflict is returned when an existing Idempotency-Key is reused with different request content.
	ErrIdempotencyConflict = errors.New("This request key was already used with different details.")
)

// IdempotencySpec scopes a single idempotent creation request to an actor,
// operation kind, client-provided key, and canonical request content hash.
type IdempotencySpec struct {
	ActorKind   string // "user" or "persona"
	ActorID     string // UUID
	OpKind      string // e.g. "task.create", "picture_note.create", "file.upload"
	Key         string // validated Idempotency-Key header; empty disables idempotency
	RequestHash string // hex sha256 of canonical request content
}

// IdempotencyResult carries the final HTTP status code and the created/updated
// resource IDs (never a cached response body), plus whether the key was
// replayed from an earlier committed transaction. On replay, callers re-read
// the resource live from the database with live access checks so deleted words,
// redacted goals, and revoked room memberships are never replayed.
type IdempotencyResult struct {
	Replayed    bool
	StatusCode  int
	ResourceIDs []string
}

type txCtxKey struct{}

// dbQuerier is satisfied by both *pgxpool.Pool and pgx.Tx.
type dbQuerier interface {
	Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

func withTx(ctx context.Context, tx pgx.Tx) context.Context {
	return context.WithValue(ctx, txCtxKey{}, tx)
}

func txFromContext(ctx context.Context) (pgx.Tx, bool) {
	tx, ok := ctx.Value(txCtxKey{}).(pgx.Tx)
	return tx, ok && tx != nil
}

// begin starts a new transaction on the pool, or a SAVEPOINT on the outer
// transaction carried by ctx (so RunIdempotent commits the entity and the
// idempotency key atomically in one transaction).
func (s *Store) begin(ctx context.Context) (pgx.Tx, error) {
	if tx, ok := txFromContext(ctx); ok {
		return tx.Begin(ctx)
	}
	return s.pool.Begin(ctx)
}

// q returns the active transaction from ctx when inside RunIdempotent, or the
// connection pool otherwise.
func (s *Store) q(ctx context.Context) dbQuerier {
	if tx, ok := txFromContext(ctx); ok {
		return tx
	}
	return s.pool
}

// ValidateIdempotencyKey trims and validates a client Idempotency-Key header.
// Empty means "no key supplied". Non-empty keys must be 8..128 ASCII chars in
// [A-Za-z0-9._:-].
func ValidateIdempotencyKey(raw string) (string, error) {
	k := strings.TrimSpace(raw)
	if k == "" {
		return "", nil
	}
	if len(k) < 8 || len(k) > 128 {
		return "", ErrIdempotencyInvalid
	}
	for i := 0; i < len(k); i++ {
		c := k[i]
		ok := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') ||
			c == '-' || c == '_' || c == '.' || c == ':'
		if !ok {
			return "", ErrIdempotencyInvalid
		}
	}
	return k, nil
}

// CanonicalRequestHash computes a stable SHA-256 hex digest over arbitrary
// JSON-serializable values representing a request's semantic content.
func CanonicalRequestHash(parts ...any) string {
	b, _ := json.Marshal(parts)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func validateIdempotencyScope(actorKind, actorID, opKind, rawKey string) (string, string, error) {
	key, err := ValidateIdempotencyKey(rawKey)
	if err != nil {
		return "", "", err
	}
	ak := strings.ToLower(strings.TrimSpace(actorKind))
	if (ak != "user" && ak != "persona") || !isValidUUID(actorID) || strings.TrimSpace(opKind) == "" {
		return "", "", ErrIdempotencyInvalid
	}
	return ak, key, nil
}

// LookupIdempotencyKey performs a fast, lock-free read of an unexpired
// idempotency record. Upload routes call this before reading bodies or doing
// file I/O so new keys still fail fast on early quota checks while replays can
// skip media processing and storage writes altogether.
func (s *Store) LookupIdempotencyKey(
	ctx context.Context,
	actorKind, actorID, opKind, rawKey string,
) (found bool, requestHash string, statusCode int, resourceIDs []string, err error) {
	ak, key, err := validateIdempotencyScope(actorKind, actorID, opKind, rawKey)
	if err != nil {
		return false, "", 0, nil, err
	}
	if key == "" {
		return false, "", 0, nil, nil
	}
	err = s.pool.QueryRow(ctx, `
		SELECT request_hash, status_code, resource_ids
		FROM idempotency_keys
		WHERE actor_kind = $1 AND actor_id = $2::uuid AND op_kind = $3 AND idem_key = $4
		  AND expires_at > now()
	`, ak, actorID, opKind, key).Scan(&requestHash, &statusCode, &resourceIDs)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, "", 0, nil, nil
	}
	if err != nil {
		return false, "", 0, nil, fmt.Errorf("lookup idempotency key: %w", err)
	}
	return true, requestHash, statusCode, resourceIDs, nil
}

// ClaimOrReplayIdempotencyKey atomically records (or replays) an idempotency
// key inside a short single-roundtrip transaction. Used by file uploads after
// file I/O completes so no database connection or quota lock is ever held
// during slot waiting, media processing, or object storage puts.
func (s *Store) ClaimOrReplayIdempotencyKey(
	ctx context.Context,
	spec IdempotencySpec,
	statusCode int,
	resourceIDs []string,
) (IdempotencyResult, error) {
	ak, key, err := validateIdempotencyScope(spec.ActorKind, spec.ActorID, spec.OpKind, spec.Key)
	if err != nil {
		return IdempotencyResult{}, err
	}
	if key == "" {
		return IdempotencyResult{Replayed: false, StatusCode: statusCode, ResourceIDs: resourceIDs}, nil
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return IdempotencyResult{}, fmt.Errorf("begin claim idempotent tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	lockName := "idem:" + ak + ":" + spec.ActorID + ":" + spec.OpKind + ":" + key
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, lockName); err != nil {
		return IdempotencyResult{}, fmt.Errorf("lock idempotency key: %w", err)
	}

	var existingHash string
	var existingStatus int
	var existingIDs []string
	err = tx.QueryRow(ctx, `
		SELECT request_hash, status_code, resource_ids
		FROM idempotency_keys
		WHERE actor_kind = $1 AND actor_id = $2::uuid AND op_kind = $3 AND idem_key = $4
		  AND expires_at > now()
	`, ak, spec.ActorID, spec.OpKind, key).Scan(&existingHash, &existingStatus, &existingIDs)
	if err == nil {
		if existingHash != spec.RequestHash {
			return IdempotencyResult{}, ErrIdempotencyConflict
		}
		return IdempotencyResult{
			Replayed:    true,
			StatusCode:  existingStatus,
			ResourceIDs: existingIDs,
		}, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return IdempotencyResult{}, fmt.Errorf("lookup idempotency key: %w", err)
	}

	if resourceIDs == nil {
		resourceIDs = []string{}
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO idempotency_keys (
			actor_kind, actor_id, op_kind, idem_key, request_hash, status_code, resource_ids, created_at, expires_at
		) VALUES ($1, $2::uuid, $3, $4, $5, $6, $7, now(), now() + interval '24 hours')
		ON CONFLICT (actor_kind, actor_id, op_kind, idem_key) DO UPDATE SET
			request_hash = EXCLUDED.request_hash,
			status_code  = EXCLUDED.status_code,
			resource_ids = EXCLUDED.resource_ids,
			created_at   = EXCLUDED.created_at,
			expires_at   = EXCLUDED.expires_at
	`, ak, spec.ActorID, spec.OpKind, key, spec.RequestHash, statusCode, resourceIDs)
	if err != nil {
		return IdempotencyResult{}, fmt.Errorf("store idempotency key: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return IdempotencyResult{}, fmt.Errorf("commit claim idempotent tx: %w", err)
	}
	return IdempotencyResult{
		Replayed:    false,
		StatusCode:  statusCode,
		ResourceIDs: resourceIDs,
	}, nil
}

// RunIdempotent executes fn inside a single Postgres transaction together with
// an idempotency_keys row keyed by (actor_kind, actor_id, op_kind, idem_key).
// Concurrent requests carrying the same key serialize on pg_advisory_xact_lock
// so the second waits and receives the first request's committed resource IDs
// (or ErrIdempotencyConflict if its request hash differs). Only short pure-DB
// work may run inside fn — never file I/O or slot waiting.
func (s *Store) RunIdempotent(
	ctx context.Context,
	spec IdempotencySpec,
	fn func(txCtx context.Context) (statusCode int, resourceIDs []string, err error),
) (IdempotencyResult, error) {
	key, err := ValidateIdempotencyKey(spec.Key)
	if err != nil {
		return IdempotencyResult{}, err
	}
	if key == "" {
		status, ids, err := fn(ctx)
		if err != nil {
			return IdempotencyResult{}, err
		}
		return IdempotencyResult{Replayed: false, StatusCode: status, ResourceIDs: ids}, nil
	}
	actorKind, key, err := validateIdempotencyScope(spec.ActorKind, spec.ActorID, spec.OpKind, key)
	if err != nil {
		return IdempotencyResult{}, err
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return IdempotencyResult{}, fmt.Errorf("begin idempotent tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	lockName := "idem:" + actorKind + ":" + spec.ActorID + ":" + spec.OpKind + ":" + key
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, lockName); err != nil {
		return IdempotencyResult{}, fmt.Errorf("lock idempotency key: %w", err)
	}

	var existingHash string
	var existingStatus int
	var existingIDs []string
	err = tx.QueryRow(ctx, `
		SELECT request_hash, status_code, resource_ids
		FROM idempotency_keys
		WHERE actor_kind = $1 AND actor_id = $2::uuid AND op_kind = $3 AND idem_key = $4
		  AND expires_at > now()
	`, actorKind, spec.ActorID, spec.OpKind, key).Scan(&existingHash, &existingStatus, &existingIDs)
	if err == nil {
		if existingHash != spec.RequestHash {
			return IdempotencyResult{}, ErrIdempotencyConflict
		}
		return IdempotencyResult{
			Replayed:    true,
			StatusCode:  existingStatus,
			ResourceIDs: existingIDs,
		}, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return IdempotencyResult{}, fmt.Errorf("lookup idempotency key: %w", err)
	}

	status, ids, err := fn(withTx(ctx, tx))
	if err != nil {
		return IdempotencyResult{}, err
	}
	if ids == nil {
		ids = []string{}
	}

	_, err = tx.Exec(ctx, `
		INSERT INTO idempotency_keys (
			actor_kind, actor_id, op_kind, idem_key, request_hash, status_code, resource_ids, created_at, expires_at
		) VALUES ($1, $2::uuid, $3, $4, $5, $6, $7, now(), now() + interval '24 hours')
		ON CONFLICT (actor_kind, actor_id, op_kind, idem_key) DO UPDATE SET
			request_hash = EXCLUDED.request_hash,
			status_code  = EXCLUDED.status_code,
			resource_ids = EXCLUDED.resource_ids,
			created_at   = EXCLUDED.created_at,
			expires_at   = EXCLUDED.expires_at
	`, actorKind, spec.ActorID, spec.OpKind, key, spec.RequestHash, status, ids)
	if err != nil {
		return IdempotencyResult{}, fmt.Errorf("store idempotency key: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return IdempotencyResult{}, fmt.Errorf("commit idempotent tx: %w", err)
	}
	return IdempotencyResult{
		Replayed:    false,
		StatusCode:  status,
		ResourceIDs: ids,
	}, nil
}

// PruneExpiredIdempotencyKeys deletes idempotency records past their 24-hour TTL.
func (s *Store) PruneExpiredIdempotencyKeys(ctx context.Context) (int64, error) {
	tag, err := s.pool.Exec(ctx, `DELETE FROM idempotency_keys WHERE expires_at <= now()`)
	if err != nil {
		return 0, fmt.Errorf("prune idempotency keys: %w", err)
	}
	return tag.RowsAffected(), nil
}
