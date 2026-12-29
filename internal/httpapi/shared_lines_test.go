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

type sharedTestEnv struct {
	st      *store.Store
	api     *API
	srv     *httptest.Server
	now     time.Time
	cleanup func()
}

func setupSharedLinesEnv(t *testing.T) *sharedTestEnv {
	t.Helper()
	dsn := os.Getenv("CHATTERMAX_TEST_DSN")
	if dsn == "" {
		t.Skip("set CHATTERMAX_TEST_DSN to run shared lines integration tests")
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
	if _, err := conn.Exec(ctx, `SELECT pg_advisory_lock(7384779)`); err != nil {
		conn.Release()
		pool.Close()
		t.Fatalf("advisory lock: %v", err)
	}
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

	st := store.New(pool)
	authSvc := auth.NewService(st, auth.NewAuthenticator("dev", ""), "", false)
	api := New(st, "dev", dnd.New("", ""))
	api.SetCardUserResolver(authSvc.UserFromRequest)
	hub := gateway.NewHub()
	api.SetAccessSyncer(hub)
	gw := gateway.NewHandler(hub, st, authSvc.UserFromRequest, dnd.New("", ""))

	env := &sharedTestEnv{
		st:  st,
		api: api,
		now: time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC), // Monday
	}
	api.SetSharedClock(func() time.Time { return env.now })

	protected := http.NewServeMux()
	api.Register(protected)
	protected.HandleFunc("GET /api/me", authSvc.MeHandler)

	root := http.NewServeMux()
	root.HandleFunc("GET /api/persona/rooms", api.PersonaRoomsHandler)
	root.Handle("GET /gateway", gw)
	api.RegisterSharedLines(root)
	root.Handle("/api/", authSvc.Required(protected))

	env.srv = httptest.NewServer(api.SharedLineKeyGuard(root))
	env.cleanup = func() {
		env.srv.Close()
		pool.Close()
	}
	return env
}

func doSharedReq(t *testing.T, srv *httptest.Server, method, path, cookieTok, authHeader, queryKey, body string) (*http.Response, []byte) {
	t.Helper()
	full := srv.URL + path
	if queryKey != "" {
		sep := "?"
		if strings.Contains(full, "?") {
			sep = "&"
		}
		full += sep + "key=" + queryKey
	}
	var rdr io.Reader
	if body != "" {
		rdr = strings.NewReader(body)
	}
	req, err := http.NewRequest(method, full, rdr)
	if err != nil {
		t.Fatalf("new req: %v", err)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if cookieTok != "" {
		req.AddCookie(&http.Cookie{Name: "chattermax_session", Value: cookieTok})
	}
	if authHeader != "" {
		req.Header.Set("Authorization", authHeader)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	return resp, raw
}

func makeSharedUser(t *testing.T, st *store.Store, name string) (store.User, string) {
	t.Helper()
	ctx := context.Background()
	sub := fmt.Sprintf("shared-%s-%d", strings.ToLower(name), time.Now().UnixNano())
	u, err := st.UpsertUserBySubject(ctx, sub, name, "", "")
	if err != nil {
		t.Fatalf("upsert user %s: %v", name, err)
	}
	tok, err := st.CreateSession(ctx, u.ID)
	if err != nil {
		t.Fatalf("session %s: %v", name, err)
	}
	return u, tok
}

func makeSharedServer(t *testing.T, st *store.Store, owner store.User, slugPrefix string) store.Server {
	t.Helper()
	ctx := context.Background()
	slug := fmt.Sprintf("%s-%d", slugPrefix, time.Now().UnixNano())
	sv, err := st.CreateServer(ctx, slug, "Server "+slugPrefix, owner.ID)
	if err != nil {
		t.Fatalf("create server: %v", err)
	}
	return sv
}

func mintSharedKeyViaAPI(t *testing.T, srv *httptest.Server, serverID, ownerCookie, teamName string) (string, string) {
	t.Helper()
	resp, raw := doSharedReq(t, srv, "POST", "/api/servers/"+serverID+"/shared-lines/keys", ownerCookie, "", "", fmt.Sprintf(`{"teamName":%q}`, teamName))
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("mint shared key: want 201, got %d (%s)", resp.StatusCode, string(raw))
	}
	var out struct {
		Key    store.SharedLineKey `json:"key"`
		Secret string              `json:"secret"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("decode key resp: %v", err)
	}
	if !strings.HasPrefix(out.Secret, store.SharedLineKeyPrefix) {
		t.Fatalf("expected cmsl_ prefix, got %q", out.Secret)
	}
	return out.Key.ID, out.Secret
}

func TestSharedLinesRefusedFieldsKeepOldLines(t *testing.T) {
	env := setupSharedLinesEnv(t)
	defer env.cleanup()

	alice, aliceTok := makeSharedUser(t, env.st, "Alice")
	sv := makeSharedServer(t, env.st, alice, "refuse")
	_, secret := mintSharedKeyViaAPI(t, env.srv, sv.ID, aliceTok, "Alpha Team")

	seedBody := `{
		"v": 1,
		"lines": [{
			"ref": "ref0000000000001",
			"title": "Keep this original line safe",
			"with": "both",
			"state": "working",
			"waits": "nobody",
			"question": null,
			"notes": [{"text": "Initial note"}]
		}]
	}`
	resp, raw := doSharedReq(t, env.srv, "PUT", "/api/servers/"+sv.ID+"/shared-lines", "", "Bearer "+secret, "", seedBody)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("seed PUT failed: %d %s", resp.StatusCode, string(raw))
	}

	var fortyOne []map[string]any
	for i := 0; i < 41; i++ {
		fortyOne = append(fortyOne, map[string]any{
			"ref":      fmt.Sprintf("ref00000000000%02d", i),
			"title":    "Line item",
			"with":     "us",
			"state":    "planned",
			"waits":    "nobody",
			"question": nil,
			"notes":    []any{},
		})
	}
	fortyOneJSON, _ := json.Marshal(map[string]any{"v": 1, "lines": fortyOne})

	cases := []struct {
		name string
		body string
	}{
		{"wrong_version", `{"v":2,"lines":[]}`},
		{"missing_version", `{"lines":[]}`},
		{"missing_lines", `{"v":1}`},
		{"too_many_lines_41", string(fortyOneJSON)},
		{"unknown_top_field", `{"v":1,"lines":[],"extra":true}`},
		{"unknown_line_field", `{"v":1,"lines":[{"ref":"ref0000000000002","title":"X","with":"us","state":"working","waits":"nobody","question":null,"notes":[],"ticket":"99"}]}`},
		{"ref_too_short", `{"v":1,"lines":[{"ref":"ref000000000001","title":"X","with":"us","state":"working","waits":"nobody","question":null,"notes":[]}]}`},
		{"ref_too_long", `{"v":1,"lines":[{"ref":"ref00000000000001","title":"X","with":"us","state":"working","waits":"nobody","question":null,"notes":[]}]}`},
		{"ref_bad_char", `{"v":1,"lines":[{"ref":"ref00000000000!1","title":"X","with":"us","state":"working","waits":"nobody","question":null,"notes":[]}]}`},
		{"duplicate_ref", `{"v":1,"lines":[{"ref":"ref0000000000002","title":"A","with":"us","state":"working","waits":"nobody","question":null,"notes":[]},{"ref":"ref0000000000002","title":"B","with":"us","state":"working","waits":"nobody","question":null,"notes":[]}]}`},
		{"empty_title", `{"v":1,"lines":[{"ref":"ref0000000000002","title":"   ","with":"us","state":"working","waits":"nobody","question":null,"notes":[]}]}`},
		{"title_121_runes", fmt.Sprintf(`{"v":1,"lines":[{"ref":"ref0000000000002","title":%q,"with":"us","state":"working","waits":"nobody","question":null,"notes":[]}]}`, strings.Repeat("a", 121))},
		{"bad_with", `{"v":1,"lines":[{"ref":"ref0000000000002","title":"X","with":"everyone","state":"working","waits":"nobody","question":null,"notes":[]}]}`},
		{"bad_state", `{"v":1,"lines":[{"ref":"ref0000000000002","title":"X","with":"us","state":"archived","waits":"nobody","question":null,"notes":[]}]}`},
		{"bad_waits", `{"v":1,"lines":[{"ref":"ref0000000000002","title":"X","with":"us","state":"waiting","waits":"alice","question":null,"notes":[]}]}`},
		{"question_missing_against", `{"v":1,"lines":[{"ref":"ref0000000000002","title":"X","with":"both","state":"waiting","waits":"a_person","question":{"text":"Pick one","choices":["Yes","No"],"against":""},"notes":[]}]}`},
		{"question_text_201", fmt.Sprintf(`{"v":1,"lines":[{"ref":"ref0000000000002","title":"X","with":"both","state":"waiting","waits":"a_person","question":{"text":%q,"choices":["Yes","No"],"against":"Takes longer"},"notes":[]}]}`, strings.Repeat("q", 201))},
		{"question_choices_1", `{"v":1,"lines":[{"ref":"ref0000000000002","title":"X","with":"both","state":"waiting","waits":"a_person","question":{"text":"Pick","choices":["Only one"],"against":"Takes longer"},"notes":[]}]}`},
		{"question_choices_5", `{"v":1,"lines":[{"ref":"ref0000000000002","title":"X","with":"both","state":"waiting","waits":"a_person","question":{"text":"Pick","choices":["A","B","C","D","E"],"against":"Takes longer"},"notes":[]}]}`},
		{"question_choice_61", fmt.Sprintf(`{"v":1,"lines":[{"ref":"ref0000000000002","title":"X","with":"both","state":"waiting","waits":"a_person","question":{"text":"Pick","choices":[%q,"B"],"against":"Takes longer"},"notes":[]}]}`, strings.Repeat("c", 61))},
		{"question_against_161", fmt.Sprintf(`{"v":1,"lines":[{"ref":"ref0000000000002","title":"X","with":"both","state":"waiting","waits":"a_person","question":{"text":"Pick","choices":["A","B"],"against":%q},"notes":[]}]}`, strings.Repeat("g", 161))},
		{"question_unknown_field", `{"v":1,"lines":[{"ref":"ref0000000000002","title":"X","with":"both","state":"waiting","waits":"a_person","question":{"text":"Pick","choices":["A","B"],"against":"Risk","askedAt":"2026-06-01"},"notes":[]}]}`},
		{"missing_notes", `{"v":1,"lines":[{"ref":"ref0000000000002","title":"X","with":"us","state":"working","waits":"nobody","question":null}]}`},
		{"too_many_notes_6", `{"v":1,"lines":[{"ref":"ref0000000000002","title":"X","with":"us","state":"working","waits":"nobody","question":null,"notes":[{"text":"1"},{"text":"2"},{"text":"3"},{"text":"4"},{"text":"5"},{"text":"6"}]}]}`},
		{"note_501_runes", fmt.Sprintf(`{"v":1,"lines":[{"ref":"ref0000000000002","title":"X","with":"us","state":"working","waits":"nobody","question":null,"notes":[{"text":%q}]}]}`, strings.Repeat("n", 501))},
		{"note_unknown_field", `{"v":1,"lines":[{"ref":"ref0000000000002","title":"X","with":"us","state":"working","waits":"nobody","question":null,"notes":[{"text":"hi","writer":"Alice"}]}]}`},
		{"trailing_json", `{"v":1,"lines":[]} {"extra":1}`},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r, b := doSharedReq(t, env.srv, "PUT", "/api/servers/"+sv.ID+"/shared-lines", "", "Bearer "+secret, "", tc.body)
			if r.StatusCode != http.StatusBadRequest {
				t.Fatalf("%s: want 400, got %d (%s)", tc.name, r.StatusCode, string(b))
			}
			gr, gb := doSharedReq(t, env.srv, "GET", "/api/servers/"+sv.ID+"/shared-lines", aliceTok, "", "", "")
			if gr.StatusCode != http.StatusOK {
				t.Fatalf("GET after %s: want 200, got %d", tc.name, gr.StatusCode)
			}
			var view store.SharedPageView
			if err := json.Unmarshal(gb, &view); err != nil {
				t.Fatalf("decode view: %v", err)
			}
			if len(view.Lines) != 1 || view.Lines[0].Ref != "ref0000000000001" || view.Lines[0].Title != "Keep this original line safe" {
				t.Fatalf("after %s: old line was altered: %+v", tc.name, view.Lines)
			}
		})
	}

	// Positive twin: exact boundary lengths pass.
	boundaryBody := fmt.Sprintf(`{
		"v": 1,
		"lines": [{
			"ref": "ref0000000000009",
			"title": %q,
			"with": "both",
			"state": "waiting",
			"waits": "a_person",
			"question": {
				"text": %q,
				"choices": [%q, "Option B"],
				"against": %q
			},
			"notes": [{"text":%q},{"text":"2"},{"text":"3"},{"text":"4"},{"text":"5"}]
		}]
	}`, strings.Repeat("t", 120), strings.Repeat("q", 200), strings.Repeat("c", 60), strings.Repeat("a", 160), strings.Repeat("n", 500))
	r, b := doSharedReq(t, env.srv, "PUT", "/api/servers/"+sv.ID+"/shared-lines", "", "Bearer "+secret, "", boundaryBody)
	if r.StatusCode != http.StatusOK {
		t.Fatalf("boundary twin PUT failed: %d %s", r.StatusCode, string(b))
	}
}

func TestSharedLinesAccessAndKeyIsolation(t *testing.T) {
	env := setupSharedLinesEnv(t)
	defer env.cleanup()
	ctx := context.Background()

	alice, aliceTok := makeSharedUser(t, env.st, "Alice")
	bob, bobTok := makeSharedUser(t, env.st, "Bob")
	cora, coraTok := makeSharedUser(t, env.st, "Cora")

	svA := makeSharedServer(t, env.st, alice, "alpha")
	svB := makeSharedServer(t, env.st, cora, "beta")
	if err := env.st.AddServerMember(ctx, svA.ID, bob.ID, "member"); err != nil {
		t.Fatalf("add bob: %v", err)
	}

	// Before any key or trial exists, Enabled is false (menu hidden).
	_, rawInit := doSharedReq(t, env.srv, "GET", "/api/servers/"+svA.ID+"/shared-lines", aliceTok, "", "", "")
	var vInit store.SharedPageView
	_ = json.Unmarshal(rawInit, &vInit)
	if vInit.Enabled {
		t.Fatalf("expected enabled=false before any key or trial exists")
	}

	persona, err := env.st.CreatePersona(ctx, svA.ID, alice.ID, "helper", "Helper", "host", "helper-1")
	if err != nil {
		t.Fatalf("create persona: %v", err)
	}
	personaKey, err := env.st.MintPersonaKey(ctx, persona.ID, "test")
	if err != nil {
		t.Fatalf("mint persona key: %v", err)
	}

	// Non-owner Bob -> 403 on keys; stranger Cora -> 404 on everything.
	if r, _ := doSharedReq(t, env.srv, "POST", "/api/servers/"+svA.ID+"/shared-lines/keys", bobTok, "", "", `{"teamName":"Bob Team"}`); r.StatusCode != http.StatusForbidden {
		t.Fatalf("member mint key: want 403, got %d", r.StatusCode)
	}
	if r, _ := doSharedReq(t, env.srv, "GET", "/api/servers/"+svA.ID+"/shared-lines/keys", bobTok, "", "", ""); r.StatusCode != http.StatusForbidden {
		t.Fatalf("member list keys: want 403, got %d", r.StatusCode)
	}
	for _, tc := range []struct{ method, path, body string }{
		{"GET", "/api/servers/" + svA.ID + "/shared-lines", ""},
		{"POST", "/api/servers/" + svA.ID + "/shared-lines/trial", `{"choice":"keep"}`},
		{"POST", "/api/servers/" + svA.ID + "/shared-lines/stop", `{}`},
		{"GET", "/api/servers/" + svA.ID + "/shared-lines/keys", ""},
	} {
		if r, _ := doSharedReq(t, env.srv, tc.method, tc.path, coraTok, "", "", tc.body); r.StatusCode != http.StatusNotFound {
			t.Fatalf("stranger %s %s: want 404, got %d", tc.method, tc.path, r.StatusCode)
		}
	}

	keyID, secret := mintSharedKeyViaAPI(t, env.srv, svA.ID, aliceTok, "Alpha Team")

	// With an active key, Enabled becomes true.
	_, rawAfterKey := doSharedReq(t, env.srv, "GET", "/api/servers/"+svA.ID+"/shared-lines", aliceTok, "", "", "")
	var vAfterKey store.SharedPageView
	_ = json.Unmarshal(rawAfterKey, &vAfterKey)
	if !vAfterKey.Enabled {
		t.Fatalf("expected enabled=true once a key exists")
	}

	// Listing keys never returns the plaintext secret again.
	listResp, listRaw := doSharedReq(t, env.srv, "GET", "/api/servers/"+svA.ID+"/shared-lines/keys", aliceTok, "", "", "")
	if listResp.StatusCode != http.StatusOK {
		t.Fatalf("owner list keys: want 200, got %d", listResp.StatusCode)
	}
	if bytes.Contains(listRaw, []byte(secret)) {
		t.Fatalf("key list leaked raw secret!")
	}

	// Persona key (Bearer, raw Authorization, or ?key=) gets 403 on every shared-lines endpoint.
	validPayload := `{"v":1,"lines":[{"ref":"ref0000000000001","title":"Ship speed","with":"us","state":"working","waits":"nobody","question":null,"notes":[]}]}`
	for _, tc := range []struct{ method, path, authHdr, qKey, body string }{
		{"GET", "/api/servers/" + svA.ID + "/shared-lines", "Bearer " + personaKey, "", ""},
		{"GET", "/api/servers/" + svA.ID + "/shared-lines", personaKey, "", ""},
		{"GET", "/api/servers/" + svA.ID + "/shared-lines", "", personaKey, ""},
		{"PUT", "/api/servers/" + svA.ID + "/shared-lines", "Bearer " + personaKey, "", validPayload},
		{"PUT", "/api/servers/" + svA.ID + "/shared-lines", personaKey, "", validPayload},
		{"POST", "/api/servers/" + svA.ID + "/shared-lines/trial", "Bearer " + personaKey, "", `{"choice":"keep"}`},
		{"POST", "/api/servers/" + svA.ID + "/shared-lines/stop", "Bearer " + personaKey, "", `{}`},
		{"GET", "/api/servers/" + svA.ID + "/shared-lines/keys", "Bearer " + personaKey, "", ""},
		{"POST", "/api/servers/" + svA.ID + "/shared-lines/keys", "Bearer " + personaKey, "", `{"teamName":"X"}`},
	} {
		r, b := doSharedReq(t, env.srv, tc.method, tc.path, "", tc.authHdr, tc.qKey, tc.body)
		if r.StatusCode != http.StatusForbidden {
			t.Fatalf("persona %s %s (auth=%q): want 403, got %d (%s)", tc.method, tc.path, tc.authHdr, r.StatusCode, string(b))
		}
	}

	// Human cookie (even owner Alice) gets 403 on PUT.
	if r, _ := doSharedReq(t, env.srv, "PUT", "/api/servers/"+svA.ID+"/shared-lines", aliceTok, "", "", validPayload); r.StatusCode != http.StatusForbidden {
		t.Fatalf("human cookie PUT: want 403, got %d", r.StatusCode)
	}

	// Shared-lines key (Bearer, lowercase bearer, raw Authorization without Bearer, or ?key=) gets 403 everywhere else.
	for _, tc := range []struct{ method, path, authHdr, qKey, body string }{
		{"GET", "/api/me", "Bearer " + secret, "", ""},
		{"GET", "/api/me", "bearer " + secret, "", ""},
		{"GET", "/api/me", secret, "", ""},
		{"GET", "/api/servers", "Bearer " + secret, "", ""},
		{"GET", "/api/servers/" + svA.ID + "/shared-lines", "Bearer " + secret, "", ""},
		{"POST", "/api/servers/" + svA.ID + "/shared-lines/trial", "Bearer " + secret, "", `{"choice":"keep"}`},
		{"POST", "/api/servers/" + svA.ID + "/shared-lines/stop", "Bearer " + secret, "", `{}`},
		{"GET", "/api/servers/" + svA.ID + "/shared-lines/keys", "Bearer " + secret, "", ""},
		{"GET", "/api/persona/rooms", "Bearer " + secret, "", ""},
		{"GET", "/api/persona/rooms", secret, "", ""},
		{"GET", "/api/persona/rooms", "", secret, ""},
		{"GET", "/gateway", "Bearer " + secret, "", ""},
		{"GET", "/gateway", "", secret, ""},
		{"PUT", "/api/servers/" + svA.ID + "/shared-lines", secret, "", validPayload},
		{"PUT", "/api/servers/" + svA.ID + "/shared-lines", "", secret, validPayload},
		{"PUT", "/api/servers/" + svB.ID + "/shared-lines", "Bearer " + secret, "", validPayload},
	} {
		r, b := doSharedReq(t, env.srv, tc.method, tc.path, "", tc.authHdr, tc.qKey, tc.body)
		if r.StatusCode != http.StatusForbidden {
			t.Fatalf("shared-lines key %s %s (auth=%q q=%q): want 403, got %d (%s)", tc.method, tc.path, tc.authHdr, tc.qKey, r.StatusCode, string(b))
		}
	}

	// Valid PUT on Server A succeeds; member Bob reads it.
	if r, b := doSharedReq(t, env.srv, "PUT", "/api/servers/"+svA.ID+"/shared-lines", "", "Bearer "+secret, "", validPayload); r.StatusCode != http.StatusOK {
		t.Fatalf("valid PUT: want 200, got %d (%s)", r.StatusCode, string(b))
	}
	gr, gb := doSharedReq(t, env.srv, "GET", "/api/servers/"+svA.ID+"/shared-lines", bobTok, "", "", "")
	if gr.StatusCode != http.StatusOK {
		t.Fatalf("member Bob GET: want 200, got %d", gr.StatusCode)
	}
	var view store.SharedPageView
	_ = json.Unmarshal(gb, &view)
	if len(view.Lines) != 1 || view.Lines[0].TeamName != "Alpha Team" || view.CanDecideTrial {
		t.Fatalf("unexpected view for member Bob: %+v", view)
	}

	// Non-owner Bob cannot revoke; owner Alice revokes in one tap -> lines gone, key returns 401.
	if r, _ := doSharedReq(t, env.srv, "DELETE", "/api/servers/"+svA.ID+"/shared-lines/keys/"+keyID, bobTok, "", "", ""); r.StatusCode != http.StatusForbidden {
		t.Fatalf("member revoke: want 403, got %d", r.StatusCode)
	}
	if r, _ := doSharedReq(t, env.srv, "DELETE", "/api/servers/"+svA.ID+"/shared-lines/keys/"+keyID, aliceTok, "", "", ""); r.StatusCode != http.StatusNoContent {
		t.Fatalf("owner revoke: want 204, got %d", r.StatusCode)
	}
	gr2, gb2 := doSharedReq(t, env.srv, "GET", "/api/servers/"+svA.ID+"/shared-lines", bobTok, "", "", "")
	if gr2.StatusCode != http.StatusOK {
		t.Fatalf("GET after revoke: want 200, got %d", gr2.StatusCode)
	}
	var view2 store.SharedPageView
	_ = json.Unmarshal(gb2, &view2)
	if len(view2.Lines) != 0 {
		t.Fatalf("expected 0 lines after key revoke, got %d", len(view2.Lines))
	}
	if r, _ := doSharedReq(t, env.srv, "PUT", "/api/servers/"+svA.ID+"/shared-lines", "", "Bearer "+secret, "", validPayload); r.StatusCode != http.StatusUnauthorized {
		t.Fatalf("revoked key PUT: want 401, got %d", r.StatusCode)
	}

	// Revoking a key before any trial started makes Enabled false again.
	svNoTrial := makeSharedServer(t, env.st, alice, "notrial")
	kTmp, _ := mintSharedKeyViaAPI(t, env.srv, svNoTrial.ID, aliceTok, "Temp Team")
	_, _ = doSharedReq(t, env.srv, "DELETE", "/api/servers/"+svNoTrial.ID+"/shared-lines/keys/"+kTmp, aliceTok, "", "", "")
	_, rawGone := doSharedReq(t, env.srv, "GET", "/api/servers/"+svNoTrial.ID+"/shared-lines", aliceTok, "", "", "")
	var vGone store.SharedPageView
	_ = json.Unmarshal(rawGone, &vGone)
	if vGone.Enabled {
		t.Fatalf("expected enabled=false after revoking only key when no trial exists")
	}
}

func TestSharedLinesOrderingFreshnessAndNoLongerShared(t *testing.T) {
	env := setupSharedLinesEnv(t)
	defer env.cleanup()

	alice, aliceTok := makeSharedUser(t, env.st, "Alice")
	sv := makeSharedServer(t, env.st, alice, "order")
	_, secAlpha := mintSharedKeyViaAPI(t, env.srv, sv.ID, aliceTok, "Alpha Team")
	_, secBeta := mintSharedKeyViaAPI(t, env.srv, sv.ID, aliceTok, "Beta Team")

	_, raw0 := doSharedReq(t, env.srv, "GET", "/api/servers/"+sv.ID+"/shared-lines", aliceTok, "", "", "")
	var v0 store.SharedPageView
	_ = json.Unmarshal(raw0, &v0)
	if v0.CopyAge != "none" || v0.TrialState != "not_started" {
		t.Fatalf("before sync: want none/not_started, got %s/%s", v0.CopyAge, v0.TrialState)
	}

	payloadAlpha := `{
		"v": 1,
		"lines": [
			{"ref":"ref0000000000005","title":"Retired task","with":"us","state":"no_longer_shared","waits":"nobody","question":null,"notes":[]},
			{"ref":"ref0000000000004","title":"Finished task","with":"us","state":"done","waits":"nobody","question":null,"notes":[]},
			{"ref":"ref0000000000003","title":"Planned task","with":"them","state":"planned","waits":"nobody","question":null,"notes":[]},
			{"ref":"ref0000000000002","title":"Working task","with":"us","state":"working","waits":"nobody","question":null,"notes":[]},
			{"ref":"ref0000000000001","title":"Needs a person","with":"both","state":"waiting","waits":"a_person","question":{"text":"Pick a color","choices":["Blue","Gold"],"against":"Gold is brighter at night"},"notes":[{"text":"Ready for input"}]}
		]
	}`
	payloadBeta := `{"v":1,"lines":[{"ref":"refb000000000001","title":"Beta work","with":"us","state":"working","waits":"nobody","question":null,"notes":[]}]}`

	if r, b := doSharedReq(t, env.srv, "PUT", "/api/servers/"+sv.ID+"/shared-lines", "", "Bearer "+secAlpha, "", payloadAlpha); r.StatusCode != http.StatusOK {
		t.Fatalf("PUT alpha failed: %d %s", r.StatusCode, string(b))
	}
	if r, b := doSharedReq(t, env.srv, "PUT", "/api/servers/"+sv.ID+"/shared-lines", "", "Bearer "+secBeta, "", payloadBeta); r.StatusCode != http.StatusOK {
		t.Fatalf("PUT beta failed: %d %s", r.StatusCode, string(b))
	}

	_, raw1 := doSharedReq(t, env.srv, "GET", "/api/servers/"+sv.ID+"/shared-lines", aliceTok, "", "", "")
	rawStr := string(raw1)
	for _, forbidden := range []string{"2026-", "updatedAt", "createdAt", "lastSyncAt", "noLongerSharedSince"} {
		if strings.Contains(rawStr, forbidden) {
			t.Fatalf("GET shared-lines leaked timestamp/meta %q in %s", forbidden, rawStr)
		}
	}
	var v1 store.SharedPageView
	_ = json.Unmarshal(raw1, &v1)
	if v1.CopyAge != "today" || len(v1.Teams) != 2 || v1.Teams[0].TeamName != "Alpha Team" || v1.Teams[0].CopyAge != "today" || v1.Teams[1].TeamName != "Beta Team" || v1.Teams[1].CopyAge != "today" {
		t.Fatalf("unexpected per-team freshness: %+v", v1.Teams)
	}
	wantOrder := []string{"ref0000000000001", "ref0000000000002", "refb000000000001", "ref0000000000003", "ref0000000000004", "ref0000000000005"}
	if len(v1.Lines) != len(wantOrder) {
		t.Fatalf("want %d lines, got %d", len(wantOrder), len(v1.Lines))
	}
	for i, w := range wantOrder {
		if v1.Lines[i].Ref != w {
			t.Fatalf("index %d: want %s, got %s", i, w, v1.Lines[i].Ref)
		}
	}

	// At +12h resend Alpha only: at +23h no_longer_shared still visible.
	env.now = env.now.Add(12 * time.Hour)
	if r, _ := doSharedReq(t, env.srv, "PUT", "/api/servers/"+sv.ID+"/shared-lines", "", "Bearer "+secAlpha, "", payloadAlpha); r.StatusCode != http.StatusOK {
		t.Fatalf("resend +12h failed: %d", r.StatusCode)
	}
	env.now = env.now.Add(11 * time.Hour) // +23h total
	_, raw23 := doSharedReq(t, env.srv, "GET", "/api/servers/"+sv.ID+"/shared-lines", aliceTok, "", "", "")
	var v23 store.SharedPageView
	_ = json.Unmarshal(raw23, &v23)
	if len(v23.Lines) != 6 {
		t.Fatalf("at +23h: want 6 lines, got %d", len(v23.Lines))
	}

	// At +24h01m: no_longer_shared is gone; Alpha is "today" (+12h01m ago), Beta is "older" (+24h01m ago).
	env.now = env.now.Add(61 * time.Minute)
	_, raw24 := doSharedReq(t, env.srv, "GET", "/api/servers/"+sv.ID+"/shared-lines", aliceTok, "", "", "")
	var v24 store.SharedPageView
	_ = json.Unmarshal(raw24, &v24)
	if len(v24.Lines) != 5 {
		t.Fatalf("at +24h01m: want 5 lines (no_longer_shared expired), got %d", len(v24.Lines))
	}
	if v24.Teams[0].CopyAge != "today" || v24.Teams[1].CopyAge != "older" {
		t.Fatalf("at +24h01m: want Alpha=today, Beta=older; got %+v", v24.Teams)
	}

	// At +27h: resending Alpha does NOT resurrect the retired no_longer_shared line.
	env.now = env.now.Add(3 * time.Hour)
	if r, _ := doSharedReq(t, env.srv, "PUT", "/api/servers/"+sv.ID+"/shared-lines", "", "Bearer "+secAlpha, "", payloadAlpha); r.StatusCode != http.StatusOK {
		t.Fatalf("resend +27h failed: %d", r.StatusCode)
	}
	_, raw27 := doSharedReq(t, env.srv, "GET", "/api/servers/"+sv.ID+"/shared-lines", aliceTok, "", "", "")
	var v27 store.SharedPageView
	_ = json.Unmarshal(raw27, &v27)
	if len(v27.Lines) != 5 {
		t.Fatalf("at +27h after resend: retired line must stay gone, got %d lines", len(v27.Lines))
	}
}

func TestSharedLinesSevenDayTrialAndStopAndRestart(t *testing.T) {
	env := setupSharedLinesEnv(t)
	defer env.cleanup()
	ctx := context.Background()

	alice, aliceTok := makeSharedUser(t, env.st, "Alice") // owner
	bob, bobTok := makeSharedUser(t, env.st, "Bob")       // admin
	cora, coraTok := makeSharedUser(t, env.st, "Cora")    // plain member
	oneLine := `{"v":1,"lines":[{"ref":"ref0000000000001","title":"Shared goal","with":"both","state":"working","waits":"nobody","question":null,"notes":[]}]}`

	// Scenario 1: Owner + Admin keep (durable kept_at), Member Cora gets 403, voter leaves after kept, then owner stops, then new key restarts.
	svKeep := makeSharedServer(t, env.st, alice, "keep")
	_ = env.st.AddServerMember(ctx, svKeep.ID, bob.ID, "admin")
	_ = env.st.AddServerMember(ctx, svKeep.ID, cora.ID, "member")
	_, secOld := mintSharedKeyViaAPI(t, env.srv, svKeep.ID, aliceTok, "Alpha Team")

	// Empty PUT does NOT start the 7-day clock.
	if r, _ := doSharedReq(t, env.srv, "PUT", "/api/servers/"+svKeep.ID+"/shared-lines", "", "Bearer "+secOld, "", `{"v":1,"lines":[]}`); r.StatusCode != http.StatusOK {
		t.Fatalf("empty PUT failed: %d", r.StatusCode)
	}
	_, rawEmpty := doSharedReq(t, env.srv, "GET", "/api/servers/"+svKeep.ID+"/shared-lines", aliceTok, "", "", "")
	var vEmpty store.SharedPageView
	_ = json.Unmarshal(rawEmpty, &vEmpty)
	if vEmpty.TrialState != "not_started" {
		t.Fatalf("empty PUT must not start trial, got %q", vEmpty.TrialState)
	}

	// First real line starts the clock on Monday June 1, 2026 (day 10 = Thursday June 11).
	if r, _ := doSharedReq(t, env.srv, "PUT", "/api/servers/"+svKeep.ID+"/shared-lines", "", "Bearer "+secOld, "", oneLine); r.StatusCode != http.StatusOK {
		t.Fatalf("first real PUT failed: %d", r.StatusCode)
	}
	if r, _ := doSharedReq(t, env.srv, "POST", "/api/servers/"+svKeep.ID+"/shared-lines/trial", aliceTok, "", "", `{"choice":"keep"}`); r.StatusCode != http.StatusConflict {
		t.Fatalf("vote before day 7: want 409, got %d", r.StatusCode)
	}

	// Scenario 2: Day-10 auto-end via PUT BEFORE ANY GET.
	svPutAutoEnd := makeSharedServer(t, env.st, alice, "putautoend")
	_ = env.st.AddServerMember(ctx, svPutAutoEnd.ID, bob.ID, "admin")
	_, secAuto := mintSharedKeyViaAPI(t, env.srv, svPutAutoEnd.ID, aliceTok, "Alpha Team")
	_, _ = doSharedReq(t, env.srv, "PUT", "/api/servers/"+svPutAutoEnd.ID+"/shared-lines", "", "Bearer "+secAuto, "", oneLine)

	// Jump to day 7 + 1 minute (Monday June 8).
	env.now = env.now.Add(7*24*time.Hour + time.Minute)

	// Plain member Cora gets 403 on /trial and /stop, and sees canDecideTrial=false.
	_, rawCora := doSharedReq(t, env.srv, "GET", "/api/servers/"+svKeep.ID+"/shared-lines", coraTok, "", "", "")
	var vCora store.SharedPageView
	_ = json.Unmarshal(rawCora, &vCora)
	if vCora.TrialState != "review" || vCora.CanDecideTrial || vCora.ReviewUntilWeekday != "" {
		t.Fatalf("member Cora should not see trial controls: %+v", vCora)
	}
	if r, _ := doSharedReq(t, env.srv, "POST", "/api/servers/"+svKeep.ID+"/shared-lines/trial", coraTok, "", "", `{"choice":"keep"}`); r.StatusCode != http.StatusForbidden {
		t.Fatalf("member Cora vote: want 403, got %d", r.StatusCode)
	}
	if r, _ := doSharedReq(t, env.srv, "POST", "/api/servers/"+svKeep.ID+"/shared-lines/stop", coraTok, "", "", `{}`); r.StatusCode != http.StatusForbidden {
		t.Fatalf("member Cora stop: want 403, got %d", r.StatusCode)
	}

	// Owner Alice sees review + weekday "Thursday" (day 10 = June 11, 2026) with no timestamps in JSON.
	_, rawAliceRev := doSharedReq(t, env.srv, "GET", "/api/servers/"+svKeep.ID+"/shared-lines", aliceTok, "", "", "")
	if strings.Contains(string(rawAliceRev), "2026-") {
		t.Fatalf("review GET leaked timestamp: %s", string(rawAliceRev))
	}
	var vAliceRev store.SharedPageView
	_ = json.Unmarshal(rawAliceRev, &vAliceRev)
	if vAliceRev.TrialState != "review" || !vAliceRev.CanDecideTrial || vAliceRev.ReviewUntilWeekday != "Thursday" {
		t.Fatalf("owner Alice review view unexpected: %+v", vAliceRev)
	}

	// Alice votes keep on svKeep and svPutAutoEnd.
	rA, bA := doSharedReq(t, env.srv, "POST", "/api/servers/"+svKeep.ID+"/shared-lines/trial", aliceTok, "", "", `{"choice":"keep"}`)
	if rA.StatusCode != http.StatusOK {
		t.Fatalf("Alice keep vote: want 200, got %d (%s)", rA.StatusCode, string(bA))
	}
	var vA store.SharedPageView
	_ = json.Unmarshal(bA, &vA)
	if vA.TrialState != "review" || vA.KeepCount != 1 || vA.MyVote != "keep" {
		t.Fatalf("after 1 keep: want review/1/keep, got %+v", vA)
	}
	_, _ = doSharedReq(t, env.srv, "POST", "/api/servers/"+svPutAutoEnd.ID+"/shared-lines/trial", aliceTok, "", "", `{"choice":"keep"}`)

	// At day 9 + 12h (inside 3-day window), svPutAutoEnd is STILL in review (not auto-ended at day 8!).
	env.now = env.now.Add(2*24*time.Hour + 12*time.Hour)
	_, rawDay9 := doSharedReq(t, env.srv, "GET", "/api/servers/"+svPutAutoEnd.ID+"/shared-lines", aliceTok, "", "", "")
	var vDay9 store.SharedPageView
	_ = json.Unmarshal(rawDay9, &vDay9)
	if vDay9.TrialState != "review" || len(vDay9.Lines) != 1 {
		t.Fatalf("at day 9.5: want still review with 1 line, got %+v", vDay9)
	}

	// Admin Bob votes keep on svKeep -> kept (kept_at persisted)!
	rB, bB := doSharedReq(t, env.srv, "POST", "/api/servers/"+svKeep.ID+"/shared-lines/trial", bobTok, "", "", `{"choice":"keep"}`)
	if rB.StatusCode != http.StatusOK {
		t.Fatalf("Admin Bob keep vote: want 200, got %d (%s)", rB.StatusCode, string(bB))
	}
	var vB store.SharedPageView
	_ = json.Unmarshal(bB, &vB)
	if vB.TrialState != "kept" || len(vB.Lines) != 1 {
		t.Fatalf("after owner+admin keep: want kept with 1 line, got %+v", vB)
	}

	// Post-kept: any vote on /trial (including let_go) returns 409 and lines stay!
	if r, _ := doSharedReq(t, env.srv, "POST", "/api/servers/"+svKeep.ID+"/shared-lines/trial", bobTok, "", "", `{"choice":"let_go"}`); r.StatusCode != http.StatusConflict {
		t.Fatalf("post-kept let_go on /trial: want 409, got %d", r.StatusCode)
	}
	if r, _ := doSharedReq(t, env.srv, "POST", "/api/servers/"+svKeep.ID+"/shared-lines/trial", aliceTok, "", "", `{"choice":"keep"}`); r.StatusCode != http.StatusConflict {
		t.Fatalf("post-kept keep on /trial: want 409, got %d", r.StatusCode)
	}

	// Jump past day 10 (now = day 10 + 1h):
	env.now = env.now.Add(13 * time.Hour)

	// Voter Bob is demoted to member AFTER kept -> svKeep stays kept and lines STAY!
	if _, err := env.st.UpdateServerMemberRole(ctx, svKeep.ID, alice.ID, bob.ID, "member"); err != nil {
		t.Fatalf("demote bob: %v", err)
	}
	_, rawAfterLeave := doSharedReq(t, env.srv, "GET", "/api/servers/"+svKeep.ID+"/shared-lines", aliceTok, "", "", "")
	var vAfterLeave store.SharedPageView
	_ = json.Unmarshal(rawAfterLeave, &vAfterLeave)
	if vAfterLeave.TrialState != "kept" || len(vAfterLeave.Lines) != 1 {
		t.Fatalf("after kept voter demotion past day 10: want kept with 1 line, got %+v", vAfterLeave)
	}

	// svPutAutoEnd: day 10 passed with only 1 keep; PUT runs BEFORE any GET -> 409 AND 0 lines in DB!
	rAutoPut, _ := doSharedReq(t, env.srv, "PUT", "/api/servers/"+svPutAutoEnd.ID+"/shared-lines", "", "Bearer "+secAuto, "", oneLine)
	if rAutoPut.StatusCode != http.StatusConflict {
		t.Fatalf("day 10 PUT before GET: want 409, got %d", rAutoPut.StatusCode)
	}
	_, rawAutoAfter := doSharedReq(t, env.srv, "GET", "/api/servers/"+svPutAutoEnd.ID+"/shared-lines", aliceTok, "", "", "")
	var vAutoAfter store.SharedPageView
	_ = json.Unmarshal(rawAutoAfter, &vAutoAfter)
	if vAutoAfter.TrialState != "ended" || len(vAutoAfter.Lines) != 0 {
		t.Fatalf("after day-10 PUT auto-end: want ended with 0 lines, got %+v", vAutoAfter)
	}

	// Post-kept Stop sharing: member Cora -> 403; demoted Bob -> 403; owner Alice -> 200 (ended, 0 lines, old key PUT 409).
	if r, _ := doSharedReq(t, env.srv, "POST", "/api/servers/"+svKeep.ID+"/shared-lines/stop", coraTok, "", "", `{}`); r.StatusCode != http.StatusForbidden {
		t.Fatalf("post-kept member Cora stop: want 403, got %d", r.StatusCode)
	}
	if r, _ := doSharedReq(t, env.srv, "POST", "/api/servers/"+svKeep.ID+"/shared-lines/stop", bobTok, "", "", `{}`); r.StatusCode != http.StatusForbidden {
		t.Fatalf("post-kept demoted Bob stop: want 403, got %d", r.StatusCode)
	}
	rStop, bStop := doSharedReq(t, env.srv, "POST", "/api/servers/"+svKeep.ID+"/shared-lines/stop", aliceTok, "", "", `{}`)
	if rStop.StatusCode != http.StatusOK {
		t.Fatalf("post-kept owner stop: want 200, got %d (%s)", rStop.StatusCode, string(bStop))
	}
	var vStop store.SharedPageView
	_ = json.Unmarshal(bStop, &vStop)
	if vStop.TrialState != "ended" || len(vStop.Lines) != 0 || !vStop.Enabled {
		t.Fatalf("after owner stop: want ended/0 lines/enabled=true, got %+v", vStop)
	}
	if r, _ := doSharedReq(t, env.srv, "PUT", "/api/servers/"+svKeep.ID+"/shared-lines", "", "Bearer "+secOld, "", oneLine); r.StatusCode != http.StatusConflict {
		t.Fatalf("old key PUT after stop: want 409, got %d", r.StatusCode)
	}

	// After the end: with the old key still listed, Enabled stays true; once all
	// active keys are revoked, Enabled becomes false so the menu entry hides.
	svEndHide := makeSharedServer(t, env.st, alice, "endhide")
	kEndID, secEndHide := mintSharedKeyViaAPI(t, env.srv, svEndHide.ID, aliceTok, "Alpha Team")
	_, _ = doSharedReq(t, env.srv, "PUT", "/api/servers/"+svEndHide.ID+"/shared-lines", "", "Bearer "+secEndHide, "", oneLine)
	_, bEndStop := doSharedReq(t, env.srv, "POST", "/api/servers/"+svEndHide.ID+"/shared-lines/stop", aliceTok, "", "", `{}`)
	var vEndWithKey store.SharedPageView
	_ = json.Unmarshal(bEndStop, &vEndWithKey)
	if vEndWithKey.TrialState != "ended" || !vEndWithKey.Enabled {
		t.Fatalf("ended trial with active key still listed: want ended + enabled=true, got %+v", vEndWithKey)
	}
	if r, _ := doSharedReq(t, env.srv, "DELETE", "/api/servers/"+svEndHide.ID+"/shared-lines/keys/"+kEndID, aliceTok, "", "", ""); r.StatusCode != http.StatusNoContent {
		t.Fatalf("revoke ended key: want 204, got %d", r.StatusCode)
	}
	_, rawEndNoKey := doSharedReq(t, env.srv, "GET", "/api/servers/"+svEndHide.ID+"/shared-lines", aliceTok, "", "", "")
	var vEndNoKey store.SharedPageView
	_ = json.Unmarshal(rawEndNoKey, &vEndNoKey)
	if vEndNoKey.TrialState != "ended" || vEndNoKey.Enabled {
		t.Fatalf("ended trial with no active keys: want ended + enabled=false, got %+v", vEndNoKey)
	}

	// After the end: a NEW key made by the owner starts a fresh week on its first non-empty lines, with old votes gone; old key stays 409.
	_, secNew := mintSharedKeyViaAPI(t, env.srv, svKeep.ID, aliceTok, "Alpha Team")
	// Empty PUT with new key does NOT restart.
	if r, _ := doSharedReq(t, env.srv, "PUT", "/api/servers/"+svKeep.ID+"/shared-lines", "", "Bearer "+secNew, "", `{"v":1,"lines":[]}`); r.StatusCode != http.StatusConflict {
		t.Fatalf("empty PUT with new key after end: want 409, got %d", r.StatusCode)
	}
	// First non-empty PUT with new key starts a brand-new week!
	if r, b := doSharedReq(t, env.srv, "PUT", "/api/servers/"+svKeep.ID+"/shared-lines", "", "Bearer "+secNew, "", oneLine); r.StatusCode != http.StatusOK {
		t.Fatalf("new key non-empty PUT after end: want 200, got %d (%s)", r.StatusCode, string(b))
	}
	// Old key STILL stays refused (409) even during the new week.
	if r, _ := doSharedReq(t, env.srv, "PUT", "/api/servers/"+svKeep.ID+"/shared-lines", "", "Bearer "+secOld, "", oneLine); r.StatusCode != http.StatusConflict {
		t.Fatalf("old key PUT during new week: want 409, got %d", r.StatusCode)
	}
	// New week is active with 1 line, and 7 days later opens fresh review with keepCount=0 (old votes cleared!).
	_, rawNewActive := doSharedReq(t, env.srv, "GET", "/api/servers/"+svKeep.ID+"/shared-lines", aliceTok, "", "", "")
	var vNewActive store.SharedPageView
	_ = json.Unmarshal(rawNewActive, &vNewActive)
	if vNewActive.TrialState != "active" || len(vNewActive.Lines) != 1 {
		t.Fatalf("new week active state unexpected: %+v", vNewActive)
	}
	env.now = env.now.Add(7*24*time.Hour + time.Minute)
	_, rawNewRev := doSharedReq(t, env.srv, "GET", "/api/servers/"+svKeep.ID+"/shared-lines", aliceTok, "", "", "")
	var vNewRev store.SharedPageView
	_ = json.Unmarshal(rawNewRev, &vNewRev)
	if vNewRev.TrialState != "review" || vNewRev.KeepCount != 0 || vNewRev.MyVote != "" {
		t.Fatalf("new week day 7 must have 0 old votes, got %+v", vNewRev)
	}
}

func TestSharedLinesReviewUntilWeekdayConservative(t *testing.T) {
	env := setupSharedLinesEnv(t)
	defer env.cleanup()

	alice, aliceTok := makeSharedUser(t, env.st, "Alice")
	oneLine := `{"v":1,"lines":[{"ref":"ref0000000000001","title":"Shared goal","with":"both","state":"working","waits":"nobody","question":null,"notes":[]}]}`

	// Friday 2026-06-12 at 03:00, 11:00, and 15:00 UTC -> end-12h gives Thursday, Thursday, Friday.
	cases := []struct {
		name    string
		endUTC  time.Time
		wantDay string
	}{
		{"end_0300_utc", time.Date(2026, 6, 12, 3, 0, 0, 0, time.UTC), "Thursday"},
		{"end_1100_utc", time.Date(2026, 6, 12, 11, 0, 0, 0, time.UTC), "Thursday"},
		{"end_1500_utc", time.Date(2026, 6, 12, 15, 0, 0, 0, time.UTC), "Friday"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sv := makeSharedServer(t, env.st, alice, "wd-"+tc.name)
			_, sec := mintSharedKeyViaAPI(t, env.srv, sv.ID, aliceTok, "Alpha Team")
			startAt := tc.endUTC.Add(-store.SharedTrialAutoEndAfter)
			env.now = startAt
			if r, b := doSharedReq(t, env.srv, "PUT", "/api/servers/"+sv.ID+"/shared-lines", "", "Bearer "+sec, "", oneLine); r.StatusCode != http.StatusOK {
				t.Fatalf("seed PUT failed: %d %s", r.StatusCode, string(b))
			}
			// Jump to day 7 + 1m (inside review window).
			env.now = startAt.Add(store.SharedTrialReviewAfter + time.Minute)
			_, raw := doSharedReq(t, env.srv, "GET", "/api/servers/"+sv.ID+"/shared-lines", aliceTok, "", "", "")
			var view store.SharedPageView
			_ = json.Unmarshal(raw, &view)
			if view.TrialState != "review" || view.ReviewUntilWeekday != tc.wantDay {
				t.Fatalf("%s (end=%s): want review/%s, got %s/%q", tc.name, tc.endUTC.Format(time.RFC3339), tc.wantDay, view.TrialState, view.ReviewUntilWeekday)
			}
		})
	}
}

func TestSharedLinesConcurrentPutAndStopNo500(t *testing.T) {
	env := setupSharedLinesEnv(t)
	defer env.cleanup()

	alice, aliceTok := makeSharedUser(t, env.st, "Alice")
	oneLine := `{"v":1,"lines":[{"ref":"ref0000000000001","title":"Shared goal","with":"both","state":"working","waits":"nobody","question":null,"notes":[]}]}`

	for round := 0; round < 3; round++ {
		sv := makeSharedServer(t, env.st, alice, fmt.Sprintf("race-%d", round))
		_, sec := mintSharedKeyViaAPI(t, env.srv, sv.ID, aliceTok, "Alpha Team")
		if r, b := doSharedReq(t, env.srv, "PUT", "/api/servers/"+sv.ID+"/shared-lines", "", "Bearer "+sec, "", oneLine); r.StatusCode != http.StatusOK {
			t.Fatalf("round %d seed PUT: %d %s", round, r.StatusCode, string(b))
		}

		const writers = 10
		start := make(chan struct{})
		var wg sync.WaitGroup
		putStatuses := make([]int, writers)
		var stopStatus int

		for i := 0; i < writers; i++ {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				<-start
				body := fmt.Sprintf(`{"v":1,"lines":[{"ref":"ref00000000000%02d","title":"Line %d","with":"both","state":"working","waits":"nobody","question":null,"notes":[]}]}`, idx, idx)
				resp, _ := doSharedReq(t, env.srv, "PUT", "/api/servers/"+sv.ID+"/shared-lines", "", "Bearer "+sec, "", body)
				putStatuses[idx] = resp.StatusCode
			}(i)
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			resp, _ := doSharedReq(t, env.srv, "POST", "/api/servers/"+sv.ID+"/shared-lines/stop", aliceTok, "", "", `{}`)
			stopStatus = resp.StatusCode
		}()

		close(start)
		wg.Wait()

		if stopStatus != http.StatusOK {
			t.Fatalf("round %d stop: want 200, got %d", round, stopStatus)
		}
		for i, code := range putStatuses {
			if code != http.StatusOK && code != http.StatusConflict {
				t.Fatalf("round %d concurrent PUT %d: want 200 or 409 (never 500), got %d", round, i, code)
			}
		}

		_, rawAfter := doSharedReq(t, env.srv, "GET", "/api/servers/"+sv.ID+"/shared-lines", aliceTok, "", "", "")
		var after store.SharedPageView
		_ = json.Unmarshal(rawAfter, &after)
		if after.TrialState != "ended" || len(after.Lines) != 0 {
			t.Fatalf("round %d after stop: want ended with 0 lines, got %+v", round, after)
		}
		if r, _ := doSharedReq(t, env.srv, "PUT", "/api/servers/"+sv.ID+"/shared-lines", "", "Bearer "+sec, "", oneLine); r.StatusCode != http.StatusConflict {
			t.Fatalf("round %d post-stop PUT: want 409, got %d", round, r.StatusCode)
		}
	}
}

func TestSharedLinesStopBroadcastsToHumanNotPersona(t *testing.T) {
	env := setupSharedLinesEnv(t)
	defer env.cleanup()

	ctx := context.Background()
	alice, aliceTok := makeSharedUser(t, env.st, "Alice")
	bob, bobTok := makeSharedUser(t, env.st, "Bob")
	sv := makeSharedServer(t, env.st, alice, "live-stop")
	if err := env.st.AddServerMember(ctx, sv.ID, bob.ID, "member"); err != nil {
		t.Fatalf("add bob: %v", err)
	}
	persona, err := env.st.CreatePersona(ctx, sv.ID, alice.ID, "bot", "Bot", "host", "bot-1")
	if err != nil {
		t.Fatalf("create persona: %v", err)
	}
	personaKey, err := env.st.MintPersonaKey(ctx, persona.ID, "k")
	if err != nil {
		t.Fatalf("create persona key: %v", err)
	}

	_, sec := mintSharedKeyViaAPI(t, env.srv, sv.ID, aliceTok, "Alpha Team")
	oneLine := `{"v":1,"lines":[{"ref":"ref0000000000001","title":"Shared goal","with":"both","state":"working","waits":"nobody","question":null,"notes":[]}]}`
	if r, b := doSharedReq(t, env.srv, "PUT", "/api/servers/"+sv.ID+"/shared-lines", "", "Bearer "+sec, "", oneLine); r.StatusCode != http.StatusOK {
		t.Fatalf("seed PUT: %d %s", r.StatusCode, string(b))
	}

	wsURL := "ws" + strings.TrimPrefix(env.srv.URL, "http") + "/gateway"
	bobHdr := http.Header{
		"Cookie": {"chattermax_session=" + bobTok},
		"Origin": {env.srv.URL},
	}
	bobWS, _, err := websocket.DefaultDialer.Dial(wsURL, bobHdr)
	if err != nil {
		t.Fatalf("dial bob ws: %v", err)
	}
	defer bobWS.Close()
	// Drain initial ready frame for Bob.
	_ = bobWS.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, _, err := bobWS.ReadMessage(); err != nil {
		t.Fatalf("read bob ready: %v", err)
	}

	botWS, _, err := websocket.DefaultDialer.Dial(wsURL+"?key="+personaKey, nil)
	if err != nil {
		t.Fatalf("dial bot ws: %v", err)
	}
	defer botWS.Close()
	_ = botWS.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, _, err := botWS.ReadMessage(); err != nil {
		t.Fatalf("read bot ready: %v", err)
	}

	// Alice stops sharing; Bob's second open page gets a shared.lines frame immediately, Bot gets nothing.
	if r, b := doSharedReq(t, env.srv, "POST", "/api/servers/"+sv.ID+"/shared-lines/stop", aliceTok, "", "", `{}`); r.StatusCode != http.StatusOK {
		t.Fatalf("stop: %d %s", r.StatusCode, string(b))
	}

	_ = bobWS.SetReadDeadline(time.Now().Add(2 * time.Second))
	_, rawBob, err := bobWS.ReadMessage()
	if err != nil {
		t.Fatalf("bob did not receive shared.lines frame after stop: %v", err)
	}
	var frame struct {
		Type     string `json:"type"`
		ServerID string `json:"serverId"`
	}
	if err := json.Unmarshal(rawBob, &frame); err != nil {
		t.Fatalf("unmarshal bob frame: %v", err)
	}
	if frame.Type != "shared.lines" || frame.ServerID != sv.ID {
		t.Fatalf("want shared.lines for %s, got %+v", sv.ID, frame)
	}

	// Twin: persona socket must NOT receive any shared.lines frame.
	_ = botWS.SetReadDeadline(time.Now().Add(200 * time.Millisecond))
	if _, rawBot, err := botWS.ReadMessage(); err == nil {
		t.Fatalf("persona unexpectedly received frame after shared stop: %s", string(rawBot))
	}
}
