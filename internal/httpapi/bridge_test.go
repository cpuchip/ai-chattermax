package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"testing"
	"time"

	"github.com/cpuchip/ai-chattermax/internal/auth"
	"github.com/cpuchip/ai-chattermax/internal/db"
	"github.com/cpuchip/ai-chattermax/internal/dnd"
	"github.com/cpuchip/ai-chattermax/internal/store"
)

func TestServerBridgeAPI(t *testing.T) {
	dsn := os.Getenv("CHATTERMAX_TEST_DSN")
	if dsn == "" {
		t.Skip("set CHATTERMAX_TEST_DSN to run bridge API integration tests")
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

	owner, err := st.UpsertUserBySubject(ctx, uniq("br-o"), "Owner", "", "")
	if err != nil {
		t.Fatalf("owner: %v", err)
	}
	member, err := st.UpsertUserBySubject(ctx, uniq("br-m"), "Member", "", "")
	if err != nil {
		t.Fatalf("member: %v", err)
	}
	outsider, err := st.UpsertUserBySubject(ctx, uniq("br-x"), "Outsider", "", "")
	if err != nil {
		t.Fatalf("outsider: %v", err)
	}
	sv1, err := st.CreateServer(ctx, uniq("br-s1"), "Workshop", owner.ID)
	if err != nil {
		t.Fatalf("sv1: %v", err)
	}
	sv2, err := st.CreateServer(ctx, uniq("br-s2"), "Other", owner.ID)
	if err != nil {
		t.Fatalf("sv2: %v", err)
	}
	if err := st.AddServerMember(ctx, sv1.ID, member.ID, "member"); err != nil {
		t.Fatalf("add member: %v", err)
	}

	ownerTok, err := st.CreateSession(ctx, owner.ID)
	if err != nil {
		t.Fatalf("owner session: %v", err)
	}
	memberTok, err := st.CreateSession(ctx, member.ID)
	if err != nil {
		t.Fatalf("member session: %v", err)
	}
	outTok, err := st.CreateSession(ctx, outsider.ID)
	if err != nil {
		t.Fatalf("outsider session: %v", err)
	}

	authSvc := auth.NewService(st, auth.NewAuthenticator("dev", ""), "", false)

	call := func(a *API, sessTok, serverID string) (int, bool) {
		protected := http.NewServeMux()
		a.Register(protected)
		handler := authSvc.Required(protected)
		req := httptest.NewRequest(http.MethodGet, "/api/servers/"+serverID+"/bridge", nil)
		if sessTok != "" {
			req.AddCookie(&http.Cookie{Name: "chattermax_session", Value: sessTok})
		}
		rr := httptest.NewRecorder()
		handler.ServeHTTP(rr, req)
		var out struct {
			Enabled bool `json:"enabled"`
		}
		_ = json.Unmarshal(rr.Body.Bytes(), &out)
		return rr.Code, out.Enabled
	}

	// Default empty config -> nowhere enabled, unauthenticated 401, outsider 403
	apiOff := New(st, "dev", dnd.New("", ""))
	if code, _ := call(apiOff, "", sv1.ID); code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated: code=%d, want 401", code)
	}
	if code, on := call(apiOff, ownerTok, sv1.ID); code != http.StatusOK || on {
		t.Fatalf("default empty config: code=%d on=%v, want 200 false", code, on)
	}
	if code, _ := call(apiOff, outTok, sv1.ID); code != http.StatusForbidden {
		t.Fatalf("outsider on disabled server: code=%d, want 403", code)
	}

	// Bound to sv1 -> enabled on sv1 for members only, false on sv2, 403 for outsider
	apiOn := New(st, "dev", dnd.New("", ""))
	apiOn.SetBridgeServerID(sv1.ID)
	if code, on := call(apiOn, ownerTok, sv1.ID); code != http.StatusOK || !on {
		t.Fatalf("owner on bound server: code=%d on=%v, want 200 true", code, on)
	}
	if code, on := call(apiOn, memberTok, sv1.ID); code != http.StatusOK || !on {
		t.Fatalf("member on bound server: code=%d on=%v, want 200 true", code, on)
	}
	if code, on := call(apiOn, ownerTok, sv2.ID); code != http.StatusOK || on {
		t.Fatalf("owner on unbound server: code=%d on=%v, want 200 false", code, on)
	}
	if code, _ := call(apiOn, outTok, sv1.ID); code != http.StatusForbidden {
		t.Fatalf("outsider on bound server: code=%d, want 403", code)
	}
}
