package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/cpuchip/ai-chattermax/internal/auth"
	"github.com/cpuchip/ai-chattermax/internal/db"
	"github.com/cpuchip/ai-chattermax/internal/dnd"
	"github.com/cpuchip/ai-chattermax/internal/giphy"
	"github.com/cpuchip/ai-chattermax/internal/store"
)

func TestGiphyOriginCheck(t *testing.T) {
	reqSame := httptest.NewRequest(http.MethodPatch, "https://chat.example.test/api/servers/s1/giphy", nil)
	reqSame.Host = "chat.example.test"
	reqSame.Header.Set("Origin", "https://chat.example.test")
	if !allowedMutationOrigin("google", reqSame) {
		t.Fatal("same-host Origin must be allowed")
	}

	reqEvil := httptest.NewRequest(http.MethodPatch, "https://chat.example.test/api/servers/s1/giphy", nil)
	reqEvil.Host = "chat.example.test"
	reqEvil.Header.Set("Origin", "https://evil.example")
	if allowedMutationOrigin("google", reqEvil) {
		t.Fatal("cross-origin PATCH must be rejected in google auth mode")
	}

	reqNoOrigin := httptest.NewRequest(http.MethodPatch, "https://chat.example.test/api/servers/s1/giphy", nil)
	reqNoOrigin.Host = "chat.example.test"
	if !allowedMutationOrigin("google", reqNoOrigin) {
		t.Fatal("non-browser request with no Origin header should be allowed")
	}
}

func TestServerGiphyAPI(t *testing.T) {
	dsn := os.Getenv("CHATTERMAX_TEST_DSN")
	if dsn == "" {
		t.Skip("set CHATTERMAX_TEST_DSN to run giphy API integration tests")
	}
	ctx := context.Background()
	pool, err := db.Open(ctx, dsn)
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer pool.Close()

	files, _ := filepath.Glob("../../migrations/*.sql")
	sort.Strings(files)
	conn, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire conn: %v", err)
	}
	if _, err := conn.Exec(ctx, `SELECT pg_advisory_lock(7384629)`); err != nil {
		conn.Release()
		t.Fatalf("advisory lock: %v", err)
	}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			_, _ = conn.Exec(ctx, `SELECT pg_advisory_unlock(7384629)`)
			conn.Release()
			t.Fatalf("read %s: %v", f, err)
		}
		if _, err := conn.Exec(ctx, string(b)); err != nil {
			_, _ = conn.Exec(ctx, `SELECT pg_advisory_unlock(7384629)`)
			conn.Release()
			t.Fatalf("apply %s: %v", f, err)
		}
	}
	_, _ = conn.Exec(ctx, `SELECT pg_advisory_unlock(7384629)`)
	conn.Release()

	st := store.New(pool)
	uniq := func(p string) string { return fmt.Sprintf("%s-%d", p, time.Now().UnixNano()) }
	owner, err := st.UpsertUserBySubject(ctx, uniq("dev:gowner"), "Owner", "", "")
	if err != nil {
		t.Fatalf("owner: %v", err)
	}
	admin, _ := st.UpsertUserBySubject(ctx, uniq("dev:gadmin"), "Admin", "", "")
	member, _ := st.UpsertUserBySubject(ctx, uniq("dev:gmember"), "Member", "", "")
	outsider, _ := st.UpsertUserBySubject(ctx, uniq("dev:gout"), "Outsider", "", "")
	sv, err := st.CreateServer(ctx, uniq("srv-giphy"), "Giphy Server", owner.ID)
	if err != nil {
		t.Fatalf("server: %v", err)
	}
	_ = st.AddServerMember(ctx, sv.ID, admin.ID, "admin")
	_ = st.AddServerMember(ctx, sv.ID, member.ID, "member")

	ownerTok, _ := st.CreateSession(ctx, owner.ID)
	adminTok, _ := st.CreateSession(ctx, admin.ID)
	memberTok, _ := st.CreateSession(ctx, member.ID)
	outTok, _ := st.CreateSession(ctx, outsider.ID)

	authSvc := auth.NewService(st, auth.NewAuthenticator("google", ""), "", false)
	api := New(st, "google", dnd.New("", ""))
	protected := http.NewServeMux()
	api.Register(protected)
	handler := authSvc.Required(protected)

	doReq := func(method, target, sessTok, origin, body string) *httptest.ResponseRecorder {
		var rdr *bytes.Reader
		if body != "" {
			rdr = bytes.NewReader([]byte(body))
		} else {
			rdr = bytes.NewReader(nil)
		}
		req := httptest.NewRequest(method, target, rdr)
		req.Host = "chat.example.test"
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		if sessTok != "" {
			req.AddCookie(&http.Cookie{Name: "chattermax_session", Value: sessTok})
		}
		rr := httptest.NewRecorder()
		handler.ServeHTTP(rr, req)
		return rr
	}

	path := "/api/servers/" + sv.ID + "/giphy"

	// Unauthenticated -> 401; outsider -> 403.
	if rr := doReq("GET", path, "", "", ""); rr.Code != http.StatusUnauthorized {
		t.Fatalf("unauth GET expected 401, got %d", rr.Code)
	}
	if rr := doReq("GET", path, outTok, "", ""); rr.Code != http.StatusForbidden {
		t.Fatalf("outsider GET expected 403, got %d", rr.Code)
	}

	// Default state: disabled, rating g, empty apiKey.
	rr := doReq("GET", path, memberTok, "", "")
	if rr.Code != http.StatusOK {
		t.Fatalf("member GET expected 200, got %d: %s", rr.Code, rr.Body.String())
	}
	var cfg giphy.Config
	if err := json.Unmarshal(rr.Body.Bytes(), &cfg); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if cfg.Enabled || cfg.APIKey != "" || cfg.Rating != giphy.RatingG {
		t.Fatalf("unexpected default cfg: %+v", cfg)
	}

	// Admin and member MUST get 403 on PATCH.
	for _, tok := range []string{adminTok, memberTok, outTok} {
		if rr := doReq("PATCH", path, tok, "https://chat.example.test", `{"apiKey":"test-key","rating":"pg"}`); rr.Code != http.StatusForbidden {
			t.Fatalf("non-owner PATCH expected 403, got %d", rr.Code)
		}
	}

	// Cross-origin owner PATCH -> 403.
	if rr := doReq("PATCH", path, ownerTok, "https://evil.example", `{"apiKey":"test-key","rating":"g"}`); rr.Code != http.StatusForbidden {
		t.Fatalf("cross-origin PATCH expected 403, got %d", rr.Code)
	}

	// Overlong key -> 400.
	longKey := `{"apiKey":"` + strings.Repeat("k", giphy.MaxAPIKeyLen+1) + `","rating":"g"}`
	if rr := doReq("PATCH", path, ownerTok, "https://chat.example.test", longKey); rr.Code != http.StatusBadRequest {
		t.Fatalf("overlong key expected 400, got %d", rr.Code)
	}

	// Owner sets key + pg -> PATCH response omits apiKey; GET keeps apiKey for client-side GIPHY search.
	rrPatch := doReq("PATCH", path, ownerTok, "https://chat.example.test", `{"apiKey":"fake-test-key-123","rating":"pg"}`)
	if rrPatch.Code != http.StatusOK {
		t.Fatalf("owner PATCH expected 200, got %d: %s", rrPatch.Code, rrPatch.Body.String())
	}
	if strings.Contains(rrPatch.Body.String(), "fake-test-key-123") || strings.Contains(rrPatch.Body.String(), "apiKey") {
		t.Fatalf("PATCH response must not echo apiKey: %s", rrPatch.Body.String())
	}
	rr = doReq("GET", path, memberTok, "", "")
	if err := json.Unmarshal(rr.Body.Bytes(), &cfg); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if !cfg.Enabled || cfg.APIKey != "fake-test-key-123" || cfg.Rating != "pg" {
		t.Fatalf("unexpected cfg after set: %+v", cfg)
	}

	// Rating-only update (omitting apiKey) keeps stored key intact and clamps disallowed rating ("r") to "g".
	rrRating := doReq("PATCH", path, ownerTok, "https://chat.example.test", `{"rating":"r"}`)
	if rrRating.Code != http.StatusOK {
		t.Fatalf("owner PATCH r expected 200, got %d", rrRating.Code)
	}
	if strings.Contains(rrRating.Body.String(), "fake-test-key-123") || strings.Contains(rrRating.Body.String(), "apiKey") {
		t.Fatalf("rating-only PATCH response must not echo apiKey: %s", rrRating.Body.String())
	}
	rr = doReq("GET", path, memberTok, "", "")
	cfg = giphy.Config{}
	_ = json.Unmarshal(rr.Body.Bytes(), &cfg)
	if !cfg.Enabled || cfg.APIKey != "fake-test-key-123" || cfg.Rating != "g" {
		t.Fatalf("expected stored key preserved and rating clamped to g, got %+v", cfg)
	}

	// Clearing key disables GIFs.
	if rr := doReq("PATCH", path, ownerTok, "https://chat.example.test", `{"apiKey":"","rating":"g"}`); rr.Code != http.StatusOK {
		t.Fatalf("owner clear PATCH expected 200, got %d", rr.Code)
	}
	rr = doReq("GET", path, memberTok, "", "")
	cfg = giphy.Config{}
	_ = json.Unmarshal(rr.Body.Bytes(), &cfg)
	if cfg.Enabled || cfg.APIKey != "" || cfg.Rating != "g" {
		t.Fatalf("expected disabled after clear, got %+v", cfg)
	}
}
