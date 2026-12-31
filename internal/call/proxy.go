package call

import (
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/cpuchip/ai-chattermax/internal/store"
	"github.com/gorilla/websocket"
)

const (
	maxSignalBytes   = 256 << 10
	maxUpstreamBytes = 1 << 20
)

// UserResolver resolves the signed-in human from the session cookie.
type UserResolver func(r *http.Request) (store.User, bool)

type proxiedConn struct {
	roomID   string
	userID   string
	ticketID string
	client   *websocket.Conn
	upstream *websocket.Conn
	closeMu  sync.Mutex
	closed   bool
}

func (p *proxiedConn) closeBoth(code int, reason string) {
	p.closeMu.Lock()
	if p.closed {
		p.closeMu.Unlock()
		return
	}
	p.closed = true
	p.closeMu.Unlock()

	deadline := time.Now().Add(time.Second)
	if code > 0 {
		_ = p.client.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(code, reason), deadline)
	}
	_ = p.client.Close()
	_ = p.upstream.Close()
}

// Proxy is the chat's authenticated /call/rtc* door into LiveKit on the private
// network. Every entry verifies: signed-in human, same-origin request, valid
// HS256 ticket belonging to that user, active call, and current room access.
// Cookie, Authorization, and X-Forwarded-For headers are always stripped.
type Proxy struct {
	manager      *Manager
	userResolver UserResolver
	httpClient   *http.Client
	dialer       *websocket.Dialer

	mu    sync.Mutex
	conns map[*proxiedConn]struct{}
}

// NewProxy constructs the /call/rtc* authenticated reverse proxy.
func NewProxy(mgr *Manager, resolver UserResolver) *Proxy {
	p := &Proxy{
		manager:      mgr,
		userResolver: resolver,
		httpClient: &http.Client{
			Timeout: 10 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		dialer: &websocket.Dialer{
			HandshakeTimeout: 10 * time.Second,
		},
		conns: make(map[*proxiedConn]struct{}),
	}
	if mgr != nil {
		mgr.SetProxy(p)
	}
	return p
}

// CloseUser drops active proxied /call/rtc WebSockets for userID in roomID.
// If onlyTicketID is non-empty, only connections opened with that ticket are closed.
func (p *Proxy) CloseUser(roomID, userID, onlyTicketID string, code int, reason string) {
	if p == nil {
		return
	}
	p.mu.Lock()
	var targets []*proxiedConn
	for c := range p.conns {
		if c.roomID == roomID && c.userID == userID {
			if onlyTicketID == "" || c.ticketID == onlyTicketID {
				targets = append(targets, c)
			}
		}
	}
	p.mu.Unlock()
	for _, c := range targets {
		c.closeBoth(code, reason)
	}
}

// CloseRoom drops every active proxied /call/rtc WebSocket for roomID.
func (p *Proxy) CloseRoom(roomID string, code int, reason string) {
	if p == nil {
		return
	}
	p.mu.Lock()
	var targets []*proxiedConn
	for c := range p.conns {
		if c.roomID == roomID {
			targets = append(targets, c)
		}
	}
	p.mu.Unlock()
	for _, c := range targets {
		c.closeBoth(code, reason)
	}
}

func (p *Proxy) track(c *proxiedConn) {
	p.mu.Lock()
	p.conns[c] = struct{}{}
	p.mu.Unlock()
}

func (p *Proxy) untrack(c *proxiedConn) {
	p.mu.Lock()
	delete(p.conns, c)
	p.mu.Unlock()
}

// allowedUpstreamPath enforces an exact allowlist of paths used by livekit-client
// and rejects any raw path containing dot-segments or encoded traversal.
func allowedUpstreamPath(r *http.Request) (upstreamPath string, isWS bool, ok bool) {
	rawPath := r.URL.EscapedPath()
	if r.RequestURI != "" {
		rawTarget := r.RequestURI
		if strings.HasPrefix(rawTarget, "http://") || strings.HasPrefix(rawTarget, "https://") {
			if idx := strings.Index(rawTarget, "://"); idx >= 0 {
				rest := rawTarget[idx+3:]
				if slash := strings.IndexByte(rest, '/'); slash >= 0 {
					rawTarget = rest[slash:]
				} else {
					rawTarget = "/"
				}
			}
		}
		if idx := strings.IndexByte(rawTarget, '?'); idx >= 0 {
			rawPath = rawTarget[:idx]
		} else {
			rawPath = rawTarget
		}
	}
	lower := strings.ToLower(rawPath)
	if strings.Contains(lower, "..") || strings.Contains(lower, "%2e") || strings.Contains(lower, "%2f") || strings.Contains(lower, "\\") {
		return "", false, false
	}
	switch rawPath {
	case "/call/rtc":
		return "/rtc", true, true
	case "/call/rtc/v1":
		return "/rtc/v1", true, true
	case "/call/rtc/validate":
		return "/rtc/validate", false, true
	case "/call/rtc/v1/validate":
		return "/rtc/v1/validate", false, true
	default:
		return "", false, false
	}
}

func sameOriginRequest(r *http.Request, requireOrigin bool) bool {
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin != "" {
		u, err := url.Parse(origin)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return false
		}
		if !strings.EqualFold(u.Host, r.Host) {
			return false
		}
	} else if requireOrigin {
		return false
	}
	if sfs := strings.TrimSpace(r.Header.Get("Sec-Fetch-Site")); sfs != "" {
		if !strings.EqualFold(sfs, "same-origin") {
			return false
		}
	}
	return true
}

func hasPersonaAuth(r *http.Request) bool {
	if strings.TrimSpace(r.Header.Get("X-API-Key")) != "" {
		return true
	}
	authz := strings.TrimSpace(r.Header.Get("Authorization"))
	if len(authz) > 7 && strings.EqualFold(authz[:7], "Bearer ") {
		return true
	}
	return false
}

// ServeHTTP enforces all entry checks on /call/* and proxies only allowed /call/rtc* paths.
func (p *Proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if p == nil || p.manager == nil || p.userResolver == nil {
		writeProxyJSON(w, http.StatusNotFound, `{"error":"not found"}`)
		return
	}
	upstreamPath, allowWS, ok := allowedUpstreamPath(r)
	if !ok {
		writeProxyJSON(w, http.StatusNotFound, `{"error":"not found"}`)
		return
	}
	if r.Method != http.MethodGet {
		writeProxyJSON(w, http.StatusMethodNotAllowed, `{"error":"method not allowed"}`)
		return
	}
	if hasPersonaAuth(r) {
		writeProxyJSON(w, http.StatusForbidden, `{"error":"only people can join calls"}`)
		return
	}

	isUpgrade := allowWS && websocket.IsWebSocketUpgrade(r)
	if !sameOriginRequest(r, isUpgrade) {
		writeProxyJSON(w, http.StatusForbidden, `{"error":"forbidden"}`)
		return
	}

	user, signedIn := p.userResolver(r)
	if !signedIn || user.ID == "" {
		writeProxyJSON(w, http.StatusUnauthorized, `{"error":"unauthorized"}`)
		return
	}

	token := strings.TrimSpace(r.URL.Query().Get("access_token"))
	if token == "" {
		writeProxyJSON(w, http.StatusUnauthorized, `{"error":"unauthorized"}`)
		return
	}
	claims, err := VerifyToken(token, p.manager.apiKey, p.manager.apiSecret, p.manager.nowFn())
	if err != nil || !claims.Video.RoomJoin || claims.Sub != user.ID {
		writeProxyJSON(w, http.StatusForbidden, `{"error":"forbidden"}`)
		return
	}
	roomID, ok := RoomIDFromLKRoom(claims.Video.Room)
	if !ok {
		writeProxyJSON(w, http.StatusForbidden, `{"error":"forbidden"}`)
		return
	}
	switch p.manager.AuthorizeEntry(r.Context(), roomID, user.ID, claims.JTI, claims.NBF) {
	case EntryAllow:
	case EntryNotReady:
		writeProxyJSON(w, http.StatusServiceUnavailable, `{"error":"call service starting"}`)
		return
	default:
		writeProxyJSON(w, http.StatusForbidden, `{"error":"forbidden"}`)
		return
	}

	if isUpgrade {
		p.proxyWebSocket(w, r, upstreamPath, roomID, user.ID, claims.JTI)
		return
	}
	p.proxyHTTP(w, r, upstreamPath)
}

func (p *Proxy) proxyHTTP(w http.ResponseWriter, r *http.Request, upstreamPath string) {
	target := p.manager.LiveKitURL() + upstreamPath
	if r.URL.RawQuery != "" {
		target += "?" + r.URL.RawQuery
	}
	upReq, err := http.NewRequestWithContext(r.Context(), http.MethodGet, target, nil)
	if err != nil {
		writeProxyJSON(w, http.StatusBadGateway, `{"error":"call server unavailable"}`)
		return
	}
	// Strip Cookie, Authorization, X-Forwarded-For, X-Real-Ip (only forward minimal safe headers).
	if accept := r.Header.Get("Accept"); accept != "" {
		upReq.Header.Set("Accept", accept)
	}
	resp, err := p.httpClient.Do(upReq)
	if err != nil {
		writeProxyJSON(w, http.StatusBadGateway, `{"error":"call server unavailable"}`)
		return
	}
	defer resp.Body.Close()

	if ct := resp.Header.Get("Content-Type"); ct != "" {
		w.Header().Set("Content-Type", ct)
	}
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(w, io.LimitReader(resp.Body, 1<<20))
}

func (p *Proxy) proxyWebSocket(w http.ResponseWriter, r *http.Request, upstreamPath, roomID, userID, ticketID string) {
	wsBase := p.manager.LiveKitURL()
	if strings.HasPrefix(wsBase, "https://") {
		wsBase = "wss://" + strings.TrimPrefix(wsBase, "https://")
	} else if strings.HasPrefix(wsBase, "http://") {
		wsBase = "ws://" + strings.TrimPrefix(wsBase, "http://")
	}
	target := wsBase + upstreamPath
	if r.URL.RawQuery != "" {
		target += "?" + r.URL.RawQuery
	}

	// Build clean upstream WS headers: NEVER pass Cookie, Authorization, or X-Forwarded-For.
	upHeaders := http.Header{}
	var subprotocols []string
	if rawProto := strings.TrimSpace(r.Header.Get("Sec-WebSocket-Protocol")); rawProto != "" {
		for _, part := range strings.Split(rawProto, ",") {
			if s := strings.TrimSpace(part); s != "" {
				subprotocols = append(subprotocols, s)
			}
		}
		if len(subprotocols) > 0 {
			upHeaders.Set("Sec-WebSocket-Protocol", strings.Join(subprotocols, ", "))
		}
	}

	upConn, upResp, err := p.dialer.DialContext(r.Context(), target, upHeaders)
	if err != nil {
		if upResp != nil {
			defer upResp.Body.Close()
			w.WriteHeader(upResp.StatusCode)
			_, _ = io.Copy(w, io.LimitReader(upResp.Body, 64<<10))
			return
		}
		writeProxyJSON(w, http.StatusBadGateway, `{"error":"call server unavailable"}`)
		return
	}

	respHeaders := http.Header{}
	if upConn.Subprotocol() != "" {
		respHeaders.Set("Sec-WebSocket-Protocol", upConn.Subprotocol())
	}
	upgrader := websocket.Upgrader{
		ReadBufferSize:  4096,
		WriteBufferSize: 4096,
		CheckOrigin:     func(req *http.Request) bool { return sameOriginRequest(req, true) },
	}
	clientConn, err := upgrader.Upgrade(w, r, respHeaders)
	if err != nil {
		_ = upConn.Close()
		return
	}

	// The call server refuses larger signalling messages anyway; without a limit here
	// one frame would be held in the chat's memory whole.
	clientConn.SetReadLimit(maxSignalBytes)
	upConn.SetReadLimit(maxUpstreamBytes)

	pc := &proxiedConn{
		roomID:   roomID,
		userID:   userID,
		ticketID: ticketID,
		client:   clientConn,
		upstream: upConn,
	}
	p.track(pc)
	defer func() {
		p.untrack(pc)
		pc.closeBoth(0, "")
	}()

	done := make(chan struct{}, 2)
	relay := func(dst, src *websocket.Conn) {
		defer func() { done <- struct{}{} }()
		for {
			msgType, data, err := src.ReadMessage()
			if err != nil {
				if ce, ok := err.(*websocket.CloseError); ok {
					_ = dst.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(ce.Code, ce.Text), time.Now().Add(time.Second))
				}
				return
			}
			if err := dst.WriteMessage(msgType, data); err != nil {
				return
			}
		}
	}

	go relay(upConn, clientConn)
	go relay(clientConn, upConn)
	<-done
}

func writeProxyJSON(w http.ResponseWriter, code int, body string) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_, _ = w.Write([]byte(body))
}
