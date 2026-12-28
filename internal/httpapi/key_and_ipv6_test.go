package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"strings"
	"testing"

	static "github.com/cpuchip/ai-chattermax"
	"github.com/cpuchip/ai-chattermax/internal/db"
	"github.com/cpuchip/ai-chattermax/internal/store"
)

func openKeyTestStore(t *testing.T) *store.Store {
	t.Helper()
	dsn := os.Getenv("CHATTERMAX_TEST_DSN")
	if dsn == "" {
		t.Skip("CHATTERMAX_TEST_DSN not set")
	}
	ctx := context.Background()
	pool, err := db.Open(ctx, dsn)
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(pool.Close)
	if err := db.Migrate(ctx, pool, static.Migrations); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	return store.New(pool)
}

func TestAttachRateLimitKeyIPv6(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"198.51.100.7", "198.51.100.7"},
		{"::ffff:198.51.100.7", "198.51.100.7"},
		{"2001:db8:abcd:12::1", "2001:db8:abcd:12::/64"},
		{"2001:db8:abcd:12:ffff:ffff:ffff:ffff", "2001:db8:abcd:12::/64"},
		{"2001:db8:abcd:13::1", "2001:db8:abcd:13::/64"},
	}
	for _, tc := range cases {
		addr := netip.MustParseAddr(tc.in)
		got := NormalizeRateLimitIP(addr)
		if got != tc.want {
			t.Fatalf("NormalizeRateLimitIP(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestPersonaKeyDBFaultReturns503Not401(t *testing.T) {
	st := openKeyTestStore(t)
	api := New(st, "dev", nil)

	// Unknown key with live context -> 401.
	req401 := httptest.NewRequest(http.MethodGet, "/api/persona/rooms", nil)
	req401.Header.Set("Authorization", "Bearer cmk_unknown_key")
	rec401 := httptest.NewRecorder()
	api.PersonaRoomsHandler(rec401, req401)
	if rec401.Code != http.StatusUnauthorized {
		t.Fatalf("unknown key got %d, want 401", rec401.Code)
	}

	// DB/context fault -> 503 (never 401).
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	req503 := httptest.NewRequest(http.MethodGet, "/api/persona/rooms", nil).WithContext(ctx)
	req503.Header.Set("Authorization", "Bearer cmk_unknown_key")
	rec503 := httptest.NewRecorder()
	api.PersonaRoomsHandler(rec503, req503)
	if rec503.Code != http.StatusServiceUnavailable {
		t.Fatalf("DB fault got %d (%s), want 503", rec503.Code, rec503.Body.String())
	}
}

func TestAttachStartIPv6Same64Capped(t *testing.T) {
	st := openKeyTestStore(t)
	api := New(st, "dev", nil)
	cidrs, err := ParseTrustedProxyCIDRs("127.0.0.1/32")
	if err != nil {
		t.Fatalf("parse cidrs: %v", err)
	}
	api.SetTrustedProxyCIDRs(cidrs)

	var secrets []string
	t.Cleanup(func() {
		for _, sec := range secrets {
			_ = st.CancelAttachRequest(context.Background(), sec)
		}
	})

	for i := 1; i <= 5; i++ {
		req := httptest.NewRequest(http.MethodPost, "/api/attach/start", strings.NewReader(`{"agentKind":"claude","deviceName":"box"}`))
		req.RemoteAddr = "127.0.0.1:41000"
		req.Header.Set("X-Forwarded-For", "2001:db8:beef:7::"+string(rune('0'+i)))
		rec := httptest.NewRecorder()
		api.attachStart(rec, req)
		if rec.Code != http.StatusCreated {
			t.Fatalf("start #%d got %d (%s), want 201", i, rec.Code, rec.Body.String())
		}
		if idx := strings.Index(rec.Body.String(), `"pollSecret":"`); idx >= 0 {
			rest := rec.Body.String()[idx+len(`"pollSecret":"`):]
			if end := strings.IndexByte(rest, '"'); end > 0 {
				secrets = append(secrets, rest[:end])
			}
		}
	}

	req6 := httptest.NewRequest(http.MethodPost, "/api/attach/start", strings.NewReader(`{"agentKind":"claude","deviceName":"box"}`))
	req6.RemoteAddr = "127.0.0.1:41000"
	req6.Header.Set("X-Forwarded-For", "2001:db8:beef:7::abcd")
	rec6 := httptest.NewRecorder()
	api.attachStart(rec6, req6)
	if rec6.Code != http.StatusTooManyRequests {
		t.Fatalf("6th start in same /64 got %d (%s), want 429", rec6.Code, rec6.Body.String())
	}
}
