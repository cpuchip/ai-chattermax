package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cpuchip/ai-chattermax/internal/auth"
	"github.com/cpuchip/ai-chattermax/internal/db"
	"github.com/cpuchip/ai-chattermax/internal/dnd"
	"github.com/cpuchip/ai-chattermax/internal/gateway"
	"github.com/cpuchip/ai-chattermax/internal/store"
	"github.com/gorilla/websocket"
)

type mockDNDServer struct {
	srv      *httptest.Server
	mu       sync.Mutex
	bound    map[string]string
	reqCount atomic.Int64
}

func newMockDNDServer() *mockDNDServer {
	m := &mockDNDServer{bound: map[string]string{}}
	mux := http.NewServeMux()
	count := func(h http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			m.reqCount.Add(1)
			h(w, r)
		}
	}
	mux.HandleFunc("GET /api/campaigns", count(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[{"id":1,"name":"North-Campaign","status":"active","room_id":""}]`))
	}))
	mux.HandleFunc("GET /api/rooms/{roomID}/campaign", count(func(w http.ResponseWriter, r *http.Request) {
		m.mu.Lock()
		c := m.bound[r.PathValue("roomID")]
		m.mu.Unlock()
		if c == "" {
			http.Error(w, `{"error":"no campaign bound"}`, http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"name":%q}`, c)
	}))
	mux.HandleFunc("PUT /api/rooms/{roomID}/campaign", count(func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Campaign string `json:"campaign"`
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		m.mu.Lock()
		prev := m.bound[r.PathValue("roomID")]
		if in.Campaign == "" {
			delete(m.bound, r.PathValue("roomID"))
		} else {
			m.bound[r.PathValue("roomID")] = in.Campaign
		}
		m.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if in.Campaign == "" {
			_, _ = fmt.Fprintf(w, `{"unbound":%q}`, prev)
		} else {
			_, _ = fmt.Fprintf(w, `{"name":%q}`, in.Campaign)
		}
	}))
	mux.HandleFunc("GET /api/rooms/{roomID}/characters", count(func(w http.ResponseWriter, r *http.Request) {
		m.mu.Lock()
		c := m.bound[r.PathValue("roomID")]
		m.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"campaign":%q,"characters":[{"name":"Hero","player":"Alice"}]}`, c)
	}))
	mux.HandleFunc("GET /api/rooms/{roomID}/player/{player}", count(func(w http.ResponseWriter, r *http.Request) {
		m.mu.Lock()
		c := m.bound[r.PathValue("roomID")]
		m.mu.Unlock()
		if c == "" {
			http.Error(w, `{"error":"no campaign bound"}`, http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"name":"Hero","player":%q,"campaign":%q}`, r.PathValue("player"), c)
	}))
	mux.HandleFunc("GET /api/characters/{name}", count(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"name":%q,"player":"Alice","campaign":%q}`, r.PathValue("name"), r.URL.Query().Get("campaign"))
	}))
	mux.HandleFunc("PATCH /api/characters/{name}", count(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"name":%q,"player":"Alice","campaign":%q}`, r.PathValue("name"), r.URL.Query().Get("campaign"))
	}))
	mux.HandleFunc("POST /api/characters/{name}/check", count(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"character":%q,"label":"Stealth","mod":3,"breakdown":"DEX +3"}`, r.PathValue("name"))
	}))
	mux.HandleFunc("POST /api/characters/{name}/attack", count(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"character":%q,"result":{"weapon":"Sword","to_hit":5,"breakdown":"+5","damage_roll":"1d8+3"}}`, r.PathValue("name"))
	}))
	mux.HandleFunc("POST /api/characters/{name}/cast", count(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"character":%q,"spell":"Firebolt","level":0}`, r.PathValue("name"))
	}))
	mux.HandleFunc("POST /api/characters/{name}/hp", count(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"character":%q,"hp_current":10,"hp_max":15,"delta":-5}`, r.PathValue("name"))
	}))
	m.srv = httptest.NewServer(mux)
	return m
}

func (m *mockDNDServer) close() { m.srv.Close() }

func openDNDTestStore(t *testing.T) (*store.Store, func()) {
	t.Helper()
	dsn := os.Getenv("CHATTERMAX_TEST_DSN")
	if dsn == "" {
		t.Skip("set CHATTERMAX_TEST_DSN to run D&D server-scope tests")
	}
	ctx := context.Background()
	pool, err := db.Open(ctx, dsn)
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	files, _ := filepath.Glob("../../migrations/*.sql")
	sort.Strings(files)
	conn, err := pool.Acquire(ctx)
	if err != nil {
		pool.Close()
		t.Fatalf("acquire: %v", err)
	}
	_, _ = conn.Exec(ctx, `SELECT pg_advisory_lock(7384779)`)
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			_, _ = conn.Exec(ctx, `SELECT pg_advisory_unlock(7384779)`)
			conn.Release()
			pool.Close()
			t.Fatalf("read %s: %v", f, err)
		}
		if _, err := conn.Exec(ctx, string(b)); err != nil {
			_, _ = conn.Exec(ctx, `SELECT pg_advisory_unlock(7384779)`)
			conn.Release()
			pool.Close()
			t.Fatalf("apply %s: %v", f, err)
		}
	}
	_, _ = conn.Exec(ctx, `SELECT pg_advisory_unlock(7384779)`)
	conn.Release()
	return store.New(pool), func() { pool.Close() }
}

func dndDoReq(t *testing.T, srv *httptest.Server, method, path, cookie, body string) (int, string) {
	t.Helper()
	var rd io.Reader
	if body != "" {
		rd = strings.NewReader(body)
	}
	req, err := http.NewRequest(method, srv.URL+path, rd)
	if err != nil {
		t.Fatalf("new req: %v", err)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Origin", srv.URL)
	if cookie != "" {
		req.AddCookie(&http.Cookie{Name: "chattermax_session", Value: cookie})
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("do %s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(raw)
}

type dndWS struct {
	conn   *websocket.Conn
	frames chan map[string]any
}

func dialDNDWS(t *testing.T, srv *httptest.Server, cookie, bearer string) *dndWS {
	t.Helper()
	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/gateway"
	hdr := http.Header{"Origin": {srv.URL}}
	if cookie != "" {
		hdr.Set("Cookie", "chattermax_session="+cookie)
	}
	if bearer != "" {
		hdr.Set("Authorization", "Bearer "+bearer)
	}
	conn, resp, err := websocket.DefaultDialer.Dial(wsURL, hdr)
	if err != nil {
		code := 0
		if resp != nil {
			code = resp.StatusCode
		}
		t.Fatalf("dial ws status=%d: %v", code, err)
	}
	w := &dndWS{conn: conn, frames: make(chan map[string]any, 64)}
	go func() {
		for {
			_, raw, err := conn.ReadMessage()
			if err != nil {
				return
			}
			var f map[string]any
			if json.Unmarshal(raw, &f) == nil {
				w.frames <- f
			}
		}
	}()
	select {
	case <-w.frames: // hello
	case <-time.After(2 * time.Second):
		t.Fatalf("hello timeout")
	}
	return w
}

func (w *dndWS) drain(d time.Duration) []map[string]any {
	var out []map[string]any
	tm := time.NewTimer(d)
	defer tm.Stop()
	for {
		select {
		case f := <-w.frames:
			out = append(out, f)
		case <-tm.C:
			return out
		}
	}
}

func sendWSExpectError(t *testing.T, w *dndWS, channel, body string) string {
	t.Helper()
	_ = w.conn.WriteJSON(map[string]any{"type": "message", "channel": channel, "body": body})
	frames := w.drain(200 * time.Millisecond)
	for _, f := range frames {
		if f["type"] == "error" {
			msg, _ := f["message"].(string)
			return msg
		}
		if f["type"] == "message" {
			t.Fatalf("command %q unexpectedly posted message: %v", body, f)
		}
	}
	t.Fatalf("command %q produced no error frame (got %v)", body, frames)
	return ""
}

func sendWSExpectMessage(t *testing.T, w *dndWS, channel, body string) string {
	t.Helper()
	_ = w.conn.WriteJSON(map[string]any{"type": "message", "channel": channel, "body": body})
	frames := w.drain(250 * time.Millisecond)
	for _, f := range frames {
		if f["type"] == "message" {
			if m, ok := f["message"].(map[string]any); ok {
				s, _ := m["body"].(string)
				return s
			}
		}
		if f["type"] == "error" {
			t.Fatalf("command %q unexpectedly errored: %v", body, f)
		}
	}
	t.Fatalf("command %q produced no message frame (got %v)", body, frames)
	return ""
}

func TestDNDScopeAndPermissions(t *testing.T) {
	st, closeDB := openDNDTestStore(t)
	defer closeDB()
	ctx := context.Background()

	mockDND := newMockDNDServer()
	defer mockDND.close()

	suf := fmt.Sprintf("dnd%d", time.Now().UnixNano())
	mkUser := func(tag, name string) (store.User, string) {
		u, err := st.UpsertUserBySubject(ctx, suf+"-"+tag, name, suf+"-"+tag+"@example.test", "")
		if err != nil {
			t.Fatalf("user %s: %v", tag, err)
		}
		tok, err := st.CreateSession(ctx, u.ID)
		if err != nil {
			t.Fatalf("sess %s: %v", tag, err)
		}
		return u, tok
	}
	alice, aliceTok := mkUser("alice", "Alice")
	bob, bobTok := mkUser("bob", "Bob")
	cora, coraTok := mkUser("cora", "Cora")
	erin, erinTok := mkUser("erin", "Erin")

	s1, err := st.CreateServer(ctx, suf+"-s1", "Server One", alice.ID)
	if err != nil {
		t.Fatalf("s1: %v", err)
	}
	_ = st.AddServerMember(ctx, s1.ID, bob.ID, "admin")
	_ = st.AddServerMember(ctx, s1.ID, cora.ID, "member")
	s1Room, err := st.CreateRoom(ctx, s1.ID, "tavern", "Tavern", "public", "", alice.ID)
	if err != nil {
		t.Fatalf("s1Room: %v", err)
	}
	s1Priv, err := st.CreateRoom(ctx, s1.ID, "vault", "Vault", "private", "", alice.ID)
	if err != nil {
		t.Fatalf("s1Priv: %v", err)
	}
	_ = st.AddRoomMember(ctx, s1Priv.ID, alice.ID, "moderator")

	s2, err := st.CreateServer(ctx, suf+"-s2", "Server Two", erin.ID)
	if err != nil {
		t.Fatalf("s2: %v", err)
	}
	s2Room, err := st.CreateRoom(ctx, s2.ID, "lounge", "Lounge", "public", "", erin.ID)
	if err != nil {
		t.Fatalf("s2Room: %v", err)
	}
	// Pre-bind s2Room in mock dnd-tools to verify Chattermax blocks even if a binding exists upstream.
	mockDND.mu.Lock()
	mockDND.bound[s2Room.ID] = "Legacy-S2"
	mockDND.mu.Unlock()

	// Personas on s1: Alice (owner), Bob (admin), Cora (member)
	mkPersona := func(serverID, ownerID, slug, name, roomID string) (store.Persona, string) {
		p, err := st.CreatePersona(ctx, serverID, ownerID, suf+"-"+slug, name, "", "external")
		if err != nil {
			t.Fatalf("persona %s: %v", slug, err)
		}
		key, err := st.MintPersonaKey(ctx, p.ID, "k")
		if err != nil {
			t.Fatalf("key %s: %v", slug, err)
		}
		_ = st.GrantPersonaRoom(ctx, p.ID, roomID, ownerID)
		return p, key
	}
	_, aliceAgentKey := mkPersona(s1.ID, alice.ID, "dm", "DMAgent", s1Room.ID)
	_, bobAgentKey := mkPersona(s1.ID, bob.ID, "bob", "BobAgent", s1Room.ID)
	_, coraAgentKey := mkPersona(s1.ID, cora.ID, "mem", "MemberAgent", s1Room.ID)
	_, erinAgentKey := mkPersona(s2.ID, erin.ID, "s2dm", "S2Agent", s2Room.ID)

	// DM on s1 between Alice and Bob
	dmAliceBob, err := st.OpenDMWithUser(ctx, s1.ID, alice.ID, bob.ID)
	if err != nil {
		t.Fatalf("dm: %v", err)
	}

	buildSrv := func(cli *dnd.Client) *httptest.Server {
		authSvc := auth.NewService(st, auth.NewAuthenticator("google", ""), "", false)
		api := New(st, "google", cli)
		hub := gateway.NewHub()
		api.SetAccessSyncer(hub)
		gw := gateway.NewHandler(hub, st, authSvc.UserFromRequest, cli)
		gw.SetStrictOrigin(true)
		protected := http.NewServeMux()
		api.Register(protected)
		root := http.NewServeMux()
		root.Handle("GET /gateway", gw)
		root.Handle("/api/", authSvc.Required(protected))
		return httptest.NewServer(root)
	}

	// Reference server with DND_URL="" (D&D completely unconfigured).
	srvUnset := buildSrv(dnd.New("", ""))
	defer srvUnset.Close()

	// -------------------------------------------------------------------------
	// 1. Empty DND_SERVER_IDS (even when DND_URL is set) => off everywhere, 0 upstream calls.
	// -------------------------------------------------------------------------
	srvEmpty := buildSrv(dnd.NewWithServers(mockDND.srv.URL, "k", " , "))
	defer srvEmpty.Close()
	before := mockDND.reqCount.Load()

	httpChecks := []struct {
		method, path, cookie, body string
	}{
		{"GET", "/api/dnd/campaigns", aliceTok, ""},
		{"GET", "/api/dnd/campaigns", coraTok, ""},
		{"GET", "/api/dnd/campaigns", erinTok, ""},
		{"GET", "/api/dnd/rooms/" + s1Room.ID + "/campaign", aliceTok, ""},
		{"PUT", "/api/dnd/rooms/" + s1Room.ID + "/campaign", aliceTok, `{"campaign":"North-Campaign"}`},
		{"GET", "/api/dnd/rooms/" + s1Room.ID + "/characters", aliceTok, ""},
		{"GET", "/api/dnd/rooms/" + s1Room.ID + "/me", aliceTok, ""},
		{"GET", "/api/dnd/rooms/" + s1Room.ID + "/characters/Hero", aliceTok, ""},
		{"PATCH", "/api/dnd/rooms/" + s1Room.ID + "/characters/Hero", aliceTok, `{"hp_current":9}`},
	}
	for _, hc := range httpChecks {
		wantCode, wantBody := dndDoReq(t, srvUnset, hc.method, hc.path, hc.cookie, hc.body)
		gotCode, gotBody := dndDoReq(t, srvEmpty, hc.method, hc.path, hc.cookie, hc.body)
		if gotCode != http.StatusNotImplemented || gotCode != wantCode || gotBody != wantBody {
			t.Errorf("empty DND_SERVER_IDS %s %s: got %d (%q), want %d (%q)", hc.method, hc.path, gotCode, gotBody, wantCode, wantBody)
		}
	}
	if _, cmdBody := dndDoReq(t, srvEmpty, "GET", "/api/commands", aliceTok, ""); strings.Contains(cmdBody, `"group":"dnd"`) {
		t.Errorf("empty DND_SERVER_IDS /api/commands should not list D&D commands: %s", cmdBody)
	}
	if mockDND.reqCount.Load() != before {
		t.Errorf("empty DND_SERVER_IDS made %d upstream dnd-tools calls, want 0", mockDND.reqCount.Load()-before)
	}

	// -------------------------------------------------------------------------
	// 2. DND_SERVER_IDS contains ONLY Server 1 (uppercase + spaces + extra comma).
	// -------------------------------------------------------------------------
	srvScoped := buildSrv(dnd.NewWithServers(mockDND.srv.URL, "k", "  "+strings.ToUpper(s1.ID)+" , 00000000-0000-0000-0000-000000000099 , "))
	defer srvScoped.Close()

	// 2a. Server 2 (not in DND_SERVER_IDS) gets exact same answers as unset on ALL HTTP routes & 0 upstream calls.
	before = mockDND.reqCount.Load()
	s2Checks := []struct {
		method, path, body string
	}{
		{"GET", "/api/dnd/campaigns", ""},
		{"GET", "/api/dnd/rooms/" + s2Room.ID + "/campaign", ""},
		{"PUT", "/api/dnd/rooms/" + s2Room.ID + "/campaign", `{"campaign":"North-Campaign"}`},
		{"GET", "/api/dnd/rooms/" + s2Room.ID + "/characters", ""},
		{"GET", "/api/dnd/rooms/" + s2Room.ID + "/me", ""},
		{"GET", "/api/dnd/rooms/" + s2Room.ID + "/characters/Hero", ""},
		{"PATCH", "/api/dnd/rooms/" + s2Room.ID + "/characters/Hero", `{"hp_current":9}`},
	}
	for _, hc := range s2Checks {
		wantCode, wantBody := dndDoReq(t, srvUnset, hc.method, hc.path, erinTok, hc.body)
		gotCode, gotBody := dndDoReq(t, srvScoped, hc.method, hc.path, erinTok, hc.body)
		if gotCode != http.StatusNotImplemented || gotCode != wantCode || gotBody != wantBody {
			t.Errorf("S2 %s %s: got %d (%q), want %d (%q)", hc.method, hc.path, gotCode, gotBody, wantCode, wantBody)
		}
	}
	if _, cmdBody := dndDoReq(t, srvScoped, "GET", "/api/commands", erinTok, ""); strings.Contains(cmdBody, `"group":"dnd"`) {
		t.Errorf("S2-only user /api/commands should not list D&D commands: %s", cmdBody)
	}
	if mockDND.reqCount.Load() != before {
		t.Errorf("S2 HTTP checks made %d upstream dnd-tools calls, want 0", mockDND.reqCount.Load()-before)
	}

	// 2b. Server 2 WS commands + bare /init match unset server and make 0 upstream calls.
	before = mockDND.reqCount.Load()
	wsErinUnset := dialDNDWS(t, srvUnset, erinTok, "")
	defer wsErinUnset.conn.Close()
	wsErinScoped := dialDNDWS(t, srvScoped, erinTok, "")
	defer wsErinScoped.conn.Close()
	wsS2Agent := dialDNDWS(t, srvScoped, "", erinAgentKey)
	defer wsS2Agent.conn.Close()

	_ = wsErinUnset.conn.WriteJSON(map[string]any{"type": "subscribe", "channel": s2Room.ID})
	_ = wsErinScoped.conn.WriteJSON(map[string]any{"type": "subscribe", "channel": s2Room.ID})
	_ = wsS2Agent.conn.WriteJSON(map[string]any{"type": "subscribe", "channel": s2Room.ID})
	_ = wsErinUnset.drain(150 * time.Millisecond)
	_ = wsErinScoped.drain(150 * time.Millisecond)
	_ = wsS2Agent.drain(150 * time.Millisecond)

	// Start an initiative round on s2Room so bare /init reaches the D&D branch.
	sendWSExpectMessage(t, wsErinScoped, s2Room.ID, "/initiative start")
	_ = wsErinUnset.drain(150 * time.Millisecond)

	wsDndCmds := []string{
		"/dnd enable North-Campaign",
		"/dnd disable",
		"/campaign",
		"/campaign bind North-Campaign",
		"/campaign unbind",
		"/check stealth",
		"/save dex",
		"/attack goblin",
		"/cast firebolt",
		"/hp -5",
		"/archive",
		"/resume",
		"/init",
	}
	for _, cmd := range wsDndCmds {
		wantErr := sendWSExpectError(t, wsErinUnset, s2Room.ID, cmd)
		gotErr := sendWSExpectError(t, wsErinScoped, s2Room.ID, cmd)
		if gotErr != wantErr {
			t.Errorf("S2 WS %q: got error %q, want %q", cmd, gotErr, wantErr)
		}
	}
	// S2 persona also cannot run /dnd enable on S2.
	_ = wsS2Agent.drain(150 * time.Millisecond)
	_ = sendWSExpectError(t, wsS2Agent, s2Room.ID, "/dnd enable North-Campaign")
	if mockDND.reqCount.Load() != before {
		t.Errorf("S2 WS checks made %d upstream dnd-tools calls, want 0", mockDND.reqCount.Load()-before)
	}

	// 2c. DM on S1 cannot run D&D commands (0 upstream calls).
	before = mockDND.reqCount.Load()
	wsAlice := dialDNDWS(t, srvScoped, aliceTok, "")
	defer wsAlice.conn.Close()
	_ = wsAlice.conn.WriteJSON(map[string]any{"type": "subscribe", "channel": dmAliceBob.ID})
	_ = wsAlice.drain(150 * time.Millisecond)
	_ = sendWSExpectError(t, wsAlice, dmAliceBob.ID, "/dnd enable North-Campaign")
	if mockDND.reqCount.Load() != before {
		t.Errorf("DM /dnd enable made upstream calls, want 0")
	}

	// -------------------------------------------------------------------------
	// 3. Server 1 (IN DND_SERVER_IDS): campaigns list admin-only, room routes work,
	//    persona bind/unbind allowed ONLY when persona owner is a room admin.
	// -------------------------------------------------------------------------
	if code, body := dndDoReq(t, srvScoped, "GET", "/api/dnd/campaigns", aliceTok, ""); code != http.StatusOK || !strings.Contains(body, "North-Campaign") {
		t.Errorf("S1 owner GET /api/dnd/campaigns: got %d (%s), want 200", code, body)
	}
	if code, body := dndDoReq(t, srvScoped, "GET", "/api/dnd/campaigns", bobTok, ""); code != http.StatusOK || !strings.Contains(body, "North-Campaign") {
		t.Errorf("S1 admin GET /api/dnd/campaigns: got %d (%s), want 200", code, body)
	}
	if code, body := dndDoReq(t, srvScoped, "GET", "/api/dnd/campaigns", coraTok, ""); code != http.StatusForbidden {
		t.Errorf("S1 plain member GET /api/dnd/campaigns: got %d (%s), want 403", code, body)
	}
	if _, cmdBody := dndDoReq(t, srvScoped, "GET", "/api/commands", coraTok, ""); !strings.Contains(cmdBody, `"group":"dnd"`) {
		t.Errorf("S1 member /api/commands should include D&D commands: %s", cmdBody)
	}

	// Private room admin check: Bob is S1 admin but NOT in s1Priv -> UserIsRoomAdmin must be false!
	if isAdmin, err := st.UserIsRoomAdmin(ctx, s1Priv.ID, bob.ID); err != nil || isAdmin {
		t.Errorf("UserIsRoomAdmin(s1Priv, bob outside priv) = %v, err=%v; want false", isAdmin, err)
	}
	if isAdmin, err := st.UserIsRoomAdmin(ctx, s1Priv.ID, alice.ID); err != nil || !isAdmin {
		t.Errorf("UserIsRoomAdmin(s1Priv, alice in priv) = %v, err=%v; want true", isAdmin, err)
	}

	// Subscribe Alice + personas to s1Room.
	wsAliceAgent := dialDNDWS(t, srvScoped, "", aliceAgentKey)
	defer wsAliceAgent.conn.Close()
	wsBobAgent := dialDNDWS(t, srvScoped, "", bobAgentKey)
	defer wsBobAgent.conn.Close()
	wsCoraAgent := dialDNDWS(t, srvScoped, "", coraAgentKey)
	defer wsCoraAgent.conn.Close()
	for _, w := range []*dndWS{wsAlice, wsAliceAgent, wsBobAgent, wsCoraAgent} {
		_ = w.conn.WriteJSON(map[string]any{"type": "subscribe", "channel": s1Room.ID})
	}
	for _, w := range []*dndWS{wsAlice, wsAliceAgent, wsBobAgent, wsCoraAgent} {
		_ = w.drain(150 * time.Millisecond)
	}

	// Plain member Cora's persona CANNOT bind, unbind, archive, or resume.
	before = mockDND.reqCount.Load()
	for _, cmd := range []string{"/dnd enable North-Campaign", "/dnd disable", "/campaign bind North-Campaign", "/campaign unbind", "/archive", "/resume"} {
		_ = sendWSExpectError(t, wsCoraAgent, s1Room.ID, cmd)
	}
	if mockDND.reqCount.Load() != before {
		t.Errorf("plain member persona admin commands made %d upstream calls, want 0", mockDND.reqCount.Load()-before)
	}

	// Owner Alice's persona CAN bind, archive, resume, and unbind.
	if msg := sendWSExpectMessage(t, wsAliceAgent, s1Room.ID, "/dnd enable North-Campaign"); !strings.Contains(msg, "North-Campaign") {
		t.Errorf("owner persona /dnd enable: %q", msg)
	}
	if msg := sendWSExpectMessage(t, wsAliceAgent, s1Room.ID, "/archive"); !strings.Contains(msg, "archived") {
		t.Errorf("owner persona /archive: %q", msg)
	}
	if msg := sendWSExpectMessage(t, wsAliceAgent, s1Room.ID, "/resume"); !strings.Contains(msg, "resumed") {
		t.Errorf("owner persona /resume: %q", msg)
	}

	// Room HTTP endpoints + chat commands + bare /init work on S1 while bound.
	if code, body := dndDoReq(t, srvScoped, "GET", "/api/dnd/rooms/"+s1Room.ID+"/campaign", coraTok, ""); code != http.StatusOK || !strings.Contains(body, "North-Campaign") {
		t.Errorf("S1 GET room campaign: %d %s", code, body)
	}
	if code, body := dndDoReq(t, srvScoped, "GET", "/api/dnd/rooms/"+s1Room.ID+"/characters", coraTok, ""); code != http.StatusOK || !strings.Contains(body, "Hero") {
		t.Errorf("S1 GET room characters: %d %s", code, body)
	}
	if code, body := dndDoReq(t, srvScoped, "GET", "/api/dnd/rooms/"+s1Room.ID+"/me", aliceTok, ""); code != http.StatusOK || !strings.Contains(body, "Hero") {
		t.Errorf("S1 GET room me: %d %s", code, body)
	}
	if code, body := dndDoReq(t, srvScoped, "GET", "/api/dnd/rooms/"+s1Room.ID+"/characters/Hero", coraTok, ""); code != http.StatusOK {
		t.Errorf("S1 GET character: %d %s", code, body)
	}
	if code, body := dndDoReq(t, srvScoped, "PATCH", "/api/dnd/rooms/"+s1Room.ID+"/characters/Hero", aliceTok, `{"hp_current":9}`); code != http.StatusOK {
		t.Errorf("S1 PATCH character: %d %s", code, body)
	}
	_ = wsAlice.drain(150 * time.Millisecond)
	if msg := sendWSExpectMessage(t, wsAlice, s1Room.ID, "/check stealth"); !strings.Contains(msg, "Stealth") {
		t.Errorf("S1 /check: %q", msg)
	}
	if msg := sendWSExpectMessage(t, wsAlice, s1Room.ID, "/initiative start"); !strings.Contains(msg, "Roll for initiative") {
		t.Errorf("S1 /initiative start: %q", msg)
	}
	if msg := sendWSExpectMessage(t, wsAlice, s1Room.ID, "/init"); !strings.Contains(msg, "from the sheet") {
		t.Errorf("S1 bare /init: %q", msg)
	}

	// Admin Bob's persona can unbind & rebind while Bob is admin, then loses that ability immediately upon Bob's demotion.
	_ = wsBobAgent.drain(150 * time.Millisecond)
	if msg := sendWSExpectMessage(t, wsBobAgent, s1Room.ID, "/campaign unbind"); !strings.Contains(msg, "unbound") {
		t.Errorf("admin persona /campaign unbind: %q", msg)
	}
	if msg := sendWSExpectMessage(t, wsBobAgent, s1Room.ID, "/campaign bind North-Campaign"); !strings.Contains(msg, "North-Campaign") {
		t.Errorf("admin persona /campaign bind: %q", msg)
	}
	if _, err := st.UpdateServerMemberRole(ctx, s1.ID, alice.ID, bob.ID, "member"); err != nil {
		t.Fatalf("demote bob: %v", err)
	}
	_ = sendWSExpectError(t, wsBobAgent, s1Room.ID, "/campaign unbind")
	_ = sendWSExpectError(t, wsBobAgent, s1Room.ID, "/dnd disable")
	// Owner Alice's persona can still unbind.
	_ = wsAliceAgent.drain(150 * time.Millisecond)
	if msg := sendWSExpectMessage(t, wsAliceAgent, s1Room.ID, "/dnd disable"); !strings.Contains(msg, "D&D disabled") {
		t.Errorf("owner persona /dnd disable: %q", msg)
	}
}
