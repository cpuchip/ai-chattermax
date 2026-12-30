package call

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func signQuietBody(priv ed25519.PrivateKey, body []byte) string {
	msg := append([]byte("call-quiet\n"), body...)
	return base64.StdEncoding.EncodeToString(ed25519.Sign(priv, msg))
}

func TestQuietCoordinatorAuthLongPollWaitAndStaleness(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	_, otherPriv, _ := ed25519.GenerateKey(nil)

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

	q, err := NewQuietCoordinator(QuietConfig{
		Keys:        "u-alice=" + base64.StdEncoding.EncodeToString(pub),
		Now:         getNow,
		PollTimeout: 400 * time.Millisecond,
		WaitTimeout: 400 * time.Millisecond,
		FreeDelay:   80 * time.Millisecond,
		StaleAfter:  45 * time.Second,
	})
	if err != nil || q == nil {
		t.Fatalf("NewQuietCoordinator: %v", err)
	}
	defer q.Stop()

	doPost := func(uid string, body []byte, sig string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/call/quiet", bytes.NewReader(body))
		req.RemoteAddr = "127.0.0.1:43210"
		if uid != "" {
			req.Header.Set("X-Quiet-User", uid)
		}
		if sig != "" {
			req.Header.Set("X-Quiet-Signature", sig)
		}
		rr := httptest.NewRecorder()
		q.ServeHTTP(rr, req)
		return rr
	}

	mkBody := func(atMs int64, nonce, st string, seen int64) []byte {
		b, _ := json.Marshal(map[string]any{
			"v":     1,
			"at":    atMs,
			"nonce": nonce,
			"state": st,
			"seen":  seen,
		})
		return b
	}

	// 1. Uniform 401 across every failure reason.
	bValid := mkBody(getNow().UnixMilli(), "nonce-0123456789-a", "listening", 0)
	badCases := []struct {
		name string
		uid  string
		body []byte
		sig  string
	}{
		{"unknown user", "u-bob", bValid, signQuietBody(priv, bValid)},
		{"wrong signature", "u-alice", bValid, signQuietBody(otherPriv, bValid)},
		{"clock too old", "u-alice", mkBody(getNow().Add(-65*time.Second).UnixMilli(), "nonce-0123456789-b", "listening", 0), ""},
		{"clock too future", "u-alice", mkBody(getNow().Add(65*time.Second).UnixMilli(), "nonce-0123456789-c", "listening", 0), ""},
		{"short nonce", "u-alice", mkBody(getNow().UnixMilli(), "short", "listening", 0), ""},
		{"bad state", "u-alice", mkBody(getNow().UnixMilli(), "nonce-0123456789-d", "recording", 0), ""},
	}
	var first401Body string
	for _, tc := range badCases {
		sig := tc.sig
		if sig == "" {
			sig = signQuietBody(priv, tc.body)
		}
		rr := doPost(tc.uid, tc.body, sig)
		if rr.Code != http.StatusUnauthorized {
			t.Fatalf("%s: expected 401, got %d (%s)", tc.name, rr.Code, rr.Body.String())
		}
		if first401Body == "" {
			first401Body = rr.Body.String()
		} else if rr.Body.String() != first401Body {
			t.Fatalf("%s: non-uniform 401 body: got %q want %q", tc.name, rr.Body.String(), first401Body)
		}
	}

	// >1 KB body rejected.
	big := bytes.Repeat([]byte("x"), 1025)
	if rr := doPost("u-alice", big, signQuietBody(priv, big)); rr.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("expected 413 for >1KB body, got %d", rr.Code)
	}

	// 2. Valid request returns want="free", seq=1 and NO extra fields.
	rr := doPost("u-alice", bValid, signQuietBody(priv, bValid))
	if rr.Code != http.StatusOK {
		t.Fatalf("valid POST failed: %d %s", rr.Code, rr.Body.String())
	}
	var resp map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode resp: %v", err)
	}
	if len(resp) != 3 || resp["want"] != "free" || resp["seq"] != float64(1) || resp["v"] != float64(1) {
		t.Fatalf("unexpected response shape (must have only v, want, seq): %+v", resp)
	}

	// Replay of exact same nonce rejected with same 401.
	rrReplay := doPost("u-alice", bValid, signQuietBody(priv, bValid))
	if rrReplay.Code != http.StatusUnauthorized || rrReplay.Body.String() != first401Body {
		t.Fatalf("expected uniform 401 on replay, got %d %q", rrReplay.Code, rrReplay.Body.String())
	}

	// 3. Long-poll with seen=1 wakes immediately when RequestQuiet runs, and WaitQuiet succeeds once helper posts state="quiet".
	pollDone := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		bPoll := mkBody(getNow().UnixMilli(), "nonce-0123456789-poll", "listening", 1)
		pollDone <- doPost("u-alice", bPoll, signQuietBody(priv, bPoll))
	}()
	time.Sleep(30 * time.Millisecond)

	waitDone := make(chan bool, 1)
	go func() {
		waitDone <- q.WaitQuiet(context.Background(), "u-alice")
	}()

	select {
	case pr := <-pollDone:
		if pr.Code != http.StatusOK || !strings.Contains(pr.Body.String(), `"want":"quiet"`) {
			t.Fatalf("expected immediate wake with want:quiet, got %d %s", pr.Code, pr.Body.String())
		}
	case <-time.After(300 * time.Millisecond):
		t.Fatalf("long-poll did not wake immediately on RequestQuiet")
	}

	// Helper confirms quiet.
	bQuiet := mkBody(getNow().UnixMilli(), "nonce-0123456789-quiet", "quiet", 0)
	if qr := doPost("u-alice", bQuiet, signQuietBody(priv, bQuiet)); qr.Code != http.StatusOK {
		t.Fatalf("quiet confirmation failed: %d", qr.Code)
	}

	select {
	case ok := <-waitDone:
		if !ok {
			t.Fatalf("expected WaitQuiet to succeed after fresh quiet report")
		}
	case <-time.After(300 * time.Millisecond):
		t.Fatalf("WaitQuiet did not return after confirmation")
	}

	// 4. Status is quiet right now, and flips to warning after >45s without fresh report.
	cfg, isQuiet, warn := q.Status("u-alice")
	if !cfg || !isQuiet || warn {
		t.Fatalf("expected configured=true, quiet=true, warn=false; got %v %v %v", cfg, isQuiet, warn)
	}
	advance(46 * time.Second)
	cfg, isQuiet, warn = q.Status("u-alice")
	if !cfg || isQuiet || !warn {
		t.Fatalf("expected stale warning after 46s; got %v %v %v", cfg, isQuiet, warn)
	}

	// 5. WaitQuiet times out if helper does not reply.
	if q.WaitQuiet(context.Background(), "u-alice") {
		t.Fatalf("expected WaitQuiet to return false when helper is silent")
	}

	// 6. ScheduleFree transitions back to want="free" after FreeDelay.
	q.ScheduleFree("u-alice")
	time.Sleep(120 * time.Millisecond)
	bAfterFree := mkBody(getNow().UnixMilli(), "nonce-0123456789-afterfree", "quiet", 0)
	rrFree := doPost("u-alice", bAfterFree, signQuietBody(priv, bAfterFree))
	if rrFree.Code != http.StatusOK || !strings.Contains(rrFree.Body.String(), `"want":"free"`) {
		t.Fatalf("expected want:free after FreeDelay, got %d %s", rrFree.Code, rrFree.Body.String())
	}

	// 7. Empty CALL_QUIET_KEYS returns nil coordinator.
	qNil, err := NewQuietCoordinator(QuietConfig{Keys: ""})
	if err != nil || qNil != nil {
		t.Fatalf("expected nil coordinator when keys empty, got %v %v", qNil, err)
	}
}
