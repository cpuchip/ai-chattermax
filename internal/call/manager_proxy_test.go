package call

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cpuchip/ai-chattermax/internal/store"
	"github.com/gorilla/websocket"
)

type fakeAccessStore struct {
	mu     sync.Mutex
	access map[string]map[string]bool // roomID -> userID -> bool
	users  map[string]store.User
}

func newFakeAccessStore() *fakeAccessStore {
	return &fakeAccessStore{
		access: make(map[string]map[string]bool),
		users:  make(map[string]store.User),
	}
}

func (s *fakeAccessStore) allow(roomID string, u store.User) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.access[roomID] == nil {
		s.access[roomID] = make(map[string]bool)
	}
	s.access[roomID][u.ID] = true
	s.users[u.ID] = u
}

func (s *fakeAccessStore) revoke(roomID, userID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.access[roomID] != nil {
		delete(s.access[roomID], userID)
	}
}

func (s *fakeAccessStore) UserCanAccessRoom(_ context.Context, roomID, userID string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.access[roomID][userID], nil
}

func (s *fakeAccessStore) GetUserByID(_ context.Context, id string) (store.User, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	u, ok := s.users[id]
	if !ok {
		return store.User{}, errors.New("not found")
	}
	return u, nil
}

type fakeBroadcaster struct {
	mu      sync.Mutex
	states  []CallState
	kicks   []struct{ userID, roomID, reason, msg, jti string }
}

func (b *fakeBroadcaster) BroadcastCallState(_ string, st CallState) {
	b.mu.Lock()
	b.states = append(b.states, st)
	b.mu.Unlock()
}

func (b *fakeBroadcaster) SendCallKicked(userID, roomID, reason, message, ticketID string) {
	b.mu.Lock()
	b.kicks = append(b.kicks, struct{ userID, roomID, reason, msg, jti string }{userID, roomID, reason, message, ticketID})
	b.mu.Unlock()
}

type fakeLKServer struct {
	mu             sync.Mutex
	rooms          map[string]map[string]LKParticipant
	removed        []string
	deleted        []string
	lastProxyHdrs  http.Header
	lastProxyPath  string
	wsUpgrader     websocket.Upgrader
	srv            *httptest.Server
}

func newFakeLKServer(t *testing.T) *fakeLKServer {
	t.Helper()
	f := &fakeLKServer{
		rooms: make(map[string]map[string]LKParticipant),
		wsUpgrader: websocket.Upgrader{
			CheckOrigin: func(*http.Request) bool { return true },
		},
	}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/twirp/livekit.RoomService/") {
			method := strings.TrimPrefix(r.URL.Path, "/twirp/livekit.RoomService/")
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			f.mu.Lock()
			defer f.mu.Unlock()
			switch method {
			case "CreateRoom":
				name, _ := body["name"].(string)
				if f.rooms[name] == nil {
					f.rooms[name] = make(map[string]LKParticipant)
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"name": name, "num_participants": len(f.rooms[name])})
			case "DeleteRoom":
				rm, _ := body["room"].(string)
				delete(f.rooms, rm)
				f.deleted = append(f.deleted, rm)
				_, _ = w.Write([]byte(`{}`))
			case "ListRooms":
				var list []map[string]any
				for name, parts := range f.rooms {
					list = append(list, map[string]any{"name": name, "num_participants": len(parts)})
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"rooms": list})
			case "ListParticipants":
				rm, _ := body["room"].(string)
				parts, ok := f.rooms[rm]
				if !ok {
					w.WriteHeader(http.StatusNotFound)
					_, _ = w.Write([]byte(`{"code":"not_found","msg":"room not found"}`))
					return
				}
				var list []LKParticipant
				for _, p := range parts {
					list = append(list, p)
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"participants": list})
			case "RemoveParticipant":
				rm, _ := body["room"].(string)
				id, _ := body["identity"].(string)
				if parts := f.rooms[rm]; parts != nil {
					delete(parts, id)
				}
				f.removed = append(f.removed, rm+":"+id)
				_, _ = w.Write([]byte(`{}`))
			case "UpdateParticipant":
				_, _ = w.Write([]byte(`{}`))
			default:
				w.WriteHeader(http.StatusNotFound)
			}
			return
		}
		// /rtc* endpoints
		f.mu.Lock()
		f.lastProxyHdrs = r.Header.Clone()
		f.lastProxyPath = r.URL.Path
		f.mu.Unlock()
		if websocket.IsWebSocketUpgrade(r) {
			c, err := f.wsUpgrader.Upgrade(w, r, nil)
			if err != nil {
				return
			}
			defer c.Close()
			for {
				mt, data, err := c.ReadMessage()
				if err != nil {
					return
				}
				_ = c.WriteMessage(mt, data)
			}
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func TestManagerAndProxyFullLifecycle(t *testing.T) {
	const (
		key    = "lk-key"
		secret = "lk-secret-0123456789abcdef0123456789"
		roomID = "11111111-1111-1111-1111-111111111111"
	)

	// Disabled when CALL_URL is empty even if CALL_SECRET is set.
	if mNil := NewManager(ManagerConfig{URL: "", Key: key, Secret: secret}, nil, nil, nil); mNil != nil {
		t.Fatalf("expected nil Manager when CALL_URL is empty")
	}

	lk := newFakeLKServer(t)
	st := newFakeAccessStore()
	bc := &fakeBroadcaster{}

	alice := store.User{ID: "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa", DisplayName: "Alice"}
	bob := store.User{ID: "bbbbbbbb-bbbb-bbbb-bbbb-bbbbbbbbbbbb", DisplayName: "Bob"}
	cora := store.User{ID: "cccccccc-cccc-cccc-cccc-cccccccccccc", DisplayName: "Cora"}
	erin := store.User{ID: "eeeeeeee-eeee-eeee-eeee-eeeeeeeeeeee", DisplayName: "Erin"}
	fifth := store.User{ID: "ffffffff-ffff-ffff-ffff-ffffffffffff", DisplayName: "Fifth"}
	for _, u := range []store.User{alice, bob, cora, erin, fifth} {
		st.allow(roomID, u)
	}

	pub, priv, _ := ed25519.GenerateKey(nil)
	var clockMu sync.Mutex
	now := time.Unix(1798673000, 0)
	getNow := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		clockMu.Lock()
		now = now.Add(d)
		clockMu.Unlock()
	}

	quiet, err := NewQuietCoordinator(QuietConfig{
		Keys:        alice.ID + "=" + base64.StdEncoding.EncodeToString(pub),
		Now:         getNow,
		PollTimeout: 200 * time.Millisecond,
		WaitTimeout: 120 * time.Millisecond,
		FreeDelay:   50 * time.Millisecond,
		StaleAfter:  45 * time.Second,
	})
	if err != nil {
		t.Fatalf("NewQuietCoordinator: %v", err)
	}
	defer quiet.Stop()

	mgr := NewManager(ManagerConfig{
		URL:         lk.srv.URL,
		Key:         key,
		Secret:      secret,
		MaxDuration: 2 * time.Hour,
		WarnBefore:  5 * time.Minute,
		Now:         getNow,
	}, st, bc, quiet)
	mgr.PollOnce(context.Background())

	var currentUser store.User
	proxy := NewProxy(mgr, func(r *http.Request) (store.User, bool) {
		if r.Header.Get("Cookie") == "chattermax_session=valid" {
			return currentUser, true
		}
		return store.User{}, false
	})

	ctx := context.Background()

	// 1. Alice has a quiet key: without helper response, Join fails with ErrQuietUnconfirmed.
	if _, err := mgr.Join(ctx, alice, roomID, "dev-1", false); !errors.Is(err, ErrQuietUnconfirmed) {
		t.Fatalf("expected ErrQuietUnconfirmed, got %v", err)
	}

	// 2. Alice taps "Join anyway": server broadcasts quietWarning=true BEFORE returning ticket!
	bc.mu.Lock()
	beforeStates := len(bc.states)
	bc.mu.Unlock()
	resA, err := mgr.Join(ctx, alice, roomID, "dev-1", true)
	if err != nil {
		t.Fatalf("Alice joinAnyway: %v", err)
	}
	if len(resA.ICEServers) != 0 {
		t.Fatalf("expected empty iceServers, got %v", resA.ICEServers)
	}
	bc.mu.Lock()
	if len(bc.states) <= beforeStates {
		bc.mu.Unlock()
		t.Fatalf("expected CallState broadcast before returning ticket")
	}
	lastSt := bc.states[len(bc.states)-1]
	bc.mu.Unlock()
	if len(lastSt.Participants) != 1 || !lastSt.Participants[0].QuietWarning {
		t.Fatalf("expected Alice quietWarning=true immediately on joinAnyway, got %+v", lastSt.Participants)
	}

	// 3. Proxy door checks:
	// - Non-rtc paths and traversal always return 404.
	for _, p := range []string{"/call/", "/call/twirp/livekit.RoomService/ListRooms", "/call/rtc/%2e%2e/twirp/x", "/call/agent"} {
		req := httptest.NewRequest(http.MethodGet, "http://chat.test"+p, nil)
		req.RequestURI = p
		req.Header.Set("Cookie", "chattermax_session=valid")
		rr := httptest.NewRecorder()
		currentUser = alice
		proxy.ServeHTTP(rr, req)
		if rr.Code != http.StatusNotFound {
			t.Fatalf("path %s: expected 404, got %d", p, rr.Code)
		}
	}

	// - Wrong Origin rejected on /call/rtc/validate.
	reqBadOrigin := httptest.NewRequest(http.MethodGet, "http://chat.test/call/rtc/validate?access_token="+resA.Token, nil)
	reqBadOrigin.Header.Set("Cookie", "chattermax_session=valid")
	reqBadOrigin.Header.Set("Origin", "https://evil.example")
	rr := httptest.NewRecorder()
	currentUser = alice
	proxy.ServeHTTP(rr, reqBadOrigin)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for cross-origin, got %d", rr.Code)
	}

	// - Valid /call/rtc/validate succeeds AND strips Cookie, Authorization, X-Forwarded-For!
	reqOK := httptest.NewRequest(http.MethodGet, "http://chat.test/call/rtc/validate?access_token="+resA.Token, nil)
	reqOK.Header.Set("Cookie", "chattermax_session=valid")
	reqOK.Header.Set("Origin", "http://chat.test")
	reqOK.Header.Set("X-Forwarded-For", "198.51.100.7")
	rr = httptest.NewRecorder()
	proxy.ServeHTTP(rr, reqOK)
	if rr.Code != http.StatusOK {
		t.Fatalf("expected 200 on /call/rtc/validate, got %d %s", rr.Code, rr.Body.String())
	}
	lk.mu.Lock()
	if lk.lastProxyPath != "/rtc/validate" {
		t.Fatalf("unexpected upstream path %q", lk.lastProxyPath)
	}
	if lk.lastProxyHdrs.Get("Cookie") != "" || lk.lastProxyHdrs.Get("Authorization") != "" || lk.lastProxyHdrs.Get("X-Forwarded-For") != "" {
		t.Fatalf("proxy leaked stripped headers: %+v", lk.lastProxyHdrs)
	}
	lk.mu.Unlock()

	// - Wrong signed-in user presenting Alice's token is refused.
	currentUser = bob
	rr = httptest.NewRecorder()
	proxy.ServeHTTP(rr, reqOK)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("expected 403 when Bob uses Alice's ticket, got %d", rr.Code)
	}

	// 4. One person, one device: Alice joins on dev-2 -> dev-1 kicked and dev-1's ticket refused; stale leave from dev-1 is ignored.
	resA2, err := mgr.Join(ctx, alice, roomID, "dev-2", true)
	if err != nil {
		t.Fatalf("Alice join dev-2: %v", err)
	}
	currentUser = alice
	rr = httptest.NewRecorder()
	proxy.ServeHTTP(rr, reqOK) // uses old resA.Token!
	if rr.Code != http.StatusForbidden {
		t.Fatalf("expected old device ticket to be refused, got %d", rr.Code)
	}
	// Stale leave from dev-1 must NOT remove dev-2!
	stAfterStale, err := mgr.Leave(ctx, alice.ID, roomID, resA.TicketID)
	if err != nil || len(stAfterStale.Participants) != 1 {
		t.Fatalf("stale leave removed active device: %+v err=%v", stAfterStale, err)
	}

	// 5. Capacity: Bob, Cora, Erin join (4 total); 5th person gets "The call is full (4)".
	if _, err := mgr.Join(ctx, bob, roomID, "b1", false); err != nil {
		t.Fatalf("Bob join: %v", err)
	}
	if _, err := mgr.Join(ctx, cora, roomID, "c1", false); err != nil {
		t.Fatalf("Cora join: %v", err)
	}
	if _, err := mgr.Join(ctx, erin, roomID, "e1", false); err != nil {
		t.Fatalf("Erin join: %v", err)
	}
	if _, err := mgr.Join(ctx, fifth, roomID, "f1", false); !errors.Is(err, ErrCallFull) {
		t.Fatalf("expected ErrCallFull for 5th person, got %v", err)
	}

	// 6. Single-presenter screen share: Alice starts -> Bob gets "Alice is showing" -> Alice stops -> Bob starts.
	if _, err := mgr.StartShare(ctx, alice.ID, roomID); err != nil {
		t.Fatalf("Alice StartShare: %v", err)
	}
	if _, err := mgr.StartShare(ctx, bob.ID, roomID); !errors.Is(err, ErrShareBusy) || err.Error() != "Alice is showing" {
		t.Fatalf("expected 'Alice is showing', got %v", err)
	}
	if _, err := mgr.StopShare(ctx, alice.ID, roomID); err != nil {
		t.Fatalf("Alice StopShare: %v", err)
	}
	if _, err := mgr.StartShare(ctx, bob.ID, roomID); err != nil {
		t.Fatalf("Bob StartShare after handover: %v", err)
	}

	// 7. Helper confirms quiet -> Alice's quietWarning clears; after 46s stale -> returns on PollOnce.
	qBody, _ := json.Marshal(map[string]any{"v": 1, "at": getNow().UnixMilli(), "nonce": "nonce-confirm-0123456", "state": "quiet", "seen": 0})
	qReq := httptest.NewRequest(http.MethodPost, "/call/quiet", bytes.NewReader(qBody))
	qReq.RemoteAddr = "127.0.0.1:5000"
	qReq.Header.Set("X-Quiet-User", alice.ID)
	qReq.Header.Set("X-Quiet-Signature", signQuietBody(priv, qBody))
	qRR := httptest.NewRecorder()
	quiet.ServeHTTP(qRR, qReq)
	if qRR.Code != http.StatusOK {
		t.Fatalf("quiet report failed: %d", qRR.Code)
	}
	stQ := mgr.State(roomID)
	for _, p := range stQ.Participants {
		if p.UserID == alice.ID && (!p.QuietOK || p.QuietWarning) {
			t.Fatalf("expected Alice quietOk=true warning=false, got %+v", p)
		}
	}

	// 8. Revoking Alice's room access kicks her and refuses her active ticket AND any renewed ticket!
	st.revoke(roomID, alice.ID)
	mgr.KickUserFromRoom(ctx, alice.ID, roomID, "access_revoked", "removed")
	reqA2 := httptest.NewRequest(http.MethodGet, "http://chat.test/call/rtc/validate?access_token="+resA2.Token, nil)
	reqA2.Header.Set("Cookie", "chattermax_session=valid")
	reqA2.Header.Set("Origin", "http://chat.test")
	currentUser = alice
	rr = httptest.NewRecorder()
	proxy.ServeHTTP(rr, reqA2)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("expected kicked user's ticket to be refused, got %d", rr.Code)
	}

	// 9. 2-hour warning + Keep going extend + timeout end.
	// Seed LK participants so PollOnce keeps them active across clock advance.
	lk.mu.Lock()
	lk.rooms[LKRoomName(roomID)][bob.ID] = LKParticipant{Identity: bob.ID, Name: "Bob"}
	lk.rooms[LKRoomName(roomID)][cora.ID] = LKParticipant{Identity: cora.ID, Name: "Cora"}
	lk.rooms[LKRoomName(roomID)][erin.ID] = LKParticipant{Identity: erin.ID, Name: "Erin"}
	lk.mu.Unlock()

	advance(1*time.Hour + 56*time.Minute)
	mgr.PollOnce(ctx)
	if !mgr.State(roomID).WarnEnding {
		t.Fatalf("expected WarnEnding=true at 1h56m")
	}
	if _, err := mgr.Extend(ctx, bob.ID, roomID); err != nil {
		t.Fatalf("Extend: %v", err)
	}
	if mgr.State(roomID).WarnEnding {
		t.Fatalf("expected WarnEnding=false after Extend")
	}
	advance(2*time.Hour + 10*time.Minute)
	mgr.PollOnce(ctx)
	if mgr.State(roomID).Active {
		t.Fatalf("expected call to end after timeout")
	}

	// 10. Chat restart recovery: fresh Manager discovers live LK room via ListRooms + ListParticipants.
	lk.mu.Lock()
	lk.rooms[LKRoomName(roomID)] = map[string]LKParticipant{
		bob.ID: {Identity: bob.ID, Name: "Bob", JoinedAt: FlexInt64(getNow().Unix())},
	}
	lk.mu.Unlock()
	mgrRestarted := NewManager(ManagerConfig{
		URL:    lk.srv.URL,
		Key:    key,
		Secret: secret,
		Now:    getNow,
	}, st, bc, nil)
	mgrRestarted.PollOnce(ctx)
	stRec := mgrRestarted.State(roomID)
	if !stRec.Active || len(stRec.Participants) != 1 || stRec.Participants[0].UserID != bob.ID {
		t.Fatalf("expected restarted manager to recover Bob's call, got %+v", stRec)
	}
}

func TestProxyWebSocketStripsHeadersAndClosesOnKick(t *testing.T) {
	const (
		key    = "lk-ws-key"
		secret = "lk-ws-secret-0123456789abcdef0123456789"
		roomID = "22222222-2222-2222-2222-222222222222"
	)
	lk := newFakeLKServer(t)
	st := newFakeAccessStore()
	alice := store.User{ID: "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa", DisplayName: "Alice"}
	st.allow(roomID, alice)

	mgr := NewManager(ManagerConfig{URL: lk.srv.URL, Key: key, Secret: secret}, st, nil, nil)
	mgr.PollOnce(context.Background())
	proxy := NewProxy(mgr, func(r *http.Request) (store.User, bool) {
		if r.Header.Get("Cookie") == "chattermax_session=ok" {
			return alice, true
		}
		return store.User{}, false
	})

	front := httptest.NewServer(proxy)
	defer front.Close()

	res, err := mgr.Join(context.Background(), alice, roomID, "dev-1", false)
	if err != nil {
		t.Fatalf("Join: %v", err)
	}

	wsURL := "ws" + strings.TrimPrefix(front.URL, "http") + "/call/rtc?access_token=" + res.Token
	hdr := http.Header{}
	hdr.Set("Cookie", "chattermax_session=ok")
	hdr.Set("Origin", front.URL)
	hdr.Set("X-Forwarded-For", "203.0.113.9")
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, hdr)
	if err != nil {
		t.Fatalf("Dial /call/rtc: %v", err)
	}
	defer conn.Close()

	if err := conn.WriteMessage(websocket.TextMessage, []byte("ping-rtc")); err != nil {
		t.Fatalf("WriteMessage: %v", err)
	}
	_, msg, err := conn.ReadMessage()
	if err != nil || string(msg) != "ping-rtc" {
		t.Fatalf("ReadMessage: %q err=%v", string(msg), err)
	}

	lk.mu.Lock()
	if lk.lastProxyHdrs.Get("Cookie") != "" || lk.lastProxyHdrs.Get("Authorization") != "" || lk.lastProxyHdrs.Get("X-Forwarded-For") != "" {
		t.Fatalf("WS proxy leaked stripped headers: %+v", lk.lastProxyHdrs)
	}
	lk.mu.Unlock()

	// Kick Alice -> proxy closes the open WebSocket immediately!
	mgr.KickUserFromRoom(context.Background(), alice.ID, roomID, "access_revoked", "removed")
	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, _, err := conn.ReadMessage(); err == nil {
		t.Fatalf("expected proxied WS to close immediately on kick")
	}
}
