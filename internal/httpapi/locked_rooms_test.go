package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cpuchip/ai-chattermax/internal/auth"
	"github.com/cpuchip/ai-chattermax/internal/db"
	"github.com/cpuchip/ai-chattermax/internal/dnd"
	"github.com/cpuchip/ai-chattermax/internal/gateway"
	"github.com/cpuchip/ai-chattermax/internal/store"
	"github.com/gorilla/websocket"
)

func setupLockedRoomsEnv(t *testing.T) (*store.Store, *httptest.Server, *gateway.Hub, func()) {
	t.Helper()
	dsn := os.Getenv("CHATTERMAX_TEST_DSN")
	if dsn == "" {
		t.Skip("set CHATTERMAX_TEST_DSN to run locked room integration tests")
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
		t.Fatalf("acquire conn: %v", err)
	}
	if _, err := conn.Exec(ctx, `SELECT pg_advisory_lock(7384771)`); err != nil {
		conn.Release()
		pool.Close()
		t.Fatalf("advisory lock: %v", err)
	}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			_, _ = conn.Exec(ctx, `SELECT pg_advisory_unlock(7384771)`)
			conn.Release()
			pool.Close()
			t.Fatalf("read %s: %v", f, err)
		}
		if _, err := conn.Exec(ctx, string(b)); err != nil {
			_, _ = conn.Exec(ctx, `SELECT pg_advisory_unlock(7384771)`)
			conn.Release()
			pool.Close()
			t.Fatalf("apply %s: %v", f, err)
		}
	}
	_, _ = conn.Exec(ctx, `SELECT pg_advisory_unlock(7384771)`)
	conn.Release()

	st := store.New(pool)
	authSvc := auth.NewService(st, auth.NewAuthenticator("google", ""), "", false)
	api := New(st, "google", dnd.New("", ""))
	hub := gateway.NewHub()
	api.SetAccessSyncer(hub)
	api.SetAttachPresence(hub)
	api.SetCardBroadcaster(hub)
	api.SetTaskBroadcaster(hub)
	api.SetPictureNoteBroadcaster(hub)
	api.SetMessageActionBroadcaster(hub)
	api.SetCardUserResolver(authSvc.UserFromRequest)

	gw := gateway.NewHandler(hub, st, authSvc.UserFromRequest, dnd.New("", ""))
	gw.SetStrictOrigin(true)

	protected := http.NewServeMux()
	api.Register(protected)
	root := http.NewServeMux()
	root.HandleFunc("GET /api/persona/rooms", api.PersonaRoomsHandler)
	root.HandleFunc("GET /api/persona/messages/{num}", api.PersonaMessageByNumHandler)
	root.HandleFunc("GET /api/persona/rooms/{id}/threads/{messageId}", api.PersonaRoomThreadHandler)
	root.HandleFunc("GET /api/persona/rooms/{id}/pins", api.PersonaListRoomPinsHandler)
	root.Handle("GET /gateway", gw)
	root.Handle("/api/", authSvc.Required(protected))

	srv := httptest.NewServer(root)
	cleanup := func() {
		srv.Close()
		pool.Close()
	}
	return st, srv, hub, cleanup
}

func doLockedReq(t *testing.T, srv *httptest.Server, method, path, cookieTok, bearerKey, queryKey, origin, body string) *http.Response {
	t.Helper()
	full := srv.URL + path
	if queryKey != "" {
		sep := "?"
		if strings.Contains(full, "?") {
			sep = "&"
		}
		full += sep + "key=" + queryKey
	}
	var rdr *bytes.Reader
	if body != "" {
		rdr = bytes.NewReader([]byte(body))
	} else {
		rdr = bytes.NewReader(nil)
	}
	req, err := http.NewRequest(method, full, rdr)
	if err != nil {
		t.Fatalf("new req: %v", err)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if origin != "" {
		req.Header.Set("Origin", origin)
	} else if method != http.MethodGet {
		req.Header.Set("Origin", srv.URL)
	}
	if cookieTok != "" {
		req.AddCookie(&http.Cookie{Name: "chattermax_session", Value: cookieTok})
	}
	if bearerKey != "" {
		req.Header.Set("Authorization", "Bearer "+bearerKey)
	}
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatalf("do %s %s: %v", method, path, err)
	}
	return resp
}

type wsTestConn struct {
	conn   *websocket.Conn
	frames chan map[string]any
}

func dialGateway(t *testing.T, srv *httptest.Server, cookieTok, bearerKey string) *wsTestConn {
	t.Helper()
	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/gateway"
	hdr := http.Header{}
	if cookieTok != "" {
		hdr.Set("Cookie", "chattermax_session="+cookieTok)
		hdr.Set("Origin", srv.URL)
	}
	if bearerKey != "" {
		hdr.Set("Authorization", "Bearer "+bearerKey)
	}
	conn, resp, err := websocket.DefaultDialer.Dial(wsURL, hdr)
	if err != nil {
		code := 0
		if resp != nil {
			code = resp.StatusCode
		}
		t.Fatalf("dial gateway (status=%d): %v", code, err)
	}
	ch := make(chan map[string]any, 128)
	go func() {
		defer close(ch)
		for {
			_, raw, err := conn.ReadMessage()
			if err != nil {
				return
			}
			var m map[string]any
			if json.Unmarshal(raw, &m) == nil {
				ch <- m
			}
		}
	}()
	tc := &wsTestConn{conn: conn, frames: ch}
	tc.waitType(t, "ready", 3*time.Second)
	return tc
}

func (w *wsTestConn) Close() { _ = w.conn.Close() }

func (w *wsTestConn) WriteJSON(v any) error { return w.conn.WriteJSON(v) }

func (w *wsTestConn) drain(wait time.Duration) []map[string]any {
	var out []map[string]any
	timer := time.NewTimer(wait)
	defer timer.Stop()
	for {
		select {
		case m, ok := <-w.frames:
			if !ok {
				return out
			}
			out = append(out, m)
		case <-timer.C:
			return out
		}
	}
}

func (w *wsTestConn) waitType(t *testing.T, wantType string, timeout time.Duration) map[string]any {
	t.Helper()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	for {
		select {
		case m, ok := <-w.frames:
			if !ok {
				t.Fatalf("ws closed while waiting for frame %q", wantType)
			}
			if m["type"] == wantType {
				return m
			}
		case <-timer.C:
			t.Fatalf("timed out waiting for ws frame %q", wantType)
		}
	}
}

func TestLockedRoomMembershipAndRolesMatrix(t *testing.T) {
	st, srv, _, cleanup := setupLockedRoomsEnv(t)
	defer cleanup()

	ctx := context.Background()
	uniq := func(p string) string { return fmt.Sprintf("%s-%d", p, time.Now().UnixNano()) }

	alice, _ := st.UpsertUserBySubject(ctx, uniq("dev:alice"), "Alice", "", "")
	bob, _ := st.UpsertUserBySubject(ctx, uniq("dev:bob"), "Bob", "", "")
	cora, _ := st.UpsertUserBySubject(ctx, uniq("dev:cora"), "Cora", "", "")
	erin, _ := st.UpsertUserBySubject(ctx, uniq("dev:erin"), "Erin", "", "")
	outsider, _ := st.UpsertUserBySubject(ctx, uniq("dev:outsider"), "Outsider", "", "")

	sv, err := st.CreateServer(ctx, uniq("srv-lock"), "Lock Ship", alice.ID)
	if err != nil {
		t.Fatalf("create server: %v", err)
	}
	otherSv, err := st.CreateServer(ctx, uniq("srv-other"), "Other Ship", outsider.ID)
	if err != nil {
		t.Fatalf("create other server: %v", err)
	}
	_ = st.AddServerMember(ctx, sv.ID, bob.ID, "admin")
	_ = st.AddServerMember(ctx, sv.ID, cora.ID, "moderator")
	_ = st.AddServerMember(ctx, sv.ID, erin.ID, "member")

	pubRoom, _ := st.CreateRoom(ctx, sv.ID, uniq("pub"), "general", "public", "", alice.ID)
	vault, _ := st.CreateRoom(ctx, sv.ID, uniq("vault"), "vault", "private", "", alice.ID)
	_ = st.AddRoomMember(ctx, vault.ID, alice.ID, "moderator")

	// Bob (admin) creates his own locked room without Alice (owner).
	ops, _ := st.CreateRoom(ctx, sv.ID, uniq("ops"), "ops", "private", "", bob.ID)
	_ = st.AddRoomMember(ctx, ops.ID, bob.ID, "moderator")

	quill, _ := st.CreatePersona(ctx, sv.ID, alice.ID, uniq("quill"), "Quill", "", "bot")
	quillKey, _ := st.MintPersonaKey(ctx, quill.ID, "k1")
	erinBot, _ := st.CreatePersona(ctx, sv.ID, erin.ID, uniq("erinbot"), "ErinBot", "", "bot")
	otherBot, _ := st.CreatePersona(ctx, otherSv.ID, outsider.ID, uniq("otherbot"), "OtherBot", "", "bot")

	aliceTok, _ := st.CreateSession(ctx, alice.ID)
	bobTok, _ := st.CreateSession(ctx, bob.ID)
	coraTok, _ := st.CreateSession(ctx, cora.ID)
	erinTok, _ := st.CreateSession(ctx, erin.ID)
	outTok, _ := st.CreateSession(ctx, outsider.ID)

	// 1. MAY NOT: Admin (Bob) NOT in vault cannot list, add, remove people or personas, or grant via /personas.
	//    MAY NOT: Owner (Alice) NOT in ops cannot list, add, remove people or personas.
	for _, tc := range []struct {
		name, method, path, tok, body string
		want                          int
	}{
		{"admin outside vault GET members", "GET", "/api/rooms/" + vault.ID + "/members", bobTok, "", 404},
		{"admin outside vault POST member", "POST", "/api/rooms/" + vault.ID + "/members", bobTok, `{"userId":"` + cora.ID + `"}`, 404},
		{"admin outside vault DELETE member", "DELETE", "/api/rooms/" + vault.ID + "/members/" + alice.ID, bobTok, "", 404},
		{"admin outside vault POST persona", "POST", "/api/rooms/" + vault.ID + "/personas", bobTok, `{"personaId":"` + quill.ID + `"}`, 404},
		{"admin outside vault DELETE persona", "DELETE", "/api/rooms/" + vault.ID + "/personas/" + quill.ID, bobTok, "", 404},
		{"admin outside vault grant persona", "POST", "/api/personas/" + quill.ID + "/grants", bobTok, `{"roomId":"` + vault.ID + `"}`, 403},
		{"owner outside ops GET members", "GET", "/api/rooms/" + ops.ID + "/members", aliceTok, "", 404},
		{"owner outside ops POST member", "POST", "/api/rooms/" + ops.ID + "/members", aliceTok, `{"userId":"` + cora.ID + `"}`, 404},
		{"owner outside ops POST persona", "POST", "/api/rooms/" + ops.ID + "/personas", aliceTok, `{"personaId":"` + quill.ID + `"}`, 404},
		{"public room reject add member", "POST", "/api/rooms/" + pubRoom.ID + "/members", aliceTok, `{"userId":"` + cora.ID + `"}`, 400},
		{"cross-origin add member rejected", "POST", "/api/rooms/" + vault.ID + "/members", aliceTok, `{"userId":"` + bob.ID + `"}`, 403},
	} {
		origin := ""
		if strings.Contains(tc.name, "cross-origin") {
			origin = "https://evil.example"
		}
		resp := doLockedReq(t, srv, tc.method, tc.path, tc.tok, "", "", origin, tc.body)
		resp.Body.Close()
		if resp.StatusCode != tc.want {
			t.Fatalf("%s: status=%d, want %d", tc.name, resp.StatusCode, tc.want)
		}
	}

	// TWIN MAY: Owner (Alice) IN vault adds Bob (admin), Cora (moderator), Erin (member), and Quill (persona).
	for _, uid := range []string{bob.ID, cora.ID, erin.ID} {
		resp := doLockedReq(t, srv, "POST", "/api/rooms/"+vault.ID+"/members", aliceTok, "", "", "", `{"userId":"`+uid+`"}`)
		resp.Body.Close()
		if resp.StatusCode != 200 {
			t.Fatalf("owner in vault add %s: status=%d, want 200", uid, resp.StatusCode)
		}
	}
	// TWIN MAY: Bob (admin IN ops) adds Alice (owner) to ops, after which Alice IN ops CAN list members.
	if resp := doLockedReq(t, srv, "POST", "/api/rooms/"+ops.ID+"/members", bobTok, "", "", "", `{"userId":"`+alice.ID+`"}`); resp.StatusCode != 200 {
		t.Fatalf("admin in ops add owner: status=%d, want 200", resp.StatusCode)
	} else {
		resp.Body.Close()
	}
	if resp := doLockedReq(t, srv, "GET", "/api/rooms/"+ops.ID+"/members", aliceTok, "", "", "", ""); resp.StatusCode != 200 {
		t.Fatalf("owner now in ops GET members: status=%d, want 200", resp.StatusCode)
	} else {
		resp.Body.Close()
	}

	// TWIN MAY: Bob (admin now IN vault) adds Quill to vault, and lists members seeing all 4 people + Quill.
	if resp := doLockedReq(t, srv, "POST", "/api/rooms/"+vault.ID+"/personas", bobTok, "", "", "", `{"personaId":"`+quill.ID+`"}`); resp.StatusCode != 200 {
		t.Fatalf("admin in vault add persona: status=%d, want 200", resp.StatusCode)
	} else {
		resp.Body.Close()
	}
	resp := doLockedReq(t, srv, "GET", "/api/rooms/"+vault.ID+"/members", coraTok, "", "", "", "")
	if resp.StatusCode != 200 {
		t.Fatalf("moderator in vault GET members: status=%d, want 200", resp.StatusCode)
	}
	var mResp struct {
		CanManage bool            `json:"canManage"`
		Members   []store.Member  `json:"members"`
		Personas  []store.Persona `json:"personas"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&mResp); err != nil {
		t.Fatalf("decode members: %v", err)
	}
	resp.Body.Close()
	if mResp.CanManage || len(mResp.Members) != 4 || len(mResp.Personas) != 1 || mResp.Personas[0].ID != quill.ID {
		t.Fatalf("unexpected vault members view for moderator: %+v", mResp)
	}

	// 2. MAY NOT: Moderator (Cora) and Member (Erin) IN vault cannot add/remove people or personas (even Erin's own persona!).
	for _, tc := range []struct {
		name, method, path, tok, body string
		want                          int
	}{
		{"moderator add member", "POST", "/api/rooms/" + vault.ID + "/members", coraTok, `{"userId":"` + outsider.ID + `"}`, 403},
		{"moderator remove member", "DELETE", "/api/rooms/" + vault.ID + "/members/" + erin.ID, coraTok, "", 403},
		{"moderator add persona", "POST", "/api/rooms/" + vault.ID + "/personas", coraTok, `{"personaId":"` + erinBot.ID + `"}`, 403},
		{"moderator remove persona", "DELETE", "/api/rooms/" + vault.ID + "/personas/" + quill.ID, coraTok, "", 403},
		{"member add member", "POST", "/api/rooms/" + vault.ID + "/members", erinTok, `{"userId":"` + outsider.ID + `"}`, 403},
		{"member remove member", "DELETE", "/api/rooms/" + vault.ID + "/members/" + cora.ID, erinTok, "", 403},
		{"member add own persona via room endpoint", "POST", "/api/rooms/" + vault.ID + "/personas", erinTok, `{"personaId":"` + erinBot.ID + `"}`, 403},
		{"member add own persona via /grants", "POST", "/api/personas/" + erinBot.ID + "/grants", erinTok, `{"roomId":"` + vault.ID + `"}`, 403},
		{"member remove persona via /grants", "DELETE", "/api/personas/" + quill.ID + "/grants/" + vault.ID, erinTok, "", 403},
	} {
		r := doLockedReq(t, srv, tc.method, tc.path, tc.tok, "", "", "", tc.body)
		r.Body.Close()
		if r.StatusCode != tc.want {
			t.Fatalf("%s: status=%d, want %d", tc.name, r.StatusCode, tc.want)
		}
	}

	// 3. MAY NOT: Adding a non-server-member or persona from another server fails (400).
	//    TWIN MAY: Adding a server member and active server persona succeeds (tested above).
	if r := doLockedReq(t, srv, "POST", "/api/rooms/"+vault.ID+"/members", aliceTok, "", "", "", `{"userId":"`+outsider.ID+`"}`); r.StatusCode != 400 {
		t.Fatalf("add non-server-member: status=%d, want 400", r.StatusCode)
	} else {
		r.Body.Close()
	}
	if r := doLockedReq(t, srv, "POST", "/api/rooms/"+vault.ID+"/personas", aliceTok, "", "", "", `{"personaId":"`+otherBot.ID+`"}`); r.StatusCode != 400 {
		t.Fatalf("add other-server persona: status=%d, want 400", r.StatusCode)
	} else {
		r.Body.Close()
	}

	// 4. MAY NOT: Persona / agent key can NEVER add/remove people or personas or change server roles
	//    (neither with Bearer/query key alone -> 401, nor paired with a human cookie -> 403).
	agentPaths := []struct{ method, path, body string }{
		{"POST", "/api/rooms/" + vault.ID + "/members", `{"userId":"` + cora.ID + `"}`},
		{"DELETE", "/api/rooms/" + vault.ID + "/members/" + cora.ID, ""},
		{"POST", "/api/rooms/" + vault.ID + "/personas", `{"personaId":"` + erinBot.ID + `"}`},
		{"DELETE", "/api/rooms/" + vault.ID + "/personas/" + quill.ID, ""},
		{"POST", "/api/personas/" + erinBot.ID + "/grants", `{"roomId":"` + vault.ID + `"}`},
		{"DELETE", "/api/personas/" + quill.ID + "/grants/" + vault.ID, ""},
		{"PATCH", "/api/servers/" + sv.ID + "/members/" + erin.ID + "/role", `{"role":"admin"}`},
	}
	for _, ap := range agentPaths {
		r1 := doLockedReq(t, srv, ap.method, ap.path, "", quillKey, "", "", ap.body)
		r1.Body.Close()
		if r1.StatusCode != 401 {
			t.Fatalf("agent bearer-only %s %s: status=%d, want 401", ap.method, ap.path, r1.StatusCode)
		}
		r2 := doLockedReq(t, srv, ap.method, ap.path, "", "", quillKey, "", ap.body)
		r2.Body.Close()
		if r2.StatusCode != 401 {
			t.Fatalf("agent query-key-only %s %s: status=%d, want 401", ap.method, ap.path, r2.StatusCode)
		}
		r3 := doLockedReq(t, srv, ap.method, ap.path, aliceTok, quillKey, "", "", ap.body)
		r3.Body.Close()
		if r3.StatusCode != 403 {
			t.Fatalf("cookie+agent bearer %s %s: status=%d, want 403", ap.method, ap.path, r3.StatusCode)
		}
	}

	// 5. MAY NOT: Non-owner admin (Bob) cannot remove server owner (Alice) from vault;
	//    and nobody can remove the last owner/admin from a locked room.
	if r := doLockedReq(t, srv, "DELETE", "/api/rooms/"+vault.ID+"/members/"+alice.ID, bobTok, "", "", "", ""); r.StatusCode != 403 {
		t.Fatalf("admin remove server owner from vault: status=%d, want 403", r.StatusCode)
	} else {
		r.Body.Close()
	}
	// TWIN MAY: Owner (Alice) CAN remove admin (Bob) from vault.
	if r := doLockedReq(t, srv, "DELETE", "/api/rooms/"+vault.ID+"/members/"+bob.ID, aliceTok, "", "", "", ""); r.StatusCode != 204 {
		t.Fatalf("owner remove admin from vault: status=%d, want 204", r.StatusCode)
	} else {
		r.Body.Close()
	}
	// Now Alice is the ONLY owner/admin in vault -> removing Alice is refused (400).
	if r := doLockedReq(t, srv, "DELETE", "/api/rooms/"+vault.ID+"/members/"+alice.ID, aliceTok, "", "", "", ""); r.StatusCode != 400 {
		t.Fatalf("remove last owner/admin from vault: status=%d, want 400", r.StatusCode)
	} else {
		r.Body.Close()
	}
	// Private room grant privacy: Bob (admin NOT in vault now) calling GET /api/personas/{quill}/grants
	// sees only a masked entry ("a room you can't see") with empty slug/topic, never vault's real name.
	rGrants := doLockedReq(t, srv, "GET", "/api/personas/"+quill.ID+"/grants", bobTok, "", "", "", "")
	if rGrants.StatusCode != 200 {
		t.Fatalf("bob GET persona grants: status=%d", rGrants.StatusCode)
	}
	var bobGrants []store.Room
	_ = json.NewDecoder(rGrants.Body).Decode(&bobGrants)
	rGrants.Body.Close()
	for _, gr := range bobGrants {
		if gr.ID == vault.ID && (gr.Name != "a room you can't see" || gr.Slug != "") {
			t.Fatalf("admin outside vault leaked private room name/slug via /personas/{id}/grants: %+v", gr)
		}
	}
	// TWIN MAY: Alice (owner IN vault) sees vault in GET /api/personas/{quill}/grants.
	rGrantsA := doLockedReq(t, srv, "GET", "/api/personas/"+quill.ID+"/grants", aliceTok, "", "", "", "")
	var aliceGrants []store.Room
	_ = json.NewDecoder(rGrantsA.Body).Decode(&aliceGrants)
	rGrantsA.Body.Close()
	foundVault := false
	for _, gr := range aliceGrants {
		if gr.ID == vault.ID {
			foundVault = true
		}
	}
	if !foundVault {
		t.Fatalf("owner inside vault missing vault from /personas/{id}/grants")
	}

	// 6. Server role management: MAY NOT vs TWIN MAY.
	for _, tc := range []struct {
		name, tok, targetID, role string
		want                      int
	}{
		{"admin cannot change member role", bobTok, erin.ID, "moderator", 403},
		{"admin cannot raise self", bobTok, bob.ID, "owner", 400},
		{"moderator cannot change member role", coraTok, erin.ID, "admin", 403},
		{"member cannot raise self to admin", erinTok, erin.ID, "admin", 403},
		{"outsider cannot change role", outTok, erin.ID, "admin", 403},
		{"owner cannot change own role", aliceTok, alice.ID, "admin", 403},
		{"owner cannot assign owner role", aliceTok, erin.ID, "owner", 400},
		{"owner cannot assign unknown role", aliceTok, erin.ID, "captain", 400},
		{"owner cannot set role for non-member", aliceTok, outsider.ID, "admin", 404},
		{"admin cannot touch owner role", bobTok, alice.ID, "member", 403},
	} {
		r := doLockedReq(t, srv, "PATCH", "/api/servers/"+sv.ID+"/members/"+tc.targetID+"/role", tc.tok, "", "", "", `{"role":"`+tc.role+`"}`)
		r.Body.Close()
		if r.StatusCode != tc.want {
			t.Fatalf("%s: status=%d, want %d", tc.name, r.StatusCode, tc.want)
		}
	}

	// TWIN MAY: Owner promotes Erin (already IN vault) to admin -> Erin immediately CAN add Bob back to vault!
	rProm := doLockedReq(t, srv, "PATCH", "/api/servers/"+sv.ID+"/members/"+erin.ID+"/role", aliceTok, "", "", "", `{"role":"admin"}`)
	if rProm.StatusCode != 200 {
		t.Fatalf("owner promote erin to admin: status=%d, want 200", rProm.StatusCode)
	}
	var promoted store.Member
	_ = json.NewDecoder(rProm.Body).Decode(&promoted)
	rProm.Body.Close()
	if promoted.Role != "admin" {
		t.Fatalf("expected promoted role admin, got %q", promoted.Role)
	}
	if r := doLockedReq(t, srv, "POST", "/api/rooms/"+vault.ID+"/members", erinTok, "", "", "", `{"userId":"`+bob.ID+`"}`); r.StatusCode != 200 {
		t.Fatalf("newly promoted admin in vault add Bob: status=%d, want 200", r.StatusCode)
	} else {
		r.Body.Close()
	}

	// Owner changes Erin to moderator, then member -> Erin immediately loses locked-room management rights!
	if r := doLockedReq(t, srv, "PATCH", "/api/servers/"+sv.ID+"/members/"+erin.ID+"/role", aliceTok, "", "", "", `{"role":"moderator"}`); r.StatusCode != 200 {
		t.Fatalf("owner set erin moderator: status=%d, want 200", r.StatusCode)
	} else {
		r.Body.Close()
	}
	if r := doLockedReq(t, srv, "DELETE", "/api/rooms/"+vault.ID+"/members/"+bob.ID, erinTok, "", "", "", ""); r.StatusCode != 403 {
		t.Fatalf("demoted moderator in vault remove Bob: status=%d, want 403", r.StatusCode)
	} else {
		r.Body.Close()
	}
	if r := doLockedReq(t, srv, "PATCH", "/api/servers/"+sv.ID+"/members/"+erin.ID+"/role", aliceTok, "", "", "", `{"role":"member"}`); r.StatusCode != 200 {
		t.Fatalf("owner set erin member: status=%d, want 200", r.StatusCode)
	} else {
		r.Body.Close()
	}

	// MAY NOT: Demoting an admin who is the sole owner/admin of a locked room MUST be refused (409).
	soloVault, err := st.CreateRoom(ctx, sv.ID, uniq("solovault"), "bob-solo-vault", "private", "", bob.ID)
	if err != nil {
		t.Fatalf("create bob solo vault: %v", err)
	}
	if err := st.AddRoomMember(ctx, soloVault.ID, bob.ID, "moderator"); err != nil {
		t.Fatalf("add bob to soloVault: %v", err)
	}
	if r := doLockedReq(t, srv, "PATCH", "/api/servers/"+sv.ID+"/members/"+bob.ID+"/role", aliceTok, "", "", "", `{"role":"member"}`); r.StatusCode != 409 {
		t.Fatalf("demote sole admin of locked room: status=%d, want 409", r.StatusCode)
	} else {
		r.Body.Close()
	}
	// TWIN MAY: Once owner Alice joins soloVault, Alice CAN demote Bob (200).
	if r := doLockedReq(t, srv, "POST", "/api/rooms/"+soloVault.ID+"/members", bobTok, "", "", "", `{"userId":"`+alice.ID+`"}`); r.StatusCode != 200 {
		t.Fatalf("bob add alice to soloVault: status=%d, want 200", r.StatusCode)
	} else {
		r.Body.Close()
	}
	if r := doLockedReq(t, srv, "PATCH", "/api/servers/"+sv.ID+"/members/"+bob.ID+"/role", aliceTok, "", "", "", `{"role":"moderator"}`); r.StatusCode != 200 {
		t.Fatalf("demote bob after adding owner to soloVault: status=%d, want 200", r.StatusCode)
	} else {
		r.Body.Close()
	}
}

func TestLockedRoomRemovalCountsAtOnceForPersonAndPersona(t *testing.T) {
	st, srv, _, cleanup := setupLockedRoomsEnv(t)
	defer cleanup()

	ctx := context.Background()
	uniq := func(p string) string { return fmt.Sprintf("%s-%d", p, time.Now().UnixNano()) }

	alice, _ := st.UpsertUserBySubject(ctx, uniq("dev:alice2"), "Alice", "", "")
	erin, _ := st.UpsertUserBySubject(ctx, uniq("dev:erin2"), "Erin", "", "")
	sv, _ := st.CreateServer(ctx, uniq("srv-rev"), "Revoke Ship", alice.ID)
	_ = st.AddServerMember(ctx, sv.ID, erin.ID, "member")

	vault, _ := st.CreateRoom(ctx, sv.ID, uniq("vault2"), "vault", "private", "", alice.ID)
	_ = st.AddRoomMember(ctx, vault.ID, alice.ID, "moderator")

	quill, _ := st.CreatePersona(ctx, sv.ID, alice.ID, uniq("quill2"), "Quill", "", "bot")
	quillKey, _ := st.MintPersonaKey(ctx, quill.ID, "k1")

	aliceTok, _ := st.CreateSession(ctx, alice.ID)
	erinTok, _ := st.CreateSession(ctx, erin.ID)

	// Add Erin and Quill to the locked room via the real HTTP endpoints.
	if r := doLockedReq(t, srv, "POST", "/api/rooms/"+vault.ID+"/members", aliceTok, "", "", "", `{"userId":"`+erin.ID+`"}`); r.StatusCode != 200 {
		t.Fatalf("add erin: status=%d", r.StatusCode)
	} else {
		r.Body.Close()
	}
	if r := doLockedReq(t, srv, "POST", "/api/rooms/"+vault.ID+"/personas", aliceTok, "", "", "", `{"personaId":"`+quill.ID+`"}`); r.StatusCode != 200 {
		t.Fatalf("add quill: status=%d", r.StatusCode)
	} else {
		r.Body.Close()
	}

	// Open live WebSockets for Alice, Erin, and Quill and subscribe all three to vault.
	wsAlice := dialGateway(t, srv, aliceTok, "")
	defer wsAlice.Close()
	wsErin := dialGateway(t, srv, erinTok, "")
	defer wsErin.Close()
	wsQuill := dialGateway(t, srv, "", quillKey)
	defer wsQuill.Close()

	for _, c := range []*wsTestConn{wsAlice, wsErin, wsQuill} {
		_ = c.WriteJSON(map[string]any{"type": "subscribe", "channel": vault.ID, "threaded": true})
		c.waitType(t, "history", 3*time.Second)
		c.waitType(t, "presence", 3*time.Second)
	}
	// Drain initial join presence frames.
	_ = wsAlice.drain(100 * time.Millisecond)
	_ = wsErin.drain(100 * time.Millisecond)
	_ = wsQuill.drain(100 * time.Millisecond)

	// TWIN MAY (while Erin and Quill are in vault):
	// Alice sends a message mentioning @Erin and @Quill with unique search word "cobaltlantern".
	_ = wsAlice.WriteJSON(map[string]any{
		"type":    "message",
		"channel": vault.ID,
		"body":    "Hello @Erin and @Quill about cobaltlantern",
		"echo":    true,
	})
	rootFrame := wsAlice.waitType(t, "message", 3*time.Second)
	rootMsg := rootFrame["message"].(map[string]any)
	rootID := rootMsg["id"].(string)
	rootNum := int64(rootMsg["num"].(float64))

	// Both Erin and Quill receive the live message; Erin also gets a live alert.
	erinMsgFrame := wsErin.waitType(t, "message", 3*time.Second)
	if erinMsgFrame["channel"] != vault.ID {
		t.Fatalf("erin live message channel=%v, want %s", erinMsgFrame["channel"], vault.ID)
	}
	_ = wsErin.waitType(t, "notification", 3*time.Second)
	quillMsgFrame := wsQuill.waitType(t, "message", 3*time.Second)
	if quillMsgFrame["channel"] != vault.ID {
		t.Fatalf("quill live message channel=%v, want %s", quillMsgFrame["channel"], vault.ID)
	}

	// Erin posts a thread reply while in vault, and sets a room stop (to test immediate stop pruning on removal).
	_ = wsErin.WriteJSON(map[string]any{
		"type":         "message",
		"channel":      vault.ID,
		"threadRootId": rootID,
		"body":         "Erin thread reply cobaltlantern",
		"echo":         true,
	})
	_ = wsErin.waitType(t, "message", 3*time.Second)
	_ = wsAlice.drain(120 * time.Millisecond)
	_ = wsQuill.drain(120 * time.Millisecond)

	if r := doLockedReq(t, srv, "PATCH", "/api/rooms/"+vault.ID+"/work", erinTok, "", "", "", `{"workingPaused":true}`); r.StatusCode != 200 {
		t.Fatalf("erin set stop while in vault: status=%d", r.StatusCode)
	} else {
		r.Body.Close()
	}
	// Pin root message as Alice.
	if r := doLockedReq(t, srv, "POST", "/api/rooms/"+vault.ID+"/pins", aliceTok, "", "", "", `{"messageId":"`+rootID+`"}`); r.StatusCode != 201 {
		t.Fatalf("alice pin: status=%d", r.StatusCode)
	} else {
		r.Body.Close()
	}

	// Verify Erin's twin MAY on alerts, threads, search, by-num, around, and pins.
	checkStatus := func(label, method, path, tok, bearer string, want int) {
		t.Helper()
		r := doLockedReq(t, srv, method, path, tok, bearer, "", "", "")
		r.Body.Close()
		if r.StatusCode != want {
			t.Fatalf("%s: status=%d, want %d", label, r.StatusCode, want)
		}
	}
	checkStatus("erin in vault thread", "GET", "/api/rooms/"+vault.ID+"/threads/"+rootID, erinTok, "", 200)
	checkStatus("erin in vault search", "GET", "/api/rooms/"+vault.ID+"/search?q=cobaltlantern", erinTok, "", 200)
	checkStatus("erin in vault by-num", "GET", fmt.Sprintf("/api/messages/by-num/%d", rootNum), erinTok, "", 200)
	checkStatus("erin in vault around", "GET", "/api/rooms/"+vault.ID+"/messages/around/"+rootID, erinTok, "", 200)
	checkStatus("erin in vault pins", "GET", "/api/rooms/"+vault.ID+"/pins", erinTok, "", 200)
	rNotifBefore := doLockedReq(t, srv, "GET", "/api/notifications", erinTok, "", "", "", "")
	var notifsBefore []store.Notification
	_ = json.NewDecoder(rNotifBefore.Body).Decode(&notifsBefore)
	rNotifBefore.Body.Close()
	if len(notifsBefore) == 0 {
		t.Fatalf("erin in vault expected >=1 alert, got 0")
	}

	// Verify Quill's twin MAY on persona routes.
	checkStatus("quill in vault by-num", "GET", fmt.Sprintf("/api/persona/messages/%d", rootNum), "", quillKey, 200)
	checkStatus("quill in vault thread", "GET", "/api/persona/rooms/"+vault.ID+"/threads/"+rootID, "", quillKey, 200)
	checkStatus("quill in vault pins", "GET", "/api/persona/rooms/"+vault.ID+"/pins", "", quillKey, 200)
	rPRoomsBefore := doLockedReq(t, srv, "GET", "/api/persona/rooms", "", quillKey, "", "", "")
	var pRoomsBefore struct{ Rooms []store.Room `json:"rooms"` }
	_ = json.NewDecoder(rPRoomsBefore.Body).Decode(&pRoomsBefore)
	rPRoomsBefore.Body.Close()
	if !slices.ContainsFunc(pRoomsBefore.Rooms, func(rm store.Room) bool { return rm.ID == vault.ID }) {
		t.Fatalf("quill in vault expected vault in /api/persona/rooms")
	}

	// Drain any stop/pin frames before removing Erin.
	_ = wsErin.drain(120 * time.Millisecond)
	_ = wsQuill.drain(120 * time.Millisecond)
	_ = wsAlice.drain(120 * time.Millisecond)

	// === REMOVE ERIN FROM LOCKED ROOM ===
	if r := doLockedReq(t, srv, "DELETE", "/api/rooms/"+vault.ID+"/members/"+erin.ID, aliceTok, "", "", "", ""); r.StatusCode != 204 {
		t.Fatalf("remove erin: status=%d, want 204", r.StatusCode)
	} else {
		r.Body.Close()
	}

	// 1) Erin's still-open WebSocket IMMEDIATELY receives "unsubscribed".
	unsubErin := wsErin.waitType(t, "unsubscribed", 3*time.Second)
	if unsubErin["channel"] != vault.ID {
		t.Fatalf("erin unsubscribed channel=%v, want %s", unsubErin["channel"], vault.ID)
	}
	_ = wsAlice.drain(120 * time.Millisecond)

	// Erin's room stop was immediately pruned (room stays stopped/orphan, Erin no longer listed in stops).
	updatedVault, err := st.GetRoom(ctx, vault.ID)
	if err != nil {
		t.Fatalf("get vault after removal: %v", err)
	}
	if !updatedVault.WorkingPaused || !updatedVault.WorkingPausedOrphan || len(updatedVault.Stops) != 0 {
		t.Fatalf("expected Erin's stop pruned into orphan pause, got paused=%v orphan=%v stops=%+v",
			updatedVault.WorkingPaused, updatedVault.WorkingPausedOrphan, updatedVault.Stops)
	}

	// 2) Alice posts a new message mentioning @Erin + a thread reply in the thread Erin joined:
	//    Erin's open WS must receive ZERO messages and ZERO alerts!
	_ = wsAlice.WriteJSON(map[string]any{
		"type":    "message",
		"channel": vault.ID,
		"body":    "Secret after removal @Erin silveranchor",
		"echo":    true,
	})
	_ = wsAlice.waitType(t, "message", 3*time.Second)
	_ = wsAlice.WriteJSON(map[string]any{
		"type":         "message",
		"channel":      vault.ID,
		"threadRootId": rootID,
		"body":         "Thread follow-up after Erin removed",
		"echo":         true,
	})
	_ = wsAlice.waitType(t, "message", 3*time.Second)

	// Erin tries to re-subscribe, fetch history, and post on the still-open WS -> all ignored.
	_ = wsErin.WriteJSON(map[string]any{"type": "subscribe", "channel": vault.ID})
	_ = wsErin.WriteJSON(map[string]any{"type": "history", "channel": vault.ID})
	_ = wsErin.WriteJSON(map[string]any{"type": "message", "channel": vault.ID, "body": "intruder post", "echo": true})
	erinLeaked := wsErin.drain(250 * time.Millisecond)
	if len(erinLeaked) != 0 {
		t.Fatalf("removed Erin received %d WS frames after removal: %+v", len(erinLeaked), erinLeaked)
	}
	msgs, _ := st.ListRoomMessages(ctx, vault.ID, 50)
	for _, m := range msgs {
		if strings.Contains(m.Body, "intruder post") {
			t.Fatalf("removed Erin was able to post into locked room over open WS")
		}
	}

	// 3) Alerts, threads, search, by-num, around, pins, members all immediately refuse Erin!
	rNotifAfter := doLockedReq(t, srv, "GET", "/api/notifications", erinTok, "", "", "", "")
	var notifsAfter []store.Notification
	_ = json.NewDecoder(rNotifAfter.Body).Decode(&notifsAfter)
	rNotifAfter.Body.Close()
	if len(notifsAfter) != 0 {
		t.Fatalf("removed Erin still sees %d alerts: %+v", len(notifsAfter), notifsAfter)
	}
	checkStatus("removed erin thread", "GET", "/api/rooms/"+vault.ID+"/threads/"+rootID, erinTok, "", 403)
	checkStatus("removed erin search", "GET", "/api/rooms/"+vault.ID+"/search?q=cobaltlantern", erinTok, "", 403)
	checkStatus("removed erin by-num", "GET", fmt.Sprintf("/api/messages/by-num/%d", rootNum), erinTok, "", 404)
	checkStatus("removed erin around", "GET", "/api/rooms/"+vault.ID+"/messages/around/"+rootID, erinTok, "", 404)
	checkStatus("removed erin pins", "GET", "/api/rooms/"+vault.ID+"/pins", erinTok, "", 404)
	checkStatus("removed erin members", "GET", "/api/rooms/"+vault.ID+"/members", erinTok, "", 404)

	// === REMOVE QUILL (PERSONA) FROM LOCKED ROOM ===
	_ = wsQuill.drain(120 * time.Millisecond)
	if r := doLockedReq(t, srv, "DELETE", "/api/rooms/"+vault.ID+"/personas/"+quill.ID, aliceTok, "", "", "", ""); r.StatusCode != 204 {
		t.Fatalf("remove quill: status=%d, want 204", r.StatusCode)
	} else {
		r.Body.Close()
	}

	// 1) Quill's still-open WebSocket IMMEDIATELY receives "unsubscribed".
	unsubQuill := wsQuill.waitType(t, "unsubscribed", 3*time.Second)
	if unsubQuill["channel"] != vault.ID {
		t.Fatalf("quill unsubscribed channel=%v, want %s", unsubQuill["channel"], vault.ID)
	}

	// 2) Alice posts @Quill; Quill attempts subscribe + post -> receives ZERO frames and posts NOTHING.
	_ = wsAlice.WriteJSON(map[string]any{
		"type":    "message",
		"channel": vault.ID,
		"body":    "Secret after @Quill removed",
		"echo":    true,
	})
	_ = wsAlice.waitType(t, "message", 3*time.Second)
	_ = wsQuill.WriteJSON(map[string]any{"type": "subscribe", "channel": vault.ID})
	_ = wsQuill.WriteJSON(map[string]any{"type": "message", "channel": vault.ID, "body": "persona intruder", "echo": true})
	quillLeaked := wsQuill.drain(250 * time.Millisecond)
	if len(quillLeaked) != 0 {
		t.Fatalf("removed Quill received %d WS frames after removal: %+v", len(quillLeaked), quillLeaked)
	}
	msgs, _ = st.ListRoomMessages(ctx, vault.ID, 50)
	for _, m := range msgs {
		if strings.Contains(m.Body, "persona intruder") {
			t.Fatalf("removed Quill was able to post into locked room over open WS")
		}
	}

	// 3) Persona HTTP routes immediately stop exposing vault.
	rPRoomsAfter := doLockedReq(t, srv, "GET", "/api/persona/rooms", "", quillKey, "", "", "")
	var pRoomsAfter struct{ Rooms []store.Room `json:"rooms"` }
	_ = json.NewDecoder(rPRoomsAfter.Body).Decode(&pRoomsAfter)
	rPRoomsAfter.Body.Close()
	if slices.ContainsFunc(pRoomsAfter.Rooms, func(rm store.Room) bool { return rm.ID == vault.ID }) {
		t.Fatalf("removed Quill still sees vault in /api/persona/rooms")
	}
	checkStatus("removed quill by-num", "GET", fmt.Sprintf("/api/persona/messages/%d", rootNum), "", quillKey, 404)
	checkStatus("removed quill thread", "GET", "/api/persona/rooms/"+vault.ID+"/threads/"+rootID, "", quillKey, 404)
	checkStatus("removed quill pins", "GET", "/api/persona/rooms/"+vault.ID+"/pins", "", quillKey, 404)
}

func TestLockedRoomAgentOwnerRulePreexistingAndSelfWithdraw(t *testing.T) {
	st, srv, _, cleanup := setupLockedRoomsEnv(t)
	defer cleanup()

	ctx := context.Background()
	uniq := func(p string) string { return fmt.Sprintf("%s-%d", p, time.Now().UnixNano()) }

	alice, _ := st.UpsertUserBySubject(ctx, uniq("dev:own-a"), "Alice", "", "")
	bob, _ := st.UpsertUserBySubject(ctx, uniq("dev:own-b"), "Bob", "", "")
	erin, _ := st.UpsertUserBySubject(ctx, uniq("dev:own-e"), "Erin", "", "")

	sv, _ := st.CreateServer(ctx, uniq("srv-own"), "Owner Rule Ship", alice.ID)
	_ = st.AddServerMember(ctx, sv.ID, bob.ID, "admin")
	_ = st.AddServerMember(ctx, sv.ID, erin.ID, "member")

	pubRoom, _ := st.CreateRoom(ctx, sv.ID, uniq("pub"), "general", "public", "", alice.ID)
	vault, _ := st.CreateRoom(ctx, sv.ID, uniq("vault"), "vault", "private", "", alice.ID)
	_ = st.AddRoomMember(ctx, vault.ID, alice.ID, "moderator")

	erinBot, _ := st.CreatePersona(ctx, sv.ID, erin.ID, uniq("erinbot"), "ErinBot", "", "bot")
	legacyBot, _ := st.CreatePersona(ctx, sv.ID, bob.ID, uniq("legacybot"), "LegacyBot", "", "bot")
	aliceBot, _ := st.CreatePersona(ctx, sv.ID, alice.ID, uniq("alicebot"), "AliceBot", "", "bot")

	aliceTok, _ := st.CreateSession(ctx, alice.ID)
	bobTok, _ := st.CreateSession(ctx, bob.ID)
	erinTok, _ := st.CreateSession(ctx, erin.ID)

	// 1. MAY NOT: Adding an agent to a locked room whose owner (Erin) is NOT in that room fails with 409 and names Erin.
	rDeny := doLockedReq(t, srv, "POST", "/api/rooms/"+vault.ID+"/personas", aliceTok, "", "", "", `{"personaId":"`+erinBot.ID+`"}`)
	bodyBytes, _ := io.ReadAll(rDeny.Body)
	rDeny.Body.Close()
	if rDeny.StatusCode != 409 {
		t.Fatalf("add persona whose owner is outside locked room: status=%d, want 409: %s", rDeny.StatusCode, string(bodyBytes))
	}
	if !strings.Contains(string(bodyBytes), "Erin isn't in this room, so their agents can't join yet.") {
		t.Fatalf("unexpected refusal message: %s", string(bodyBytes))
	}
	if rDeny2 := doLockedReq(t, srv, "POST", "/api/personas/"+erinBot.ID+"/grants", aliceTok, "", "", "", `{"roomId":"`+vault.ID+`"}`); rDeny2.StatusCode != 409 {
		t.Fatalf("grant persona whose owner is outside locked room: status=%d, want 409", rDeny2.StatusCode)
	} else {
		rDeny2.Body.Close()
	}

	// TWIN MAY (open room): Open rooms stay as they are (ErinBot can be granted to public room directly).
	if rPub := doLockedReq(t, srv, "POST", "/api/personas/"+erinBot.ID+"/grants", aliceTok, "", "", "", `{"roomId":"`+pubRoom.ID+`"}`); rPub.StatusCode != 200 {
		t.Fatalf("grant persona to open room: status=%d, want 200", rPub.StatusCode)
	} else {
		rPub.Body.Close()
	}

	// TWIN MAY (locked room): Once Alice adds Erin to vault, Alice CAN add ErinBot (200).
	if rAddE := doLockedReq(t, srv, "POST", "/api/rooms/"+vault.ID+"/members", aliceTok, "", "", "", `{"userId":"`+erin.ID+`"}`); rAddE.StatusCode != 200 {
		t.Fatalf("add erin to vault: status=%d, want 200", rAddE.StatusCode)
	} else {
		rAddE.Body.Close()
	}
	if rAddB := doLockedReq(t, srv, "POST", "/api/rooms/"+vault.ID+"/personas", aliceTok, "", "", "", `{"personaId":"`+erinBot.ID+`"}`); rAddB.StatusCode != 200 {
		t.Fatalf("add erinBot after Erin joined vault: status=%d, want 200", rAddB.StatusCode)
	} else {
		rAddB.Body.Close()
	}

	// 2. Pre-existing agent whose owner (Bob) is NOT in vault stays visible with ownerInRoom=false
	//    and ownerName="Bob", and owner/admin inside CAN remove it; Bob outside sees masked grant
	//    ("a room you can't see") and CAN withdraw his OWN agent, but CANNOT withdraw AliceBot.
	if err := st.GrantPersonaRoom(ctx, legacyBot.ID, vault.ID, alice.ID); err != nil {
		t.Fatalf("seed legacyBot grant: %v", err)
	}
	if err := st.GrantPersonaRoom(ctx, aliceBot.ID, vault.ID, alice.ID); err != nil {
		t.Fatalf("seed aliceBot grant: %v", err)
	}
	rList := doLockedReq(t, srv, "GET", "/api/rooms/"+vault.ID+"/members", aliceTok, "", "", "", "")
	var mResp struct {
		Personas []store.Persona `json:"personas"`
	}
	_ = json.NewDecoder(rList.Body).Decode(&mResp)
	rList.Body.Close()
	var sawLegacy bool
	for _, p := range mResp.Personas {
		if p.ID == legacyBot.ID {
			sawLegacy = true
			if p.OwnerInRoom == nil || *p.OwnerInRoom || p.OwnerName != "Bob" {
				t.Fatalf("expected legacyBot ownerName=Bob ownerInRoom=false, got %+v", p)
			}
		}
	}
	if !sawLegacy {
		t.Fatalf("legacyBot missing from room members list")
	}

	// Bob (outside vault) lists grants of his OWN agent legacyBot -> masked room name, no slug leak.
	rGrants := doLockedReq(t, srv, "GET", "/api/personas/"+legacyBot.ID+"/grants", bobTok, "", "", "", "")
	if rGrants.StatusCode != 200 {
		t.Fatalf("bob list own persona grants: status=%d, want 200", rGrants.StatusCode)
	}
	var grants []store.Room
	_ = json.NewDecoder(rGrants.Body).Decode(&grants)
	rGrants.Body.Close()
	if len(grants) != 1 || grants[0].Name != "a room you can't see" || grants[0].Slug != "" {
		t.Fatalf("expected masked grant for Bob outside vault, got %+v", grants)
	}

	// MAY NOT: Bob (admin outside vault) CANNOT withdraw Alice's agent aliceBot via /grants (404).
	if rNoOther := doLockedReq(t, srv, "DELETE", "/api/personas/"+aliceBot.ID+"/grants/"+vault.ID, bobTok, "", "", "", ""); rNoOther.StatusCode != 404 {
		t.Fatalf("bob outside vault revoke Alice's agent: status=%d, want 404", rNoOther.StatusCode)
	} else {
		rNoOther.Body.Close()
	}

	// TWIN MAY: Bob (outside vault) CAN withdraw his OWN agent legacyBot via /grants (204).
	if rSelfOut := doLockedReq(t, srv, "DELETE", "/api/personas/"+legacyBot.ID+"/grants/"+vault.ID, bobTok, "", "", "", ""); rSelfOut.StatusCode != 204 {
		t.Fatalf("bob outside vault withdraw own agent: status=%d, want 204", rSelfOut.StatusCode)
	} else {
		rSelfOut.Body.Close()
	}

	// Re-seed legacyBot and verify Alice (owner inside vault) can also remove a pre-existing agent.
	_ = st.GrantPersonaRoom(ctx, legacyBot.ID, vault.ID, alice.ID)
	if rAdminRm := doLockedReq(t, srv, "DELETE", "/api/rooms/"+vault.ID+"/personas/"+legacyBot.ID, aliceTok, "", "", "", ""); rAdminRm.StatusCode != 204 {
		t.Fatalf("alice inside vault remove pre-existing agent: status=%d, want 204", rAdminRm.StatusCode)
	} else {
		rAdminRm.Body.Close()
	}
	// Erin (owner of erinBot, inside vault as plain member) CAN withdraw her own agent via /grants (204).
	if rErinSelf := doLockedReq(t, srv, "DELETE", "/api/personas/"+erinBot.ID+"/grants/"+vault.ID, erinTok, "", "", "", ""); rErinSelf.StatusCode != 204 {
		t.Fatalf("erin withdraw own agent via /grants: status=%d, want 204", rErinSelf.StatusCode)
	} else {
		rErinSelf.Body.Close()
	}
}

func TestLockedRoomRemovingPersonRevokesTheirOwnedAgentsAndNewKeyReadsNothing(t *testing.T) {
	st, srv, _, cleanup := setupLockedRoomsEnv(t)
	defer cleanup()

	ctx := context.Background()
	uniq := func(p string) string { return fmt.Sprintf("%s-%d", p, time.Now().UnixNano()) }

	alice, _ := st.UpsertUserBySubject(ctx, uniq("dev:casc-a"), "Alice", "", "")
	bob, _ := st.UpsertUserBySubject(ctx, uniq("dev:casc-b"), "Bob", "", "")
	sv, _ := st.CreateServer(ctx, uniq("srv-casc"), "Cascade Ship", alice.ID)
	_ = st.AddServerMember(ctx, sv.ID, bob.ID, "member")

	vault, _ := st.CreateRoom(ctx, sv.ID, uniq("vault-casc"), "vault", "private", "", alice.ID)
	_ = st.AddRoomMember(ctx, vault.ID, alice.ID, "moderator")
	_ = st.AddRoomMember(ctx, vault.ID, bob.ID, "member")

	bobBot, _ := st.CreatePersona(ctx, sv.ID, bob.ID, uniq("bobbot"), "BobBot", "", "bot")
	bobKey1, _ := st.MintPersonaKey(ctx, bobBot.ID, "k1")
	aliceBot, _ := st.CreatePersona(ctx, sv.ID, alice.ID, uniq("alicebot"), "AliceBot", "", "bot")
	aliceBotKey, _ := st.MintPersonaKey(ctx, aliceBot.ID, "k1")

	aliceTok, _ := st.CreateSession(ctx, alice.ID)
	bobTok, _ := st.CreateSession(ctx, bob.ID)

	// Add both BobBot and AliceBot to vault while both owners are inside.
	for _, pid := range []string{bobBot.ID, aliceBot.ID} {
		if r := doLockedReq(t, srv, "POST", "/api/rooms/"+vault.ID+"/personas", aliceTok, "", "", "", `{"personaId":"`+pid+`"}`); r.StatusCode != 200 {
			t.Fatalf("add persona %s: status=%d, want 200", pid, r.StatusCode)
		} else {
			r.Body.Close()
		}
	}

	wsAlice := dialGateway(t, srv, aliceTok, "")
	defer wsAlice.Close()
	wsBobBot := dialGateway(t, srv, "", bobKey1)
	defer wsBobBot.Close()
	wsAliceBot := dialGateway(t, srv, "", aliceBotKey)
	defer wsAliceBot.Close()

	for _, w := range []*wsTestConn{wsAlice, wsBobBot, wsAliceBot} {
		_ = w.WriteJSON(map[string]any{"type": "subscribe", "channel": vault.ID})
		_ = w.waitType(t, "history", 3*time.Second)
	}
	_ = wsBobBot.drain(100 * time.Millisecond)
	_ = wsAliceBot.drain(100 * time.Millisecond)

	// Remove Bob from vault -> BobBot MUST lose grant AND live WS in the SAME step!
	if r := doLockedReq(t, srv, "DELETE", "/api/rooms/"+vault.ID+"/members/"+bob.ID, aliceTok, "", "", "", ""); r.StatusCode != 204 {
		t.Fatalf("remove bob: status=%d, want 204", r.StatusCode)
	} else {
		r.Body.Close()
	}

	unsub := wsBobBot.waitType(t, "unsubscribed", 3*time.Second)
	if unsub["channel"] != vault.ID {
		t.Fatalf("bobBot unsubscribed channel=%v, want %s", unsub["channel"], vault.ID)
	}

	// Bob mints a BRAND NEW key for BobBot AFTER removal and tries to read the next message.
	rMint := doLockedReq(t, srv, "POST", "/api/personas/"+bobBot.ID+"/keys", bobTok, "", "", "", `{"label":"after-removal"}`)
	if rMint.StatusCode != 201 {
		t.Fatalf("bob mint new key: status=%d, want 201", rMint.StatusCode)
	}
	var minted struct {
		Key string `json:"key"`
	}
	_ = json.NewDecoder(rMint.Body).Decode(&minted)
	rMint.Body.Close()

	wsBobBotNew := dialGateway(t, srv, "", minted.Key)
	defer wsBobBotNew.Close()
	_ = wsBobBotNew.WriteJSON(map[string]any{"type": "subscribe", "channel": vault.ID})
	_ = wsBobBotNew.WriteJSON(map[string]any{"type": "history", "channel": vault.ID})

	// Alice posts a secret message after Bob's removal.
	_ = wsAlice.WriteJSON(map[string]any{
		"type":    "message",
		"channel": vault.ID,
		"body":    "post-bob-removal-secret-msg",
		"echo":    true,
	})
	mAlice := wsAlice.waitType(t, "message", 3*time.Second)
	mAliceMsg := mAlice["message"].(map[string]any)
	mNum := int64(mAliceMsg["num"].(float64))

	// BobBot (both old and new key) receives ZERO messages and HTTP reads return nothing/404.
	if leaked := wsBobBotNew.drain(250 * time.Millisecond); len(leaked) != 0 {
		t.Fatalf("bobBot with new key received %d frames after Bob removed: %+v", len(leaked), leaked)
	}
	rRooms := doLockedReq(t, srv, "GET", "/api/persona/rooms", "", minted.Key, "", "", "")
	var pRooms struct{ Rooms []store.Room `json:"rooms"` }
	_ = json.NewDecoder(rRooms.Body).Decode(&pRooms)
	rRooms.Body.Close()
	if slices.ContainsFunc(pRooms.Rooms, func(rm store.Room) bool { return rm.ID == vault.ID }) {
		t.Fatalf("bobBot new key still sees vault in /api/persona/rooms")
	}
	if rMsg := doLockedReq(t, srv, "GET", fmt.Sprintf("/api/persona/messages/%d", mNum), "", minted.Key, "", "", ""); rMsg.StatusCode != 404 {
		t.Fatalf("bobBot new key GET message: status=%d, want 404", rMsg.StatusCode)
	} else {
		rMsg.Body.Close()
	}

	// TWIN MAY: Alice's own agent AliceBot stays in vault and DOES receive Alice's message!
	got := wsAliceBot.waitType(t, "message", 3*time.Second)
	if !strings.Contains(fmt.Sprint(got["message"]), "post-bob-removal-secret-msg") {
		t.Fatalf("aliceBot expected post-removal message, got %+v", got)
	}
}

func TestLockedRoomSubscribeVsRemovalLeavesZeroStaleEars(t *testing.T) {
	st, srv, _, cleanup := setupLockedRoomsEnv(t)
	defer cleanup()

	ctx := context.Background()
	uniq := func(p string) string { return fmt.Sprintf("%s-%d", p, time.Now().UnixNano()) }

	alice, _ := st.UpsertUserBySubject(ctx, uniq("dev:race-a"), "Alice", "", "")
	bob, _ := st.UpsertUserBySubject(ctx, uniq("dev:race-b"), "Bob", "", "")
	sv, _ := st.CreateServer(ctx, uniq("srv-race"), "Race Ship", alice.ID)
	_ = st.AddServerMember(ctx, sv.ID, bob.ID, "member")

	vault, _ := st.CreateRoom(ctx, sv.ID, uniq("vault-race"), "vault", "private", "", alice.ID)
	_ = st.AddRoomMember(ctx, vault.ID, alice.ID, "moderator")

	bobBot, _ := st.CreatePersona(ctx, sv.ID, bob.ID, uniq("racebot"), "RaceBot", "", "bot")
	bobBotKey, _ := st.MintPersonaKey(ctx, bobBot.ID, "k1")

	aliceTok, _ := st.CreateSession(ctx, alice.ID)
	bobTok, _ := st.CreateSession(ctx, bob.ID)

	wsAlice := dialGateway(t, srv, aliceTok, "")
	defer wsAlice.Close()
	_ = wsAlice.WriteJSON(map[string]any{"type": "subscribe", "channel": vault.ID})
	_ = wsAlice.waitType(t, "history", 3*time.Second)

	// 1. Human subscribe vs remove race: 60 iterations, MUST leave 0 stale ears.
	wsBob := dialGateway(t, srv, bobTok, "")
	defer wsBob.Close()
	const rounds = 60
	for i := 0; i < rounds; i++ {
		if err := st.AddRoomMember(ctx, vault.ID, bob.ID, "member"); err != nil {
			t.Fatalf("round %d add bob: %v", i, err)
		}
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			_ = wsBob.WriteJSON(map[string]any{"type": "subscribe", "channel": vault.ID})
		}()
		go func() {
			defer wg.Done()
			r := doLockedReq(t, srv, "DELETE", "/api/rooms/"+vault.ID+"/members/"+bob.ID, aliceTok, "", "", "", "")
			r.Body.Close()
		}()
		wg.Wait()
		// Drain any in-flight frames from before removal settled, then send a brand-new post-removal sentinel.
		_ = wsBob.drain(35 * time.Millisecond)
		sentinel := fmt.Sprintf("human-race-sentinel-%d", i)
		_ = wsAlice.WriteJSON(map[string]any{"type": "message", "channel": vault.ID, "body": sentinel, "echo": true})
		_ = wsAlice.waitType(t, "message", 3*time.Second)
		for _, f := range wsBob.drain(40 * time.Millisecond) {
			if f["type"] == "message" && strings.Contains(fmt.Sprint(f["message"]), sentinel) {
				t.Fatalf("human subscribe-vs-remove race leaked sentinel on round %d: %+v", i, f)
			}
		}
	}

	// 2. Persona subscribe vs remove race: 60 iterations, MUST leave 0 stale ears.
	if err := st.AddRoomMember(ctx, vault.ID, bob.ID, "member"); err != nil {
		t.Fatalf("re-add bob for persona race: %v", err)
	}
	wsBot := dialGateway(t, srv, "", bobBotKey)
	defer wsBot.Close()
	for i := 0; i < rounds; i++ {
		if err := st.GrantPersonaRoom(ctx, bobBot.ID, vault.ID, alice.ID); err != nil {
			t.Fatalf("round %d grant bobBot: %v", i, err)
		}
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			_ = wsBot.WriteJSON(map[string]any{"type": "subscribe", "channel": vault.ID})
		}()
		go func() {
			defer wg.Done()
			r := doLockedReq(t, srv, "DELETE", "/api/rooms/"+vault.ID+"/personas/"+bobBot.ID, aliceTok, "", "", "", "")
			r.Body.Close()
		}()
		wg.Wait()
		_ = wsBot.drain(35 * time.Millisecond)
		sentinel := fmt.Sprintf("persona-race-sentinel-%d", i)
		_ = wsAlice.WriteJSON(map[string]any{"type": "message", "channel": vault.ID, "body": sentinel, "echo": true})
		_ = wsAlice.waitType(t, "message", 3*time.Second)
		for _, f := range wsBot.drain(40 * time.Millisecond) {
			if f["type"] == "message" && strings.Contains(fmt.Sprint(f["message"]), sentinel) {
				t.Fatalf("persona subscribe-vs-remove race leaked sentinel on round %d: %+v", i, f)
			}
		}
	}

	// 3. TWIN MAY: Subscribing when NOT removed succeeds and receives messages for both human and persona.
	_ = st.GrantPersonaRoom(ctx, bobBot.ID, vault.ID, alice.ID)
	_ = wsBob.WriteJSON(map[string]any{"type": "subscribe", "channel": vault.ID})
	_ = wsBob.waitType(t, "history", 3*time.Second)
	_ = wsBot.WriteJSON(map[string]any{"type": "subscribe", "channel": vault.ID})
	_ = wsBot.waitType(t, "history", 3*time.Second)
	_ = wsAlice.WriteJSON(map[string]any{"type": "message", "channel": vault.ID, "body": "twin-live-ok", "echo": true})
	_ = wsAlice.waitType(t, "message", 3*time.Second)
	mB := wsBob.waitType(t, "message", 3*time.Second)
	mP := wsBot.waitType(t, "message", 3*time.Second)
	if !strings.Contains(fmt.Sprint(mB["message"]), "twin-live-ok") || !strings.Contains(fmt.Sprint(mP["message"]), "twin-live-ok") {
		t.Fatalf("twin subscribe did not receive live message: human=%+v persona=%+v", mB, mP)
	}
}

func TestUpdateServerMemberRoleSanitizesAvatarURL(t *testing.T) {
	st, srv, _, cleanup := setupLockedRoomsEnv(t)
	defer cleanup()
	ctx := context.Background()
	pool, err := db.Open(ctx, os.Getenv("CHATTERMAX_TEST_DSN"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer pool.Close()
	uniq := func(p string) string { return fmt.Sprintf("%s-%d", p, time.Now().UnixNano()) }

	alice, err := st.UpsertUserBySubject(ctx, uniq("dev:alice"), "Alice", "", "")
	if err != nil {
		t.Fatalf("alice: %v", err)
	}
	bob, err := st.UpsertUserBySubject(ctx, uniq("dev:bob"), "Bob", "", "")
	if err != nil {
		t.Fatalf("bob: %v", err)
	}
	erin, err := st.UpsertUserBySubject(ctx, uniq("dev:erin"), "Erin", "", "")
	if err != nil {
		t.Fatalf("erin: %v", err)
	}
	sv, err := st.CreateServer(ctx, uniq("srv-role-ava"), "Role Avatar Test", alice.ID)
	if err != nil {
		t.Fatalf("server: %v", err)
	}
	_ = st.AddServerMember(ctx, sv.ID, bob.ID, "member")
	_ = st.AddServerMember(ctx, sv.ID, erin.ID, "member")
	aliceTok, _ := st.CreateSession(ctx, alice.ID)

	// Seed a legacy foreign URL on Bob and a server-managed URL on Erin.
	const foreignURL = "https://lh3.googleusercontent.com/foreign-avatar.jpg"
	const managedURL = "/api/avatars/av_0123456789abcdef0123456789abcdef.jpg"
	if _, err := pool.Exec(ctx, `UPDATE users SET avatar_url = $1 WHERE id = $2`, foreignURL, bob.ID); err != nil {
		t.Fatalf("seed bob foreign avatar: %v", err)
	}
	if _, err := pool.Exec(ctx, `UPDATE users SET avatar_url = $1 WHERE id = $2`, managedURL, erin.ID); err != nil {
		t.Fatalf("seed erin managed avatar: %v", err)
	}

	// MUST NOT: role update response strips foreign/Google avatar URLs.
	rBob := doLockedReq(t, srv, "PATCH", "/api/servers/"+sv.ID+"/members/"+bob.ID+"/role", aliceTok, "", "", "", `{"role":"moderator"}`)
	if rBob.StatusCode != 200 {
		t.Fatalf("update bob role: status=%d, want 200", rBob.StatusCode)
	}
	var updatedBob store.Member
	_ = json.NewDecoder(rBob.Body).Decode(&updatedBob)
	rBob.Body.Close()
	if updatedBob.AvatarURL != "" {
		t.Fatalf("UpdateServerMemberRole leaked foreign avatarUrl=%q, want empty", updatedBob.AvatarURL)
	}

	// TWIN MAY: role update response preserves valid server-managed /api/avatars URLs.
	rErin := doLockedReq(t, srv, "PATCH", "/api/servers/"+sv.ID+"/members/"+erin.ID+"/role", aliceTok, "", "", "", `{"role":"moderator"}`)
	if rErin.StatusCode != 200 {
		t.Fatalf("update erin role: status=%d, want 200", rErin.StatusCode)
	}
	var updatedErin store.Member
	_ = json.NewDecoder(rErin.Body).Decode(&updatedErin)
	rErin.Body.Close()
	if updatedErin.AvatarURL != managedURL {
		t.Fatalf("UpdateServerMemberRole managed avatarUrl=%q, want %q", updatedErin.AvatarURL, managedURL)
	}
}
