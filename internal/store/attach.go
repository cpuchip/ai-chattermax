package store

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/netip"
	"strings"
	"time"
	"unicode"

	"github.com/jackc/pgx/v5"
)

const (
	// Crockford base32 without lookalikes (no 0/O/1/I/L). 30^8 ~= 6.56e11 (~39 bits).
	attachCodeAlphabet = "23456789ABCDEFGHJKMNPQRSTVWXYZ"
	attachCodeLen      = 8
	attachTTL          = 10 * time.Minute
	attachMaxOpenPerIP = 5
	attachMaxOpenTotal = 100
	attachWrongTapCap  = 3
	attachWrongTapWin  = time.Hour
)

var (
	ErrAttachNotFound       = errors.New("attach request not found or expired")
	ErrAttachTooManyOpen    = errors.New("too many open attach requests")
	ErrAttachLockedOut      = errors.New("too many wrong number taps; wait an hour before trying again")
	ErrAttachWrongNumber    = errors.New("wrong verification number")
	ErrAttachForbidden      = errors.New("no access to selected server or channel")
	ErrAttachAlreadyClaimed = errors.New("attach request already claimed")
	ErrAttachNotApproved    = errors.New("attach request is not approved or has expired")
	ErrAttachAccessLost     = errors.New("approver no longer has access to the selected server or channels")
	ErrAttachInvalid        = errors.New("invalid attach request parameters")
)

type CreateAttachInput struct {
	AgentKind   string
	DeviceName  string
	RequesterIP string
}

type CreatedAttachRequest struct {
	ID            string    `json:"id"`
	ShortCode     string    `json:"shortCode"`
	FormattedCode string    `json:"formattedCode"`
	PollSecret    string    `json:"pollSecret"`
	VerifyNumber  int       `json:"verifyNumber"`
	Choices       []int     `json:"choices"`
	ExpiresAt     time.Time `json:"expiresAt"`
}

// AttachLookup holds the browser-safe fields returned after code lookup.
// It intentionally omits VerifyNumber so the correct choice is never disclosed.
type AttachLookup struct {
	ID          string    `json:"requestId"`
	AgentKind   string    `json:"agentKind"`
	DeviceName  string    `json:"deviceName"`
	RequesterIP string    `json:"-"`
	Choices     []int     `json:"choices"`
	CreatedAt   time.Time `json:"createdAt"`
	ExpiresAt   time.Time `json:"expiresAt"`
}

type ApproveAttachInput struct {
	RequestID    string
	UserID       string
	ServerID     string
	PersonaName  string
	RoomIDs      []string
	RoomGrants   map[string]RoomGrantOptions
	TappedNumber int
	NoneOfThese  bool
}

type ApprovedAttachResult struct {
	RequestID   string    `json:"requestId"`
	Status      string    `json:"status"`
	PersonaName string    `json:"personaName"`
	PersonaSlug string    `json:"personaSlug"`
	RoomIDs     []string  `json:"roomIds"`
	ApprovedAt  time.Time `json:"approvedAt"`
}

type AttachPollRoom struct {
	ID   string `json:"id"`
	Slug string `json:"slug"`
	Name string `json:"name"`
}

type AttachPollResult struct {
	Status       string           `json:"status"`
	ApproverName string           `json:"approverName,omitempty"`
	ServerName   string           `json:"serverName,omitempty"`
	PersonaName  string           `json:"personaName,omitempty"`
	PersonaSlug  string           `json:"personaSlug,omitempty"`
	Rooms        []AttachPollRoom `json:"rooms,omitempty"`
	ExpiresAt    time.Time        `json:"expiresAt"`
}

type ClaimAttachResult struct {
	Key     string           `json:"key"`
	Persona Persona          `json:"persona"`
	Rooms   []AttachPollRoom `json:"rooms"`
}

type AttachApproverStatus struct {
	RequestID        string     `json:"requestId"`
	Status           string     `json:"status"`
	PersonaName      string     `json:"personaName"`
	PersonaSlug      string     `json:"personaSlug"`
	CreatedPersonaID string     `json:"createdPersonaId,omitempty"`
	RoomIDs          []string   `json:"roomIds"`
	ApprovedAt       *time.Time `json:"approvedAt,omitempty"`
	ClaimedAt        *time.Time `json:"claimedAt,omitempty"`
	ExpiresAt        time.Time  `json:"expiresAt"`
}

// NormalizeAttachShortCode strips spaces and hyphens and uppercases the code.
func NormalizeAttachShortCode(raw string) string {
	var b strings.Builder
	for _, r := range strings.ToUpper(strings.TrimSpace(raw)) {
		if r == '-' || r == ' ' || r == '\t' {
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

// FormatAttachShortCode inserts a single hyphen for readability (XXXX-XXXX).
func FormatAttachShortCode(code string) string {
	norm := NormalizeAttachShortCode(code)
	if len(norm) == 8 {
		return norm[:4] + "-" + norm[4:]
	}
	return norm
}

func randomAttachShortCode() (string, error) {
	max := big.NewInt(int64(len(attachCodeAlphabet)))
	out := make([]byte, attachCodeLen)
	for i := 0; i < attachCodeLen; i++ {
		n, err := rand.Int(rand.Reader, max)
		if err != nil {
			return "", err
		}
		out[i] = attachCodeAlphabet[n.Int64()]
	}
	return string(out), nil
}

func randomTwoDigit() (int, error) {
	n, err := rand.Int(rand.Reader, big.NewInt(90))
	if err != nil {
		return 0, err
	}
	return 10 + int(n.Int64()), nil
}

func randomVerifyAndChoices() (int, []int, error) {
	verify, err := randomTwoDigit()
	if err != nil {
		return 0, nil, err
	}
	choices := []int{verify}
	for len(choices) < 3 {
		d, err := randomTwoDigit()
		if err != nil {
			return 0, nil, err
		}
		dup := false
		for _, c := range choices {
			if c == d {
				dup = true
				break
			}
		}
		if !dup {
			choices = append(choices, d)
		}
	}
	// Crypto Fisher-Yates shuffle.
	for i := len(choices) - 1; i > 0; i-- {
		jBig, err := rand.Int(rand.Reader, big.NewInt(int64(i+1)))
		if err != nil {
			return 0, nil, err
		}
		j := int(jBig.Int64())
		choices[i], choices[j] = choices[j], choices[i]
	}
	return verify, choices, nil
}

func sanitizeAttachText(raw string, maxRunes int) string {
	var b strings.Builder
	count := 0
	for _, r := range strings.TrimSpace(raw) {
		if r < 0x20 || r == 0x7f || unicode.IsControl(r) {
			continue
		}
		b.WriteRune(r)
		count++
		if count >= maxRunes {
			break
		}
	}
	return strings.TrimSpace(b.String())
}

func slugifyPersonaName(name string) string {
	var b strings.Builder
	lastDash := false
	for _, r := range strings.ToLower(strings.TrimSpace(name)) {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9'):
			b.WriteRune(r)
			lastDash = false
		default:
			if !lastDash && b.Len() > 0 {
				b.WriteByte('-')
				lastDash = true
			}
		}
		if b.Len() >= 48 {
			break
		}
	}
	slug := strings.Trim(b.String(), "-")
	if slug == "" {
		slug = "agent"
	}
	return slug
}

func resolveUniquePersonaSlugTx(ctx context.Context, tx pgx.Tx, serverID, baseSlug string) (string, error) {
	base := slugifyPersonaName(baseSlug)
	for n := 1; n <= 500; n++ {
		cand := base
		if n > 1 {
			cand = fmt.Sprintf("%s-%d", base, n)
		}
		var exists bool
		err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM personas WHERE server_id = $1 AND slug = $2)`, serverID, cand).Scan(&exists)
		if err != nil {
			return "", err
		}
		if !exists {
			return cand, nil
		}
	}
	tok, err := randomToken(4)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%s-%s", base, tok), nil
}

func dedupeNonEmptyStrings(in []string) []string {
	seen := make(map[string]bool, len(in))
	out := make([]string, 0, len(in))
	for _, s := range in {
		s = strings.TrimSpace(s)
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	return out
}

// CreateAttachRequest starts a short-lived one-button attach flow and stores
// only hashes of the short code and poll secret, plus the fixed 3 number choices.
func (s *Store) CreateAttachRequest(ctx context.Context, in CreateAttachInput) (CreatedAttachRequest, error) {
	kind := strings.ToLower(strings.TrimSpace(in.AgentKind))
	if kind == "" {
		kind = "claude"
	}
	if kind != "claude" && kind != "agy" {
		return CreatedAttachRequest{}, fmt.Errorf("%w: unsupported agent kind", ErrAttachInvalid)
	}
	deviceName := sanitizeAttachText(in.DeviceName, 80)
	if deviceName == "" {
		deviceName = "This computer"
	}
	reqIP := strings.TrimSpace(in.RequesterIP)

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return CreatedAttachRequest{}, fmt.Errorf("begin attach start tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// Best-effort cleanup of old expired rows so the table stays small.
	_, _ = tx.Exec(ctx, `DELETE FROM attach_requests WHERE expires_at < now() - interval '24 hours'`)

	var globalOpen int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM attach_requests WHERE status = 'pending' AND expires_at > now()`).Scan(&globalOpen); err != nil {
		return CreatedAttachRequest{}, fmt.Errorf("count global open attach: %w", err)
	}
	if globalOpen >= attachMaxOpenTotal {
		return CreatedAttachRequest{}, ErrAttachTooManyOpen
	}
	if reqIP != "" {
		var ipOpen int
		if addr, perr := netip.ParseAddr(reqIP); perr == nil && addr.Unmap().Is6() {
			pfx := netip.PrefixFrom(addr.Unmap(), 64).Masked().String()
			if err := tx.QueryRow(ctx, `
				SELECT count(*) FROM attach_requests
				WHERE status = 'pending' AND expires_at > now()
				  AND requester_ip <> ''
				  AND requester_ip::inet <<= $1::cidr`, pfx).Scan(&ipOpen); err != nil {
				return CreatedAttachRequest{}, fmt.Errorf("count ipv6 /64 open attach: %w", err)
			}
		} else {
			if err := tx.QueryRow(ctx, `SELECT count(*) FROM attach_requests WHERE status = 'pending' AND expires_at > now() AND requester_ip = $1`, reqIP).Scan(&ipOpen); err != nil {
				return CreatedAttachRequest{}, fmt.Errorf("count ip open attach: %w", err)
			}
		}
		if ipOpen >= attachMaxOpenPerIP {
			return CreatedAttachRequest{}, ErrAttachTooManyOpen
		}
	}

	shortCode, err := randomAttachShortCode()
	if err != nil {
		return CreatedAttachRequest{}, err
	}
	pollTok, err := randomToken(32)
	if err != nil {
		return CreatedAttachRequest{}, err
	}
	pollSecret := "cmp_" + pollTok
	verifyNum, choices, err := randomVerifyAndChoices()
	if err != nil {
		return CreatedAttachRequest{}, err
	}
	choices16 := make([]int16, len(choices))
	for i, c := range choices {
		choices16[i] = int16(c)
	}
	expiresAt := time.Now().UTC().Add(attachTTL)

	var id string
	err = tx.QueryRow(ctx, `
		INSERT INTO attach_requests (short_code_hash, poll_secret_hash, agent_kind, device_name, requester_ip, verify_number, choices, expires_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
		RETURNING id::text`,
		hashKey(shortCode), hashKey(pollSecret), kind, deviceName, reqIP, int16(verifyNum), choices16, expiresAt,
	).Scan(&id)
	if err != nil {
		return CreatedAttachRequest{}, fmt.Errorf("insert attach request: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return CreatedAttachRequest{}, fmt.Errorf("commit attach start: %w", err)
	}

	return CreatedAttachRequest{
		ID:            id,
		ShortCode:     shortCode,
		FormattedCode: FormatAttachShortCode(shortCode),
		PollSecret:    pollSecret,
		VerifyNumber:  verifyNum,
		Choices:       choices,
		ExpiresAt:     expiresAt,
	}, nil
}

// LookupAttachRequest atomically binds a pending, unexpired short code to the
// first signed-in account that opens it and returns the browser-safe details.
// Any other account, or any unknown, expired, burned, approved, claimed, or
// cancelled code, returns ErrAttachNotFound identically and disturbs nothing.
func (s *Store) LookupAttachRequest(ctx context.Context, rawShortCode, userID string) (AttachLookup, error) {
	norm := NormalizeAttachShortCode(rawShortCode)
	if len(norm) != attachCodeLen || !isValidUUID(userID) {
		return AttachLookup{}, ErrAttachNotFound
	}
	var (
		out       AttachLookup
		choices16 []int16
	)
	err := s.pool.QueryRow(ctx, `
		UPDATE attach_requests
		SET opened_by_user_id = COALESCE(opened_by_user_id, $2::uuid)
		WHERE short_code_hash = $1
		  AND status = 'pending'
		  AND expires_at > now()
		  AND (opened_by_user_id IS NULL OR opened_by_user_id = $2::uuid)
		RETURNING id::text, agent_kind, device_name, requester_ip, choices, created_at, expires_at`,
		hashKey(norm), userID,
	).Scan(&out.ID, &out.AgentKind, &out.DeviceName, &out.RequesterIP, &choices16, &out.CreatedAt, &out.ExpiresAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return AttachLookup{}, ErrAttachNotFound
	}
	if err != nil {
		return AttachLookup{}, fmt.Errorf("lookup attach request: %w", err)
	}
	out.Choices = make([]int, len(choices16))
	for i, c := range choices16 {
		out.Choices[i] = int(c)
	}
	return out, nil
}

func checkUserRoomsAccessTx(ctx context.Context, tx pgx.Tx, userID, serverID string, roomIDs []string) error {
	var role string
	err := tx.QueryRow(ctx, `SELECT role FROM server_members WHERE server_id = $1 AND user_id = $2`, serverID, userID).Scan(&role)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrAttachForbidden
	}
	if err != nil {
		return err
	}
	isAdmin := role == "owner" || role == "admin"
	for _, rid := range roomIDs {
		var ok bool
		err := tx.QueryRow(ctx, `
			SELECT EXISTS (
				SELECT 1 FROM rooms r
				WHERE r.id = $1 AND r.server_id = $2
				  AND (r.visibility = 'public'
				       OR ($4 AND EXISTS (SELECT 1 FROM room_members rm WHERE rm.room_id = r.id AND rm.user_id = $3)))
			)`, rid, serverID, userID, isAdmin).Scan(&ok)
		if err != nil {
			return err
		}
		if !ok {
			return ErrAttachForbidden
		}
	}
	return nil
}

// ApproveAttachRequest verifies the tapped number, enforces the 3-wrong-taps/1h
// lockout, verifies server and channel access, resolves slug collisions, and
// marks the request approved WITHOUT creating a persona or minting a key yet.
func (s *Store) ApproveAttachRequest(ctx context.Context, in ApproveAttachInput) (ApprovedAttachResult, error) {
	if !isValidUUID(in.RequestID) {
		return ApprovedAttachResult{}, ErrAttachNotFound
	}
	if !isValidUUID(in.UserID) {
		return ApprovedAttachResult{}, ErrAttachInvalid
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return ApprovedAttachResult{}, fmt.Errorf("begin approve tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// Lockout check: 3 wrong taps in the past hour blocks approving for an hour.
	var wrongCount int
	if err := tx.QueryRow(ctx, `
		SELECT count(*) FROM attach_wrong_taps
		WHERE user_id = $1 AND created_at > now() - $2::interval`,
		in.UserID, fmt.Sprintf("%d seconds", int(attachWrongTapWin.Seconds())),
	).Scan(&wrongCount); err != nil {
		return ApprovedAttachResult{}, fmt.Errorf("count wrong taps: %w", err)
	}
	if wrongCount >= attachWrongTapCap {
		return ApprovedAttachResult{}, ErrAttachLockedOut
	}

	var (
		status         string
		verifyNumber   int16
		expiresAt      time.Time
		openedByUserID *string
	)
	err = tx.QueryRow(ctx, `
		SELECT status, verify_number, expires_at, opened_by_user_id::text
		FROM attach_requests
		WHERE id = $1
		FOR UPDATE`, in.RequestID,
	).Scan(&status, &verifyNumber, &expiresAt, &openedByUserID)
	if errors.Is(err, pgx.ErrNoRows) {
		return ApprovedAttachResult{}, ErrAttachNotFound
	}
	if err != nil {
		return ApprovedAttachResult{}, fmt.Errorf("lock attach request: %w", err)
	}
	if status != "pending" || !expiresAt.After(time.Now()) {
		return ApprovedAttachResult{}, ErrAttachNotFound
	}
	// Only the first account that opened the code may approve or burn it;
	// every other account gets the ordinary 404 and disturbs nothing.
	if openedByUserID == nil || *openedByUserID != in.UserID {
		return ApprovedAttachResult{}, ErrAttachNotFound
	}

	// Wrong number or "None of these": stop immediately and record the wrong tap.
	// Use 'cancelled' for "None of these" and 'burned' for a wrong number so the
	// polling terminal prints the matching plain-English sentence without a schema change.
	if in.NoneOfThese || in.TappedNumber != int(verifyNumber) {
		nextStatus := "burned"
		if in.NoneOfThese {
			nextStatus = "cancelled"
		}
		if _, err := tx.Exec(ctx, `UPDATE attach_requests SET status = $2 WHERE id = $1`, in.RequestID, nextStatus); err != nil {
			return ApprovedAttachResult{}, fmt.Errorf("burn attach request: %w", err)
		}
		if _, err := tx.Exec(ctx, `INSERT INTO attach_wrong_taps (user_id, request_id) VALUES ($1, $2)`, in.UserID, in.RequestID); err != nil {
			return ApprovedAttachResult{}, fmt.Errorf("record wrong tap: %w", err)
		}
		if err := tx.Commit(ctx); err != nil {
			return ApprovedAttachResult{}, fmt.Errorf("commit burn: %w", err)
		}
		return ApprovedAttachResult{}, ErrAttachWrongNumber
	}

	personaName := sanitizeAttachText(in.PersonaName, 64)
	if personaName == "" {
		return ApprovedAttachResult{}, fmt.Errorf("%w: agent name is required", ErrAttachInvalid)
	}
	roomIDs := dedupeNonEmptyStrings(in.RoomIDs)
	if len(roomIDs) == 0 || len(roomIDs) > 50 {
		return ApprovedAttachResult{}, fmt.Errorf("%w: pick at least one channel", ErrAttachInvalid)
	}
	if !isValidUUID(in.ServerID) {
		return ApprovedAttachResult{}, fmt.Errorf("%w: invalid server id", ErrAttachInvalid)
	}
	for _, rid := range roomIDs {
		if !isValidUUID(rid) {
			return ApprovedAttachResult{}, fmt.Errorf("%w: invalid channel id", ErrAttachInvalid)
		}
	}

	if err := checkUserRoomsAccessTx(ctx, tx, in.UserID, in.ServerID, roomIDs); err != nil {
		return ApprovedAttachResult{}, err
	}

	slug, err := resolveUniquePersonaSlugTx(ctx, tx, in.ServerID, personaName)
	if err != nil {
		return ApprovedAttachResult{}, fmt.Errorf("resolve persona slug: %w", err)
	}

	cleanGrants := map[string]RoomGrantOptions{}
	for rid, opt := range in.RoomGrants {
		if !isValidUUID(rid) {
			continue
		}
		if opt.WriteMode != nil && !IsValidWriteMode(*opt.WriteMode) {
			return ApprovedAttachResult{}, fmt.Errorf("%w: invalid writeMode for room", ErrAttachInvalid)
		}
		if opt.RespondPolicy != nil && !IsValidRespondPolicy(*opt.RespondPolicy) {
			return ApprovedAttachResult{}, fmt.Errorf("%w: invalid respondPolicy for room", ErrAttachInvalid)
		}
		cleanGrants[rid] = opt
	}
	grantsJSON, err := json.Marshal(cleanGrants)
	if err != nil {
		return ApprovedAttachResult{}, fmt.Errorf("marshal room grants: %w", err)
	}

	var approvedAt time.Time
	err = tx.QueryRow(ctx, `
		UPDATE attach_requests
		SET status = 'approved',
		    approver_user_id = $2,
		    server_id = $3,
		    persona_name = $4,
		    persona_slug = $5,
		    room_ids = $6::uuid[],
		    room_grants = $7::jsonb,
		    approved_at = now()
		WHERE id = $1 AND status = 'pending' AND expires_at > now()
		RETURNING approved_at`,
		in.RequestID, in.UserID, in.ServerID, personaName, slug, roomIDs, grantsJSON,
	).Scan(&approvedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return ApprovedAttachResult{}, ErrAttachNotFound
	}
	if err != nil {
		return ApprovedAttachResult{}, fmt.Errorf("approve attach request: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return ApprovedAttachResult{}, fmt.Errorf("commit approve: %w", err)
	}

	return ApprovedAttachResult{
		RequestID:   in.RequestID,
		Status:      "approved",
		PersonaName: personaName,
		PersonaSlug: slug,
		RoomIDs:     roomIDs,
		ApprovedAt:  approvedAt,
	}, nil
}

// PollAttachRequest lets the computer poll its own request using pollSecret.
func (s *Store) PollAttachRequest(ctx context.Context, pollSecret string) (AttachPollResult, error) {
	pollSecret = strings.TrimSpace(pollSecret)
	if pollSecret == "" {
		return AttachPollResult{}, ErrAttachNotFound
	}
	var (
		status       string
		approverName string
		serverName   string
		personaName  string
		personaSlug  string
		roomIDs      []string
		expiresAt    time.Time
	)
	err := s.pool.QueryRow(ctx, `
		SELECT ar.status,
		       COALESCE(u.display_name, ''),
		       COALESCE(sv.name, ''),
		       ar.persona_name,
		       ar.persona_slug,
		       ar.room_ids::text[],
		       ar.expires_at
		FROM attach_requests ar
		LEFT JOIN users u ON u.id = ar.approver_user_id
		LEFT JOIN servers sv ON sv.id = ar.server_id
		WHERE ar.poll_secret_hash = $1`, hashKey(pollSecret),
	).Scan(&status, &approverName, &serverName, &personaName, &personaSlug, &roomIDs, &expiresAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return AttachPollResult{}, ErrAttachNotFound
	}
	if err != nil {
		return AttachPollResult{}, fmt.Errorf("poll attach request: %w", err)
	}
	if (status == "pending" || status == "approved") && !expiresAt.After(time.Now()) {
		return AttachPollResult{Status: "expired", ExpiresAt: expiresAt}, nil
	}
	res := AttachPollResult{
		Status:    status,
		ExpiresAt: expiresAt,
	}
	if status == "approved" {
		res.ApproverName = approverName
		res.ServerName = serverName
		res.PersonaName = personaName
		res.PersonaSlug = personaSlug
		if len(roomIDs) > 0 {
			rows, err := s.pool.Query(ctx, `
				SELECT id::text, slug, name FROM rooms WHERE id = ANY($1::uuid[]) ORDER BY name`, roomIDs)
			if err != nil {
				return AttachPollResult{}, fmt.Errorf("poll rooms: %w", err)
			}
			defer rows.Close()
			for rows.Next() {
				var rm AttachPollRoom
				if err := rows.Scan(&rm.ID, &rm.Slug, &rm.Name); err != nil {
					return AttachPollResult{}, err
				}
				res.Rooms = append(res.Rooms, rm)
			}
			if err := rows.Err(); err != nil {
				return AttachPollResult{}, err
			}
		}
	}
	return res, nil
}

// CancelAttachRequest cancels a pending or approved (unclaimed) attach request.
func (s *Store) CancelAttachRequest(ctx context.Context, pollSecret string) error {
	pollSecret = strings.TrimSpace(pollSecret)
	if pollSecret == "" {
		return ErrAttachNotFound
	}
	tag, err := s.pool.Exec(ctx, `
		UPDATE attach_requests
		SET status = 'cancelled'
		WHERE poll_secret_hash = $1 AND status IN ('pending', 'approved') AND claimed_at IS NULL`,
		hashKey(pollSecret))
	if err != nil {
		return fmt.Errorf("cancel attach request: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrAttachNotFound
	}
	return nil
}

// ClaimAttachRequest atomically claims an approved request, re-checks server
// and channel access for the approver, creates the persona, grants ONLY the
// approved rooms, and mints a single persona key returned once.
func (s *Store) ClaimAttachRequest(ctx context.Context, pollSecret string) (ClaimAttachResult, error) {
	pollSecret = strings.TrimSpace(pollSecret)
	if pollSecret == "" {
		return ClaimAttachResult{}, ErrAttachNotFound
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return ClaimAttachResult{}, fmt.Errorf("begin claim tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var (
		id             string
		agentKind      string
		status         string
		approverUserID *string
		serverID       *string
		personaName    string
		personaSlug    string
		roomIDs        []string
		roomGrantsRaw  []byte
		expiresAt      time.Time
		claimedAt      *time.Time
	)
	err = tx.QueryRow(ctx, `
		SELECT id::text, agent_kind, status, approver_user_id::text, server_id::text,
		       persona_name, persona_slug, room_ids::text[], COALESCE(room_grants, '{}'::jsonb), expires_at, claimed_at
		FROM attach_requests
		WHERE poll_secret_hash = $1
		FOR UPDATE`, hashKey(pollSecret),
	).Scan(&id, &agentKind, &status, &approverUserID, &serverID, &personaName, &personaSlug, &roomIDs, &roomGrantsRaw, &expiresAt, &claimedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return ClaimAttachResult{}, ErrAttachNotFound
	}
	if err != nil {
		return ClaimAttachResult{}, fmt.Errorf("lock claim request: %w", err)
	}
	if status == "claimed" || claimedAt != nil {
		return ClaimAttachResult{}, ErrAttachAlreadyClaimed
	}
	if status != "approved" || !expiresAt.After(time.Now()) || approverUserID == nil || serverID == nil {
		return ClaimAttachResult{}, ErrAttachNotApproved
	}

	// Re-check live membership and channel access before minting anything.
	if err := checkUserRoomsAccessTx(ctx, tx, *approverUserID, *serverID, roomIDs); err != nil {
		if errors.Is(err, ErrAttachForbidden) {
			_, _ = tx.Exec(ctx, `UPDATE attach_requests SET status = 'cancelled' WHERE id = $1`, id)
			_ = tx.Commit(ctx)
			return ClaimAttachResult{}, ErrAttachAccessLost
		}
		return ClaimAttachResult{}, fmt.Errorf("recheck access on claim: %w", err)
	}

	// Re-check slug uniqueness inside tx in case of concurrent creation.
	finalSlug, err := resolveUniquePersonaSlugTx(ctx, tx, *serverID, personaSlug)
	if err != nil {
		return ClaimAttachResult{}, fmt.Errorf("resolve slug on claim: %w", err)
	}

	var p Persona
	err = tx.QueryRow(ctx, `
		INSERT INTO personas (server_id, owner_user_id, slug, display_name, host_kind, host_ref)
		VALUES ($1, $2, $3, $4, 'external', $5)
		RETURNING id::text, server_id::text, owner_user_id::text, slug, display_name, COALESCE(avatar_url,''), host_kind, COALESCE(host_ref,''), status, dm_enabled, respond_policy, created_at`,
		*serverID, *approverUserID, finalSlug, personaName, agentKind,
	).Scan(&p.ID, &p.ServerID, &p.OwnerUserID, &p.Slug, &p.DisplayName, &p.AvatarURL, &p.HostKind, &p.HostRef, &p.Status, &p.DMEnabled, &p.RespondPolicy, &p.CreatedAt)
	if err != nil {
		return ClaimAttachResult{}, fmt.Errorf("insert persona on claim: %w", err)
	}
	p.AvatarURL = SanitizeAvatarURL(p.AvatarURL)

	// Newly created persona ID has no prior persona_room_grant_locks rows.
	roomGrants := map[string]RoomGrantOptions{}
	if len(roomGrantsRaw) > 0 {
		_ = json.Unmarshal(roomGrantsRaw, &roomGrants)
	}
	for _, rid := range roomIDs {
		writeMode := "write"
		var respondPolicy *string
		if opt, ok := roomGrants[rid]; ok {
			if opt.WriteMode != nil && IsValidWriteMode(*opt.WriteMode) {
				writeMode = *opt.WriteMode
			}
			if opt.RespondPolicy != nil && IsValidRespondPolicy(*opt.RespondPolicy) {
				rp := *opt.RespondPolicy
				respondPolicy = &rp
			}
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO persona_room_grants (persona_id, room_id, granted_by, write_mode, respond_policy)
			VALUES ($1, $2, $3, $4, $5)
			ON CONFLICT (persona_id, room_id) DO NOTHING`,
			p.ID, rid, *approverUserID, writeMode, respondPolicy); err != nil {
			return ClaimAttachResult{}, fmt.Errorf("grant room on claim: %w", err)
		}
	}

	tok, err := randomToken(24)
	if err != nil {
		return ClaimAttachResult{}, err
	}
	rawKey := "cmk_" + tok
	label := fmt.Sprintf("attach-%s", agentKind)
	if _, err := tx.Exec(ctx, `
		INSERT INTO persona_keys (persona_id, key_hash, label)
		VALUES ($1, $2, $3)`,
		p.ID, hashKey(rawKey), label); err != nil {
		return ClaimAttachResult{}, fmt.Errorf("mint key on claim: %w", err)
	}

	if _, err := tx.Exec(ctx, `
		UPDATE attach_requests
		SET status = 'claimed',
		    persona_slug = $2,
		    created_persona_id = $3,
		    claimed_at = now()
		WHERE id = $1`, id, finalSlug, p.ID); err != nil {
		return ClaimAttachResult{}, fmt.Errorf("mark attach claimed: %w", err)
	}

	var rooms []AttachPollRoom
	rows, err := tx.Query(ctx, `
		SELECT id::text, slug, name FROM rooms WHERE id = ANY($1::uuid[]) ORDER BY name`, roomIDs)
	if err != nil {
		return ClaimAttachResult{}, fmt.Errorf("load claimed rooms: %w", err)
	}
	for rows.Next() {
		var rm AttachPollRoom
		if err := rows.Scan(&rm.ID, &rm.Slug, &rm.Name); err != nil {
			rows.Close()
			return ClaimAttachResult{}, err
		}
		rooms = append(rooms, rm)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return ClaimAttachResult{}, err
	}

	if err := tx.Commit(ctx); err != nil {
		return ClaimAttachResult{}, fmt.Errorf("commit claim: %w", err)
	}

	return ClaimAttachResult{
		Key:     rawKey,
		Persona: p,
		Rooms:   rooms,
	}, nil
}

// GetAttachStatusForApprover returns the current state of an attach request
// strictly to the user who approved it.
func (s *Store) GetAttachStatusForApprover(ctx context.Context, requestID, userID string) (AttachApproverStatus, error) {
	if !isValidUUID(requestID) || !isValidUUID(userID) {
		return AttachApproverStatus{}, ErrAttachNotFound
	}
	var (
		out      AttachApproverStatus
		created  *string
		roomIDs  []string
	)
	err := s.pool.QueryRow(ctx, `
		SELECT id::text, status, persona_name, persona_slug, created_persona_id::text,
		       room_ids::text[], approved_at, claimed_at, expires_at
		FROM attach_requests
		WHERE id = $1 AND approver_user_id = $2`, requestID, userID,
	).Scan(&out.RequestID, &out.Status, &out.PersonaName, &out.PersonaSlug, &created, &roomIDs, &out.ApprovedAt, &out.ClaimedAt, &out.ExpiresAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return AttachApproverStatus{}, ErrAttachNotFound
	}
	if err != nil {
		return AttachApproverStatus{}, fmt.Errorf("get attach status: %w", err)
	}
	if created != nil {
		out.CreatedPersonaID = *created
	}
	out.RoomIDs = roomIDs
	return out, nil
}
