package store

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
)

const (
	SharedLineKeyPrefix     = "cmsl_"
	MaxSharedLines          = 40
	MaxSharedTitleRunes     = 120
	MaxSharedQuestionRunes  = 200
	MaxSharedChoiceRunes    = 60
	MinSharedChoices        = 2
	MaxSharedChoices        = 4
	MaxSharedAgainstRunes   = 160
	MaxSharedNotes          = 5
	MaxSharedNoteRunes      = 500
	MaxSharedTeamNameRunes  = 60
	SharedTrialReviewAfter  = 7 * 24 * time.Hour
	SharedTrialAutoEndAfter = 8 * 24 * time.Hour
	SharedNoLongerKeepFor   = 24 * time.Hour
	SharedCopyTodayWindow   = 24 * time.Hour
)

var (
	ErrSharedLineBadInput   = errors.New("invalid shared lines payload")
	ErrSharedKeyNotFound    = errors.New("shared-lines key not found")
	ErrSharedTrialEnded     = errors.New("this trial has ended")
	ErrSharedTrialNotReview = errors.New("trial review has not started yet")
	sharedRefRe             = regexp.MustCompile(`^[A-Za-z0-9_-]{16}$`)
)

// SharedLineQuestion is the contract v1 question object.
type SharedLineQuestion struct {
	Text    string   `json:"text"`
	Choices []string `json:"choices"`
	Against string   `json:"against"`
}

// SharedLineNote is the contract v1 note object (text only; no writer, no time).
type SharedLineNote struct {
	Text string `json:"text"`
}

// SharedLineInput is one line in the contract v1 payload.
type SharedLineInput struct {
	Ref      string              `json:"ref"`
	Title    string              `json:"title"`
	With     string              `json:"with"`
	State    string              `json:"state"`
	Waits    string              `json:"waits"`
	Question *SharedLineQuestion `json:"question"`
	Notes    []SharedLineNote    `json:"notes"`
}

// SharedLinesPayload is the contract v1 body for PUT /api/servers/{id}/shared-lines.
type SharedLinesPayload struct {
	V     *int              `json:"v"`
	Lines []SharedLineInput `json:"lines"`
}

// SharedLineKey is a server-scoped, team-scoped ingest key record (never carries the secret).
type SharedLineKey struct {
	ID         string     `json:"id"`
	ServerID   string     `json:"serverId"`
	TeamName   string     `json:"teamName"`
	KeyPrefix  string     `json:"keyPrefix"`
	CreatedBy  string     `json:"createdBy"`
	CreatedAt  time.Time  `json:"createdAt"`
	RevokedAt  *time.Time `json:"revokedAt,omitempty"`
	CopyAge    string     `json:"copyAge"` // "none" | "today" | "older"
}

// SharedLineView is one line returned to signed-in server members on the shared page.
// Never carries internal timestamps, writers, or counters.
type SharedLineView struct {
	Ref      string              `json:"ref"`
	TeamName string              `json:"teamName"`
	Title    string              `json:"title"`
	With     string              `json:"with"`
	State    string              `json:"state"`
	Waits    string              `json:"waits"`
	Question *SharedLineQuestion `json:"question"`
	Notes    []SharedLineNote    `json:"notes"`
}

// SharedPageView is the human-facing read model for "What we're building".
// Freshness is strictly coarse ("none" | "today" | "older") with no exact times.
type SharedPageView struct {
	ServerID   string           `json:"serverId"`
	CopyAge    string           `json:"copyAge"`    // "none" | "today" | "older"
	TrialState string           `json:"trialState"` // "not_started" | "active" | "review" | "kept" | "ended"
	MyVote     string           `json:"myVote,omitempty"`
	KeepCount  int              `json:"keepCount,omitempty"`
	Lines      []SharedLineView `json:"lines"`
}

func sharedLineErr(format string, args ...any) error {
	return fmt.Errorf("%w: "+format, append([]any{ErrSharedLineBadInput}, args...)...)
}

// ValidateSharedLinesPayload strictly parses and validates contract v1 JSON.
// Unknown fields, wrong version, missing required fields, overlong text, or
// excess items are all refused whole with a clear error message.
func ValidateSharedLinesPayload(raw []byte) (SharedLinesPayload, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var p SharedLinesPayload
	if err := dec.Decode(&p); err != nil {
		return SharedLinesPayload{}, sharedLineErr("invalid JSON (%v)", err)
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return SharedLinesPayload{}, sharedLineErr("unexpected trailing data after JSON body")
	}
	if p.V == nil || *p.V != 1 {
		return SharedLinesPayload{}, sharedLineErr("version v must be 1")
	}
	if p.Lines == nil {
		return SharedLinesPayload{}, sharedLineErr("lines array is required")
	}
	if len(p.Lines) > MaxSharedLines {
		return SharedLinesPayload{}, sharedLineErr("at most %d lines are allowed", MaxSharedLines)
	}

	seenRefs := make(map[string]bool, len(p.Lines))
	for i := range p.Lines {
		ln := &p.Lines[i]
		if !sharedRefRe.MatchString(ln.Ref) {
			return SharedLinesPayload{}, sharedLineErr("line %d: ref must be exactly 16 letters, digits, hyphens, or underscores", i)
		}
		if seenRefs[ln.Ref] {
			return SharedLinesPayload{}, sharedLineErr("line %d: duplicate ref %q", i, ln.Ref)
		}
		seenRefs[ln.Ref] = true

		titleTrim := strings.TrimSpace(ln.Title)
		titleLen := utf8.RuneCountInString(ln.Title)
		if titleTrim == "" || titleLen < 1 || titleLen > MaxSharedTitleRunes {
			return SharedLinesPayload{}, sharedLineErr("line %d: title must be 1 to %d characters", i, MaxSharedTitleRunes)
		}

		switch ln.With {
		case "us", "them", "both":
		default:
			return SharedLinesPayload{}, sharedLineErr("line %d: with must be us, them, or both", i)
		}

		switch ln.State {
		case "planned", "working", "waiting", "done", "no_longer_shared":
		default:
			return SharedLinesPayload{}, sharedLineErr("line %d: state must be planned, working, waiting, done, or no_longer_shared", i)
		}

		switch ln.Waits {
		case "nobody", "a_person", "the_other_team", "a_computer":
		default:
			return SharedLinesPayload{}, sharedLineErr("line %d: waits must be nobody, a_person, the_other_team, or a_computer", i)
		}

		if ln.Question != nil {
			q := ln.Question
			qTextLen := utf8.RuneCountInString(q.Text)
			if strings.TrimSpace(q.Text) == "" || qTextLen > MaxSharedQuestionRunes {
				return SharedLinesPayload{}, sharedLineErr("line %d: question.text must be 1 to %d characters", i, MaxSharedQuestionRunes)
			}
			if len(q.Choices) < MinSharedChoices || len(q.Choices) > MaxSharedChoices {
				return SharedLinesPayload{}, sharedLineErr("line %d: question.choices must have %d to %d options", i, MinSharedChoices, MaxSharedChoices)
			}
			for ci, ch := range q.Choices {
				cLen := utf8.RuneCountInString(ch)
				if strings.TrimSpace(ch) == "" || cLen > MaxSharedChoiceRunes {
					return SharedLinesPayload{}, sharedLineErr("line %d: question.choices[%d] must be 1 to %d characters", i, ci, MaxSharedChoiceRunes)
				}
			}
			aLen := utf8.RuneCountInString(q.Against)
			if strings.TrimSpace(q.Against) == "" || aLen > MaxSharedAgainstRunes {
				return SharedLinesPayload{}, sharedLineErr("line %d: question.against is required and must be 1 to %d characters", i, MaxSharedAgainstRunes)
			}
		}

		if ln.Notes == nil {
			return SharedLinesPayload{}, sharedLineErr("line %d: notes array is required", i)
		}
		if len(ln.Notes) > MaxSharedNotes {
			return SharedLinesPayload{}, sharedLineErr("line %d: at most %d notes are allowed", i, MaxSharedNotes)
		}
		for ni, n := range ln.Notes {
			nLen := utf8.RuneCountInString(n.Text)
			if strings.TrimSpace(n.Text) == "" || nLen > MaxSharedNoteRunes {
				return SharedLinesPayload{}, sharedLineErr("line %d: notes[%d].text must be 1 to %d characters", i, ni, MaxSharedNoteRunes)
			}
		}
	}
	return p, nil
}

func coarseCopyAge(lastSync *time.Time, now time.Time) string {
	if lastSync == nil || lastSync.IsZero() {
		return "none"
	}
	if now.Sub(*lastSync) < SharedCopyTodayWindow {
		return "today"
	}
	return "older"
}

func (s *Store) requireServerOwnerForShared(ctx context.Context, serverID, userID string) error {
	if !IsValidUUID(serverID) || !IsValidUUID(userID) {
		return ErrRoomNotFound
	}
	var role string
	err := s.pool.QueryRow(ctx, `
		SELECT role FROM server_members
		WHERE server_id = $1::uuid AND user_id = $2::uuid`, serverID, userID).Scan(&role)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrRoomNotFound
	}
	if err != nil {
		return err
	}
	if role != "owner" {
		return ErrRoomForbidden
	}
	return nil
}

// CreateSharedLineKey mints a single-purpose shared-lines key for one team on
// one server. Only the server owner may create it; the plaintext secret is
// returned once and stored only as a SHA-256 hash.
func (s *Store) CreateSharedLineKey(ctx context.Context, serverID, actorUserID, teamName string) (SharedLineKey, string, error) {
	if err := s.requireServerOwnerForShared(ctx, serverID, actorUserID); err != nil {
		return SharedLineKey{}, "", err
	}
	teamName = strings.TrimSpace(teamName)
	if teamName == "" || utf8.RuneCountInString(teamName) > MaxSharedTeamNameRunes {
		return SharedLineKey{}, "", sharedLineErr("teamName must be 1 to %d characters", MaxSharedTeamNameRunes)
	}
	buf := make([]byte, 24)
	if _, err := rand.Read(buf); err != nil {
		return SharedLineKey{}, "", fmt.Errorf("generate shared-lines key: %w", err)
	}
	rawSecret := SharedLineKeyPrefix + hex.EncodeToString(buf)
	prefix := rawSecret[:12]
	h := hashKey(rawSecret)

	var k SharedLineKey
	err := s.pool.QueryRow(ctx, `
		INSERT INTO shared_line_keys (server_id, team_name, key_hash, key_prefix, created_by)
		VALUES ($1::uuid, $2, $3, $4, $5::uuid)
		RETURNING id::text, server_id::text, team_name, key_prefix, created_by::text, created_at`,
		serverID, teamName, h, prefix, actorUserID,
	).Scan(&k.ID, &k.ServerID, &k.TeamName, &k.KeyPrefix, &k.CreatedBy, &k.CreatedAt)
	if err != nil {
		return SharedLineKey{}, "", fmt.Errorf("insert shared-lines key: %w", err)
	}
	k.CopyAge = "none"
	return k, rawSecret, nil
}

// ListSharedLineKeys returns active shared-lines keys for a server (owner only).
func (s *Store) ListSharedLineKeys(ctx context.Context, serverID, actorUserID string, now time.Time) ([]SharedLineKey, error) {
	if err := s.requireServerOwnerForShared(ctx, serverID, actorUserID); err != nil {
		return nil, err
	}
	rows, err := s.pool.Query(ctx, `
		SELECT id::text, server_id::text, team_name, key_prefix, created_by::text, created_at, last_sync_at
		FROM shared_line_keys
		WHERE server_id = $1::uuid AND revoked_at IS NULL
		ORDER BY created_at DESC`, serverID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]SharedLineKey, 0)
	for rows.Next() {
		var k SharedLineKey
		var lastSync *time.Time
		if err := rows.Scan(&k.ID, &k.ServerID, &k.TeamName, &k.KeyPrefix, &k.CreatedBy, &k.CreatedAt, &lastSync); err != nil {
			return nil, err
		}
		k.CopyAge = coarseCopyAge(lastSync, now)
		out = append(out, k)
	}
	return out, rows.Err()
}

// RevokeSharedLineKey revokes one shared-lines key and deletes its lines in the
// same transaction. Server owner only.
func (s *Store) RevokeSharedLineKey(ctx context.Context, serverID, actorUserID, keyID string) error {
	if err := s.requireServerOwnerForShared(ctx, serverID, actorUserID); err != nil {
		return err
	}
	if !IsValidUUID(keyID) {
		return ErrSharedKeyNotFound
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	tag, err := tx.Exec(ctx, `
		UPDATE shared_line_keys
		SET revoked_at = now()
		WHERE id = $1::uuid AND server_id = $2::uuid AND revoked_at IS NULL`, keyID, serverID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrSharedKeyNotFound
	}
	if _, err := tx.Exec(ctx, `DELETE FROM shared_lines WHERE key_id = $1::uuid`, keyID); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM shared_line_retired WHERE key_id = $1::uuid`, keyID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// ValidateSharedLineKey looks up an active (non-revoked) shared-lines key by
// its raw bearer token.
func (s *Store) ValidateSharedLineKey(ctx context.Context, raw string) (SharedLineKey, bool, error) {
	raw = strings.TrimSpace(raw)
	if !strings.HasPrefix(raw, SharedLineKeyPrefix) {
		return SharedLineKey{}, false, nil
	}
	h := hashKey(raw)
	var k SharedLineKey
	err := s.pool.QueryRow(ctx, `
		SELECT id::text, server_id::text, team_name, key_prefix, created_by::text, created_at
		FROM shared_line_keys
		WHERE key_hash = $1 AND revoked_at IS NULL`, h,
	).Scan(&k.ID, &k.ServerID, &k.TeamName, &k.KeyPrefix, &k.CreatedBy, &k.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return SharedLineKey{}, false, nil
	}
	if err != nil {
		return SharedLineKey{}, false, err
	}
	return k, true, nil
}

// ReplaceSharedLines atomically replaces one team key's stored lines on its
// server. If the server's 7-day trial has ended, returns ErrSharedTrialEnded
// without storing new lines.
func (s *Store) ReplaceSharedLines(ctx context.Context, key SharedLineKey, payload SharedLinesPayload, now time.Time) (int, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// Confirm the key is still active under lock.
	var active bool
	if err := tx.QueryRow(ctx, `
		SELECT revoked_at IS NULL
		FROM shared_line_keys
		WHERE id = $1::uuid AND server_id = $2::uuid
		FOR UPDATE`, key.ID, key.ServerID).Scan(&active); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return 0, ErrSharedKeyNotFound
		}
		return 0, err
	}
	if !active {
		return 0, ErrSharedKeyNotFound
	}

	// Check trial status; once ended, lines stay deleted and new pushes do not reopen it.
	var startedAt time.Time
	var endedAt *time.Time
	err = tx.QueryRow(ctx, `
		SELECT started_at, ended_at
		FROM shared_line_trials
		WHERE server_id = $1::uuid
		FOR UPDATE`, key.ServerID).Scan(&startedAt, &endedAt)
	hasTrial := err == nil
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return 0, err
	}
	if hasTrial && endedAt != nil {
		return 0, ErrSharedTrialEnded
	}
	if !hasTrial && len(payload.Lines) > 0 {
		if _, err := tx.Exec(ctx, `
			INSERT INTO shared_line_trials (server_id, started_at)
			VALUES ($1::uuid, $2)
			ON CONFLICT (server_id) DO NOTHING`, key.ServerID, now); err != nil {
			return 0, err
		}
	}

	// Preserve first_seen_at for no_longer_shared refs even after 24h deletion
	// so late resends cannot resurrect a line past its one-day window.
	prevNoLonger := map[string]time.Time{}
	prevRows, err := tx.Query(ctx, `
		SELECT ref, first_seen_at
		FROM shared_line_retired
		WHERE key_id = $1::uuid`, key.ID)
	if err != nil {
		return 0, err
	}
	for prevRows.Next() {
		var ref string
		var since time.Time
		if err := prevRows.Scan(&ref, &since); err != nil {
			prevRows.Close()
			return 0, err
		}
		prevNoLonger[ref] = since
	}
	if err := prevRows.Err(); err != nil {
		prevRows.Close()
		return 0, err
	}
	prevRows.Close()

	if _, err := tx.Exec(ctx, `DELETE FROM shared_lines WHERE key_id = $1::uuid`, key.ID); err != nil {
		return 0, err
	}

	stored := 0
	for _, ln := range payload.Lines {
		var noLongerSince *time.Time
		if ln.State == "no_longer_shared" {
			if prev, ok := prevNoLonger[ln.Ref]; ok {
				if now.Sub(prev) >= SharedNoLongerKeepFor {
					continue // already expired past 1 day; omit
				}
				t := prev
				noLongerSince = &t
			} else {
				t := now
				noLongerSince = &t
				if _, err := tx.Exec(ctx, `
					INSERT INTO shared_line_retired (key_id, ref, first_seen_at)
					VALUES ($1::uuid, $2, $3)
					ON CONFLICT (key_id, ref) DO NOTHING`, key.ID, ln.Ref, now); err != nil {
					return 0, err
				}
			}
		} else if _, wasRetired := prevNoLonger[ln.Ref]; wasRetired {
			// If explicitly re-shared later, clear the old retirement timestamp.
			if _, err := tx.Exec(ctx, `
				DELETE FROM shared_line_retired
				WHERE key_id = $1::uuid AND ref = $2`, key.ID, ln.Ref); err != nil {
				return 0, err
			}
		}
		var qRaw []byte
		if ln.Question != nil {
			qRaw, err = json.Marshal(ln.Question)
			if err != nil {
				return 0, err
			}
		}
		notesSlice := ln.Notes
		if notesSlice == nil {
			notesSlice = []SharedLineNote{}
		}
		nRaw, err := json.Marshal(notesSlice)
		if err != nil {
			return 0, err
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO shared_lines (server_id, key_id, ref, title, with_who, state, waits, question, notes, no_longer_shared_since, updated_at)
			VALUES ($1::uuid, $2::uuid, $3, $4, $5, $6, $7, $8, $9, $10, $11)`,
			key.ServerID, key.ID, ln.Ref, ln.Title, ln.With, ln.State, ln.Waits, qRaw, nRaw, noLongerSince, now); err != nil {
			return 0, err
		}
		stored++
	}

	if _, err := tx.Exec(ctx, `UPDATE shared_line_keys SET last_sync_at = $2 WHERE id = $1::uuid`, key.ID, now); err != nil {
		return 0, err
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, err
	}
	return stored, nil
}

func sharedLineSortRank(ln SharedLineView) int {
	if ln.State == "no_longer_shared" {
		return 5
	}
	if ln.State == "done" {
		return 4
	}
	if ln.Waits == "a_person" {
		return 0
	}
	if ln.State == "waiting" {
		return 1
	}
	if ln.State == "working" {
		return 2
	}
	return 3 // planned
}

// GetSharedPage loads "What we're building" for a signed-in server member.
// Non-members get ErrRoomNotFound (404). Evaluates the 7-day trial rule and
// 1-day expiry of no_longer_shared lines against now.
func (s *Store) GetSharedPage(ctx context.Context, serverID, userID string, now time.Time) (SharedPageView, error) {
	if !IsValidUUID(serverID) || !IsValidUUID(userID) {
		return SharedPageView{}, ErrRoomNotFound
	}
	var isMember bool
	if err := s.pool.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM server_members WHERE server_id = $1::uuid AND user_id = $2::uuid
		)`, serverID, userID).Scan(&isMember); err != nil {
		return SharedPageView{}, err
	}
	if !isMember {
		return SharedPageView{}, ErrRoomNotFound
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return SharedPageView{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	view, err := s.buildSharedPageTx(ctx, tx, serverID, userID, now)
	if err != nil {
		return SharedPageView{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return SharedPageView{}, err
	}
	return view, nil
}

func (s *Store) buildSharedPageTx(ctx context.Context, tx pgx.Tx, serverID, userID string, now time.Time) (SharedPageView, error) {
	view := SharedPageView{
		ServerID:   serverID,
		CopyAge:    "none",
		TrialState: "not_started",
		Lines:      []SharedLineView{},
	}

	var startedAt time.Time
	var endedAt *time.Time
	err := tx.QueryRow(ctx, `
		SELECT started_at, ended_at
		FROM shared_line_trials
		WHERE server_id = $1::uuid
		FOR UPDATE`, serverID).Scan(&startedAt, &endedAt)
	hasTrial := err == nil
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return SharedPageView{}, err
	}

	if hasTrial {
		if endedAt != nil {
			view.TrialState = "ended"
			_, _ = tx.Exec(ctx, `DELETE FROM shared_lines WHERE server_id = $1::uuid`, serverID)
			_, _ = tx.Exec(ctx, `DELETE FROM shared_line_retired WHERE key_id IN (SELECT id FROM shared_line_keys WHERE server_id = $1::uuid)`, serverID)
			return view, nil
		}

		// Load votes cast by current server members.
		vRows, verr := tx.Query(ctx, `
			SELECT v.user_id::text, v.choice
			FROM shared_line_trial_votes v
			JOIN server_members sm ON sm.server_id = v.server_id AND sm.user_id = v.user_id
			WHERE v.server_id = $1::uuid`, serverID)
		if verr != nil {
			return SharedPageView{}, verr
		}
		keepCount := 0
		letGoCount := 0
		myVote := ""
		for vRows.Next() {
			var uid, choice string
			if err := vRows.Scan(&uid, &choice); err != nil {
				vRows.Close()
				return SharedPageView{}, err
			}
			if uid == userID {
				myVote = choice
			}
			if choice == "keep" {
				keepCount++
			} else if choice == "let_go" {
				letGoCount++
			}
		}
		if err := vRows.Err(); err != nil {
			vRows.Close()
			return SharedPageView{}, err
		}
		vRows.Close()

		elapsed := now.Sub(startedAt)
		if letGoCount > 0 || (elapsed >= SharedTrialAutoEndAfter && keepCount < 2) {
			if _, err := tx.Exec(ctx, `UPDATE shared_line_trials SET ended_at = $2 WHERE server_id = $1::uuid`, serverID, now); err != nil {
				return SharedPageView{}, err
			}
			if _, err := tx.Exec(ctx, `DELETE FROM shared_lines WHERE server_id = $1::uuid`, serverID); err != nil {
				return SharedPageView{}, err
			}
			if _, err := tx.Exec(ctx, `DELETE FROM shared_line_retired WHERE key_id IN (SELECT id FROM shared_line_keys WHERE server_id = $1::uuid)`, serverID); err != nil {
				return SharedPageView{}, err
			}
			view.TrialState = "ended"
			return view, nil
		}
		if elapsed >= SharedTrialReviewAfter {
			if keepCount >= 2 {
				view.TrialState = "kept"
			} else {
				view.TrialState = "review"
				view.MyVote = myVote
				view.KeepCount = keepCount
			}
		} else {
			view.TrialState = "active"
		}
	}

	// Expire any no_longer_shared lines older than 24 hours.
	cutoff := now.Add(-SharedNoLongerKeepFor)
	if _, err := tx.Exec(ctx, `
		DELETE FROM shared_lines
		WHERE server_id = $1::uuid
		  AND state = 'no_longer_shared'
		  AND no_longer_shared_since IS NOT NULL
		  AND no_longer_shared_since <= $2`, serverID, cutoff); err != nil {
		return SharedPageView{}, err
	}

	var latestSync *time.Time
	if err := tx.QueryRow(ctx, `
		SELECT MAX(last_sync_at)
		FROM shared_line_keys
		WHERE server_id = $1::uuid AND revoked_at IS NULL`, serverID).Scan(&latestSync); err != nil {
		return SharedPageView{}, err
	}
	view.CopyAge = coarseCopyAge(latestSync, now)

	rows, err := tx.Query(ctx, `
		SELECT l.ref, k.team_name, l.title, l.with_who, l.state, l.waits, l.question, l.notes
		FROM shared_lines l
		JOIN shared_line_keys k ON k.id = l.key_id
		WHERE l.server_id = $1::uuid
		  AND k.revoked_at IS NULL`, serverID)
	if err != nil {
		return SharedPageView{}, err
	}
	defer rows.Close()

	lines := make([]SharedLineView, 0)
	for rows.Next() {
		var ln SharedLineView
		var qRaw, nRaw []byte
		if err := rows.Scan(&ln.Ref, &ln.TeamName, &ln.Title, &ln.With, &ln.State, &ln.Waits, &qRaw, &nRaw); err != nil {
			return SharedPageView{}, err
		}
		if len(qRaw) > 0 && string(qRaw) != "null" {
			var q SharedLineQuestion
			if err := json.Unmarshal(qRaw, &q); err == nil {
				ln.Question = &q
			}
		}
		ln.Notes = []SharedLineNote{}
		if len(nRaw) > 0 {
			_ = json.Unmarshal(nRaw, &ln.Notes)
		}
		lines = append(lines, ln)
	}
	if err := rows.Err(); err != nil {
		return SharedPageView{}, err
	}

	sort.SliceStable(lines, func(i, j int) bool {
		ri, rj := sharedLineSortRank(lines[i]), sharedLineSortRank(lines[j])
		if ri != rj {
			return ri < rj
		}
		return lines[i].Ref < lines[j].Ref
	})
	view.Lines = lines
	return view, nil
}

// VoteSharedLineTrial records a server member's "keep" or "let_go" choice after
// the 7-day trial period. Choosing "let_go" ends the trial and deletes all
// shared lines on that server immediately.
func (s *Store) VoteSharedLineTrial(ctx context.Context, serverID, userID, choice string, now time.Time) (SharedPageView, error) {
	if choice != "keep" && choice != "let_go" {
		return SharedPageView{}, sharedLineErr("choice must be keep or let_go")
	}
	if !IsValidUUID(serverID) || !IsValidUUID(userID) {
		return SharedPageView{}, ErrRoomNotFound
	}
	var isMember bool
	if err := s.pool.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM server_members WHERE server_id = $1::uuid AND user_id = $2::uuid
		)`, serverID, userID).Scan(&isMember); err != nil {
		return SharedPageView{}, err
	}
	if !isMember {
		return SharedPageView{}, ErrRoomNotFound
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return SharedPageView{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var startedAt time.Time
	var endedAt *time.Time
	err = tx.QueryRow(ctx, `
		SELECT started_at, ended_at
		FROM shared_line_trials
		WHERE server_id = $1::uuid
		FOR UPDATE`, serverID).Scan(&startedAt, &endedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return SharedPageView{}, ErrSharedTrialNotReview
	}
	if err != nil {
		return SharedPageView{}, err
	}
	if endedAt != nil {
		return SharedPageView{}, ErrSharedTrialEnded
	}
	if now.Sub(startedAt) < SharedTrialReviewAfter {
		return SharedPageView{}, ErrSharedTrialNotReview
	}

	if _, err := tx.Exec(ctx, `
		INSERT INTO shared_line_trial_votes (server_id, user_id, choice, voted_at)
		VALUES ($1::uuid, $2::uuid, $3, $4)
		ON CONFLICT (server_id, user_id)
		DO UPDATE SET choice = EXCLUDED.choice, voted_at = EXCLUDED.voted_at`,
		serverID, userID, choice, now); err != nil {
		return SharedPageView{}, err
	}

	view, err := s.buildSharedPageTx(ctx, tx, serverID, userID, now)
	if err != nil {
		return SharedPageView{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return SharedPageView{}, err
	}
	return view, nil
}
