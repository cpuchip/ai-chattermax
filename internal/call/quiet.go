package call

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"time"
)

const (
	quietMaxBodyBytes   = 1024
	quietMaxClockSkew   = 60 * time.Second
	quietNonceMinLen    = 16
	quietNonceTTL       = 130 * time.Second
	quietFreshWindow    = 5 * time.Second
	quietStaleAfter     = 45 * time.Second
	quietDefaultWait    = 8 * time.Second
	quietDefaultPoll    = 10 * time.Second
	quietDefaultFree    = 5 * time.Second
	quietRateWindow     = time.Minute
	quietRateMaxPerIP   = 60
	quietMaxNoncesUser  = 2048
)

// QuietConfig configures the home listening-device coordinator.
type QuietConfig struct {
	Keys           string         // CALL_QUIET_KEYS: "userId=<base64-ed25519-pub>,..."
	TrustedProxies []netip.Prefix // optional reverse-proxy CIDRs for per-IP rate limiting
	Now            func() time.Time
	PollTimeout    time.Duration // default 10s
	WaitTimeout    time.Duration // default 8s
	FreeDelay      time.Duration // default 5s
	StaleAfter     time.Duration // default 45s
}

type quietUserState struct {
	pubKey       ed25519.PublicKey
	want         string // "free" | "quiet"
	seq          int64
	wishAt       time.Time
	lastState    string // "quiet" | "listening" | "unknown" | ""
	lastReportAt time.Time
	nonces       map[string]time.Time
	waiters      map[chan struct{}]struct{} // long-poll waiters (woken when seq changes)
	quietWaiters map[chan struct{}]struct{} // join waiters (woken when a report arrives)
	freeTimer    *time.Timer
	freeGen      uint64
}

// QuietCoordinator manages signed POST /call/quiet heartbeats/long-polls for
// users who have a listening device at home configured via CALL_QUIET_KEYS.
type QuietCoordinator struct {
	mu             sync.Mutex
	users          map[string]*quietUserState
	trustedProxies []netip.Prefix
	rateMu         sync.Mutex
	rateByIP       map[string][]time.Time
	nowFn          func() time.Time
	pollTimeout    time.Duration
	waitTimeout    time.Duration
	freeDelay      time.Duration
	staleAfter     time.Duration
	onStateChange  func(userID string)
	readyFn        func() bool
	busyFn         func(userID string) bool
	closed         bool
}

// NewQuietCoordinator parses CALL_QUIET_KEYS. If cfg.Keys is empty, returns (nil, nil)
// so the /call/quiet route and quiet-device gating do not exist at all.
func NewQuietCoordinator(cfg QuietConfig) (*QuietCoordinator, error) {
	raw := strings.TrimSpace(cfg.Keys)
	if raw == "" {
		return nil, nil
	}
	users := make(map[string]*quietUserState)
	for _, entry := range strings.Split(raw, ",") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		idx := strings.IndexByte(entry, '=')
		if idx <= 0 || idx == len(entry)-1 {
			return nil, fmt.Errorf("CALL_QUIET_KEYS: invalid entry (want userId=<base64-ed25519-pub>)")
		}
		uid := strings.TrimSpace(entry[:idx])
		keyB64 := strings.TrimSpace(entry[idx+1:])
		if uid == "" {
			return nil, fmt.Errorf("CALL_QUIET_KEYS: empty user id")
		}
		pub, err := decodeBase64Flexible(keyB64)
		if err != nil || len(pub) != ed25519.PublicKeySize {
			return nil, fmt.Errorf("CALL_QUIET_KEYS: invalid ed25519 public key for %s", uid)
		}
		users[uid] = &quietUserState{
			pubKey:       ed25519.PublicKey(pub),
			want:         "free",
			seq:          1,
			nonces:       make(map[string]time.Time),
			waiters:      make(map[chan struct{}]struct{}),
			quietWaiters: make(map[chan struct{}]struct{}),
		}
	}
	if len(users) == 0 {
		return nil, nil
	}
	q := &QuietCoordinator{
		users:          users,
		trustedProxies: cfg.TrustedProxies,
		rateByIP:       make(map[string][]time.Time),
		nowFn:          cfg.Now,
		pollTimeout:    cfg.PollTimeout,
		waitTimeout:    cfg.WaitTimeout,
		freeDelay:      cfg.FreeDelay,
		staleAfter:     cfg.StaleAfter,
	}
	if q.nowFn == nil {
		q.nowFn = time.Now
	}
	if q.pollTimeout <= 0 {
		q.pollTimeout = quietDefaultPoll
	}
	if q.waitTimeout <= 0 {
		q.waitTimeout = quietDefaultWait
	}
	if q.freeDelay <= 0 {
		q.freeDelay = quietDefaultFree
	}
	if q.staleAfter <= 0 {
		q.staleAfter = quietStaleAfter
	}
	return q, nil
}

// SetOnStateChange registers a callback invoked (outside locks) whenever a user's
// quiet report arrives so active calls can update their bar immediately.
func (q *QuietCoordinator) SetOnStateChange(fn func(userID string)) {
	if q == nil {
		return
	}
	q.mu.Lock()
	q.onStateChange = fn
	q.mu.Unlock()
}

// SetReadyChecker registers a readiness probe. While it returns false (before the
// first full call-server poll round completes after startup), POST /call/quiet
// answers 503 so home helpers treat it as no answer instead of "free".
func (q *QuietCoordinator) SetReadyChecker(fn func() bool) {
	if q == nil {
		return
	}
	q.mu.Lock()
	q.readyFn = fn
	q.mu.Unlock()
}

// SetBusyChecker registers a callback reporting whether userID is currently in a
// call or mid-join. Checked when the 5-second free timer fires and during reconcile.
func (q *QuietCoordinator) SetBusyChecker(fn func(userID string) bool) {
	if q == nil {
		return
	}
	q.mu.Lock()
	q.busyFn = fn
	q.mu.Unlock()
}

// Stop cancels pending free timers and wakes all waiting long-polls.
func (q *QuietCoordinator) Stop() {
	if q == nil {
		return
	}
	q.mu.Lock()
	q.closed = true
	for _, us := range q.users {
		if us.freeTimer != nil {
			us.freeTimer.Stop()
			us.freeTimer = nil
		}
		for ch := range us.waiters {
			close(ch)
			delete(us.waiters, ch)
		}
		for ch := range us.quietWaiters {
			close(ch)
			delete(us.quietWaiters, ch)
		}
	}
	q.mu.Unlock()
}

// HasUser reports whether userID has a configured listening device key.
func (q *QuietCoordinator) HasUser(userID string) bool {
	if q == nil {
		return false
	}
	q.mu.Lock()
	_, ok := q.users[userID]
	q.mu.Unlock()
	return ok
}

// RequestQuiet sets want="quiet", cancels any pending free timer, and wakes any
// waiting long-poll immediately. Returns true if the user already has a fresh
// quiet confirmation within quietFreshWindow after the active wish.
func (q *QuietCoordinator) RequestQuiet(userID string) bool {
	if q == nil {
		return true
	}
	now := q.nowFn()
	q.mu.Lock()
	defer q.mu.Unlock()
	us, ok := q.users[userID]
	if !ok {
		return true
	}
	if us.freeTimer != nil {
		us.freeTimer.Stop()
		us.freeTimer = nil
	}
	us.freeGen++
	if us.want == "quiet" && us.lastState == "quiet" && !us.lastReportAt.IsZero() && !us.lastReportAt.Before(us.wishAt) && now.Sub(us.lastReportAt) < quietFreshWindow {
		return true
	}
	us.want = "quiet"
	us.wishAt = now
	us.seq++
	wakeAll(us.waiters)
	return false
}

// WaitQuiet requests quiet for userID and blocks until either a fresh "quiet"
// report arrives after the wish or the timeout/context expires.
func (q *QuietCoordinator) WaitQuiet(ctx context.Context, userID string) bool {
	if q == nil {
		return true
	}
	if q.RequestQuiet(userID) {
		return true
	}
	deadline := time.NewTimer(q.waitTimeout)
	defer deadline.Stop()

	for {
		q.mu.Lock()
		us, ok := q.users[userID]
		if !ok {
			q.mu.Unlock()
			return true
		}
		if q.closed {
			q.mu.Unlock()
			return false
		}
		now := q.nowFn()
		if us.want == "quiet" && us.lastState == "quiet" && !us.lastReportAt.IsZero() && !us.lastReportAt.Before(us.wishAt) && now.Sub(us.lastReportAt) < quietFreshWindow {
			q.mu.Unlock()
			return true
		}
		ch := make(chan struct{})
		us.quietWaiters[ch] = struct{}{}
		q.mu.Unlock()

		select {
		case <-ch:
			continue
		case <-deadline.C:
			q.removeQuietWaiter(userID, ch)
			return false
		case <-ctx.Done():
			q.removeQuietWaiter(userID, ch)
			return false
		}
	}
}

func (q *QuietCoordinator) removeQuietWaiter(userID string, ch chan struct{}) {
	q.mu.Lock()
	if us, ok := q.users[userID]; ok {
		delete(us.quietWaiters, ch)
	}
	q.mu.Unlock()
}

// ScheduleFree schedules want="free" after q.freeDelay (5s) unless RequestQuiet
// is called again or busyFn reports the user is in a call / joining when the timer fires.
func (q *QuietCoordinator) ScheduleFree(userID string) {
	if q == nil {
		return
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	q.scheduleFreeLocked(userID)
}

func (q *QuietCoordinator) scheduleFreeLocked(userID string) {
	us, ok := q.users[userID]
	if !ok || q.closed {
		return
	}
	if us.freeTimer != nil {
		us.freeTimer.Stop()
	}
	us.freeGen++
	gen := us.freeGen
	us.freeTimer = time.AfterFunc(q.freeDelay, func() {
		q.mu.Lock()
		busyFn := q.busyFn
		closed := q.closed
		q.mu.Unlock()
		if closed {
			return
		}
		if busyFn != nil && busyFn(userID) {
			// User rejoined or is mid-join; never flip to "free" mid-call.
			q.mu.Lock()
			if cur, ok := q.users[userID]; ok && cur.freeGen == gen {
				cur.freeTimer = nil
			}
			q.mu.Unlock()
			return
		}
		q.mu.Lock()
		defer q.mu.Unlock()
		if q.closed {
			return
		}
		cur, ok := q.users[userID]
		if !ok || cur.freeGen != gen {
			return
		}
		cur.freeTimer = nil
		if cur.want != "free" {
			cur.want = "free"
			// Forget prior quiet confirmation when releasing so a later call never
			// treats the previous call's quiet report as fresh.
			cur.lastState = ""
			cur.lastReportAt = time.Time{}
			cur.seq++
			wakeAll(cur.waiters)
		}
	})
}

// Reconcile compares every configured user's busy state (in a call or mid-join)
// against their quiet wish so no error exit can leak "quiet" forever and no
// running call can ever stay on "free".
func (q *QuietCoordinator) Reconcile(isBusy func(userID string) bool) {
	if q == nil || isBusy == nil {
		return
	}
	q.mu.Lock()
	uids := make([]string, 0, len(q.users))
	for uid := range q.users {
		uids = append(uids, uid)
	}
	q.mu.Unlock()

	for _, uid := range uids {
		busy := isBusy(uid)
		q.mu.Lock()
		if q.closed {
			q.mu.Unlock()
			return
		}
		us, ok := q.users[uid]
		if !ok {
			q.mu.Unlock()
			continue
		}
		if busy {
			if us.freeTimer != nil {
				us.freeTimer.Stop()
				us.freeTimer = nil
			}
			us.freeGen++
			if us.want != "quiet" {
				us.want = "quiet"
				us.wishAt = q.nowFn()
				us.seq++
				wakeAll(us.waiters)
			}
		} else {
			if us.want == "quiet" && us.freeTimer == nil {
				q.scheduleFreeLocked(uid)
			}
		}
		q.mu.Unlock()
	}
}

// Status reports (configured, isQuiet, warning) for a participant in a call.
// A quiet confirmation only counts if it arrived after the active quiet wish
// and is no older than 45 seconds.
func (q *QuietCoordinator) Status(userID string) (configured bool, isQuiet bool, warning bool) {
	if q == nil {
		return false, false, false
	}
	now := q.nowFn()
	q.mu.Lock()
	defer q.mu.Unlock()
	us, ok := q.users[userID]
	if !ok {
		return false, false, false
	}
	if us.want == "quiet" && us.lastState == "quiet" && !us.lastReportAt.IsZero() && !us.lastReportAt.Before(us.wishAt) && now.Sub(us.lastReportAt) <= q.staleAfter {
		return true, true, false
	}
	return true, false, true
}

// ServeHTTP handles POST /call/quiet with Ed25519 signature verification,
// 1 KB cap, per-IP rate limiting, replay protection, and up to 10s long-poll.
func (q *QuietCoordinator) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if q == nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":"not found"}`))
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusMethodNotAllowed)
		_, _ = w.Write([]byte(`{"error":"method not allowed"}`))
		return
	}
	ip := q.clientIP(r)
	refuse := func() {
		if !q.allowIP(ip) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":"too many requests"}`))
			return
		}
		writeQuietUnauthorized(w)
	}

	body, err := io.ReadAll(io.LimitReader(r.Body, quietMaxBodyBytes+1))
	if err != nil {
		refuse()
		return
	}
	if len(body) > quietMaxBodyBytes {
		if !q.allowIP(ip) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":"too many requests"}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusRequestEntityTooLarge)
		_, _ = w.Write([]byte(`{"error":"body too large"}`))
		return
	}

	userID := strings.TrimSpace(r.Header.Get("X-Quiet-User"))
	sigB64 := strings.TrimSpace(r.Header.Get("X-Quiet-Signature"))
	if userID == "" || sigB64 == "" {
		refuse()
		return
	}
	sig, err := decodeBase64Flexible(sigB64)
	if err != nil || len(sig) != ed25519.SignatureSize {
		refuse()
		return
	}

	var req struct {
		V     int    `json:"v"`
		At    int64  `json:"at"`
		Nonce string `json:"nonce"`
		State string `json:"state"`
		Seen  int64  `json:"seen"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		refuse()
		return
	}
	if req.V != 1 || len(req.Nonce) < quietNonceMinLen {
		refuse()
		return
	}
	switch req.State {
	case "quiet", "listening", "unknown":
	default:
		refuse()
		return
	}

	now := q.nowFn()
	diff := now.Sub(time.UnixMilli(req.At))
	if diff < -quietMaxClockSkew || diff > quietMaxClockSkew {
		refuse()
		return
	}

	// Verify Ed25519 signature over "call-quiet\n" + exact raw body bytes.
	// A good signature always gets through (stranger floods only count refused requests).
	q.mu.Lock()
	us, ok := q.users[userID]
	readyFn := q.readyFn
	if !ok {
		q.mu.Unlock()
		refuse()
		return
	}
	pub := us.pubKey
	q.mu.Unlock()

	signed := make([]byte, len("call-quiet\n")+len(body))
	copy(signed, "call-quiet\n")
	copy(signed[len("call-quiet\n"):], body)
	if !ed25519.Verify(pub, signed, sig) {
		refuse()
		return
	}

	// Until the first full call-server poll round has succeeded after chat startup,
	// answer 503 so the home helper never receives a premature "free".
	if readyFn != nil && !readyFn() {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"error":"call state syncing"}`))
		return
	}

	// Record nonce (reject replay) and update reported device state.
	q.mu.Lock()
	pruneNonces(us.nonces, now)
	if _, seen := us.nonces[req.Nonce]; seen {
		q.mu.Unlock()
		refuse()
		return
	}
	if len(us.nonces) >= quietMaxNoncesUser {
		// Evict expired first; if still full, reject to keep memory strictly bounded.
		q.mu.Unlock()
		refuse()
		return
	}
	us.nonces[req.Nonce] = now.Add(quietNonceTTL)
	us.lastState = req.State
	us.lastReportAt = now
	wakeAll(us.quietWaiters)
	want := us.want
	seq := us.seq
	onChange := q.onStateChange
	var waitCh chan struct{}
	if req.Seen == seq && !q.closed {
		waitCh = make(chan struct{})
		us.waiters[waitCh] = struct{}{}
	}
	q.mu.Unlock()

	if onChange != nil {
		onChange(userID)
	}

	if waitCh != nil {
		timer := time.NewTimer(q.pollTimeout)
		select {
		case <-waitCh:
		case <-timer.C:
		case <-r.Context().Done():
			timer.Stop()
			q.mu.Lock()
			delete(us.waiters, waitCh)
			q.mu.Unlock()
			return
		}
		timer.Stop()
		q.mu.Lock()
		delete(us.waiters, waitCh)
		want = us.want
		seq = us.seq
		q.mu.Unlock()
	}

	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"v":    1,
		"want": want,
		"seq":  seq,
	})
}

func writeQuietUnauthorized(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusUnauthorized)
	_, _ = w.Write([]byte(`{"error":"unauthorized"}`))
}

func wakeAll(m map[chan struct{}]struct{}) {
	for ch := range m {
		close(ch)
		delete(m, ch)
	}
}

func pruneNonces(nonces map[string]time.Time, now time.Time) {
	for k, exp := range nonces {
		if !now.Before(exp) {
			delete(nonces, k)
		}
	}
}

func decodeBase64Flexible(s string) ([]byte, error) {
	s = strings.TrimSpace(s)
	if b, err := base64.StdEncoding.DecodeString(s); err == nil {
		return b, nil
	}
	if b, err := base64.RawStdEncoding.DecodeString(s); err == nil {
		return b, nil
	}
	if b, err := base64.URLEncoding.DecodeString(s); err == nil {
		return b, nil
	}
	return base64.RawURLEncoding.DecodeString(s)
}

func (q *QuietCoordinator) clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(strings.TrimSpace(r.RemoteAddr))
	if err != nil {
		host = strings.TrimSpace(r.RemoteAddr)
	}
	remoteAddr, err := netip.ParseAddr(host)
	if err != nil {
		return host
	}
	remoteAddr = remoteAddr.Unmap()
	if len(q.trustedProxies) > 0 && addrInPrefixes(remoteAddr, q.trustedProxies) {
		if xff := strings.TrimSpace(r.Header.Get("X-Forwarded-For")); xff != "" {
			parts := strings.Split(xff, ",")
			for i := len(parts) - 1; i >= 0; i-- {
				cand := strings.TrimSpace(parts[i])
				if a, err := netip.ParseAddr(cand); err == nil {
					a = a.Unmap()
					if !addrInPrefixes(a, q.trustedProxies) {
						return a.String()
					}
				}
			}
		}
	}
	return remoteAddr.String()
}

func addrInPrefixes(a netip.Addr, prefixes []netip.Prefix) bool {
	for _, p := range prefixes {
		if p.Contains(a) {
			return true
		}
	}
	return false
}

func (q *QuietCoordinator) allowIP(ip string) bool {
	now := q.nowFn()
	cutoff := now.Add(-quietRateWindow)
	q.rateMu.Lock()
	defer q.rateMu.Unlock()
	if len(q.rateByIP) > 2048 {
		for k, times := range q.rateByIP {
			kept := times[:0]
			for _, ts := range times {
				if ts.After(cutoff) {
					kept = append(kept, ts)
				}
			}
			if len(kept) == 0 {
				delete(q.rateByIP, k)
			} else {
				q.rateByIP[k] = kept
			}
		}
	}
	times := q.rateByIP[ip]
	kept := times[:0]
	for _, ts := range times {
		if ts.After(cutoff) {
			kept = append(kept, ts)
		}
	}
	if len(kept) >= quietRateMaxPerIP {
		q.rateByIP[ip] = kept
		return false
	}
	q.rateByIP[ip] = append(kept, now)
	return true
}
