package httpapi

import (
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/cpuchip/ai-chattermax/internal/auth"
	"github.com/cpuchip/ai-chattermax/internal/store"
)

// AttachPresence reports whether a newly created persona has an active gateway
// connection subscribed to at least one channel.
type AttachPresence interface {
	PersonaLiveStatus(personaID string) (connected bool, since time.Time, channels []string)
}

// ParseTrustedProxyCIDRs parses a comma-separated list of CIDRs (or single IPs).
// Empty input returns nil, meaning X-Forwarded-For is never trusted.
func ParseTrustedProxyCIDRs(raw string) ([]netip.Prefix, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	var out []netip.Prefix
	for _, part := range strings.Split(raw, ",") {
		p := strings.TrimSpace(part)
		if p == "" {
			continue
		}
		if strings.Contains(p, "/") {
			pref, err := netip.ParsePrefix(p)
			if err != nil {
				return nil, fmt.Errorf("invalid CIDR %q: %w", p, err)
			}
			out = append(out, pref.Masked())
		} else {
			addr, err := netip.ParseAddr(p)
			if err != nil {
				return nil, fmt.Errorf("invalid proxy IP %q: %w", p, err)
			}
			addr = addr.Unmap()
			out = append(out, netip.PrefixFrom(addr, addr.BitLen()))
		}
	}
	return out, nil
}

func ipInPrefixes(addr netip.Addr, prefixes []netip.Prefix) bool {
	if !addr.IsValid() || len(prefixes) == 0 {
		return false
	}
	addr = addr.Unmap()
	for _, pref := range prefixes {
		if pref.Contains(addr) {
			return true
		}
	}
	return false
}

// ClientIP returns the caller's IP address, consulting X-Forwarded-For ONLY when
// the direct peer IP falls inside trustedProxyCIDRs (taking the rightmost
// untrusted hop).
func ClientIP(r *http.Request, trusted []netip.Prefix) netip.Addr {
	host := strings.TrimSpace(r.RemoteAddr)
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.Trim(host, "[]")
	peer, err := netip.ParseAddr(host)
	if err != nil {
		return netip.Addr{}
	}
	peer = peer.Unmap()
	if !ipInPrefixes(peer, trusted) {
		return peer
	}
	xff := strings.TrimSpace(r.Header.Get("X-Forwarded-For"))
	if xff == "" {
		return peer
	}
	parts := strings.Split(xff, ",")
	var leftmostValid netip.Addr
	for i := len(parts) - 1; i >= 0; i-- {
		cand := strings.TrimSpace(parts[i])
		addr, err := netip.ParseAddr(cand)
		if err != nil {
			continue
		}
		addr = addr.Unmap()
		leftmostValid = addr
		if !ipInPrefixes(addr, trusted) {
			return addr
		}
	}
	if leftmostValid.IsValid() {
		return leftmostValid
	}
	return peer
}

// NormalizeRateLimitIP converts an IP address into the network key used for
// rate limits, open-code caps, and same-connection checks: exact IPv4 address,
// or the /64 prefix for IPv6 so every device on one home IPv6 subnet shares a
// bucket and counts as the same connection.
func NormalizeRateLimitIP(ip netip.Addr) string {
	if !ip.IsValid() {
		return ""
	}
	ip = ip.Unmap()
	if ip.Is6() {
		return netip.PrefixFrom(ip, 64).Masked().String()
	}
	return ip.String()
}

func normalizeStoredOriginKey(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if strings.Contains(raw, "/") {
		if pref, err := netip.ParsePrefix(raw); err == nil {
			return pref.Masked().String()
		}
		return raw
	}
	if addr, err := netip.ParseAddr(raw); err == nil {
		return NormalizeRateLimitIP(addr)
	}
	return raw
}

// MaskRoughOrigin turns an IP address into a coarse prefix suitable for the
// approval screen without revealing full host addresses.
func MaskRoughOrigin(ip netip.Addr) string {
	if !ip.IsValid() {
		return "unknown network"
	}
	ip = ip.Unmap()
	if ip.IsLoopback() {
		return "localhost"
	}
	if ip.Is4() {
		b := ip.As4()
		return fmt.Sprintf("%d.%d.%d.*", b[0], b[1], b[2])
	}
	pref := netip.PrefixFrom(ip, 48).Masked()
	return pref.String()
}

type windowLimiter struct {
	mu      sync.Mutex
	buckets map[string][]time.Time
	limit   int
	window  time.Duration
}

func newWindowLimiter(limit int, window time.Duration) *windowLimiter {
	return &windowLimiter{
		buckets: make(map[string][]time.Time),
		limit:   limit,
		window:  window,
	}
}

func (l *windowLimiter) allow(key string, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	cutoff := now.Add(-l.window)
	hist := l.buckets[key]
	keep := hist[:0]
	for _, ts := range hist {
		if ts.After(cutoff) {
			keep = append(keep, ts)
		}
	}
	if len(keep) >= l.limit {
		l.buckets[key] = keep
		return false
	}
	l.buckets[key] = append(keep, now)
	return true
}

func (l *windowLimiter) count(key string, now time.Time) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	cutoff := now.Add(-l.window)
	hist := l.buckets[key]
	keep := hist[:0]
	for _, ts := range hist {
		if ts.After(cutoff) {
			keep = append(keep, ts)
		}
	}
	l.buckets[key] = keep
	return len(keep)
}

func (l *windowLimiter) record(key string, now time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	cutoff := now.Add(-l.window)
	hist := l.buckets[key]
	keep := hist[:0]
	for _, ts := range hist {
		if ts.After(cutoff) {
			keep = append(keep, ts)
		}
	}
	l.buckets[key] = append(keep, now)
}

type attachLimiterState struct {
	startByIP     *windowLimiter
	lookupFailUsr *windowLimiter
	lookupFailAll *windowLimiter
}

func newAttachLimiterState() *attachLimiterState {
	return &attachLimiterState{
		startByIP:     newWindowLimiter(20, 10*time.Minute),
		lookupFailUsr: newWindowLimiter(15, 15*time.Minute),
		lookupFailAll: newWindowLimiter(200, 15*time.Minute),
	}
}

// SetTrustedProxyCIDRs configures the proxy CIDRs allowed to supply X-Forwarded-For.
func (a *API) SetTrustedProxyCIDRs(cidrs []netip.Prefix) {
	a.trustedProxies = cidrs
}

// SetAttachPresence attaches the live gateway hub so GET /api/attach/status/{id}
// reports "connected" only after the persona has an active channel subscription.
func (a *API) SetAttachPresence(p AttachPresence) {
	a.attachPresence = p
}

// RegisterAttachPublic registers the unauthenticated/pollSecret-authenticated
// attach endpoints on the root mux.
func (a *API) RegisterAttachPublic(mux *http.ServeMux) {
	mux.HandleFunc("POST /api/attach/start", a.attachStart)
	mux.HandleFunc("POST /api/attach/poll", a.attachPoll)
	mux.HandleFunc("POST /api/attach/cancel", a.attachCancel)
	mux.HandleFunc("POST /api/attach/claim", a.attachClaim)
}

func (a *API) ensureAttachLimiters() *attachLimiterState {
	a.attachLimOnce.Do(func() {
		a.attachLim = newAttachLimiterState()
	})
	return a.attachLim
}

// checkAttachOrigin enforces exact same-host Origin matching on browser-initiated
// attach mutations so sister subdomains and cross-site pages can never approve or
// look up codes using a shared cookie.
func (a *API) checkAttachOrigin(r *http.Request) bool {
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin == "" {
		return a.authMode == "dev"
	}
	u, err := url.Parse(origin)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return false
	}
	return strings.EqualFold(u.Host, r.Host)
}

func requestOrigin(r *http.Request, trusted []netip.Prefix) string {
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	} else {
		host := strings.TrimSpace(r.RemoteAddr)
		if h, _, err := net.SplitHostPort(host); err == nil {
			host = h
		}
		if peer, err := netip.ParseAddr(strings.Trim(host, "[]")); err == nil && ipInPrefixes(peer, trusted) {
			if xfProto := strings.ToLower(strings.TrimSpace(r.Header.Get("X-Forwarded-Proto"))); xfProto == "https" || xfProto == "http" {
				scheme = xfProto
			}
		}
	}
	return scheme + "://" + r.Host
}

func extractPollSecret(r *http.Request, bodySecret string) string {
	if s := strings.TrimSpace(bodySecret); s != "" {
		return s
	}
	if authz := r.Header.Get("Authorization"); strings.HasPrefix(authz, "Bearer ") {
		return strings.TrimSpace(strings.TrimPrefix(authz, "Bearer "))
	}
	return ""
}

func (a *API) attachStart(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	var req struct {
		AgentKind  string `json:"agentKind"`
		DeviceName string `json:"deviceName"`
	}
	if !decode(w, r, &req) {
		return
	}
	ip := ClientIP(r, a.trustedProxies)
	ipStr := NormalizeRateLimitIP(ip)
	lim := a.ensureAttachLimiters()
	if ipStr != "" && !lim.startByIP.allow(ipStr, time.Now()) {
		w.Header().Set("Retry-After", "60")
		writeErr(w, http.StatusTooManyRequests, "too many connect attempts from this network; try again in a few minutes")
		return
	}

	created, err := a.store.CreateAttachRequest(r.Context(), store.CreateAttachInput{
		AgentKind:   req.AgentKind,
		DeviceName:  req.DeviceName,
		RequesterIP: ipStr,
	})
	if err != nil {
		switch {
		case errors.Is(err, store.ErrAttachTooManyOpen):
			w.Header().Set("Retry-After", "60")
			writeErr(w, http.StatusTooManyRequests, "too many open connect requests right now; try again in a minute")
		case errors.Is(err, store.ErrAttachInvalid):
			writeErr(w, http.StatusBadRequest, err.Error())
		default:
			writeErr(w, http.StatusInternalServerError, "could not start connect request")
		}
		return
	}

	approveURL := requestOrigin(r, a.trustedProxies) + "/attach#" + created.FormattedCode
	writeJSON(w, http.StatusCreated, map[string]any{
		"shortCode":     created.ShortCode,
		"formattedCode": created.FormattedCode,
		"pollSecret":    created.PollSecret,
		"verifyNumber":  created.VerifyNumber,
		"expiresAt":     created.ExpiresAt,
		"approveUrl":    approveURL,
	})
}

func (a *API) attachLookup(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !a.checkAttachOrigin(r) {
		writeErr(w, http.StatusForbidden, "cross-origin request refused")
		return
	}
	u, ok := auth.UserFrom(r.Context())
	if !ok {
		writeErr(w, http.StatusUnauthorized, "not signed in")
		return
	}
	var req struct {
		ShortCode string `json:"shortCode"`
	}
	if !decode(w, r, &req) {
		return
	}

	lim := a.ensureAttachLimiters()
	now := time.Now()
	if lim.lookupFailUsr.count(u.ID, now) >= lim.lookupFailUsr.limit || lim.lookupFailAll.count("all", now) >= lim.lookupFailAll.limit {
		w.Header().Set("Retry-After", "60")
		writeErr(w, http.StatusTooManyRequests, "too many code lookups; wait a few minutes and try again")
		return
	}

	found, err := a.store.LookupAttachRequest(r.Context(), req.ShortCode, u.ID)
	if err != nil {
		if errors.Is(err, store.ErrAttachNotFound) {
			lim.lookupFailUsr.record(u.ID, now)
			lim.lookupFailAll.record("all", now)
			writeErr(w, http.StatusNotFound, "This code doesn't work any more. A code lasts 10 minutes. Run the line on your computer again and you get a new one.")
			return
		}
		writeErr(w, http.StatusInternalServerError, "could not look up code")
		return
	}

	servers, err := a.store.ListServersForUser(r.Context(), u.ID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "could not list servers")
		return
	}
	roomsByServer := make(map[string][]store.Room, len(servers))
	for _, sv := range servers {
		role, _, _ := a.store.ServerRole(r.Context(), sv.ID, u.ID)
		canManagePrivate := role == "owner" || role == "admin"
		rms, err := a.store.ListRoomsForUser(r.Context(), sv.ID, u.ID)
		if err != nil {
			continue
		}
		if canManagePrivate {
			roomsByServer[sv.ID] = rms
		} else {
			pub := make([]store.Room, 0, len(rms))
			for _, rm := range rms {
				if rm.Visibility != "private" {
					pub = append(pub, rm)
				}
			}
			roomsByServer[sv.ID] = pub
		}
	}

	ageSec := int(time.Since(found.CreatedAt).Seconds())
	if ageSec < 0 {
		ageSec = 0
	}

	connectionMatch := ""
	connectionText := ""
	if len(a.trustedProxies) > 0 {
		browserKey := NormalizeRateLimitIP(ClientIP(r, a.trustedProxies))
		reqKey := normalizeStoredOriginKey(found.RequesterIP)
		if browserKey != "" && reqKey != "" && browserKey == reqKey {
			connectionMatch = "same"
			connectionText = "Same internet connection as this device"
		} else {
			connectionMatch = "different"
			connectionText = "A different connection (normal when this device is on mobile data)"
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"requestId":       found.ID,
		"agentKind":       found.AgentKind,
		"deviceName":      found.DeviceName,
		"ageSeconds":      ageSec,
		"connectionMatch": connectionMatch,
		"connectionText":  connectionText,
		"choices":         found.Choices,
		"expiresAt":       found.ExpiresAt,
		"servers":         servers,
		"roomsByServer":   roomsByServer,
	})
}

func (a *API) attachApprove(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !a.checkAttachOrigin(r) {
		writeErr(w, http.StatusForbidden, "cross-origin request refused")
		return
	}
	u, ok := auth.UserFrom(r.Context())
	if !ok {
		writeErr(w, http.StatusUnauthorized, "not signed in")
		return
	}
	var req struct {
		RequestID    string   `json:"requestId"`
		ServerID     string   `json:"serverId"`
		PersonaName  string   `json:"personaName"`
		RoomIDs      []string                          `json:"roomIds"`
		RoomGrants   map[string]store.RoomGrantOptions `json:"roomGrants"`
		TappedNumber int                               `json:"tappedNumber"`
		NoneOfThese  bool     `json:"noneOfThese"`
	}
	if !decode(w, r, &req) {
		return
	}

	res, err := a.store.ApproveAttachRequest(r.Context(), store.ApproveAttachInput{
		RequestID:    req.RequestID,
		UserID:       u.ID,
		ServerID:     req.ServerID,
		PersonaName:  req.PersonaName,
		RoomIDs:      req.RoomIDs,
		RoomGrants:   req.RoomGrants,
		TappedNumber: req.TappedNumber,
		NoneOfThese:  req.NoneOfThese,
	})
	if err != nil {
		switch {
		case errors.Is(err, store.ErrAttachLockedOut):
			w.Header().Set("Retry-After", "3600")
			writeErr(w, http.StatusTooManyRequests, "Too many wrong taps. Try again in an hour.")
		case errors.Is(err, store.ErrAttachWrongNumber):
			if req.NoneOfThese {
				writeErr(w, http.StatusBadRequest, "Stopped. Nothing was created. If you didn't start this yourself, you don't need to do anything.")
			} else {
				writeErr(w, http.StatusBadRequest, "That's not the number on your computer. To be safe we stopped this request, and nothing was created. Was it you? Run the line on your computer again and tap the new number.")
			}
		case errors.Is(err, store.ErrAttachNotFound):
			writeErr(w, http.StatusNotFound, "This code doesn't work any more. A code lasts 10 minutes. Run the line on your computer again and you get a new one.")
		case errors.Is(err, store.ErrAttachForbidden):
			writeErr(w, http.StatusForbidden, "You don't have access to that server or channel.")
		case errors.Is(err, store.ErrAttachInvalid):
			writeErr(w, http.StatusBadRequest, err.Error())
		default:
			writeErr(w, http.StatusInternalServerError, "could not approve connect request")
		}
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (a *API) attachPoll(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	var req struct {
		PollSecret string `json:"pollSecret"`
	}
	_ = decodeOptional(r, &req)
	secret := extractPollSecret(r, req.PollSecret)
	if secret == "" {
		writeErr(w, http.StatusUnauthorized, "missing poll secret")
		return
	}
	res, err := a.store.PollAttachRequest(r.Context(), secret)
	if err != nil {
		if errors.Is(err, store.ErrAttachNotFound) {
			writeErr(w, http.StatusNotFound, "connect request not found")
			return
		}
		writeErr(w, http.StatusInternalServerError, "could not poll connect request")
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (a *API) attachCancel(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	var req struct {
		PollSecret string `json:"pollSecret"`
	}
	_ = decodeOptional(r, &req)
	secret := extractPollSecret(r, req.PollSecret)
	if secret == "" {
		writeErr(w, http.StatusUnauthorized, "missing poll secret")
		return
	}
	err := a.store.CancelAttachRequest(r.Context(), secret)
	if err != nil && !errors.Is(err, store.ErrAttachNotFound) {
		writeErr(w, http.StatusInternalServerError, "could not cancel connect request")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "cancelled"})
}

func (a *API) attachClaim(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	var req struct {
		PollSecret string `json:"pollSecret"`
	}
	_ = decodeOptional(r, &req)
	secret := extractPollSecret(r, req.PollSecret)
	if secret == "" {
		writeErr(w, http.StatusUnauthorized, "missing poll secret")
		return
	}
	res, err := a.store.ClaimAttachRequest(r.Context(), secret)
	if err != nil {
		switch {
		case errors.Is(err, store.ErrAttachNotFound):
			writeErr(w, http.StatusNotFound, "connect request not found")
		case errors.Is(err, store.ErrAttachAlreadyClaimed):
			writeErr(w, http.StatusConflict, "connect request was already claimed")
		case errors.Is(err, store.ErrAttachAccessLost):
			writeErr(w, http.StatusForbidden, "approver no longer has access to the selected channels")
		case errors.Is(err, store.ErrAttachNotApproved):
			writeErr(w, http.StatusGone, "connect request is not approved or has expired")
		default:
			writeErr(w, http.StatusInternalServerError, "could not claim connect request")
		}
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (a *API) attachStatus(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	u, ok := auth.UserFrom(r.Context())
	if !ok {
		writeErr(w, http.StatusUnauthorized, "not signed in")
		return
	}
	id := r.PathValue("id")
	st, err := a.store.GetAttachStatusForApprover(r.Context(), id, u.ID)
	if err != nil {
		if errors.Is(err, store.ErrAttachNotFound) {
			writeErr(w, http.StatusNotFound, "connect request not found")
			return
		}
		writeErr(w, http.StatusInternalServerError, "could not read connect status")
		return
	}

	state := "waiting"
	var connectedSince string
	var liveChannels []string
	switch st.Status {
	case "claimed":
		if st.CreatedPersonaID != "" && a.attachPresence != nil {
			if online, since, chans := a.attachPresence.PersonaLiveStatus(st.CreatedPersonaID); online {
				state = "connected"
				connectedSince = since.UTC().Format(time.RFC3339)
				liveChannels = chans
			}
		}
	case "approved":
		if !st.ExpiresAt.After(time.Now()) {
			state = "expired"
		}
	case "cancelled":
		state = "cancelled"
	case "burned":
		state = "burned"
	default:
		if !st.ExpiresAt.After(time.Now()) {
			state = "expired"
		}
	}

	resp := map[string]any{
		"requestId":   st.RequestID,
		"state":       state,
		"personaName": st.PersonaName,
		"personaSlug": st.PersonaSlug,
		"roomIds":     st.RoomIDs,
		"expiresAt":   st.ExpiresAt,
	}
	if st.ApprovedAt != nil {
		resp["approvedAt"] = st.ApprovedAt
	}
	if st.ClaimedAt != nil {
		resp["claimedAt"] = st.ClaimedAt
	}
	if connectedSince != "" {
		resp["connectedSince"] = connectedSince
		resp["channels"] = liveChannels
	}
	writeJSON(w, http.StatusOK, resp)
}
