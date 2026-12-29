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
	"testing"
	"time"

	"github.com/cpuchip/ai-chattermax/internal/auth"
	"github.com/cpuchip/ai-chattermax/internal/db"
	"github.com/cpuchip/ai-chattermax/internal/dnd"
	"github.com/cpuchip/ai-chattermax/internal/gateway"
	"github.com/cpuchip/ai-chattermax/internal/store"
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
	gw := gateway.NewHandler(hub, st, authSvc.UserFromRequest, dnd.New("", ""))

	env := &sharedTestEnv{
		st:  st,
		api: api,
		now: time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC),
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

	// Build 41 valid lines for max-lines test.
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
			// Verify the original line stayed intact.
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

	// Positive twin: exact boundary lengths (120 title, 200 question, 60 choice, 160 against, 500 note, 5 notes) pass.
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

	// Mint a persona key on Server A.
	persona, err := env.st.CreatePersona(ctx, svA.ID, alice.ID, "helper", "Helper", "host", "helper-1")
	if err != nil {
		t.Fatalf("create persona: %v", err)
	}
	personaKey, err := env.st.MintPersonaKey(ctx, persona.ID, "test")
	if err != nil {
		t.Fatalf("mint persona key: %v", err)
	}

	// Owner mints a shared-lines key; non-owner Bob gets 403; stranger Cora gets 404.
	if r, _ := doSharedReq(t, env.srv, "POST", "/api/servers/"+svA.ID+"/shared-lines/keys", bobTok, "", "", `{"teamName":"Bob Team"}`); r.StatusCode != http.StatusForbidden {
		t.Fatalf("member mint key: want 403, got %d", r.StatusCode)
	}
	if r, _ := doSharedReq(t, env.srv, "GET", "/api/servers/"+svA.ID+"/shared-lines/keys", bobTok, "", "", ""); r.StatusCode != http.StatusForbidden {
		t.Fatalf("member list keys: want 403, got %d", r.StatusCode)
	}
	if r, _ := doSharedReq(t, env.srv, "GET", "/api/servers/"+svA.ID+"/shared-lines", coraTok, "", "", ""); r.StatusCode != http.StatusNotFound {
		t.Fatalf("stranger GET shared page: want 404, got %d", r.StatusCode)
	}
	if r, _ := doSharedReq(t, env.srv, "POST", "/api/servers/"+svA.ID+"/shared-lines/trial", coraTok, "", "", `{"choice":"keep"}`); r.StatusCode != http.StatusNotFound {
		t.Fatalf("stranger POST trial: want 404, got %d", r.StatusCode)
	}
	if r, _ := doSharedReq(t, env.srv, "GET", "/api/servers/"+svA.ID+"/shared-lines/keys", coraTok, "", "", ""); r.StatusCode != http.StatusNotFound {
		t.Fatalf("stranger GET keys: want 404, got %d", r.StatusCode)
	}

	keyID, secret := mintSharedKeyViaAPI(t, env.srv, svA.ID, aliceTok, "Alpha Team")

	// Listing keys never returns the plaintext secret again.
	listResp, listRaw := doSharedReq(t, env.srv, "GET", "/api/servers/"+svA.ID+"/shared-lines/keys", aliceTok, "", "", "")
	if listResp.StatusCode != http.StatusOK {
		t.Fatalf("owner list keys: want 200, got %d", listResp.StatusCode)
	}
	if bytes.Contains(listRaw, []byte(secret)) {
		t.Fatalf("key list leaked raw secret!")
	}

	// Persona key gets 403 on every shared-lines endpoint (both Bearer and ?key=).
	validPayload := `{"v":1,"lines":[{"ref":"ref0000000000001","title":"Ship speed","with":"us","state":"working","waits":"nobody","question":null,"notes":[]}]}`
	for _, tc := range []struct{ method, path, authHdr, qKey, body string }{
		{"GET", "/api/servers/" + svA.ID + "/shared-lines", "Bearer " + personaKey, "", ""},
		{"GET", "/api/servers/" + svA.ID + "/shared-lines", "", personaKey, ""},
		{"PUT", "/api/servers/" + svA.ID + "/shared-lines", "Bearer " + personaKey, "", validPayload},
		{"POST", "/api/servers/" + svA.ID + "/shared-lines/trial", "Bearer " + personaKey, "", `{"choice":"keep"}`},
		{"GET", "/api/servers/" + svA.ID + "/shared-lines/keys", "Bearer " + personaKey, "", ""},
		{"POST", "/api/servers/" + svA.ID + "/shared-lines/keys", "Bearer " + personaKey, "", `{"teamName":"X"}`},
	} {
		r, b := doSharedReq(t, env.srv, tc.method, tc.path, "", tc.authHdr, tc.qKey, tc.body)
		if r.StatusCode != http.StatusForbidden {
			t.Fatalf("persona %s %s: want 403, got %d (%s)", tc.method, tc.path, r.StatusCode, string(b))
		}
	}

	// Human cookie (even owner Alice) gets 403 on PUT.
	if r, _ := doSharedReq(t, env.srv, "PUT", "/api/servers/"+svA.ID+"/shared-lines", aliceTok, "", "", validPayload); r.StatusCode != http.StatusForbidden {
		t.Fatalf("human cookie PUT: want 403, got %d", r.StatusCode)
	}

	// Shared-lines key gets 403 everywhere else (including lowercase bearer, ?key=, and another server).
	for _, tc := range []struct{ method, path, authHdr, qKey, body string }{
		{"GET", "/api/me", "Bearer " + secret, "", ""},
		{"GET", "/api/me", "bearer " + secret, "", ""},
		{"GET", "/api/servers", "Bearer " + secret, "", ""},
		{"GET", "/api/servers/" + svA.ID + "/shared-lines", "Bearer " + secret, "", ""},
		{"POST", "/api/servers/" + svA.ID + "/shared-lines/trial", "Bearer " + secret, "", `{"choice":"keep"}`},
		{"GET", "/api/servers/" + svA.ID + "/shared-lines/keys", "Bearer " + secret, "", ""},
		{"GET", "/api/persona/rooms", "Bearer " + secret, "", ""},
		{"GET", "/api/persona/rooms", "", secret, ""},
		{"GET", "/gateway", "Bearer " + secret, "", ""},
		{"GET", "/gateway", "", secret, ""},
		{"PUT", "/api/servers/" + svA.ID + "/shared-lines", "", secret, validPayload},
		{"PUT", "/api/servers/" + svB.ID + "/shared-lines", "Bearer " + secret, "", validPayload},
	} {
		r, b := doSharedReq(t, env.srv, tc.method, tc.path, "", tc.authHdr, tc.qKey, tc.body)
		if r.StatusCode != http.StatusForbidden {
			t.Fatalf("shared-lines key %s %s: want 403, got %d (%s)", tc.method, tc.path, r.StatusCode, string(b))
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
	if len(view.Lines) != 1 || view.Lines[0].TeamName != "Alpha Team" {
		t.Fatalf("unexpected view for Bob: %+v", view)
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
}

func TestSharedLinesOrderingFreshnessAndNoLongerShared(t *testing.T) {
	env := setupSharedLinesEnv(t)
	defer env.cleanup()

	alice, aliceTok := makeSharedUser(t, env.st, "Alice")
	sv := makeSharedServer(t, env.st, alice, "order")
	_, secret := mintSharedKeyViaAPI(t, env.srv, sv.ID, aliceTok, "Alpha Team")

	// Before any sync: copyAge is "none".
	_, raw0 := doSharedReq(t, env.srv, "GET", "/api/servers/"+sv.ID+"/shared-lines", aliceTok, "", "", "")
	var v0 store.SharedPageView
	_ = json.Unmarshal(raw0, &v0)
	if v0.CopyAge != "none" || v0.TrialState != "not_started" {
		t.Fatalf("before sync: want none/not_started, got %s/%s", v0.CopyAge, v0.TrialState)
	}

	payload := `{
		"v": 1,
		"lines": [
			{"ref":"ref0000000000005","title":"Retired task","with":"us","state":"no_longer_shared","waits":"nobody","question":null,"notes":[]},
			{"ref":"ref0000000000004","title":"Finished task","with":"us","state":"done","waits":"nobody","question":null,"notes":[]},
			{"ref":"ref0000000000003","title":"Planned task","with":"them","state":"planned","waits":"nobody","question":null,"notes":[]},
			{"ref":"ref0000000000002","title":"Working task","with":"us","state":"working","waits":"nobody","question":null,"notes":[]},
			{"ref":"ref0000000000001","title":"Needs a person","with":"both","state":"waiting","waits":"a_person","question":{"text":"Pick a color","choices":["Blue","Gold"],"against":"Gold is brighter at night"},"notes":[{"text":"Ready for input"}]}
		]
	}`
	if r, b := doSharedReq(t, env.srv, "PUT", "/api/servers/"+sv.ID+"/shared-lines", "", "Bearer "+secret, "", payload); r.StatusCode != http.StatusOK {
		t.Fatalf("PUT failed: %d %s", r.StatusCode, string(b))
	}

	_, raw1 := doSharedReq(t, env.srv, "GET", "/api/servers/"+sv.ID+"/shared-lines", aliceTok, "", "", "")
	// Ensure no exact timestamps or date strings leak in the human-facing JSON.
	rawStr := string(raw1)
	for _, forbidden := range []string{"2026-", "updatedAt", "createdAt", "lastSyncAt", "noLongerSharedSince"} {
		if strings.Contains(rawStr, forbidden) {
			t.Fatalf("GET shared-lines leaked timestamp/meta %q in %s", forbidden, rawStr)
		}
	}
	var v1 store.SharedPageView
	_ = json.Unmarshal(raw1, &v1)
	if v1.CopyAge != "today" {
		t.Fatalf("want copyAge=today, got %q", v1.CopyAge)
	}
	wantOrder := []string{"ref0000000000001", "ref0000000000002", "ref0000000000003", "ref0000000000004", "ref0000000000005"}
	if len(v1.Lines) != len(wantOrder) {
		t.Fatalf("want %d lines, got %d", len(wantOrder), len(v1.Lines))
	}
	for i, w := range wantOrder {
		if v1.Lines[i].Ref != w {
			t.Fatalf("index %d: want %s, got %s", i, w, v1.Lines[i].Ref)
		}
	}

	// At +12h, resend the same payload: no_longer_shared still visible at +23h (original timer preserved).
	env.now = env.now.Add(12 * time.Hour)
	if r, _ := doSharedReq(t, env.srv, "PUT", "/api/servers/"+sv.ID+"/shared-lines", "", "Bearer "+secret, "", payload); r.StatusCode != http.StatusOK {
		t.Fatalf("resend +12h failed: %d", r.StatusCode)
	}
	env.now = env.now.Add(11 * time.Hour) // +23h total
	_, raw23 := doSharedReq(t, env.srv, "GET", "/api/servers/"+sv.ID+"/shared-lines", aliceTok, "", "", "")
	var v23 store.SharedPageView
	_ = json.Unmarshal(raw23, &v23)
	if len(v23.Lines) != 5 {
		t.Fatalf("at +23h: want 5 lines (no_longer_shared still visible), got %d", len(v23.Lines))
	}

	// At +24h01m: no_longer_shared is gone!
	env.now = env.now.Add(61 * time.Minute)
	_, raw24 := doSharedReq(t, env.srv, "GET", "/api/servers/"+sv.ID+"/shared-lines", aliceTok, "", "", "")
	var v24 store.SharedPageView
	_ = json.Unmarshal(raw24, &v24)
	if len(v24.Lines) != 4 {
		t.Fatalf("at +24h01m: want 4 lines (no_longer_shared expired), got %d", len(v24.Lines))
	}

	// At +27h: resending the same payload does NOT resurrect the expired no_longer_shared line.
	env.now = env.now.Add(3 * time.Hour)
	if r, _ := doSharedReq(t, env.srv, "PUT", "/api/servers/"+sv.ID+"/shared-lines", "", "Bearer "+secret, "", payload); r.StatusCode != http.StatusOK {
		t.Fatalf("resend +27h failed: %d", r.StatusCode)
	}
	_, raw27 := doSharedReq(t, env.srv, "GET", "/api/servers/"+sv.ID+"/shared-lines", aliceTok, "", "", "")
	var v27 store.SharedPageView
	_ = json.Unmarshal(raw27, &v27)
	if len(v27.Lines) != 4 {
		t.Fatalf("at +27h after resend: retired line must stay gone, got %d lines", len(v27.Lines))
	}

	// Advance +25h without syncing: copyAge becomes "older".
	env.now = env.now.Add(25 * time.Hour)
	_, rawOld := doSharedReq(t, env.srv, "GET", "/api/servers/"+sv.ID+"/shared-lines", aliceTok, "", "", "")
	var vOld store.SharedPageView
	_ = json.Unmarshal(rawOld, &vOld)
	if vOld.CopyAge != "older" {
		t.Fatalf("after 25h without sync: want copyAge=older, got %q", vOld.CopyAge)
	}
}

func TestSharedLinesSevenDayTrial(t *testing.T) {
	env := setupSharedLinesEnv(t)
	defer env.cleanup()
	ctx := context.Background()

	alice, aliceTok := makeSharedUser(t, env.st, "Alice")
	bob, bobTok := makeSharedUser(t, env.st, "Bob")
	oneLine := `{"v":1,"lines":[{"ref":"ref0000000000001","title":"Shared goal","with":"both","state":"working","waits":"nobody","question":null,"notes":[]}]}`

	// Scenario 1: Both keep after 7 days.
	svKeep := makeSharedServer(t, env.st, alice, "keep")
	_ = env.st.AddServerMember(ctx, svKeep.ID, bob.ID, "member")
	_, secKeep := mintSharedKeyViaAPI(t, env.srv, svKeep.ID, aliceTok, "Alpha Team")

	// Empty PUT does NOT start the 7-day clock.
	if r, _ := doSharedReq(t, env.srv, "PUT", "/api/servers/"+svKeep.ID+"/shared-lines", "", "Bearer "+secKeep, "", `{"v":1,"lines":[]}`); r.StatusCode != http.StatusOK {
		t.Fatalf("empty PUT failed: %d", r.StatusCode)
	}
	_, rawEmpty := doSharedReq(t, env.srv, "GET", "/api/servers/"+svKeep.ID+"/shared-lines", aliceTok, "", "", "")
	var vEmpty store.SharedPageView
	_ = json.Unmarshal(rawEmpty, &vEmpty)
	if vEmpty.TrialState != "not_started" {
		t.Fatalf("empty PUT must not start trial, got %q", vEmpty.TrialState)
	}

	// First real line starts the 7-day clock.
	if r, _ := doSharedReq(t, env.srv, "PUT", "/api/servers/"+svKeep.ID+"/shared-lines", "", "Bearer "+secKeep, "", oneLine); r.StatusCode != http.StatusOK {
		t.Fatalf("first real PUT failed: %d", r.StatusCode)
	}
	if r, _ := doSharedReq(t, env.srv, "POST", "/api/servers/"+svKeep.ID+"/shared-lines/trial", aliceTok, "", "", `{"choice":"keep"}`); r.StatusCode != http.StatusConflict {
		t.Fatalf("vote before day 7: want 409, got %d", r.StatusCode)
	}

	// Scenario 2: One says let_go on day 7 -> ended immediately, lines deleted, PUT refused.
	svLetGo := makeSharedServer(t, env.st, alice, "letgo")
	_ = env.st.AddServerMember(ctx, svLetGo.ID, bob.ID, "member")
	_, secLetGo := mintSharedKeyViaAPI(t, env.srv, svLetGo.ID, aliceTok, "Alpha Team")
	_, _ = doSharedReq(t, env.srv, "PUT", "/api/servers/"+svLetGo.ID+"/shared-lines", "", "Bearer "+secLetGo, "", oneLine)

	// Scenario 3: Only one person keeps before day 8 -> auto-ended on day 8.
	svExpire := makeSharedServer(t, env.st, alice, "expire")
	_ = env.st.AddServerMember(ctx, svExpire.ID, bob.ID, "member")
	_, secExpire := mintSharedKeyViaAPI(t, env.srv, svExpire.ID, aliceTok, "Alpha Team")
	_, _ = doSharedReq(t, env.srv, "PUT", "/api/servers/"+svExpire.ID+"/shared-lines", "", "Bearer "+secExpire, "", oneLine)

	// Jump to day 7 + 1 minute.
	env.now = env.now.Add(7*24*time.Hour + time.Minute)

	// svKeep: Alice votes keep -> still review (keepCount=1); Bob votes keep -> kept!
	rA, bA := doSharedReq(t, env.srv, "POST", "/api/servers/"+svKeep.ID+"/shared-lines/trial", aliceTok, "", "", `{"choice":"keep"}`)
	if rA.StatusCode != http.StatusOK {
		t.Fatalf("Alice keep vote: want 200, got %d (%s)", rA.StatusCode, string(bA))
	}
	var vA store.SharedPageView
	_ = json.Unmarshal(bA, &vA)
	if vA.TrialState != "review" || vA.KeepCount != 1 || vA.MyVote != "keep" {
		t.Fatalf("after 1 keep: want review/1/keep, got %+v", vA)
	}
	rB, bB := doSharedReq(t, env.srv, "POST", "/api/servers/"+svKeep.ID+"/shared-lines/trial", bobTok, "", "", `{"choice":"keep"}`)
	if rB.StatusCode != http.StatusOK {
		t.Fatalf("Bob keep vote: want 200, got %d (%s)", rB.StatusCode, string(bB))
	}
	var vB store.SharedPageView
	_ = json.Unmarshal(bB, &vB)
	if vB.TrialState != "kept" || len(vB.Lines) != 1 {
		t.Fatalf("after 2 keeps: want kept with 1 line, got %+v", vB)
	}

	// svLetGo: Alice says keep, Bob says let_go -> immediately ended & lines deleted.
	_, _ = doSharedReq(t, env.srv, "POST", "/api/servers/"+svLetGo.ID+"/shared-lines/trial", aliceTok, "", "", `{"choice":"keep"}`)
	rLG, bLG := doSharedReq(t, env.srv, "POST", "/api/servers/"+svLetGo.ID+"/shared-lines/trial", bobTok, "", "", `{"choice":"let_go"}`)
	if rLG.StatusCode != http.StatusOK {
		t.Fatalf("Bob let_go: want 200, got %d (%s)", rLG.StatusCode, string(bLG))
	}
	var vLG store.SharedPageView
	_ = json.Unmarshal(bLG, &vLG)
	if vLG.TrialState != "ended" || len(vLG.Lines) != 0 {
		t.Fatalf("after let_go: want ended with 0 lines, got %+v", vLG)
	}
	// Further PUT after trial ended must be refused (409) and keep 0 lines.
	if r, _ := doSharedReq(t, env.srv, "PUT", "/api/servers/"+svLetGo.ID+"/shared-lines", "", "Bearer "+secLetGo, "", oneLine); r.StatusCode != http.StatusConflict {
		t.Fatalf("PUT after trial ended: want 409, got %d", r.StatusCode)
	}

	// svExpire: only Alice votes keep on day 7; jump past day 8 -> auto-ended & lines deleted.
	_, _ = doSharedReq(t, env.srv, "POST", "/api/servers/"+svExpire.ID+"/shared-lines/trial", aliceTok, "", "", `{"choice":"keep"}`)
	env.now = env.now.Add(24 * time.Hour) // day 8 + 1m
	_, bExp := doSharedReq(t, env.srv, "GET", "/api/servers/"+svExpire.ID+"/shared-lines", bobTok, "", "", "")
	var vExp store.SharedPageView
	_ = json.Unmarshal(bExp, &vExp)
	if vExp.TrialState != "ended" || len(vExp.Lines) != 0 {
		t.Fatalf("after day 8 with <2 keeps: want ended with 0 lines, got %+v", vExp)
	}
}
