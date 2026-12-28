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
	"strings"
	"testing"
	"time"

	"github.com/cpuchip/ai-chattermax/internal/auth"
	"github.com/cpuchip/ai-chattermax/internal/db"
	"github.com/cpuchip/ai-chattermax/internal/dnd"
	"github.com/cpuchip/ai-chattermax/internal/store"
)

func TestOwnerOnlyInvitesAPI(t *testing.T) {
	dsn := os.Getenv("CHATTERMAX_TEST_DSN")
	if dsn == "" {
		t.Skip("set CHATTERMAX_TEST_DSN to run invites API integration tests")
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
		t.Fatalf("acquire migration conn: %v", err)
	}
	if _, err := conn.Exec(ctx, `SELECT pg_advisory_lock(7384001)`); err != nil {
		conn.Release()
		t.Fatalf("advisory lock: %v", err)
	}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			_, _ = conn.Exec(ctx, `SELECT pg_advisory_unlock(7384001)`)
			conn.Release()
			t.Fatalf("read %s: %v", f, err)
		}
		if _, err := conn.Exec(ctx, string(b)); err != nil {
			_, _ = conn.Exec(ctx, `SELECT pg_advisory_unlock(7384001)`)
			conn.Release()
			t.Fatalf("apply %s: %v", f, err)
		}
	}
	_, _ = conn.Exec(ctx, `SELECT pg_advisory_unlock(7384001)`)
	conn.Release()

	st := store.New(pool)
	uniq := func(p string) string { return fmt.Sprintf("%s-%d", p, time.Now().UnixNano()) }
	owner, err := st.UpsertUserBySubject(ctx, uniq("dev:owner"), "Owner", "", "")
	if err != nil {
		t.Fatalf("owner: %v", err)
	}
	admin, err := st.UpsertUserBySubject(ctx, uniq("dev:admin"), "Admin", "", "")
	if err != nil {
		t.Fatalf("admin: %v", err)
	}
	member, err := st.UpsertUserBySubject(ctx, uniq("dev:member"), "Member", "", "")
	if err != nil {
		t.Fatalf("member: %v", err)
	}
	sv, err := st.CreateServer(ctx, uniq("srv-api-inv"), "Owner Invite Server", owner.ID)
	if err != nil {
		t.Fatalf("server: %v", err)
	}
	_ = st.AddServerMember(ctx, sv.ID, admin.ID, "admin")
	_ = st.AddServerMember(ctx, sv.ID, member.ID, "member")

	ownerTok, _ := st.CreateSession(ctx, owner.ID)
	adminTok, _ := st.CreateSession(ctx, admin.ID)
	memberTok, _ := st.CreateSession(ctx, member.ID)

	authSvc := auth.NewService(st, auth.NewAuthenticator("google", ""), "", false)
	api := New(st, "google", dnd.New("", ""))
	protected := http.NewServeMux()
	api.Register(protected)
	handler := authSvc.Required(protected)

	doReq := func(method, target, sessTok string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, target, nil)
		if sessTok != "" {
			req.AddCookie(&http.Cookie{Name: "chattermax_session", Value: sessTok})
		}
		rr := httptest.NewRecorder()
		handler.ServeHTTP(rr, req)
		return rr
	}

	// Non-owner admin and plain member MUST get 403 on create, list, delete!
	if rr := doReq("POST", "/api/servers/"+sv.ID+"/invites", adminTok); rr.Code != http.StatusForbidden {
		t.Fatalf("admin create invite must be 403, got %d", rr.Code)
	}
	if rr := doReq("POST", "/api/servers/"+sv.ID+"/invites", memberTok); rr.Code != http.StatusForbidden {
		t.Fatalf("member create invite must be 403, got %d", rr.Code)
	}
	if rr := doReq("GET", "/api/servers/"+sv.ID+"/invites", adminTok); rr.Code != http.StatusForbidden {
		t.Fatalf("admin list invites must be 403, got %d", rr.Code)
	}

	// Owner creates an invite -> 201 with one-time token + /invite/<token> URL, expiring in 24 hours.
	beforeCreate := time.Now()
	rrCreate := doReq("POST", "/api/servers/"+sv.ID+"/invites", ownerTok)
	if rrCreate.Code != http.StatusCreated {
		t.Fatalf("owner create invite: status=%d body=%s", rrCreate.Code, rrCreate.Body.String())
	}
	var created struct {
		ID        string `json:"id"`
		URL       string `json:"url"`
		Token     string `json:"token"`
		ExpiresAt string `json:"expiresAt"`
	}
	if err := json.Unmarshal(rrCreate.Body.Bytes(), &created); err != nil || created.ID == "" || created.Token == "" || created.URL != "/invite/"+created.Token {
		t.Fatalf("unexpected create body: %s", rrCreate.Body.String())
	}
	expAt, err := time.Parse(time.RFC3339, created.ExpiresAt)
	if err != nil {
		t.Fatalf("parse expiresAt %q: %v", created.ExpiresAt, err)
	}
	ttl := expAt.Sub(beforeCreate)
	if ttl < 23*time.Hour+55*time.Minute || ttl > 24*time.Hour+5*time.Minute {
		t.Fatalf("invite created via HTTP must expire in ~24h, got %v (expiresAt=%s)", ttl, created.ExpiresAt)
	}

	// Owner lists open invites -> contains ID, does NOT expose raw token or hash!
	rrList := doReq("GET", "/api/servers/"+sv.ID+"/invites", ownerTok)
	if rrList.Code != http.StatusOK {
		t.Fatalf("owner list invites: status=%d", rrList.Code)
	}
	listRaw := rrList.Body.String()
	if !strings.Contains(listRaw, created.ID) || strings.Contains(listRaw, created.Token) || strings.Contains(listRaw, store.HashInviteToken(created.Token)) {
		t.Fatalf("list invites must include ID and NEVER expose token/hash: %s", listRaw)
	}

	// Non-owner cannot cancel it; owner can cancel it (204).
	if rr := doReq("DELETE", "/api/servers/"+sv.ID+"/invites/"+created.ID, adminTok); rr.Code != http.StatusForbidden {
		t.Fatalf("admin delete invite must be 403, got %d", rr.Code)
	}
	if rr := doReq("DELETE", "/api/servers/"+sv.ID+"/invites/"+created.ID, ownerTok); rr.Code != http.StatusNoContent {
		t.Fatalf("owner delete invite must be 204, got %d body=%s", rr.Code, rr.Body.String())
	}
	// List is now empty!
	rrList2 := doReq("GET", "/api/servers/"+sv.ID+"/invites", ownerTok)
	if strings.Contains(rrList2.Body.String(), created.ID) {
		t.Fatalf("cancelled invite should not appear in open list: %s", rrList2.Body.String())
	}

	// At 23h59m after creation, an HTTP-created invite still works once, and a second use is refused.
	rr2359 := doReq("POST", "/api/servers/"+sv.ID+"/invites", ownerTok)
	if rr2359.Code != http.StatusCreated {
		t.Fatalf("create invite for 23h59m check: status=%d body=%s", rr2359.Code, rr2359.Body.String())
	}
	var inv2359 struct {
		ID    string `json:"id"`
		Token string `json:"token"`
	}
	if err := json.Unmarshal(rr2359.Body.Bytes(), &inv2359); err != nil {
		t.Fatalf("unmarshal inv2359: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		UPDATE invites
		SET created_at = created_at - interval '23 hours 59 minutes',
		    expires_at = expires_at - interval '23 hours 59 minutes'
		WHERE id = $1`, inv2359.ID); err != nil {
		t.Fatalf("age invite to 23h59m: %v", err)
	}
	res2359, err := st.ResolveGoogleLogin(ctx, store.GoogleLoginInput{
		Sub:             uniq("sub-2359"),
		Email:           uniq("u2359") + "@example.test",
		DisplayName:     "Hour 23 Guest",
		InviteTokenHash: store.HashInviteToken(inv2359.Token),
	})
	if err != nil || !res2359.Created || !res2359.InviteConsumed {
		t.Fatalf("invite must still work at 23h59m: res=%+v err=%v", res2359, err)
	}
	if _, err := st.ResolveGoogleLogin(ctx, store.GoogleLoginInput{
		Sub:             uniq("sub-2359-second"),
		Email:           uniq("u2359-2") + "@example.test",
		DisplayName:     "Second Guest",
		InviteTokenHash: store.HashInviteToken(inv2359.Token),
	}); err != store.ErrInviteInvalid {
		t.Fatalf("used invite must be refused a second time (ErrInviteInvalid), got %v", err)
	}

	// After 24h (aged 24h01m), an HTTP-created invite is refused.
	rr2401 := doReq("POST", "/api/servers/"+sv.ID+"/invites", ownerTok)
	if rr2401.Code != http.StatusCreated {
		t.Fatalf("create invite for 24h01m check: status=%d body=%s", rr2401.Code, rr2401.Body.String())
	}
	var inv2401 struct {
		ID    string `json:"id"`
		Token string `json:"token"`
	}
	if err := json.Unmarshal(rr2401.Body.Bytes(), &inv2401); err != nil {
		t.Fatalf("unmarshal inv2401: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		UPDATE invites
		SET created_at = created_at - interval '24 hours 1 minute',
		    expires_at = expires_at - interval '24 hours 1 minute'
		WHERE id = $1`, inv2401.ID); err != nil {
		t.Fatalf("age invite to 24h01m: %v", err)
	}
	if _, err := st.ResolveGoogleLogin(ctx, store.GoogleLoginInput{
		Sub:             uniq("sub-2401"),
		Email:           uniq("u2401") + "@example.test",
		DisplayName:     "Expired Guest",
		InviteTokenHash: store.HashInviteToken(inv2401.Token),
	}); err != store.ErrInviteInvalid {
		t.Fatalf("invite past 24h must be refused (ErrInviteInvalid), got %v", err)
	}

	// servers.join_token stays as it is for signed-in users and never creates an account when unauthenticated in google mode.
	reqUnauthJoin := httptest.NewRequest("POST", "/api/servers/join", strings.NewReader(`{"token":"`+sv.JoinToken+`"}`))
	rrUnauthJoin := httptest.NewRecorder()
	handler.ServeHTTP(rrUnauthJoin, reqUnauthJoin)
	if rrUnauthJoin.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated join_token in google mode must return 401, got %d", rrUnauthJoin.Code)
	}
	other, _ := st.UpsertUserBySubject(ctx, uniq("dev:other"), "Other", "", "")
	otherTok, _ := st.CreateSession(ctx, other.ID)
	reqAuthJoin := httptest.NewRequest("POST", "/api/servers/join", strings.NewReader(`{"token":"`+sv.JoinToken+`"}`))
	reqAuthJoin.AddCookie(&http.Cookie{Name: "chattermax_session", Value: otherTok})
	rrAuthJoin := httptest.NewRecorder()
	handler.ServeHTTP(rrAuthJoin, reqAuthJoin)
	if rrAuthJoin.Code != http.StatusOK {
		t.Fatalf("authenticated join_token must still work, got %d body=%s", rrAuthJoin.Code, rrAuthJoin.Body.String())
	}
}
