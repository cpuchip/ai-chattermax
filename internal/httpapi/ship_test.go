package httpapi

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cpuchip/ai-chattermax/internal/auth"
	"github.com/cpuchip/ai-chattermax/internal/dnd"
	"github.com/cpuchip/ai-chattermax/internal/ship"
)

func TestShipHTTPEndpointsAndSecurityHeaders(t *testing.T) {
	st, ctx := setupReadMarkTestDB(t)
	suf := strconv.FormatInt(time.Now().UnixNano(), 36)

	alice, err := st.UpsertUserBySubject(ctx, "sh-alice-"+suf, "Alice", "", "")
	if err != nil {
		t.Fatal(err)
	}
	bob, err := st.UpsertUserBySubject(ctx, "sh-bob-"+suf, "Bob", "", "")
	if err != nil {
		t.Fatal(err)
	}
	cora, err := st.UpsertUserBySubject(ctx, "sh-cora-"+suf, "Cora", "", "")
	if err != nil {
		t.Fatal(err)
	}
	sv1, err := st.CreateServer(ctx, "sh-sv1-"+suf, "Ship Server", alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	sv2, err := st.CreateServer(ctx, "sh-sv2-"+suf, "Other Server", alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.AddServerMember(ctx, sv1.ID, bob.ID, "member"); err != nil {
		t.Fatal(err)
	}
	// Cora is NOT a member of sv1.
	persona, err := st.CreatePersona(ctx, sv1.ID, alice.ID, "helper-"+suf, "Helper", "", "claude")
	if err != nil {
		t.Fatal(err)
	}
	rawKey, err := st.MintPersonaKey(ctx, persona.ID, "k1")
	if err != nil {
		t.Fatal(err)
	}

	aliceTok, _ := st.CreateSession(ctx, alice.ID)
	coraTok, _ := st.CreateSession(ctx, cora.ID)

	// Write a tiny test ship HTML file (never the real guest file).
	shipHTML := `<!doctype html><html><head><meta charset="utf-8"></head><body><div>deck</div><script>window.postMessage({type:'ready'},'*')</script></body></html>`
	shipFile := filepath.Join(t.TempDir(), "test-ship.html")
	if err := os.WriteFile(shipFile, []byte(shipHTML), 0o600); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(shipHTML))
	asset, err := ship.Load(ship.LoadOptions{
		ServerID: sv1.ID,
		FilePath: shipFile,
		SHA256:   hex.EncodeToString(sum[:]),
		Seats:    alice.ID + "=0",
	})
	if err != nil || asset == nil {
		t.Fatalf("ship.Load failed: %v", err)
	}

	authSvc := auth.NewService(st, auth.NewAuthenticator("dev", ""), "", false)
	api := New(st, "dev", dnd.New("", ""))
	api.SetShip(asset, func(id string) int {
		if id == sv1.ID {
			return 2
		}
		return 0
	}, authSvc.UserFromRequest)

	protected := http.NewServeMux()
	api.Register(protected)
	root := http.NewServeMux()
	api.RegisterShipPublic(root)
	root.Handle("/api/", authSvc.Required(protected))

	// 1. Stranger (no cookie) asking for ship file -> 404.
	req := httptest.NewRequest("GET", "/api/servers/"+sv1.ID+"/ship", nil)
	rec := httptest.NewRecorder()
	root.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("stranger GET /ship want 404, got %d", rec.Code)
	}

	// 2. Agent (Bearer persona key OR X-API-Key) -> 403.
	req = httptest.NewRequest("GET", "/api/servers/"+sv1.ID+"/ship", nil)
	req.Header.Set("Authorization", "Bearer "+rawKey)
	rec = httptest.NewRecorder()
	root.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("agent Bearer GET /ship want 403, got %d", rec.Code)
	}
	req = httptest.NewRequest("GET", "/api/servers/"+sv1.ID+"/ship", nil)
	req.Header.Set("X-API-Key", rawKey)
	rec = httptest.NewRecorder()
	root.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("agent X-API-Key GET /ship want 403, got %d", rec.Code)
	}

	// 3. Signed-in non-member Cora -> 404.
	req = httptest.NewRequest("GET", "/api/servers/"+sv1.ID+"/ship", nil)
	req.AddCookie(&http.Cookie{Name: "chattermax_session", Value: coraTok})
	rec = httptest.NewRecorder()
	root.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("non-member GET /ship want 404, got %d", rec.Code)
	}

	// 4. Member asking for wrong server sv2 -> 404.
	req = httptest.NewRequest("GET", "/api/servers/"+sv2.ID+"/ship", nil)
	req.AddCookie(&http.Cookie{Name: "chattermax_session", Value: aliceTok})
	rec = httptest.NewRecorder()
	root.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("wrong server GET /ship want 404, got %d", rec.Code)
	}

	// 5. Member Alice on sv1 -> 200 with strict CSP, SAMEORIGIN, ETag, Cache-Control, prologue.
	req = httptest.NewRequest("GET", "/api/servers/"+sv1.ID+"/ship", nil)
	req.AddCookie(&http.Cookie{Name: "chattermax_session", Value: aliceTok})
	rec = httptest.NewRecorder()
	root.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("member GET /ship want 200, got %d body=%s", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("X-Frame-Options"); got != "SAMEORIGIN" {
		t.Fatalf("X-Frame-Options want SAMEORIGIN, got %q", got)
	}
	if got := rec.Header().Get("Cache-Control"); got != "private, no-cache" {
		t.Fatalf("Cache-Control want private, no-cache, got %q", got)
	}
	etag := rec.Header().Get("ETag")
	if etag == "" {
		t.Fatalf("ETag header missing")
	}
	csp := rec.Header().Get("Content-Security-Policy")
	for _, want := range []string{
		"sandbox allow-scripts",
		"default-src 'none'",
		"connect-src 'none'",
		"form-action 'none'",
		"base-uri 'none'",
		"frame-ancestors 'self'",
		"require-trusted-types-for 'script'",
		"trusted-types 'none'",
	} {
		if !strings.Contains(csp, want) {
			t.Fatalf("CSP missing %q: %s", want, csp)
		}
	}
	if !strings.Contains(rec.Body.String(), ship.PrologueScript) {
		t.Fatalf("response HTML missing prologue script")
	}

	// 6. Member Alice with matching If-None-Match -> 304 Not Modified; non-member Cora with same ETag -> 404!
	req = httptest.NewRequest("GET", "/api/servers/"+sv1.ID+"/ship", nil)
	req.AddCookie(&http.Cookie{Name: "chattermax_session", Value: aliceTok})
	req.Header.Set("If-None-Match", etag)
	rec = httptest.NewRecorder()
	root.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotModified || rec.Body.Len() != 0 {
		t.Fatalf("matching ETag want 304 empty body, got %d len=%d", rec.Code, rec.Body.Len())
	}

	req = httptest.NewRequest("GET", "/api/servers/"+sv1.ID+"/ship", nil)
	req.AddCookie(&http.Cookie{Name: "chattermax_session", Value: coraTok})
	req.Header.Set("If-None-Match", etag)
	rec = httptest.NewRecorder()
	root.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("non-member with valid ETag must still get 404, got %d", rec.Code)
	}

	// 7. GET /api/servers/{id}/ship/config returns enabled+aboard for sv1, disabled for sv2.
	req = httptest.NewRequest("GET", "/api/servers/"+sv1.ID+"/ship/config", nil)
	req.AddCookie(&http.Cookie{Name: "chattermax_session", Value: aliceTok})
	rec = httptest.NewRecorder()
	root.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("sv1 ship/config status=%d", rec.Code)
	}
	var cfg1 struct {
		Enabled bool     `json:"enabled"`
		Aboard  int      `json:"aboard"`
		HasSeat bool     `json:"hasSeat"`
		Places  []string `json:"places"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &cfg1)
	if !cfg1.Enabled || cfg1.Aboard != 2 || !cfg1.HasSeat || len(cfg1.Places) == 0 {
		t.Fatalf("sv1 ship/config want enabled=true aboard=2 hasSeat=true places>0, got %+v", cfg1)
	}

	req = httptest.NewRequest("GET", "/api/servers/"+sv2.ID+"/ship/config", nil)
	req.AddCookie(&http.Cookie{Name: "chattermax_session", Value: aliceTok})
	rec = httptest.NewRecorder()
	root.ServeHTTP(rec, req)
	var cfg2 struct {
		Enabled bool `json:"enabled"`
		Aboard  int  `json:"aboard"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &cfg2)
	if cfg2.Enabled || cfg2.Aboard != 0 {
		t.Fatalf("sv2 ship/config want enabled=false aboard=0, got %+v", cfg2)
	}

	// 8. When SHIP_FILE is unset (api.SetShip not called / nil asset), the ship
	// is cleanly switched off: /ship returns 404 and /ship/config returns enabled=false.
	apiOff := New(st, "dev", dnd.New("", ""))
	offProtected := http.NewServeMux()
	apiOff.Register(offProtected)
	offRoot := http.NewServeMux()
	apiOff.RegisterShipPublic(offRoot)
	offRoot.Handle("/api/", authSvc.Required(offProtected))

	req = httptest.NewRequest("GET", "/api/servers/"+sv1.ID+"/ship", nil)
	req.AddCookie(&http.Cookie{Name: "chattermax_session", Value: aliceTok})
	rec = httptest.NewRecorder()
	offRoot.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("switched-off GET /ship want 404, got %d", rec.Code)
	}

	req = httptest.NewRequest("GET", "/api/servers/"+sv1.ID+"/ship/config", nil)
	req.AddCookie(&http.Cookie{Name: "chattermax_session", Value: aliceTok})
	rec = httptest.NewRecorder()
	offRoot.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("switched-off GET /ship/config want 200, got %d", rec.Code)
	}
	var cfgOff struct {
		Enabled bool `json:"enabled"`
		Aboard  int  `json:"aboard"`
		HasSeat bool `json:"hasSeat"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &cfgOff)
	if cfgOff.Enabled || cfgOff.Aboard != 0 || cfgOff.HasSeat {
		t.Fatalf("switched-off /ship/config want enabled=false aboard=0 hasSeat=false, got %+v", cfgOff)
	}
}
