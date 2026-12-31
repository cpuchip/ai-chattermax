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
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cpuchip/ai-chattermax/internal/store"
	"github.com/gorilla/websocket"
)

func postQuietSigned(q *QuietCoordinator, uid string, priv ed25519.PrivateKey, now time.Time, nonce, st string, seen int64) *httptest.ResponseRecorder {
	body, _ := json.Marshal(map[string]any{
		"v":     1,
		"at":    now.UnixMilli(),
		"nonce": nonce,
		"state": st,
		"seen":  seen,
	})
	req := httptest.NewRequest(http.MethodPost, "/call/quiet", bytes.NewReader(body))
	req.RemoteAddr = "10.0.0.5:43210"
	req.Header.Set("X-Quiet-User", uid)
	req.Header.Set("X-Quiet-Signature", signQuietBody(priv, body))
	rr := httptest.NewRecorder()
	q.ServeHTTP(rr, req)
	return rr
}

// Before the first full poll round (ListRooms + ListParticipants), both /call/quiet
// and /call/rtc* must return 503 (never "free" and never 403).
func TestBeforeFirstPollRoundReturns503ThenRecovers(t *testing.T) {
	const (
		key    = "lk-k"
		secret = "lk-s-0123456789abcdef0123456789abcdef"
		roomID = "11111111-1111-1111-1111-111111111111"
	)
	alice := store.User{ID: "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa", DisplayName: "Alice"}
	st := newFakeAccessStore()
	st.allow(roomID, alice)

	pub, priv, _ := ed25519.GenerateKey(nil)
	now := time.Unix(1798674000, 0)

	var lkDown atomic.Bool
	lkDown.Store(true)
	lk := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if lkDown.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/twirp/livekit.RoomService/ListRooms") {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"rooms": []map[string]any{{"name": LKRoomName(roomID), "num_participants": 1, "creation_time": strconv.FormatInt(now.Unix()-60, 10)}},
			})
			return
		}
		if strings.HasPrefix(r.URL.Path, "/twirp/livekit.RoomService/ListParticipants") {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"participants": []map[string]any{{"identity": alice.ID, "name": "Alice", "joined_at": strconv.FormatInt(now.Unix()-60, 10)}},
			})
			return
		}
		if r.URL.Path == "/rtc/validate" {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("ok"))
			return
		}
		_, _ = w.Write([]byte(`{}`))
	}))
	defer lk.Close()

	quiet, err := NewQuietCoordinator(QuietConfig{
		Keys:        alice.ID + "=" + base64.StdEncoding.EncodeToString(pub),
		Now:         func() time.Time { return now },
		PollTimeout: 50 * time.Millisecond,
		WaitTimeout: 100 * time.Millisecond,
		FreeDelay:   50 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer quiet.Stop()

	mgr := NewManager(ManagerConfig{
		URL:    lk.URL,
		Key:    key,
		Secret: secret,
		Now:    func() time.Time { return now },
	}, st, nil, quiet)
	proxy := NewProxy(mgr, func(*http.Request) (store.User, bool) { return alice, true })

	// Old ticket Alice got before the chat restarted.
	oldTok, err := ParticipantToken(key, secret, LKRoomName(roomID), alice.ID, "Alice", "jti-before-restart", 5*time.Minute, now)
	if err != nil {
		t.Fatal(err)
	}

	// 1. Before any PollOnce: /call/quiet MUST answer 503, and /call/rtc/validate MUST answer 503 (NOT 403!).
	rrQ := postQuietSigned(quiet, alice.ID, priv, now, "nonce-pre-round-0001", "quiet", 0)
	if rrQ.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 on /call/quiet before first round, got %d (%s)", rrQ.Code, rrQ.Body.String())
	}
	reqRTC := httptest.NewRequest(http.MethodGet, "http://chat.test/call/rtc/validate?access_token="+oldTok, nil)
	reqRTC.Header.Set("Origin", "http://chat.test")
	rrRTC := httptest.NewRecorder()
	proxy.ServeHTTP(rrRTC, reqRTC)
	if rrRTC.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 on /call/rtc/validate before first round, got %d (%s)", rrRTC.Code, rrRTC.Body.String())
	}

	// 2. PollOnce while LiveKit is still unreachable -> STILL 503!
	mgr.PollOnce(context.Background())
	rrQ2 := postQuietSigned(quiet, alice.ID, priv, now, "nonce-pre-round-0002", "quiet", 0)
	if rrQ2.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 on /call/quiet while LiveKit unreachable, got %d (%s)", rrQ2.Code, rrQ2.Body.String())
	}
	rrRTC2 := httptest.NewRecorder()
	proxy.ServeHTTP(rrRTC2, reqRTC)
	if rrRTC2.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 on /call/rtc/validate while LiveKit unreachable, got %d", rrRTC2.Code)
	}

	// 3. LiveKit answers -> first full round succeeds -> /call/quiet answers 200 want="quiet" AND old ticket works (200)!
	lkDown.Store(false)
	mgr.PollOnce(context.Background())
	rrQ3 := postQuietSigned(quiet, alice.ID, priv, now, "nonce-post-round-0003", "quiet", 0)
	if rrQ3.Code != http.StatusOK || !strings.Contains(rrQ3.Body.String(), `"want":"quiet"`) {
		t.Fatalf("expected 200 want:quiet after recovery round, got %d %s", rrQ3.Code, rrQ3.Body.String())
	}
	rrRTC3 := httptest.NewRecorder()
	proxy.ServeHTTP(rrRTC3, reqRTC)
	if rrRTC3.Code != http.StatusOK {
		t.Fatalf("expected 200 on /call/rtc/validate with old ticket after recovery, got %d %s", rrRTC3.Code, rrRTC3.Body.String())
	}
}

// Leave followed immediately by Join while DeleteRoom is slow must serialize
// DeleteRoom before CreateRoom and must not flip want back to "free" mid-call.
func TestLeaveThenImmediateJoinNeverFreesMidCall(t *testing.T) {
	const (
		key    = "lk-k"
		secret = "lk-s-0123456789abcdef0123456789abcdef"
		roomID = "22222222-2222-2222-2222-222222222222"
	)
	alice := store.User{ID: "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa", DisplayName: "Alice"}
	st := newFakeAccessStore()
	st.allow(roomID, alice)

	pub, priv, _ := ed25519.GenerateKey(nil)
	now := time.Unix(1798674000, 0)

	removeStarted := make(chan struct{})
	releaseRemove := make(chan struct{})
	var removeSlow atomic.Bool

	lk := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/DeleteRoom") && removeSlow.Load() {
			close(removeStarted)
			<-releaseRemove
		}
		if strings.HasSuffix(r.URL.Path, "/ListRooms") {
			_, _ = w.Write([]byte(`{"rooms":[]}`))
			return
		}
		_, _ = w.Write([]byte(`{}`))
	}))
	defer lk.Close()

	quiet, _ := NewQuietCoordinator(QuietConfig{
		Keys:        alice.ID + "=" + base64.StdEncoding.EncodeToString(pub),
		Now:         func() time.Time { return now },
		PollTimeout: 30 * time.Millisecond,
		WaitTimeout: 200 * time.Millisecond,
		FreeDelay:   60 * time.Millisecond,
	})
	defer quiet.Stop()

	mgr := NewManager(ManagerConfig{
		URL:    lk.URL,
		Key:    key,
		Secret: secret,
		Now:    func() time.Time { return now },
	}, st, nil, quiet)
	mgr.PollOnce(context.Background())

	// Alice joins first call.
	res1, err := mgr.Join(context.Background(), alice, roomID, "dev-1", true)
	if err != nil {
		t.Fatal(err)
	}

	// Start slow Leave (DeleteRoom blocks); while DeleteRoom is in flight, Alice taps Join again!
	removeSlow.Store(true)
	leaveDone := make(chan struct{})
	go func() {
		defer close(leaveDone)
		_, _ = mgr.Leave(context.Background(), alice.ID, roomID, res1.TicketID)
	}()
	<-removeStarted

	// Rejoin concurrently while slow Leave holds the per-channel lock:
	// Join waits for DeleteRoom to finish (never raced by DeleteRoom) and holds want="quiet".
	rejoinErr := make(chan error, 1)
	go func() {
		_, err := mgr.Join(context.Background(), alice, roomID, "dev-2", true)
		rejoinErr <- err
	}()
	time.Sleep(25 * time.Millisecond)
	close(releaseRemove)
	<-leaveDone
	if err := <-rejoinErr; err != nil {
		t.Fatalf("rejoin: %v", err)
	}

	// Wait past FreeDelay (60ms): helper MUST still receive want="quiet"!
	time.Sleep(110 * time.Millisecond)
	rr := postQuietSigned(quiet, alice.ID, priv, now, "nonce-still-quiet-0001", "quiet", 0)
	if rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), `"want":"quiet"`) {
		t.Fatalf("expected want:quiet to hold after leave+rejoin race, got %d %s", rr.Code, rr.Body.String())
	}
}

// All failure exits from Join (lost access, call full, CreateRoom error, token error)
// must return want back to "free" instead of leaving the device quiet forever.
func TestJoinErrorExitsReleaseQuietWish(t *testing.T) {
	const (
		key    = "lk-k"
		secret = "lk-s-0123456789abcdef0123456789abcdef"
		roomID = "33333333-3333-3333-3333-333333333333"
	)
	alice := store.User{ID: "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa", DisplayName: "Alice"}
	bob := store.User{ID: "bbbbbbbb-bbbb-bbbb-bbbb-bbbbbbbbbbbb", DisplayName: "Bob"}
	cora := store.User{ID: "cccccccc-cccc-cccc-cccc-cccccccccccc", DisplayName: "Cora"}
	erin := store.User{ID: "eeeeeeee-eeee-eeee-eeee-eeeeeeeeeeee", DisplayName: "Erin"}
	fifth := store.User{ID: "ffffffff-ffff-ffff-ffff-ffffffffffff", DisplayName: "Fifth"}

	pub, priv, _ := ed25519.GenerateKey(nil)
	now := time.Unix(1798674000, 0)

	t.Run("CreateRoom fails releases quiet", func(t *testing.T) {
		st := newFakeAccessStore()
		st.allow(roomID, alice)
		lk := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "/CreateRoom") {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			_, _ = w.Write([]byte(`{"rooms":[]}`))
		}))
		defer lk.Close()
		quiet, _ := NewQuietCoordinator(QuietConfig{
			Keys:        alice.ID + "=" + base64.StdEncoding.EncodeToString(pub),
			Now:         func() time.Time { return now },
			PollTimeout: 20 * time.Millisecond,
			FreeDelay:   40 * time.Millisecond,
		})
		defer quiet.Stop()
		mgr := NewManager(ManagerConfig{URL: lk.URL, Key: key, Secret: secret, Now: func() time.Time { return now }}, st, nil, quiet)
		mgr.PollOnce(context.Background())

		if _, err := mgr.Join(context.Background(), alice, roomID, "d1", true); err == nil {
			t.Fatalf("expected CreateRoom failure")
		}
		mgr.PollOnce(context.Background())
		time.Sleep(80 * time.Millisecond)
		rr := postQuietSigned(quiet, alice.ID, priv, now, "nonce-err-create-0001", "quiet", 0)
		if rr.Code != 200 || !strings.Contains(rr.Body.String(), `"want":"free"`) {
			t.Fatalf("expected want:free after CreateRoom failure, got %d %s", rr.Code, rr.Body.String())
		}
	})

	t.Run("Call full after wait releases quiet", func(t *testing.T) {
		st := newFakeAccessStore()
		for _, u := range []store.User{alice, bob, cora, erin, fifth} {
			st.allow(roomID, u)
		}
		lk := newFakeLKServer(t)
		quiet, _ := NewQuietCoordinator(QuietConfig{
			Keys:        alice.ID + "=" + base64.StdEncoding.EncodeToString(pub),
			Now:         func() time.Time { return now },
			PollTimeout: 20 * time.Millisecond,
			WaitTimeout: 400 * time.Millisecond,
			FreeDelay:   40 * time.Millisecond,
		})
		defer quiet.Stop()
		mgr := NewManager(ManagerConfig{URL: lk.srv.URL, Key: key, Secret: secret, Now: func() time.Time { return now }}, st, nil, quiet)
		mgr.PollOnce(context.Background())

		// 3 already in call so Alice passes initial cap check, then 4th joins while Alice waits on quiet!
		for _, u := range []store.User{bob, cora, erin} {
			if _, err := mgr.Join(context.Background(), u, roomID, u.ID, false); err != nil {
				t.Fatal(err)
			}
		}
		joinErr := make(chan error, 1)
		go func() {
			_, err := mgr.Join(context.Background(), alice, roomID, "a1", false)
			joinErr <- err
		}()
		time.Sleep(30 * time.Millisecond)
		// 4th person takes the last seat, then Alice's helper confirms quiet.
		if _, err := mgr.Join(context.Background(), fifth, roomID, "f1", false); err != nil {
			t.Fatal(err)
		}
		_ = postQuietSigned(quiet, alice.ID, priv, now, "nonce-full-confirm-01", "quiet", 0)
		if err := <-joinErr; !errors.Is(err, ErrCallFull) {
			t.Fatalf("expected ErrCallFull, got %v", err)
		}
		mgr.PollOnce(context.Background())
		time.Sleep(80 * time.Millisecond)
		rr := postQuietSigned(quiet, alice.ID, priv, now, "nonce-full-check-0002", "quiet", 0)
		if rr.Code != 200 || !strings.Contains(rr.Body.String(), `"want":"free"`) {
			t.Fatalf("expected want:free after late ErrCallFull, got %d %s", rr.Code, rr.Body.String())
		}
	})

	t.Run("Access revoked during wait releases quiet", func(t *testing.T) {
		st := newFakeAccessStore()
		st.allow(roomID, alice)
		lk := newFakeLKServer(t)
		quiet, _ := NewQuietCoordinator(QuietConfig{
			Keys:        alice.ID + "=" + base64.StdEncoding.EncodeToString(pub),
			Now:         func() time.Time { return now },
			PollTimeout: 20 * time.Millisecond,
			WaitTimeout: 400 * time.Millisecond,
			FreeDelay:   40 * time.Millisecond,
		})
		defer quiet.Stop()
		mgr := NewManager(ManagerConfig{URL: lk.srv.URL, Key: key, Secret: secret, Now: func() time.Time { return now }}, st, nil, quiet)
		mgr.PollOnce(context.Background())

		joinErr := make(chan error, 1)
		go func() {
			_, err := mgr.Join(context.Background(), alice, roomID, "a1", false)
			joinErr <- err
		}()
		time.Sleep(30 * time.Millisecond)
		st.revoke(roomID, alice.ID)
		_ = postQuietSigned(quiet, alice.ID, priv, now, "nonce-rev-confirm-001", "quiet", 0)
		if err := <-joinErr; !errors.Is(err, ErrRoomNotFound) {
			t.Fatalf("expected ErrRoomNotFound, got %v", err)
		}
		mgr.PollOnce(context.Background())
		time.Sleep(80 * time.Millisecond)
		rr := postQuietSigned(quiet, alice.ID, priv, now, "nonce-rev-check-00002", "quiet", 0)
		if rr.Code != 200 || !strings.Contains(rr.Body.String(), `"want":"free"`) {
			t.Fatalf("expected want:free after access revoked during wait, got %d %s", rr.Code, rr.Body.String())
		}
	})
}

// Strangers flooding invalid requests from the same proxy IP must not block
// a validly signed quiet helper request.
func TestQuietGoodSignatureNotBlockedByStrangerFlood(t *testing.T) {
	pub, priv, _ := ed25519.GenerateKey(nil)
	now := time.Unix(1798674000, 0)
	q, err := NewQuietCoordinator(QuietConfig{
		Keys:        "u-alice=" + base64.StdEncoding.EncodeToString(pub),
		Now:         func() time.Time { return now },
		PollTimeout: 20 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer q.Stop()

	// Flood 70 bad requests from the exact same IP (e.g. reverse proxy).
	got429 := false
	for i := 0; i < 70; i++ {
		req := httptest.NewRequest(http.MethodPost, "/call/quiet", strings.NewReader(`{"v":1,"at":1,"nonce":"bad-nonce-00000000","state":"quiet","seen":0}`))
		req.RemoteAddr = "10.0.0.5:43210"
		req.Header.Set("X-Quiet-User", "u-stranger")
		req.Header.Set("X-Quiet-Signature", base64.StdEncoding.EncodeToString(make([]byte, ed25519.SignatureSize)))
		rr := httptest.NewRecorder()
		q.ServeHTTP(rr, req)
		if rr.Code == http.StatusTooManyRequests {
			got429 = true
		}
	}
	if !got429 {
		t.Fatalf("expected bad requests to hit 429 eventually")
	}

	// Valid signed helper from the exact same IP MUST STILL succeed with 200!
	rr := postQuietSigned(q, "u-alice", priv, now, "nonce-valid-after-flood-1", "quiet", 0)
	if rr.Code != http.StatusOK {
		t.Fatalf("expected valid signed request to pass despite stranger flood, got %d (%s)", rr.Code, rr.Body.String())
	}
}

// Extend sets endsAt to at most now + 2h (tapping repeatedly does not stack hours).
func TestExtendCapsAtMaxDurationFromNow(t *testing.T) {
	const (
		key    = "lk-k"
		secret = "lk-s-0123456789abcdef0123456789abcdef"
		roomID = "44444444-4444-4444-4444-444444444444"
	)
	alice := store.User{ID: "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa", DisplayName: "Alice"}
	st := newFakeAccessStore()
	st.allow(roomID, alice)
	lk := newFakeLKServer(t)

	var clockMu sync.Mutex
	now := time.Unix(1798674000, 0).UTC()
	getNow := func() time.Time { clockMu.Lock(); defer clockMu.Unlock(); return now }

	mgr := NewManager(ManagerConfig{
		URL:         lk.srv.URL,
		Key:         key,
		Secret:      secret,
		MaxDuration: 2 * time.Hour,
		WarnBefore:  5 * time.Minute,
		Now:         getNow,
	}, st, nil, nil)
	mgr.PollOnce(context.Background())

	if _, err := mgr.Join(context.Background(), alice, roomID, "a1", false); err != nil {
		t.Fatal(err)
	}
	// Tap Extend three times right away: endsAt must stay at most now + 2h!
	var last CallState
	for i := 0; i < 3; i++ {
		var err error
		last, err = mgr.Extend(context.Background(), alice.ID, roomID)
		if err != nil {
			t.Fatal(err)
		}
	}
	parsedEnd, err := time.Parse(time.RFC3339, last.EndsAt)
	if err != nil {
		t.Fatal(err)
	}
	maxAllowed := getNow().Add(2 * time.Hour)
	if parsedEnd.After(maxAllowed) {
		t.Fatalf("Extend stacked past now+2h: got %s, max allowed %s", parsedEnd, maxAllowed)
	}
}

// Once LiveKit reports a participant in ListParticipants at or after their join time,
// initial connect grace (20s) is over; if they vanish on a page reload 1s later,
// the next PollOnce drops them immediately instead of leaving a 20s ghost.
func TestGraceClearedOnceSeenInLiveKit(t *testing.T) {
	const (
		key    = "lk-k"
		secret = "lk-s-0123456789abcdef0123456789abcdef"
		roomID = "55555555-5555-5555-5555-555555555555"
	)
	alice := store.User{ID: "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa", DisplayName: "Alice"}
	bob := store.User{ID: "bbbbbbbb-bbbb-bbbb-bbbb-bbbbbbbbbbbb", DisplayName: "Bob"}
	st := newFakeAccessStore()
	st.allow(roomID, alice)
	st.allow(roomID, bob)

	var clockMu sync.Mutex
	now := time.Unix(1798674000, 0).UTC()
	getNow := func() time.Time { clockMu.Lock(); defer clockMu.Unlock(); return now }
	advance := func(d time.Duration) { clockMu.Lock(); now = now.Add(d); clockMu.Unlock() }

	var bobInLK atomic.Bool
	bobInLK.Store(true)
	lk := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/ListRooms") {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"rooms": []map[string]any{{"name": LKRoomName(roomID), "num_participants": 2, "creation_time": strconv.FormatInt(getNow().Unix(), 10)}},
			})
			return
		}
		if strings.HasSuffix(r.URL.Path, "/ListParticipants") {
			parts := []map[string]any{{"identity": alice.ID, "name": "Alice", "joined_at": strconv.FormatInt(getNow().Unix(), 10)}}
			if bobInLK.Load() {
				parts = append(parts, map[string]any{"identity": bob.ID, "name": "Bob", "joined_at": strconv.FormatInt(getNow().Unix(), 10)})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"participants": parts})
			return
		}
		_, _ = w.Write([]byte(`{}`))
	}))
	defer lk.Close()

	mgr := NewManager(ManagerConfig{URL: lk.URL, Key: key, Secret: secret, Now: getNow}, st, nil, nil)
	if _, err := mgr.Join(context.Background(), alice, roomID, "a1", false); err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.Join(context.Background(), bob, roomID, "b1", false); err != nil {
		t.Fatal(err)
	}

	// First poll sees BOTH Alice and Bob present in LiveKit (clears connect grace).
	advance(1 * time.Second)
	mgr.PollOnce(context.Background())
	if got := len(mgr.State(roomID).Participants); got != 2 {
		t.Fatalf("expected 2 participants while both in LK, got %d", got)
	}

	// Bob reloads / drops 2 seconds later (still well inside the 20s initial grace).
	bobInLK.Store(false)
	advance(2 * time.Second)
	mgr.PollOnce(context.Background())

	stAfter := mgr.State(roomID)
	if len(stAfter.Participants) != 1 || stAfter.Participants[0].UserID != alice.ID {
		t.Fatalf("expected Bob dropped immediately after vanishing from LK, got %+v", stAfter.Participants)
	}
}

// A call kept going past its original duration must not end immediately when
// rediscovered after a chat restart; it keeps at least the warning window.
func TestRediscoveredExtendedCallSurvivesRestart(t *testing.T) {
	const (
		key    = "lk-k"
		secret = "lk-s-0123456789abcdef0123456789abcdef"
		roomID = "66666666-6666-6666-6666-666666666666"
	)
	alice := store.User{ID: "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa", DisplayName: "Alice"}
	st := newFakeAccessStore()
	st.allow(roomID, alice)

	now := time.Unix(1798674000, 0).UTC()
	createdAgo := now.Add(-3 * time.Hour) // past 2-hour maxDuration because call was extended

	var deleted atomic.Bool
	lk := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/DeleteRoom") {
			deleted.Store(true)
			_, _ = w.Write([]byte(`{}`))
			return
		}
		if strings.HasSuffix(r.URL.Path, "/ListRooms") {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"rooms": []map[string]any{{"name": LKRoomName(roomID), "num_participants": 1, "creation_time": strconv.FormatInt(createdAgo.Unix(), 10)}},
			})
			return
		}
		if strings.HasSuffix(r.URL.Path, "/ListParticipants") {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"participants": []map[string]any{{"identity": alice.ID, "name": "Alice", "joined_at": strconv.FormatInt(createdAgo.Unix(), 10)}},
			})
			return
		}
		_, _ = w.Write([]byte(`{}`))
	}))
	defer lk.Close()

	mgr := NewManager(ManagerConfig{
		URL:         lk.URL,
		Key:         key,
		Secret:      secret,
		MaxDuration: 2 * time.Hour,
		WarnBefore:  5 * time.Minute,
		Now:         func() time.Time { return now },
	}, st, nil, nil)

	mgr.PollOnce(context.Background())
	if deleted.Load() {
		t.Fatalf("rediscovered extended call was ended immediately on restart")
	}
	got := mgr.State(roomID)
	if !got.Active || len(got.Participants) != 1 || !got.WarnEnding {
		t.Fatalf("expected active call with WarnEnding=true after restart, got %+v", got)
	}
}

// A previous call's quiet report must be forgotten once the user returns to "free",
// so a later "Join anyway" while the helper is dead warns other participants immediately.
func TestPreviousCallQuietReportForgottenOnFree(t *testing.T) {
	pub, priv, _ := ed25519.GenerateKey(nil)
	var clockMu sync.Mutex
	now := time.Unix(1798674000, 0).UTC()
	getNow := func() time.Time { clockMu.Lock(); defer clockMu.Unlock(); return now }
	advance := func(d time.Duration) { clockMu.Lock(); now = now.Add(d); clockMu.Unlock() }

	q, err := NewQuietCoordinator(QuietConfig{
		Keys:        "u-alice=" + base64.StdEncoding.EncodeToString(pub),
		Now:         getNow,
		PollTimeout: 20 * time.Millisecond,
		FreeDelay:   30 * time.Millisecond,
		StaleAfter:  45 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer q.Stop()

	// Call 1: wish quiet, helper confirms quiet.
	q.RequestQuiet("u-alice")
	if rr := postQuietSigned(q, "u-alice", priv, getNow(), "nonce-call1-quiet-0001", "quiet", 0); rr.Code != 200 {
		t.Fatalf("call 1 quiet: %d", rr.Code)
	}
	_, isQuiet, warn := q.Status("u-alice")
	if !isQuiet || warn {
		t.Fatalf("expected quiet=true warn=false in call 1, got %v %v", isQuiet, warn)
	}

	// Call 1 ends; free timer fires and releases to "free".
	q.ScheduleFree("u-alice")
	time.Sleep(60 * time.Millisecond)

	// 10 seconds later (well inside old 45s window), helper is dead and Alice joins anyway.
	advance(10 * time.Second)
	q.RequestQuiet("u-alice")
	_, isQuiet, warn = q.Status("u-alice")
	if isQuiet || !warn {
		t.Fatalf("expected immediate warning after previous call freed and helper silent, got quiet=%v warn=%v", isQuiet, warn)
	}
}

// A stale LiveKit participant snapshot from an evicted older device must not
// clear the initial connect grace of a newly joined device.
func TestStaleLiveKitJoinedAtDoesNotClearNewDeviceGrace(t *testing.T) {
	const (
		key    = "lk-k"
		secret = "lk-s-0123456789abcdef0123456789abcdef"
		roomID = "77777777-7777-7777-7777-777777777777"
	)
	alice := store.User{ID: "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa", DisplayName: "Alice"}
	st := newFakeAccessStore()
	st.allow(roomID, alice)

	var clockMu sync.Mutex
	now := time.Unix(1798674000, 0).UTC()
	getNow := func() time.Time { clockMu.Lock(); defer clockMu.Unlock(); return now }
	advance := func(d time.Duration) { clockMu.Lock(); now = now.Add(d); clockMu.Unlock() }

	var inLK atomic.Bool
	inLK.Store(true)
	oldJoinedAt := now.Add(-10 * time.Second).Unix()
	lk := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/ListRooms") {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"rooms": []map[string]any{{"name": LKRoomName(roomID), "num_participants": 1, "creation_time": strconv.FormatInt(oldJoinedAt, 10)}},
			})
			return
		}
		if strings.HasSuffix(r.URL.Path, "/ListParticipants") {
			parts := []map[string]any{}
			if inLK.Load() {
				parts = append(parts, map[string]any{"identity": alice.ID, "name": "Alice", "joined_at": strconv.FormatInt(oldJoinedAt, 10)})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"participants": parts})
			return
		}
		_, _ = w.Write([]byte(`{}`))
	}))
	defer lk.Close()

	mgr := NewManager(ManagerConfig{URL: lk.URL, Key: key, Secret: secret, Now: getNow}, st, nil, nil)
	if _, err := mgr.Join(context.Background(), alice, roomID, "new-dev", false); err != nil {
		t.Fatal(err)
	}

	// Poll sees stale oldJoinedAt (< new-dev joinedAt): must NOT clear grace.
	advance(1 * time.Second)
	mgr.PollOnce(context.Background())

	// Old device disappears 2 seconds later while new-dev is still connecting (< 20s grace).
	inLK.Store(false)
	advance(2 * time.Second)
	mgr.PollOnce(context.Background())

	if got := len(mgr.State(roomID).Participants); got != 1 {
		t.Fatalf("expected new device to retain connect grace, got %d participants", got)
	}
}

// Leave must reject non-UUID channel IDs before touching per-room locks so
// arbitrary long paths cannot allocate unbounded lock map entries.
func TestLeaveRejectsNonUUIDWithoutAllocatingRoomLock(t *testing.T) {
	const (
		key    = "lk-k"
		secret = "lk-s-0123456789abcdef0123456789abcdef"
	)
	alice := store.User{ID: "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa", DisplayName: "Alice"}
	st := newFakeAccessStore()
	lk := newFakeLKServer(t)

	mgr := NewManager(ManagerConfig{URL: lk.srv.URL, Key: key, Secret: secret}, st, nil, nil)
	badID := "not-a-uuid-" + strings.Repeat("x", 1024)
	if _, err := mgr.Leave(context.Background(), alice.ID, badID, ""); !errors.Is(err, ErrRoomNotFound) {
		t.Fatalf("expected ErrRoomNotFound for non-UUID Leave, got %v", err)
	}

	mgr.mu.Lock()
	lockCount := len(mgr.roomLocks)
	mgr.mu.Unlock()
	if lockCount != 0 {
		t.Fatalf("expected 0 roomLocks entries after non-UUID Leave, got %d", lockCount)
	}
}

// Proxy WebSocket connections must cap message sizes from both the browser
// (256 KB) and the call server (1 MB) so oversized frames close the line instead
// of growing chat server memory unboundedly.
func TestProxyWebSocketReadLimits(t *testing.T) {
	const (
		key    = "lk-k"
		secret = "lk-s-0123456789abcdef0123456789abcdef"
		roomID = "88888888-8888-8888-8888-888888888888"
	)
	alice := store.User{ID: "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa", DisplayName: "Alice"}
	st := newFakeAccessStore()
	st.allow(roomID, alice)

	var sendOversizedFromUpstream atomic.Bool
	var upstreamGotOversized atomic.Bool
	upgrader := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}

	lk := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/rtc" {
			c, err := upgrader.Upgrade(w, r, nil)
			if err != nil {
				return
			}
			defer c.Close()
			if sendOversizedFromUpstream.Load() {
				_ = c.WriteMessage(websocket.BinaryMessage, make([]byte, (1<<20)+4096))
				_, _, _ = c.ReadMessage()
				return
			}
			for {
				mt, msg, err := c.ReadMessage()
				if err != nil {
					return
				}
				if len(msg) > 256<<10 {
					upstreamGotOversized.Store(true)
				}
				_ = c.WriteMessage(mt, []byte("ack"))
			}
		}
		if strings.HasSuffix(r.URL.Path, "/ListRooms") {
			_, _ = w.Write([]byte(`{"rooms":[]}`))
			return
		}
		_, _ = w.Write([]byte(`{}`))
	}))
	defer lk.Close()

	now := time.Now().UTC()
	mgr := NewManager(ManagerConfig{URL: lk.URL, Key: key, Secret: secret, Now: func() time.Time { return now }}, st, nil, nil)
	mgr.PollOnce(context.Background())

	res, err := mgr.Join(context.Background(), alice, roomID, "dev-1", false)
	if err != nil {
		t.Fatal(err)
	}

	proxy := NewProxy(mgr, func(*http.Request) (store.User, bool) { return alice, true })
	front := httptest.NewServer(proxy)
	defer front.Close()

	dialProxy := func() *websocket.Conn {
		wsURL := "ws" + strings.TrimPrefix(front.URL, "http") + "/call/rtc?access_token=" + res.Token
		hdr := http.Header{"Origin": {front.URL}}
		c, resp, err := websocket.DefaultDialer.Dial(wsURL, hdr)
		if err != nil {
			status := 0
			if resp != nil {
				status = resp.StatusCode
			}
			t.Fatalf("dial proxy (status=%d): %v", status, err)
		}
		return c
	}

	// 1. Oversized frame from browser (>256 KB) must close the connection without reaching upstream.
	c1 := dialProxy()
	defer c1.Close()
	_ = c1.SetReadDeadline(time.Now().Add(2 * time.Second))
	if err := c1.WriteMessage(websocket.BinaryMessage, make([]byte, (256<<10)+4096)); err != nil {
		// Write may already fail if peer closed immediately; either way read must fail.
	}
	if _, msg, err := c1.ReadMessage(); err == nil {
		t.Fatalf("expected proxy to reject >256 KB browser frame, got reply %q", string(msg))
	}
	if upstreamGotOversized.Load() {
		t.Fatalf("oversized browser frame reached upstream call server")
	}

	// 2. Oversized frame from call server (>1 MB) must close the connection without reaching browser.
	sendOversizedFromUpstream.Store(true)
	c2 := dialProxy()
	defer c2.Close()
	_ = c2.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, msg, err := c2.ReadMessage(); err == nil {
		t.Fatalf("expected proxy to reject >1 MB upstream frame, got %d bytes", len(msg))
	}
}
