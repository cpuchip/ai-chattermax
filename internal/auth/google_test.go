package auth

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cpuchip/ai-chattermax/internal/db"
	"github.com/cpuchip/ai-chattermax/internal/store"
)

// fakeOIDCIssuer serves /authorize, /token, and /jwks with an ephemeral RSA key pair
// so zero tests ever talk to real Google.
type fakeOIDCIssuer struct {
	server *httptest.Server
	key    *rsa.PrivateKey
	kid    string

	mu        sync.Mutex
	codeToID  map[string]string
	lastPKCE  string
	tokenMode func(code, verifier string) (idToken string, errStr string)
}

func newFakeOIDCIssuer(t *testing.T) *fakeOIDCIssuer {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("rsa keygen: %v", err)
	}
	f := &fakeOIDCIssuer{
		key:      key,
		kid:      "test-kid-1",
		codeToID: make(map[string]string),
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/jwks", func(w http.ResponseWriter, r *http.Request) {
		nB64 := base64.RawURLEncoding.EncodeToString(f.key.PublicKey.N.Bytes())
		eBytes := big.NewInt(int64(f.key.PublicKey.E)).Bytes()
		eB64 := base64.RawURLEncoding.EncodeToString(eBytes)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"keys": []map[string]any{{
				"kty": "RSA",
				"alg": "RS256",
				"use": "sig",
				"kid": f.kid,
				"n":   nB64,
				"e":   eB64,
			}},
		})
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		code := r.PostFormValue("code")
		verifier := r.PostFormValue("code_verifier")
		f.mu.Lock()
		f.lastPKCE = verifier
		fn := f.tokenMode
		idTok := f.codeToID[code]
		f.mu.Unlock()
		if fn != nil {
			tok, errStr := fn(code, verifier)
			if errStr != "" {
				http.Error(w, errStr, http.StatusBadRequest)
				return
			}
			idTok = tok
		}
		if idTok == "" {
			http.Error(w, "unknown code", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token": "fake-access-token",
			"token_type":   "Bearer",
			"expires_in":   3600,
			"id_token":     idTok,
		})
	})
	f.server = httptest.NewServer(mux)
	t.Cleanup(f.server.Close)
	return f
}

func (f *fakeOIDCIssuer) signJWT(t *testing.T, claims map[string]any) string {
	t.Helper()
	hdrJSON, _ := json.Marshal(map[string]any{"alg": "RS256", "typ": "JWT", "kid": f.kid})
	payJSON, _ := json.Marshal(claims)
	signingInput := base64.RawURLEncoding.EncodeToString(hdrJSON) + "." + base64.RawURLEncoding.EncodeToString(payJSON)
	h := sha256.Sum256([]byte(signingInput))
	sig, err := rsa.SignPKCS1v15(rand.Reader, f.key, crypto.SHA256, h[:])
	if err != nil {
		t.Fatalf("sign jwt: %v", err)
	}
	return signingInput + "." + base64.RawURLEncoding.EncodeToString(sig)
}

func testPGStore(t *testing.T) (*store.Store, context.Context) {
	t.Helper()
	dsn := os.Getenv("CHATTERMAX_TEST_DSN")
	if dsn == "" {
		t.Skip("set CHATTERMAX_TEST_DSN to run Google auth + Postgres tests")
	}
	ctx := context.Background()
	pool, err := db.Open(ctx, dsn)
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(pool.Close)
	files, err := filepath.Glob("../../migrations/*.sql")
	if err != nil || len(files) == 0 {
		t.Fatalf("glob migrations: %v", err)
	}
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
		sqlBytes, err := os.ReadFile(f)
		if err != nil {
			_, _ = conn.Exec(ctx, `SELECT pg_advisory_unlock(7384001)`)
			conn.Release()
			t.Fatalf("read migration %s: %v", f, err)
		}
		if _, err := conn.Exec(ctx, string(sqlBytes)); err != nil {
			_, _ = conn.Exec(ctx, `SELECT pg_advisory_unlock(7384001)`)
			conn.Release()
			t.Fatalf("apply %s: %v", f, err)
		}
	}
	_, _ = conn.Exec(ctx, `SELECT pg_advisory_unlock(7384001)`)
	conn.Release()
	return store.New(pool), ctx
}

func uniqAuth(p string) string { return fmt.Sprintf("%s-%d", p, time.Now().UnixNano()) }

func startGoogleLogin(t *testing.T, svc *Service, inviteToken, nextPath string) (state, nonce, codeChallenge string, stateCookie *http.Cookie) {
	t.Helper()
	var req *http.Request
	if inviteToken != "" {
		form := url.Values{"invite": {inviteToken}}
		if nextPath != "" {
			form.Set("next", nextPath)
		}
		req = httptest.NewRequest(http.MethodPost, "/auth/google/login", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	} else {
		target := "/auth/google/login"
		if nextPath != "" {
			target += "?next=" + url.QueryEscape(nextPath)
		}
		req = httptest.NewRequest(http.MethodGet, target, nil)
	}
	rr := httptest.NewRecorder()
	svc.GoogleLoginHandler(rr, req)
	if rr.Code != http.StatusFound && rr.Code != http.StatusSeeOther {
		t.Fatalf("login status = %d body=%s", rr.Code, rr.Body.String())
	}
	loc, err := url.Parse(rr.Header().Get("Location"))
	if err != nil {
		t.Fatalf("parse redirect: %v", err)
	}
	q := loc.Query()
	state = q.Get("state")
	nonce = q.Get("nonce")
	codeChallenge = q.Get("code_challenge")
	if state == "" || nonce == "" || codeChallenge == "" || q.Get("code_challenge_method") != "S256" {
		t.Fatalf("missing OIDC params in redirect: %s", loc.String())
	}
	if inviteToken != "" && strings.Contains(loc.String(), inviteToken) {
		t.Fatalf("raw invite token must NEVER appear in redirect URL to Google")
	}
	for _, c := range rr.Result().Cookies() {
		if c.Name == oauthStateCookieName {
			stateCookie = c
		}
	}
	if stateCookie == nil || !stateCookie.HttpOnly {
		t.Fatalf("expected HttpOnly %s cookie", oauthStateCookieName)
	}
	return state, nonce, codeChallenge, stateCookie
}

func TestGoogleAuthFlowSecurityAndRaces(t *testing.T) {
	st, ctx := testPGStore(t)
	issuer := newFakeOIDCIssuer(t)

	listedEmail := uniqAuth("listed-user") + "@example.test"
	unlistedEmail := uniqAuth("unlisted-user") + "@example.test"

	cfg := GoogleConfig{
		ClientID:           "test-client-id.apps.example",
		ClientSecret:       "test-client-secret",
		RedirectURL:        "https://chat.example.test/auth/google/callback",
		LinkBecomingEmails: ParseEmailList(listedEmail),
		AuthURL:            issuer.server.URL + "/authorize",
		TokenURL:           issuer.server.URL + "/token",
		JWKSURL:            issuer.server.URL + "/jwks",
		AllowedIssuers:     []string{issuer.server.URL},
	}
	svc := NewService(st, NewAuthenticator("google", ""), "", false)
	svc.EnableGoogle(cfg)

	// Setup an owner + server to mint invites.
	owner, err := st.UpsertUserBySubject(ctx, uniqAuth("becoming:owner"), "Owner", "owner@example.test", "")
	if err != nil {
		t.Fatalf("owner: %v", err)
	}
	sv, err := st.CreateServer(ctx, uniqAuth("srv-g"), "Google Test Server", owner.ID)
	if err != nil {
		t.Fatalf("server: %v", err)
	}

	// Capture standard logger output to verify no raw invite tokens or unlisted email addresses are logged.
	var logBuf bytes.Buffer
	origOut := log.Writer()
	log.SetOutput(&logBuf)
	t.Cleanup(func() { log.SetOutput(origOut) })

	// 1. Invite landing page shows button, sets Referrer-Policy: no-referrer, consumes NOTHING, never logs token.
	_, rawInv, err := st.CreateInvite(ctx, sv.ID, owner.ID, time.Hour)
	if err != nil {
		t.Fatalf("CreateInvite: %v", err)
	}
	for attempt := 0; attempt < 2; attempt++ {
		req := httptest.NewRequest(http.MethodGet, "/invite/"+rawInv, nil)
		req.SetPathValue("token", rawInv)
		rr := httptest.NewRecorder()
		svc.InviteLandingHandler(rr, req)
		if rr.Code != http.StatusOK {
			t.Fatalf("invite landing attempt %d: status=%d", attempt, rr.Code)
		}
		if rr.Header().Get("Referrer-Policy") != "no-referrer" {
			t.Fatalf("expected Referrer-Policy: no-referrer, got %q", rr.Header().Get("Referrer-Policy"))
		}
		if rr.Header().Get("Permissions-Policy") != "microphone=(self)" {
			t.Fatalf("expected Permissions-Policy: microphone=(self), got %q", rr.Header().Get("Permissions-Policy"))
		}
		csp := rr.Header().Get("Content-Security-Policy")
		wantFormAction := "form-action 'self' " + issuer.server.URL
		if !strings.Contains(csp, wantFormAction) || !strings.Contains(csp, "frame-ancestors 'none'") || !strings.Contains(csp, "base-uri 'none'") {
			t.Fatalf("invite CSP must include %q, frame-ancestors, and base-uri; got %q", wantFormAction, csp)
		}
		if !strings.Contains(rr.Body.String(), `action="/auth/google/login"`) || !strings.Contains(rr.Body.String(), `method="post"`) {
			t.Fatalf("invite landing should render POST form to /auth/google/login")
		}
		if !strings.Contains(rr.Body.String(), "This link works once, and stops working 24 hours after it was made.") {
			t.Fatalf("invite landing should explain 24-hour single-use lifetime; got %s", rr.Body.String())
		}
		if strings.Contains(strings.ToLower(rr.Body.String()), "one hour") {
			t.Fatalf("invite landing must not mention one hour; got %s", rr.Body.String())
		}
	}
	if _, valid, _ := st.InviteStatusByHash(ctx, store.HashInviteToken(rawInv)); !valid {
		t.Fatal("GET /invite/{token} must NOT consume the invite")
	}
	if strings.Contains(logBuf.String(), rawInv) {
		t.Fatal("raw invite token must NEVER appear in logs")
	}

	// 2. Two HTTP callbacks racing on ONE invite against real Postgres -> strictly 1 succeeds (302 + session), 1 gets 403!
	st1, n1, _, ck1 := startGoogleLogin(t, svc, rawInv, "/rooms/general")
	st2, n2, _, ck2 := startGoogleLogin(t, svc, rawInv, "/rooms/general")
	c1 := uniqAuth("code-r1")
	c2 := uniqAuth("code-r2")
	subR1 := uniqAuth("sub-r1")
	subR2 := uniqAuth("sub-r2")
	issuer.mu.Lock()
	issuer.codeToID[c1] = issuer.signJWT(t, map[string]any{
		"iss": issuer.server.URL, "aud": cfg.ClientID, "sub": subR1,
		"email": uniqAuth("r1") + "@example.test", "email_verified": true,
		"name": "Racer One", "nonce": n1, "exp": time.Now().Add(5 * time.Minute).Unix(),
	})
	issuer.codeToID[c2] = issuer.signJWT(t, map[string]any{
		"iss": issuer.server.URL, "aud": cfg.ClientID, "sub": subR2,
		"email": uniqAuth("r2") + "@example.test", "email_verified": true,
		"name": "Racer Two", "nonce": n2, "exp": time.Now().Add(5 * time.Minute).Unix(),
	})
	issuer.mu.Unlock()

	var wg sync.WaitGroup
	goStart := make(chan struct{})
	codes := make([]int, 2)
	callCb := func(idx int, code, stVal string, ck *http.Cookie) {
		defer wg.Done()
		<-goStart
		req := httptest.NewRequest(http.MethodGet, "/auth/google/callback?code="+url.QueryEscape(code)+"&state="+url.QueryEscape(stVal), nil)
		req.AddCookie(ck)
		rr := httptest.NewRecorder()
		svc.GoogleCallbackHandler(rr, req)
		codes[idx] = rr.Code
	}
	wg.Add(2)
	go callCb(0, c1, st1, ck1)
	go callCb(1, c2, st2, ck2)
	close(goStart)
	wg.Wait()
	got302, got403 := 0, 0
	for _, sc := range codes {
		if sc == http.StatusFound {
			got302++
		} else if sc == http.StatusForbidden {
			got403++
		}
	}
	if got302 != 1 || got403 != 1 {
		t.Fatalf("concurrent callbacks on one invite: expected 1x302 + 1x403, got %v", codes)
	}

	// Helper to run one callback with custom JWT claims and return recorder.
	runOneCallback := func(invite, nextPath string, claimsFn func(nonce string) map[string]any, cookieOverride *http.Cookie) *httptest.ResponseRecorder {
		stVal, nVal, _, ck := startGoogleLogin(t, svc, invite, nextPath)
		code := uniqAuth("code")
		issuer.mu.Lock()
		issuer.codeToID[code] = issuer.signJWT(t, claimsFn(nVal))
		issuer.mu.Unlock()
		req := httptest.NewRequest(http.MethodGet, "/auth/google/callback?code="+url.QueryEscape(code)+"&state="+url.QueryEscape(stVal), nil)
		if cookieOverride != nil {
			if cookieOverride.Value != "" {
				req.AddCookie(cookieOverride)
			}
		} else {
			req.AddCookie(ck)
		}
		rr := httptest.NewRecorder()
		svc.GoogleCallbackHandler(rr, req)
		return rr
	}

	// 3. Unverified email rejected (400).
	rrUnver := runOneCallback("", "/", func(n string) map[string]any {
		return map[string]any{
			"iss": issuer.server.URL, "aud": cfg.ClientID, "sub": uniqAuth("sub-unver"),
			"email": listedEmail, "email_verified": false, "name": "Unverified",
			"nonce": n, "exp": time.Now().Add(5 * time.Minute).Unix(),
		}
	}, nil)
	if rrUnver.Code != http.StatusBadRequest {
		t.Fatalf("unverified email must fail with 400, got %d", rrUnver.Code)
	}

	// 4. Wrong audience rejected (400).
	rrAud := runOneCallback("", "/", func(n string) map[string]any {
		return map[string]any{
			"iss": issuer.server.URL, "aud": "wrong-client-id.apps.example", "sub": uniqAuth("sub-aud"),
			"email": listedEmail, "email_verified": true, "name": "Wrong Aud",
			"nonce": n, "exp": time.Now().Add(5 * time.Minute).Unix(),
		}
	}, nil)
	if rrAud.Code != http.StatusBadRequest {
		t.Fatalf("wrong audience must fail with 400, got %d", rrAud.Code)
	}

	// 5. Expired ID token rejected (400).
	rrExp := runOneCallback("", "/", func(n string) map[string]any {
		return map[string]any{
			"iss": issuer.server.URL, "aud": cfg.ClientID, "sub": uniqAuth("sub-exp"),
			"email": listedEmail, "email_verified": true, "name": "Expired",
			"nonce": n, "exp": time.Now().Add(-2 * time.Minute).Unix(),
		}
	}, nil)
	if rrExp.Code != http.StatusBadRequest {
		t.Fatalf("expired token must fail with 400, got %d", rrExp.Code)
	}

	// 6a. State from another browser (missing/wrong oauth state cookie) rejected (400).
	rrBadCookie := runOneCallback("", "/", func(n string) map[string]any {
		return map[string]any{
			"iss": issuer.server.URL, "aud": cfg.ClientID, "sub": uniqAuth("sub-csrf"),
			"email": listedEmail, "email_verified": true, "name": "CSRF",
			"nonce": n, "exp": time.Now().Add(5 * time.Minute).Unix(),
		}
	}, &http.Cookie{Name: oauthStateCookieName, Value: "other-browser-cookie"})
	if rrBadCookie.Code != http.StatusBadRequest {
		t.Fatalf("state from another browser must fail with 400, got %d", rrBadCookie.Code)
	}

	// 6b. Wrong nonce in ID token rejected (400).
	rrBadNonce := runOneCallback("", "/", func(_ string) map[string]any {
		return map[string]any{
			"iss": issuer.server.URL, "aud": cfg.ClientID, "sub": uniqAuth("sub-nonce"),
			"email": listedEmail, "email_verified": true, "name": "Bad Nonce",
			"nonce": "someone-elses-nonce", "exp": time.Now().Add(5 * time.Minute).Unix(),
		}
	}, nil)
	if rrBadNonce.Code != http.StatusBadRequest {
		t.Fatalf("mismatched nonce must fail with 400, got %d", rrBadNonce.Code)
	}

	// 7. Listed becoming:<id> links once, and a second Google account with that already-linked email is refused (403).
	oldListed, err := st.UpsertUserBySubject(ctx, uniqAuth("becoming:mig"), "Old Listed", listedEmail, "")
	if err != nil {
		t.Fatalf("seed becoming listed: %v", err)
	}
	subReal := uniqAuth("sub-real")
	rrLink := runOneCallback("", "https://evil.example/phish", func(n string) map[string]any {
		return map[string]any{
			"iss": issuer.server.URL, "aud": cfg.ClientID, "sub": subReal,
			"email": listedEmail, "email_verified": true, "name": "Old Listed",
			"nonce": n, "exp": time.Now().Add(5 * time.Minute).Unix(),
		}
	}, nil)
	if rrLink.Code != http.StatusFound || rrLink.Header().Get("Location") != "/" {
		t.Fatalf("listed becoming link should succeed and sanitize open redirect to '/', got %d loc=%q", rrLink.Code, rrLink.Header().Get("Location"))
	}
	// Verify session resolves to the SAME becoming:<id> user ID!
	var sessTok string
	for _, c := range rrLink.Result().Cookies() {
		if c.Name == cookieName {
			sessTok = c.Value
		}
	}
	gotU, ok, _ := st.SessionUser(ctx, sessTok)
	if !ok || gotU.ID != oldListed.ID {
		t.Fatalf("expected session for existing becoming user %s, got ok=%v id=%s", oldListed.ID, ok, gotU.ID)
	}

	// Second Google account arriving with already-linked email MUST get 403!
	rrTakeover := runOneCallback("", "/", func(n string) map[string]any {
		return map[string]any{
			"iss": issuer.server.URL, "aud": cfg.ClientID, "sub": uniqAuth("sub-hijack"),
			"email": listedEmail, "email_verified": true, "name": "Hijacker",
			"nonce": n, "exp": time.Now().Add(5 * time.Minute).Unix(),
		}
	}, nil)
	if rrTakeover.Code != http.StatusForbidden {
		t.Fatalf("second Google account with already-linked email must get 403, got %d", rrTakeover.Code)
	}

	// 8. Unlisted email with an old becoming:<id> account: refused (403) without invite, logged by user ID ONLY (never email!).
	oldUnlisted, err := st.UpsertUserBySubject(ctx, uniqAuth("becoming:unl"), "Old Unlisted", unlistedEmail, "")
	if err != nil {
		t.Fatalf("seed becoming unlisted: %v", err)
	}
	logBuf.Reset()
	rrUnlisted := runOneCallback("", "/", func(n string) map[string]any {
		return map[string]any{
			"iss": issuer.server.URL, "aud": cfg.ClientID, "sub": uniqAuth("sub-unlisted"),
			"email": unlistedEmail, "email_verified": true, "name": "Old Unlisted",
			"nonce": n, "exp": time.Now().Add(5 * time.Minute).Unix(),
		}
	}, nil)
	if rrUnlisted.Code != http.StatusForbidden {
		t.Fatalf("unlisted email with old becoming account must get 403 without invite, got %d", rrUnlisted.Code)
	}
	logged := logBuf.String()
	if !strings.Contains(logged, oldUnlisted.ID) || strings.Contains(logged, unlistedEmail) {
		t.Fatalf("unlisted becoming login must log user ID %s and NEVER the email address; got log=%q", oldUnlisted.ID, logged)
	}

	// 9. POST /api/auth/login refuses in google mode (never creates an account).
	rrLegacy := httptest.NewRecorder()
	svc.LoginHandler(rrLegacy, httptest.NewRequest(http.MethodPost, "/api/auth/login", strings.NewReader(`{"name":"sneaky"}`)))
	if rrLegacy.Code != http.StatusUnauthorized {
		t.Fatalf("POST /api/auth/login in google mode must return 401, got %d", rrLegacy.Code)
	}

	// 10. PKCE S256 verifier sent to token endpoint matches the login challenge; wrong issuer, string email_verified, and bad signature rejected (400).
	stP, nP, chP, ckP := startGoogleLogin(t, svc, "", "/rooms/ok")
	codeP := uniqAuth("code-pkce")
	issuer.mu.Lock()
	issuer.codeToID[codeP] = issuer.signJWT(t, map[string]any{
		"iss": issuer.server.URL, "aud": cfg.ClientID, "sub": subReal,
		"email": listedEmail, "email_verified": true, "name": "Old Listed",
		"nonce": nP, "exp": time.Now().Add(5 * time.Minute).Unix(),
	})
	issuer.mu.Unlock()
	reqP := httptest.NewRequest(http.MethodGet, "/auth/google/callback?code="+url.QueryEscape(codeP)+"&state="+url.QueryEscape(stP), nil)
	reqP.AddCookie(ckP)
	rrP := httptest.NewRecorder()
	svc.GoogleCallbackHandler(rrP, reqP)
	issuer.mu.Lock()
	gotVerifier := issuer.lastPKCE
	issuer.mu.Unlock()
	if rrP.Code != http.StatusFound || rrP.Header().Get("Location") != "/rooms/ok" || pkceS256Challenge(gotVerifier) != chP {
		t.Fatalf("PKCE / relative redirect check failed: status=%d loc=%q pkceMatch=%v", rrP.Code, rrP.Header().Get("Location"), pkceS256Challenge(gotVerifier) == chP)
	}

	// Wrong issuer -> 400
	rrIss := runOneCallback("", "/", func(n string) map[string]any {
		return map[string]any{
			"iss": "https://evil-issuer.example", "aud": cfg.ClientID, "sub": subReal,
			"email": listedEmail, "email_verified": true, "name": "Wrong Iss",
			"nonce": n, "exp": time.Now().Add(5 * time.Minute).Unix(),
		}
	}, nil)
	if rrIss.Code != http.StatusBadRequest {
		t.Fatalf("wrong issuer must fail with 400, got %d", rrIss.Code)
	}

	// String "true" for email_verified (not strict boolean) -> 400
	rrStrBool := runOneCallback("", "/", func(n string) map[string]any {
		return map[string]any{
			"iss": issuer.server.URL, "aud": cfg.ClientID, "sub": subReal,
			"email": listedEmail, "email_verified": "true", "name": "String Bool",
			"nonce": n, "exp": time.Now().Add(5 * time.Minute).Unix(),
		}
	}, nil)
	if rrStrBool.Code != http.StatusBadRequest {
		t.Fatalf("string email_verified must fail with 400, got %d", rrStrBool.Code)
	}

	// Bad RSA signature (forged with a different private key) -> 400
	rogueKey, _ := rsa.GenerateKey(rand.Reader, 2048)
	stSig, nSig, _, ckSig := startGoogleLogin(t, svc, "", "/")
	codeSig := uniqAuth("code-sig")
	hdrB, _ := json.Marshal(map[string]any{"alg": "RS256", "typ": "JWT", "kid": issuer.kid})
	payB, _ := json.Marshal(map[string]any{
		"iss": issuer.server.URL, "aud": cfg.ClientID, "sub": subReal,
		"email": listedEmail, "email_verified": true, "name": "Forged",
		"nonce": nSig, "exp": time.Now().Add(5 * time.Minute).Unix(),
	})
	si := base64.RawURLEncoding.EncodeToString(hdrB) + "." + base64.RawURLEncoding.EncodeToString(payB)
	dh := sha256.Sum256([]byte(si))
	badSig, _ := rsa.SignPKCS1v15(rand.Reader, rogueKey, crypto.SHA256, dh[:])
	issuer.mu.Lock()
	issuer.codeToID[codeSig] = si + "." + base64.RawURLEncoding.EncodeToString(badSig)
	issuer.mu.Unlock()
	reqSig := httptest.NewRequest(http.MethodGet, "/auth/google/callback?code="+url.QueryEscape(codeSig)+"&state="+url.QueryEscape(stSig), nil)
	reqSig.AddCookie(ckSig)
	rrSig := httptest.NewRecorder()
	svc.GoogleCallbackHandler(rrSig, reqSig)
	if rrSig.Code != http.StatusBadRequest {
		t.Fatalf("forged RSA signature must fail with 400, got %d", rrSig.Code)
	}

	// 11. GET /auth/google/login?invite=... is refused (400): invites must be submitted by POST only.
	rrGetInv := httptest.NewRecorder()
	svc.GoogleLoginHandler(rrGetInv, httptest.NewRequest(http.MethodGet, "/auth/google/login?invite=secret-in-url", nil))
	if rrGetInv.Code != http.StatusBadRequest {
		t.Fatalf("GET /auth/google/login?invite=... must return 400, got %d", rrGetInv.Code)
	}

	// 12. Pending state map is capped and refuses politely with 429 when full.
	cappedCfg := cfg
	cappedCfg.MaxPendingStates = 3
	cappedSvc := NewService(st, NewAuthenticator("google", ""), "", false)
	cappedSvc.EnableGoogle(cappedCfg)
	for i := 0; i < 3; i++ {
		rr := httptest.NewRecorder()
		cappedSvc.GoogleLoginHandler(rr, httptest.NewRequest(http.MethodGet, "/auth/google/login", nil))
		if rr.Code != http.StatusFound {
			t.Fatalf("login %d under cap should return 302, got %d", i, rr.Code)
		}
	}
	rrFull := httptest.NewRecorder()
	cappedSvc.GoogleLoginHandler(rrFull, httptest.NewRequest(http.MethodGet, "/auth/google/login", nil))
	if rrFull.Code != http.StatusTooManyRequests || rrFull.Header().Get("Retry-After") == "" {
		t.Fatalf("login over pending cap must return 429 with Retry-After, got %d retry=%q", rrFull.Code, rrFull.Header().Get("Retry-After"))
	}
}
