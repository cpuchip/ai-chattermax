package auth

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"log"
	"math/big"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/cpuchip/ai-chattermax/internal/store"
)

const (
	defaultGoogleAuthURL  = "https://accounts.google.com/o/oauth2/v2/auth"
	defaultGoogleTokenURL = "https://oauth2.googleapis.com/token"
	defaultGoogleJWKSURL  = "https://www.googleapis.com/oauth2/v3/certs"

	oauthStateCookieName    = "chattermax_oauth_state"
	oauthStateTTL           = 10 * time.Minute
	jwksCacheTTL            = 5 * time.Minute
	defaultMaxPendingStates = 1024
)

var errTooManyPendingLogins = errors.New("too many pending logins")

// GoogleConfig holds Google OIDC parameters. Endpoints default to Google's
// standard OIDC URLs and may be overridden in tests to point at a local fake issuer.
type GoogleConfig struct {
	ClientID           string
	ClientSecret       string
	RedirectURL        string
	LinkBecomingEmails map[string]bool
	AuthURL            string
	TokenURL           string
	JWKSURL            string
	AllowedIssuers     []string
	MaxPendingStates   int
	HTTPClient         *http.Client
	Now                func() time.Time
}

// ParseEmailList parses a comma-separated list of emails into a normalized
// lowercase lookup map. Empty input yields an empty map (no auto-linking).
func ParseEmailList(raw string) map[string]bool {
	out := make(map[string]bool)
	for _, part := range strings.Split(raw, ",") {
		e := strings.ToLower(strings.TrimSpace(part))
		if e != "" {
			out[e] = true
		}
	}
	return out
}

// SafeRedirectPath allows only same-site relative paths starting with a single
// "/". Anything else (external URLs, protocol-relative "//", backslashes, or
// control chars) falls back to "/".
func SafeRedirectPath(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" || !strings.HasPrefix(s, "/") || strings.HasPrefix(s, "//") {
		return "/"
	}
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] == 0x7f || s[i] == '\\' {
			return "/"
		}
	}
	u, err := url.Parse(s)
	if err != nil || u.Scheme != "" || u.Host != "" || u.User != nil {
		return "/"
	}
	if !strings.HasPrefix(u.Path, "/") || strings.HasPrefix(u.Path, "//") {
		return "/"
	}
	return u.RequestURI()
}

type oauthPendingState struct {
	nonce             string
	codeVerifier      string
	cookieBindingHash [32]byte
	inviteTokenHash   string
	nextPath          string
	expiresAt         time.Time
}

type googleOIDC struct {
	cfg GoogleConfig

	stateMu sync.Mutex
	states  map[string]oauthPendingState

	jwksMu      sync.Mutex
	jwksKeys    map[string]*rsa.PublicKey
	jwksFetched time.Time
}

func newGoogleOIDC(cfg GoogleConfig) *googleOIDC {
	if cfg.AuthURL == "" {
		cfg.AuthURL = defaultGoogleAuthURL
	}
	if cfg.TokenURL == "" {
		cfg.TokenURL = defaultGoogleTokenURL
	}
	if cfg.JWKSURL == "" {
		cfg.JWKSURL = defaultGoogleJWKSURL
	}
	if len(cfg.AllowedIssuers) == 0 {
		cfg.AllowedIssuers = []string{"https://accounts.google.com", "accounts.google.com"}
	}
	if cfg.MaxPendingStates <= 0 {
		cfg.MaxPendingStates = defaultMaxPendingStates
	}
	if cfg.HTTPClient == nil {
		cfg.HTTPClient = &http.Client{Timeout: 10 * time.Second}
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	return &googleOIDC{
		cfg:      cfg,
		states:   make(map[string]oauthPendingState),
		jwksKeys: make(map[string]*rsa.PublicKey),
	}
}

func randHex(nBytes int) (string, error) {
	b := make([]byte, nBytes)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

func randBase64URL(nBytes int) (string, error) {
	b := make([]byte, nBytes)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

func pkceS256Challenge(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func (g *googleOIDC) createState(inviteTokenHash, nextPath string) (state, nonce, codeChallenge, cookieBinding string, err error) {
	if state, err = randHex(32); err != nil {
		return "", "", "", "", err
	}
	if nonce, err = randHex(32); err != nil {
		return "", "", "", "", err
	}
	verifier, err := randBase64URL(32)
	if err != nil {
		return "", "", "", "", err
	}
	if cookieBinding, err = randHex(32); err != nil {
		return "", "", "", "", err
	}
	now := g.cfg.Now()
	bindingHash := sha256.Sum256([]byte(cookieBinding))

	g.stateMu.Lock()
	defer g.stateMu.Unlock()
	for k, v := range g.states {
		if now.After(v.expiresAt) {
			delete(g.states, k)
		}
	}
	if len(g.states) >= g.cfg.MaxPendingStates {
		return "", "", "", "", errTooManyPendingLogins
	}
	g.states[state] = oauthPendingState{
		nonce:             nonce,
		codeVerifier:      verifier,
		cookieBindingHash: bindingHash,
		inviteTokenHash:   inviteTokenHash,
		nextPath:          SafeRedirectPath(nextPath),
		expiresAt:         now.Add(oauthStateTTL),
	}
	return state, nonce, pkceS256Challenge(verifier), cookieBinding, nil
}

func (g *googleOIDC) consumeState(state, cookieBinding string) (oauthPendingState, bool) {
	if state == "" || cookieBinding == "" {
		return oauthPendingState{}, false
	}
	g.stateMu.Lock()
	pending, ok := g.states[state]
	if ok {
		delete(g.states, state) // single-use even if expired or binding fails
	}
	g.stateMu.Unlock()
	if !ok {
		return oauthPendingState{}, false
	}
	if g.cfg.Now().After(pending.expiresAt) {
		return oauthPendingState{}, false
	}
	gotHash := sha256.Sum256([]byte(cookieBinding))
	if subtle.ConstantTimeCompare(gotHash[:], pending.cookieBindingHash[:]) != 1 {
		return oauthPendingState{}, false
	}
	return pending, true
}

// --- JWKS fetch + RS256 ID token verification -------------------------------

type jwksDoc struct {
	Keys []struct {
		Kty string `json:"kty"`
		Kid string `json:"kid"`
		Alg string `json:"alg"`
		N   string `json:"n"`
		E   string `json:"e"`
	} `json:"keys"`
}

func (g *googleOIDC) publicKeyForKID(ctx context.Context, kid string) (*rsa.PublicKey, error) {
	if kid == "" {
		return nil, errors.New("missing kid in id_token header")
	}
	now := g.cfg.Now()
	g.jwksMu.Lock()
	if pub, ok := g.jwksKeys[kid]; ok && now.Sub(g.jwksFetched) < jwksCacheTTL {
		g.jwksMu.Unlock()
		return pub, nil
	}
	g.jwksMu.Unlock()

	if err := g.refreshJWKS(ctx); err != nil {
		return nil, err
	}
	g.jwksMu.Lock()
	pub, ok := g.jwksKeys[kid]
	g.jwksMu.Unlock()
	if !ok {
		return nil, fmt.Errorf("unknown jwks kid %q", kid)
	}
	return pub, nil
}

func (g *googleOIDC) refreshJWKS(ctx context.Context) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, g.cfg.JWKSURL, nil)
	if err != nil {
		return err
	}
	resp, err := g.cfg.HTTPClient.Do(req)
	if err != nil {
		return fmt.Errorf("fetch jwks: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("fetch jwks: status %d", resp.StatusCode)
	}
	var doc jwksDoc
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&doc); err != nil {
		return fmt.Errorf("decode jwks: %w", err)
	}
	keys := make(map[string]*rsa.PublicKey, len(doc.Keys))
	for _, k := range doc.Keys {
		if k.Kty != "RSA" || k.Kid == "" || k.N == "" || k.E == "" {
			continue
		}
		nBytes, err := base64.RawURLEncoding.DecodeString(k.N)
		if err != nil {
			continue
		}
		eBytes, err := base64.RawURLEncoding.DecodeString(k.E)
		if err != nil {
			continue
		}
		eInt := int(new(big.Int).SetBytes(eBytes).Int64())
		if eInt <= 1 {
			continue
		}
		keys[k.Kid] = &rsa.PublicKey{N: new(big.Int).SetBytes(nBytes), E: eInt}
	}
	if len(keys) == 0 {
		return errors.New("jwks contained no usable RSA keys")
	}
	g.jwksMu.Lock()
	g.jwksKeys = keys
	g.jwksFetched = g.cfg.Now()
	g.jwksMu.Unlock()
	return nil
}

// GoogleClaims holds the verified fields extracted from an OIDC ID token.
type GoogleClaims struct {
	Sub     string
	Email   string
	Name    string
	Picture string
}

type jwtHeader struct {
	Alg string `json:"alg"`
	Kid string `json:"kid"`
}

// audList accepts either a single JSON string or a JSON array of strings per RFC 7519 §4.1.3.
type audList []string

func (a *audList) UnmarshalJSON(b []byte) error {
	var single string
	if err := json.Unmarshal(b, &single); err == nil {
		*a = audList{single}
		return nil
	}
	var multi []string
	if err := json.Unmarshal(b, &multi); err == nil {
		*a = audList(multi)
		return nil
	}
	return errors.New("invalid aud claim")
}

// strictBool accepts ONLY a JSON boolean (rejecting "true" strings or numbers).
type strictBool struct {
	valid bool
	value bool
}

func (sb *strictBool) UnmarshalJSON(b []byte) error {
	var v bool
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	sb.valid = true
	sb.value = v
	return nil
}

type idTokenClaims struct {
	Iss           string     `json:"iss"`
	Sub           string     `json:"sub"`
	Aud           audList    `json:"aud"`
	Azp           string     `json:"azp"`
	Exp           int64      `json:"exp"`
	Nbf           int64      `json:"nbf"`
	Nonce         string     `json:"nonce"`
	Email         string     `json:"email"`
	EmailVerified strictBool `json:"email_verified"`
	Name          string     `json:"name"`
	Picture       string     `json:"picture"`
}

func (g *googleOIDC) verifyIDToken(ctx context.Context, rawJWT, expectedNonce string) (GoogleClaims, error) {
	parts := strings.Split(rawJWT, ".")
	if len(parts) != 3 {
		return GoogleClaims{}, errors.New("malformed id_token")
	}
	hdrBytes, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return GoogleClaims{}, errors.New("bad id_token header encoding")
	}
	var hdr jwtHeader
	if err := json.Unmarshal(hdrBytes, &hdr); err != nil {
		return GoogleClaims{}, errors.New("bad id_token header json")
	}
	if hdr.Alg != "RS256" {
		return GoogleClaims{}, fmt.Errorf("unsupported id_token alg %q", hdr.Alg)
	}
	sigBytes, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return GoogleClaims{}, errors.New("bad id_token signature encoding")
	}
	pub, err := g.publicKeyForKID(ctx, hdr.Kid)
	if err != nil {
		return GoogleClaims{}, err
	}
	signingInput := parts[0] + "." + parts[1]
	digest := sha256.Sum256([]byte(signingInput))
	if err := rsa.VerifyPKCS1v15(pub, crypto.SHA256, digest[:], sigBytes); err != nil {
		return GoogleClaims{}, errors.New("id_token signature verification failed")
	}

	payBytes, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return GoogleClaims{}, errors.New("bad id_token payload encoding")
	}
	var c idTokenClaims
	if err := json.Unmarshal(payBytes, &c); err != nil {
		return GoogleClaims{}, fmt.Errorf("bad id_token claims: %w", err)
	}

	issOK := false
	for _, allowed := range g.cfg.AllowedIssuers {
		if c.Iss == allowed {
			issOK = true
			break
		}
	}
	if !issOK {
		return GoogleClaims{}, errors.New("id_token issuer mismatch")
	}

	audOK := false
	for _, a := range c.Aud {
		if a == g.cfg.ClientID {
			audOK = true
			break
		}
	}
	if !audOK || (len(c.Aud) > 1 && c.Azp != g.cfg.ClientID) {
		return GoogleClaims{}, errors.New("id_token audience mismatch")
	}

	nowUnix := g.cfg.Now().Unix()
	if c.Exp <= 0 || nowUnix >= c.Exp {
		return GoogleClaims{}, errors.New("id_token expired")
	}
	if c.Nbf > 0 && nowUnix < c.Nbf {
		return GoogleClaims{}, errors.New("id_token not yet valid")
	}

	if expectedNonce == "" || subtle.ConstantTimeCompare([]byte(c.Nonce), []byte(expectedNonce)) != 1 {
		return GoogleClaims{}, errors.New("id_token nonce mismatch")
	}
	if strings.TrimSpace(c.Sub) == "" {
		return GoogleClaims{}, errors.New("id_token missing sub")
	}
	email := strings.ToLower(strings.TrimSpace(c.Email))
	if email == "" || !c.EmailVerified.valid || !c.EmailVerified.value {
		return GoogleClaims{}, errors.New("id_token email is not verified")
	}
	return GoogleClaims{
		Sub:     strings.TrimSpace(c.Sub),
		Email:   email,
		Name:    strings.TrimSpace(c.Name),
		Picture: strings.TrimSpace(c.Picture),
	}, nil
}

type googleTokenResponse struct {
	IDToken string `json:"id_token"`
}

func (g *googleOIDC) exchangeCode(ctx context.Context, code, codeVerifier string) (string, error) {
	form := url.Values{
		"code":          {code},
		"client_id":     {g.cfg.ClientID},
		"client_secret": {g.cfg.ClientSecret},
		"redirect_uri":  {g.cfg.RedirectURL},
		"grant_type":    {"authorization_code"},
		"code_verifier": {codeVerifier},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, g.cfg.TokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := g.cfg.HTTPClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("token exchange: %w", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("token exchange status %d", resp.StatusCode)
	}
	var tr googleTokenResponse
	if err := json.Unmarshal(body, &tr); err != nil {
		return "", fmt.Errorf("decode token response: %w", err)
	}
	if tr.IDToken == "" {
		return "", errors.New("token response missing id_token")
	}
	return tr.IDToken, nil
}

// --- HTTP Handlers ----------------------------------------------------------

func setSensitivePageHeaders(w http.ResponseWriter) {
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("Permissions-Policy", "microphone=(self)")
}

// GoogleLoginHandler starts the Google OIDC PKCE flow (GET for normal login,
// POST from the invite landing page so invite tokens never ride in URLs or
// Referer headers).
func (s *Service) GoogleLoginHandler(w http.ResponseWriter, r *http.Request) {
	setSensitivePageHeaders(w)
	if s.google == nil {
		writeAuthErrorPage(w, http.StatusNotFound, "Google sign-in is not enabled.")
		return
	}
	var rawInvite, nextPath string
	if r.Method == http.MethodPost {
		_ = r.ParseForm()
		rawInvite = strings.TrimSpace(r.PostFormValue("invite"))
		nextPath = r.PostFormValue("next")
		if nextPath == "" {
			nextPath = r.PostFormValue("redirect")
		}
	} else {
		// Never accept an invite token in a GET query string (keeps tokens out of URLs/logs/Referer).
		if r.URL.Query().Has("invite") {
			writeAuthErrorPage(w, http.StatusBadRequest, "Invite links must be opened from the invite page.")
			return
		}
		nextPath = r.URL.Query().Get("next")
		if nextPath == "" {
			nextPath = r.URL.Query().Get("redirect")
		}
	}
	// Hash the invite token immediately so the raw secret is never stored or logged.
	inviteHash := store.HashInviteToken(rawInvite)

	state, nonce, challenge, cookieBinding, err := s.google.createState(inviteHash, nextPath)
	if err != nil {
		if errors.Is(err, errTooManyPendingLogins) {
			w.Header().Set("Retry-After", "60")
			writeAuthErrorPage(w, http.StatusTooManyRequests, "Too many sign-ins in progress. Please try again in a minute.")
			return
		}
		writeAuthErrorPage(w, http.StatusInternalServerError, "Could not start Google sign-in.")
		return
	}

	http.SetCookie(w, &http.Cookie{
		Name:     oauthStateCookieName,
		Value:    cookieBinding,
		Path:     "/auth/google/callback",
		Domain:   s.cookieDomain,
		MaxAge:   int(oauthStateTTL.Seconds()),
		HttpOnly: true,
		Secure:   s.cookieSecure,
		SameSite: http.SameSiteLaxMode,
	})

	params := url.Values{
		"client_id":             {s.google.cfg.ClientID},
		"redirect_uri":          {s.google.cfg.RedirectURL},
		"response_type":         {"code"},
		"scope":                 {"openid email profile"},
		"state":                 {state},
		"nonce":                 {nonce},
		"code_challenge":        {challenge},
		"code_challenge_method": {"S256"},
		"access_type":           {"online"},
		"prompt":                {"select_account"},
	}
	http.Redirect(w, r, s.google.cfg.AuthURL+"?"+params.Encode(), http.StatusFound)
}

// GoogleCallbackHandler completes the Google OIDC flow: verifies browser-bound
// state + PKCE + signed ID token (iss, aud, exp, nonce, email_verified),
// resolves/links/creates the user atomically in Postgres, and redirects strictly
// to a path on our own site.
func (s *Service) GoogleCallbackHandler(w http.ResponseWriter, r *http.Request) {
	setSensitivePageHeaders(w)
	if s.google == nil {
		writeAuthErrorPage(w, http.StatusNotFound, "Google sign-in is not enabled.")
		return
	}

	// Always clear the one-time OAuth state cookie immediately.
	var cookieBinding string
	if c, err := r.Cookie(oauthStateCookieName); err == nil {
		cookieBinding = c.Value
	}
	http.SetCookie(w, &http.Cookie{
		Name:     oauthStateCookieName,
		Value:    "",
		Path:     "/auth/google/callback",
		Domain:   s.cookieDomain,
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   s.cookieSecure,
		SameSite: http.SameSiteLaxMode,
	})

	state := r.URL.Query().Get("state")
	pending, ok := s.google.consumeState(state, cookieBinding)
	if !ok {
		writeAuthErrorPage(w, http.StatusBadRequest, "Invalid or expired sign-in state. Please try again.")
		return
	}
	if errParam := r.URL.Query().Get("error"); errParam != "" {
		writeAuthErrorPage(w, http.StatusForbidden, "Google sign-in was cancelled or denied.")
		return
	}
	code := r.URL.Query().Get("code")
	if code == "" {
		writeAuthErrorPage(w, http.StatusBadRequest, "Missing authorization code.")
		return
	}

	idToken, err := s.google.exchangeCode(r.Context(), code, pending.codeVerifier)
	if err != nil {
		log.Printf("google oauth: code exchange failed: %v", err)
		writeAuthErrorPage(w, http.StatusBadGateway, "Could not complete Google sign-in.")
		return
	}
	claims, err := s.google.verifyIDToken(r.Context(), idToken, pending.nonce)
	if err != nil {
		log.Printf("google oauth: id_token rejected: %v", err)
		writeAuthErrorPage(w, http.StatusBadRequest, "Google identity verification failed.")
		return
	}

	res, err := s.store.ResolveGoogleLogin(r.Context(), store.GoogleLoginInput{
		Sub:               claims.Sub,
		Email:             claims.Email,
		DisplayName:       claims.Name,
		AvatarURL:         claims.Picture,
		InviteTokenHash:   pending.inviteTokenHash,
		AllowBecomingLink: s.google.cfg.LinkBecomingEmails,
	})
	if res.UnlistedBecomingID != "" {
		// Log strictly by user ID, NEVER by email address.
		log.Printf("google login: unlisted becoming account user_id=%s not auto-linked", res.UnlistedBecomingID)
	}
	if err != nil {
		switch {
		case errors.Is(err, store.ErrInviteRequired):
			writeAuthErrorPage(w, http.StatusForbidden, "This server is invite-only. Ask a server owner for a one-use invite link.")
		case errors.Is(err, store.ErrInviteInvalid):
			writeAuthErrorPage(w, http.StatusForbidden, "This invite link has already been used, cancelled, or expired.")
		case errors.Is(err, store.ErrAmbiguousBecomingEmail):
			writeAuthErrorPage(w, http.StatusForbidden, "Account could not be linked automatically. Ask an owner for a one-use invite.")
		default:
			log.Printf("google login: resolve user failed: %v", err)
			writeAuthErrorPage(w, http.StatusInternalServerError, "Could not establish user session.")
		}
		return
	}

	token, err := s.store.CreateSession(r.Context(), res.User.ID)
	if err != nil {
		log.Printf("google login: create session failed: %v", err)
		writeAuthErrorPage(w, http.StatusInternalServerError, "Could not create session.")
		return
	}
	if s.OnLogin != nil {
		s.OnLogin(r.Context(), res.User)
	}
	s.setSessionCookie(w, token)
	http.Redirect(w, r, SafeRedirectPath(pending.nextPath), http.StatusFound)
}

var invitePageTmpl = template.Must(template.New("invite").Parse(`<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1">
<meta name="referrer" content="no-referrer">
<title>Join {{.ServerName}} - AI Chattermax</title>
<style>
  *{box-sizing:border-box}
  body{margin:0;min-height:100vh;display:grid;place-items:center;padding:16px;background:#0b1526;color:#f8fafc;font:15px/1.5 system-ui,-apple-system,'Segoe UI',Roboto,sans-serif}
  .card{max-width:420px;width:100%;padding:24px;border-radius:22px 6px 22px 6px;background:#122139;border:1.5px solid #d4a853;box-shadow:0 12px 32px rgba(0,0,0,.55)}
  h1{margin:0 0 8px;font-size:20px;color:#f0c96b;letter-spacing:.03em}
  p{margin:0 0 18px;color:#cbd5e1}
  button{width:100%;min-height:44px;padding:10px 16px;border:1.5px solid #f7dc94;border-radius:16px 5px 16px 5px;background:#e5b95c;color:#091322;font:700 15px system-ui,-apple-system,'Segoe UI',Roboto,sans-serif;cursor:pointer}
  button:hover{background:#f0c96b}
  button:focus-visible{outline:2.5px solid #f7dc94;outline-offset:2px}
  @media (prefers-reduced-motion:reduce){*{transition-duration:.01ms!important}}
</style>
</head>
<body>
  <main class="card">
    <h1>You're invited to {{.ServerName}}</h1>
    <p>This link works once, and stops working 24 hours after it was made. Click below to continue with Google.</p>
    <form method="post" action="/auth/google/login">
      <input type="hidden" name="invite" value="{{.Token}}">
      <button type="submit">Continue with Google</button>
    </form>
  </main>
</body>
</html>`))

var authErrTmpl = template.Must(template.New("err").Parse(`<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1">
<meta name="referrer" content="no-referrer">
<title>Sign-in - AI Chattermax</title>
<style>
  *{box-sizing:border-box}
  body{margin:0;min-height:100vh;display:grid;place-items:center;padding:16px;background:#0b1526;color:#f8fafc;font:15px/1.5 system-ui,-apple-system,'Segoe UI',Roboto,sans-serif}
  .card{max-width:420px;width:100%;padding:24px;border-radius:22px 6px 22px 6px;background:#122139;border:1.5px solid #d4a853;box-shadow:0 12px 32px rgba(0,0,0,.55)}
  h1{margin:0 0 8px;font-size:20px;color:#f87171}
  p{margin:0 0 18px;color:#cbd5e1}
  a{display:inline-flex;align-items:center;min-height:44px;color:#5eead4;text-decoration:underline;font-weight:700}
  a:hover{color:#f0c96b}
  a:focus-visible{outline:2.5px solid #f7dc94;outline-offset:2px}
</style>
</head>
<body>
  <main class="card">
    <h1>Could not sign in</h1>
    <p>{{.Message}}</p>
    <a href="/">Back to sign in</a>
  </main>
</body>
</html>`))

func writeAuthErrorPage(w http.ResponseWriter, code int, msg string) {
	setSensitivePageHeaders(w)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'; base-uri 'none'; style-src 'unsafe-inline'")
	w.WriteHeader(code)
	_ = authErrTmpl.Execute(w, struct{ Message string }{Message: msg})
}

func urlOrigin(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return ""
	}
	return u.Scheme + "://" + u.Host
}

// InviteLandingHandler serves GET /invite/{token}. It renders a confirmation
// page with a POST button, consumes NOTHING (safe against link previews), sets
// Referrer-Policy: no-referrer, and never logs the token.
func (s *Service) InviteLandingHandler(w http.ResponseWriter, r *http.Request) {
	setSensitivePageHeaders(w)
	if s.google == nil {
		writeAuthErrorPage(w, http.StatusNotFound, "Google sign-in is not enabled.")
		return
	}
	// Chromium enforces CSP form-action across redirects after a POST form submit,
	// so include the configured OIDC AuthURL origin (e.g. https://accounts.google.com).
	formAction := "'self'"
	if authOrigin := urlOrigin(s.google.cfg.AuthURL); authOrigin != "" {
		formAction += " " + authOrigin
	}
	w.Header().Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'; base-uri 'none'; style-src 'unsafe-inline'; form-action "+formAction)
	rawToken := strings.TrimSpace(r.PathValue("token"))
	tokenHash := store.HashInviteToken(rawToken)
	serverName, valid, err := s.store.InviteStatusByHash(r.Context(), tokenHash)
	if err != nil {
		writeAuthErrorPage(w, http.StatusInternalServerError, "Could not verify invite link.")
		return
	}
	if !valid {
		writeAuthErrorPage(w, http.StatusNotFound, "This invite link is invalid, already used, cancelled, or expired.")
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_ = invitePageTmpl.Execute(w, struct {
		ServerName string
		Token      string
	}{
		ServerName: serverName,
		Token:      rawToken,
	})
}
