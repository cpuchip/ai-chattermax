package bridge

import (
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"
)

const (
	// MaxIngestBytes caps the signed raw ingest body (8 MiB, enough for 500 x 2,000-rune issues).
	MaxIngestBytes = 8 << 20
	// StaleAfter marks cached data stale when GitHub's last good answer is older than 5 minutes.
	StaleAfter = 5 * time.Minute
	// UnknownAfter clears cached data when GitHub's last good answer is older than 24 hours.
	UnknownAfter = 24 * time.Hour
	// MaxFutureSkew rejects as_of timestamps more than 2 minutes ahead of server time.
	MaxFutureSkew = 2 * time.Minute
	// SignatureDomain prefixes every signed header string so signatures cannot be replayed elsewhere.
	SignatureDomain = "chattermax-bridge-v1\n"
	// SignatureHeader carries the base64-encoded Ed25519 signature over the signed header string.
	SignatureHeader = "X-Bridge-Signature"
	// AsOfHeader carries the RFC3339 timestamp signed in the header.
	AsOfHeader = "X-Bridge-As-Of"
	// BodySHA256Header carries the lowercase hex SHA-256 digest of the raw request body.
	BodySHA256Header = "X-Bridge-Body-SHA256"
	// IngestReadTimeout caps how long the server waits to receive a signed ingest body.
	IngestReadTimeout = 10 * time.Second
)

var (
	repoRe = regexp.MustCompile(`^[A-Za-z0-9._-]+/[A-Za-z0-9._-]+$`)
	hexRe  = regexp.MustCompile(`^[0-9a-f]{64}$`)

	ErrDisabled     = errors.New("bridge not configured")
	ErrTooLarge     = errors.New("payload exceeds 8 MiB")
	ErrBadSignature = errors.New("invalid signature")
	ErrBadPayload   = errors.New("invalid payload")
	ErrAsOfFuture   = errors.New("as_of is more than 2 minutes in the future")
	ErrAsOfOlder    = errors.New("as_of is older than stored snapshot")
)

// Config configures the in-memory Bridge service for one Chattermax server.
type Config struct {
	ServerID  string
	Repo      string
	PublicKey string
	UserMap   string
}

// IngestPayload is the signed JSON envelope accepted at POST /api/bridge/ingest.
type IngestPayload struct {
	AsOf      string     `json:"as_of"`
	Withdrawn bool       `json:"withdrawn"`
	HasMore   bool       `json:"has_more"`
	Issues    []RawIssue `json:"issues"`
}

// Response is returned by GET /api/servers/{id}/bridge for authorized members.
// HasMore and Items intentionally omit `omitempty` so an empty open-issues list
// serializes as "items":[] (calm), never missing (unreadable).
type Response struct {
	Enabled     bool   `json:"enabled"`
	AsOf        string `json:"as_of,omitempty"`
	StaleAfterS int    `json:"stale_after_s,omitempty"`
	Status      string `json:"status,omitempty"`
	HasMore     bool   `json:"has_more"`
	Me          string `json:"me"`
	Items       []Item `json:"items"`
}

// ParseRepo validates an "owner/repo" string without slashes or traversal.
func ParseRepo(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if !repoRe.MatchString(s) || strings.Contains(s, "..") {
		return "", fmt.Errorf("invalid BRIDGE_REPO %q", raw)
	}
	return s, nil
}

// ParsePublicKey decodes a base64-encoded 32-byte Ed25519 public key.
func ParsePublicKey(raw string) (ed25519.PublicKey, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil, errors.New("empty public key")
	}
	b, err := base64.StdEncoding.DecodeString(s)
	if err != nil {
		b, err = base64.RawStdEncoding.DecodeString(s)
		if err != nil {
			return nil, fmt.Errorf("decode BRIDGE_PUBLIC_KEY: %w", err)
		}
	}
	if len(b) != ed25519.PublicKeySize {
		return nil, fmt.Errorf("BRIDGE_PUBLIC_KEY must be %d bytes, got %d", ed25519.PublicKeySize, len(b))
	}
	return ed25519.PublicKey(b), nil
}

// ParseUserMap parses "userID=name,userID2=name2" mappings. Keys containing '@'
// are rejected so email addresses are never stored in configuration.
func ParseUserMap(raw string) map[string]string {
	out := map[string]string{}
	for _, entry := range strings.Split(raw, ",") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		k, v, ok := strings.Cut(entry, "=")
		if !ok {
			continue
		}
		k = strings.TrimSpace(k)
		v = CleanPlainText(v, MaxNameRunes, true)
		if k == "" || v == "" || strings.Contains(k, "@") {
			continue
		}
		out[k] = v
	}
	return out
}

// Service holds the Bridge configuration and in-memory issue snapshot.
// Nothing is persisted to Postgres: a restart resets to "unknown" until the
// next signed push arrives.
type Service struct {
	serverID string
	repo     string
	pubKey   ed25519.PublicKey
	userMap  map[string]string
	nowFn    func() time.Time

	mu        sync.RWMutex
	asOf      time.Time
	withdrawn bool
	hasMore   bool
	items     []Item
}

// NewService constructs a Bridge service. If any of ServerID, Repo, or
// PublicKey is missing or invalid, the returned service is disabled (returns
// 404 on ingest and enabled:false on reads).
func NewService(cfg Config) (*Service, error) {
	svID := strings.TrimSpace(cfg.ServerID)
	repoRaw := strings.TrimSpace(cfg.Repo)
	pubRaw := strings.TrimSpace(cfg.PublicKey)
	s := &Service{
		userMap: ParseUserMap(cfg.UserMap),
		nowFn:   time.Now,
	}
	if svID == "" || repoRaw == "" || pubRaw == "" {
		return s, nil
	}
	repo, err := ParseRepo(repoRaw)
	if err != nil {
		return s, err
	}
	pub, err := ParsePublicKey(pubRaw)
	if err != nil {
		return s, err
	}
	s.serverID = svID
	s.repo = repo
	s.pubKey = pub
	return s, nil
}

// Enabled reports whether Bridge ingest and reading are active.
func (s *Service) Enabled() bool {
	return s != nil && s.serverID != "" && s.repo != "" && len(s.pubKey) == ed25519.PublicKeySize
}

// EnabledFor reports whether Bridge is active for serverID.
func (s *Service) EnabledFor(serverID string) bool {
	return s.Enabled() && serverID == s.serverID
}

// UserMapCopy returns a shallow copy of the configured userID -> Bridge name map.
func (s *Service) UserMapCopy() map[string]string {
	if s == nil || len(s.userMap) == 0 {
		return nil
	}
	out := make(map[string]string, len(s.userMap))
	for k, v := range s.userMap {
		out[k] = v
	}
	return out
}

// SetClock overrides the wall clock for deterministic unit tests.
func (s *Service) SetClock(fn func() time.Time) {
	if fn != nil {
		s.nowFn = fn
	}
}

// SignedHeaderMessage builds the exact byte string signed by the sender:
//
//	"chattermax-bridge-v1\n" + serverID + "\n" + asOf + "\n" + bodySHA256Hex + "\n"
func SignedHeaderMessage(serverID, asOf, bodySHA256Hex string) []byte {
	return []byte(SignatureDomain + serverID + "\n" + asOf + "\n" + bodySHA256Hex + "\n")
}

// VerifyHeaders validates as_of format/skew/freshness, sha256 hex format, and
// the Ed25519 signature BEFORE a single byte of the HTTP request body is read.
func (s *Service) VerifyHeaders(asOfHeader, sha256Header, sigHeader string) (time.Time, string, int, error) {
	if !s.Enabled() {
		return time.Time{}, "", http.StatusNotFound, ErrDisabled
	}
	asOfRaw := strings.TrimSpace(asOfHeader)
	sumHex := strings.ToLower(strings.TrimSpace(sha256Header))
	sigRaw := strings.TrimSpace(sigHeader)
	if asOfRaw == "" || !hexRe.MatchString(sumHex) || sigRaw == "" {
		return time.Time{}, "", http.StatusUnauthorized, ErrBadSignature
	}
	sig, err := base64.StdEncoding.DecodeString(sigRaw)
	if err != nil {
		sig, err = base64.RawStdEncoding.DecodeString(sigRaw)
		if err != nil {
			return time.Time{}, "", http.StatusUnauthorized, ErrBadSignature
		}
	}
	if len(sig) != ed25519.SignatureSize {
		return time.Time{}, "", http.StatusUnauthorized, ErrBadSignature
	}
	msg := SignedHeaderMessage(s.serverID, asOfRaw, sumHex)
	if !ed25519.Verify(s.pubKey, msg, sig) {
		return time.Time{}, "", http.StatusUnauthorized, ErrBadSignature
	}
	asOf, err := time.Parse(time.RFC3339, asOfRaw)
	if err != nil {
		return time.Time{}, "", http.StatusBadRequest, fmt.Errorf("%w: invalid as_of", ErrBadPayload)
	}
	asOf = asOf.UTC()
	now := s.nowFn().UTC()
	if asOf.After(now.Add(MaxFutureSkew)) {
		return time.Time{}, "", http.StatusBadRequest, ErrAsOfFuture
	}
	s.mu.RLock()
	last := s.asOf
	s.mu.RUnlock()
	if !last.IsZero() && asOf.Before(last) {
		return time.Time{}, "", http.StatusConflict, ErrAsOfOlder
	}
	return asOf, sumHex, http.StatusOK, nil
}

// BodySHA256Hex computes the lowercase hex SHA-256 digest of raw.
func BodySHA256Hex(raw []byte) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// Ingest verifies headers, checks body size and SHA-256 digest, parses JSON,
// and projects/replaces the in-memory snapshot.
func (s *Service) Ingest(asOfHeader, sha256Header, sigHeader string, rawBody []byte) (int, error) {
	asOf, sumHex, code, err := s.VerifyHeaders(asOfHeader, sha256Header, sigHeader)
	if err != nil {
		return code, err
	}
	return s.IngestVerified(asOf, sumHex, rawBody)
}

// IngestVerified checks size, body SHA-256 digest, JSON body, and replaces the
// in-memory snapshot after VerifyHeaders has already succeeded.
func (s *Service) IngestVerified(headerAsOf time.Time, expectedSHA256 string, rawBody []byte) (int, error) {
	if !s.Enabled() {
		return http.StatusNotFound, ErrDisabled
	}
	if len(rawBody) > MaxIngestBytes {
		return http.StatusRequestEntityTooLarge, ErrTooLarge
	}
	gotHex := BodySHA256Hex(rawBody)
	if subtle.ConstantTimeCompare([]byte(gotHex), []byte(expectedSHA256)) != 1 {
		return http.StatusUnauthorized, ErrBadSignature
	}

	var payload IngestPayload
	if err := json.Unmarshal(rawBody, &payload); err != nil {
		return http.StatusBadRequest, fmt.Errorf("%w: %v", ErrBadPayload, err)
	}
	bodyAsOf, err := time.Parse(time.RFC3339, strings.TrimSpace(payload.AsOf))
	if err != nil || !bodyAsOf.UTC().Equal(headerAsOf.UTC()) {
		return http.StatusBadRequest, fmt.Errorf("%w: as_of header mismatch", ErrBadPayload)
	}

	var projected []Item
	if !payload.Withdrawn {
		// Project and clean BEFORE acquiring the lock so readers never wait on cleaning.
		projected = ProjectIssues(s.repo, payload.Issues)
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.asOf.IsZero() && headerAsOf.Before(s.asOf) {
		return http.StatusConflict, ErrAsOfOlder
	}
	s.asOf = headerAsOf
	if payload.Withdrawn {
		s.withdrawn = true
		s.hasMore = false
		s.items = nil
		return http.StatusOK, nil
	}
	s.withdrawn = false
	s.hasMore = payload.HasMore
	s.items = projected
	return http.StatusOK, nil
}

// Snapshot returns the current Bridge view for userID.
func (s *Service) Snapshot(userID string) Response {
	me := ""
	if s != nil {
		me = s.userMap[userID]
	}
	if !s.Enabled() {
		return Response{Enabled: false}
	}

	now := s.nowFn().UTC()
	s.mu.Lock()
	defer s.mu.Unlock()

	resp := Response{
		Enabled:     true,
		StaleAfterS: int(StaleAfter.Seconds()),
		Me:          me,
		Items:       []Item{},
	}
	if s.asOf.IsZero() || s.withdrawn {
		resp.Status = "unknown"
		return resp
	}
	age := now.Sub(s.asOf)
	if age > UnknownAfter {
		// Drop aged cache after 24 hours so stale history never lingers as live.
		s.items = nil
		s.hasMore = false
		resp.Status = "unknown"
		return resp
	}
	resp.AsOf = s.asOf.UTC().Format(time.RFC3339)
	resp.HasMore = s.hasMore
	if age > StaleAfter {
		resp.Status = "stale"
	} else {
		resp.Status = "ok"
	}
	copied := make([]Item, len(s.items))
	copy(copied, s.items)
	resp.Items = copied
	return resp
}
