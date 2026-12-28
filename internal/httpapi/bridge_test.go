package httpapi

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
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
	"github.com/cpuchip/ai-chattermax/internal/bridge"
	"github.com/cpuchip/ai-chattermax/internal/db"
	"github.com/cpuchip/ai-chattermax/internal/dnd"
	"github.com/cpuchip/ai-chattermax/internal/store"
)

func signBridgeHeaders(priv ed25519.PrivateKey, serverID, asOf string, raw []byte) (string, string) {
	sumHex := bridge.BodySHA256Hex(raw)
	msg := bridge.SignedHeaderMessage(serverID, asOf, sumHex)
	return sumHex, base64.StdEncoding.EncodeToString(ed25519.Sign(priv, msg))
}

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
	persona, err := st.CreatePersona(ctx, sv1.ID, owner.ID, uniq("br-bot"), "Bot", "local", "bot")
	if err != nil {
		t.Fatalf("persona: %v", err)
	}
	personaKey, err := st.MintPersonaKey(ctx, persona.ID, "test")
	if err != nil {
		t.Fatalf("mint persona key: %v", err)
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

	callGet := func(a *API, sessTok, bearer, serverID string) *httptest.ResponseRecorder {
		protected := http.NewServeMux()
		a.Register(protected)
		handler := authSvc.Required(protected)
		req := httptest.NewRequest(http.MethodGet, "/api/servers/"+serverID+"/bridge", nil)
		if sessTok != "" {
			req.AddCookie(&http.Cookie{Name: "chattermax_session", Value: sessTok})
		}
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		rr := httptest.NewRecorder()
		handler.ServeHTTP(rr, req)
		return rr
	}

	callIngest := func(a *API, asOf, sumHex, sig string, raw []byte) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/bridge/ingest", bytes.NewReader(raw))
		if asOf != "" {
			req.Header.Set(bridge.AsOfHeader, asOf)
		}
		if sumHex != "" {
			req.Header.Set(bridge.BodySHA256Header, sumHex)
		}
		if sig != "" {
			req.Header.Set(bridge.SignatureHeader, sig)
		}
		rr := httptest.NewRecorder()
		a.BridgeIngestHandler(rr, req)
		return rr
	}

	// Default unconfigured -> ingest 404, read enabled:false, unauth 401, outsider 403
	apiOff := New(st, "dev", dnd.New("", ""))
	if rr := callIngest(apiOff, "", "", "", []byte("{}")); rr.Code != http.StatusNotFound {
		t.Fatalf("unconfigured ingest = %d, want 404", rr.Code)
	}
	if rr := callGet(apiOff, "", "", sv1.ID); rr.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated = %d, want 401", rr.Code)
	}
	if rr := callGet(apiOff, outTok, "", sv1.ID); rr.Code != http.StatusForbidden {
		t.Fatalf("outsider on disabled server = %d, want 403", rr.Code)
	}
	if rr := callGet(apiOff, ownerTok, "", sv1.ID); rr.Code != http.StatusOK {
		t.Fatalf("owner on disabled server = %d, want 200", rr.Code)
	} else {
		var out bridge.Response
		_ = json.Unmarshal(rr.Body.Bytes(), &out)
		if out.Enabled {
			t.Fatalf("expected enabled=false when unconfigured")
		}
	}

	// Configured with Ed25519 key pair bound to sv1
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("keygen: %v", err)
	}
	svc, err := bridge.NewService(bridge.Config{
		ServerID:  sv1.ID,
		Repo:      "org/shared-repo",
		PublicKey: base64.StdEncoding.EncodeToString(pub),
		UserMap:   owner.ID + "=alice," + member.ID + "=bob",
	})
	if err != nil {
		t.Fatalf("bridge service: %v", err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	svc.SetClock(func() time.Time { return now })

	apiOn := New(st, "dev", dnd.New("", ""))
	apiOn.SetBridgeService(svc)

	// Persona key MUST be refused (401)
	if rr := callGet(apiOn, "", personaKey, sv1.ID); rr.Code != http.StatusUnauthorized {
		t.Fatalf("persona key GET bridge = %d, want 401", rr.Code)
	}
	// Outsider MUST get 403
	if rr := callGet(apiOn, outTok, "", sv1.ID); rr.Code != http.StatusForbidden {
		t.Fatalf("outsider GET bridge = %d, want 403", rr.Code)
	}
	// Member on unbound server gets enabled:false
	if rr := callGet(apiOn, ownerTok, "", sv2.ID); rr.Code != http.StatusOK {
		t.Fatalf("owner on sv2 = %d, want 200", rr.Code)
	} else {
		var out bridge.Response
		_ = json.Unmarshal(rr.Body.Bytes(), &out)
		if out.Enabled {
			t.Fatalf("expected enabled=false on unbound server sv2")
		}
	}

	// Ingest wrong signature -> 401 (headers rejected before reading body!), oversized -> 413, valid -> 200
	asOfStr := now.Format(time.RFC3339)
	payload, _ := json.Marshal(bridge.IngestPayload{
		AsOf: asOfStr,
		Issues: []bridge.RawIssue{
			{Number: 42, Title: "Final light", Labels: []string{"roadblock", "owner:alice", "waiting-on:bob"}, Body: "Stopped here.\nMore detail.", UpdatedAt: asOfStr},
		},
	})
	sumOK, sigOK := signBridgeHeaders(priv, sv1.ID, asOfStr, payload)
	if rr := callIngest(apiOn, asOfStr, sumOK, "bad-sig", payload); rr.Code != http.StatusUnauthorized {
		t.Fatalf("bad sig ingest = %d, want 401", rr.Code)
	}
	// Missing signature MUST return 401 without reading body bytes
	unsignedReq := httptest.NewRequest(http.MethodPost, "/api/bridge/ingest", &failOnReadReader{})
	rrUnsigned := httptest.NewRecorder()
	apiOn.BridgeIngestHandler(rrUnsigned, unsignedReq)
	if rrUnsigned.Code != http.StatusUnauthorized {
		t.Fatalf("unsigned ingest = %d, want 401 without reading body", rrUnsigned.Code)
	}
	huge := make([]byte, bridge.MaxIngestBytes+1)
	sumHuge, sigHuge := signBridgeHeaders(priv, sv1.ID, asOfStr, huge)
	if rr := callIngest(apiOn, asOfStr, sumHuge, sigHuge, huge); rr.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("huge ingest = %d, want 413", rr.Code)
	}
	if rr := callIngest(apiOn, asOfStr, sumOK, sigOK, payload); rr.Code != http.StatusOK {
		t.Fatalf("valid ingest = %d (%s), want 200", rr.Code, rr.Body.String())
	}

	// Member reads projected card + "me" + no-store
	rr := callGet(apiOn, memberTok, "", sv1.ID)
	if rr.Code != http.StatusOK || rr.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("member GET = %d cc=%q, want 200 no-store", rr.Code, rr.Header().Get("Cache-Control"))
	}
	var out bridge.Response
	if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if !out.Enabled || out.Status != "ok" || out.Me != "bob" || out.StaleAfterS != 300 || len(out.Items) != 1 {
		t.Fatalf("unexpected member response: %+v", out)
	}
	if out.Items[0].Link != "https://github.com/org/shared-repo/issues/42" {
		t.Fatalf("unexpected link: %q", out.Items[0].Link)
	}
}

type failOnReadReader struct{}

func (f *failOnReadReader) Read(_ []byte) (int, error) {
	panic("body must not be read when signature headers are missing or invalid")
}
