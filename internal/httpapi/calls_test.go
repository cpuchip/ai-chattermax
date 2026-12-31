package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cpuchip/ai-chattermax/internal/auth"
	"github.com/cpuchip/ai-chattermax/internal/call"
	"github.com/cpuchip/ai-chattermax/internal/dnd"
)

func TestCallsHTTPDisabledWhenEmpty(t *testing.T) {
	st, ctx := setupReadMarkTestDB(t)
	suf := strconv.FormatInt(time.Now().UnixNano(), 36)

	alice, err := st.UpsertUserBySubject(ctx, "call-off-alice-"+suf, "Alice", "", "")
	if err != nil {
		t.Fatal(err)
	}
	sv, err := st.CreateServer(ctx, "call-off-sv-"+suf, "Call Off Server", alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	rm, err := st.CreateRoom(ctx, sv.ID, "general", "general", "public", "", alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	aliceTok, _ := st.CreateSession(ctx, alice.ID)

	authSvc := auth.NewService(st, auth.NewAuthenticator("dev", ""), "", false)
	api := New(st, "dev", dnd.New("", ""))
	// Calls NOT configured (nil manager/quiet/proxy).
	protected := http.NewServeMux()
	api.Register(protected)
	root := http.NewServeMux()
	root.HandleFunc("GET /api/config", api.ConfigHandler)
	api.RegisterCallPublic(root)
	root.Handle("/api/", authSvc.Required(protected))

	// /api/config reports callsEnabled: false.
	rec := httptest.NewRecorder()
	root.ServeHTTP(rec, httptest.NewRequest("GET", "/api/config", nil))
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"callsEnabled":false`) {
		t.Fatalf("expected callsEnabled:false, got %d %s", rec.Code, rec.Body.String())
	}

	// All call endpoints return 404 when disabled.
	for _, tc := range []struct{ method, path string }{
		{"GET", "/api/rooms/" + rm.ID + "/call"},
		{"POST", "/api/rooms/" + rm.ID + "/call/join"},
		{"GET", "/api/servers/" + sv.ID + "/calls"},
		{"GET", "/call/rtc/validate"},
		{"POST", "/call/quiet"},
	} {
		req := httptest.NewRequest(tc.method, tc.path, nil)
		req.Header.Set("Cookie", "chattermax_session="+aliceTok)
		rr := httptest.NewRecorder()
		root.ServeHTTP(rr, req)
		if rr.Code != http.StatusNotFound {
			t.Fatalf("%s %s when disabled: got %d want 404", tc.method, tc.path, rr.Code)
		}
	}
}

func TestCallsHTTPAuthAccessRevocationAndLogoutKick(t *testing.T) {
	st, ctx := setupReadMarkTestDB(t)
	suf := strconv.FormatInt(time.Now().UnixNano(), 36)

	alice, _ := st.UpsertUserBySubject(ctx, "call-alice-"+suf, "Alice", "", "")
	bob, _ := st.UpsertUserBySubject(ctx, "call-bob-"+suf, "Bob", "", "")
	cora, _ := st.UpsertUserBySubject(ctx, "call-cora-"+suf, "Cora", "", "")
	sv, _ := st.CreateServer(ctx, "call-sv-"+suf, "Calls Server", alice.ID)
	_ = st.AddServerMember(ctx, sv.ID, bob.ID, "member")
	// Cora is NOT a member of sv.
	priv, err := st.CreateRoom(ctx, sv.ID, "vault", "vault", "private", "", alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.AddRoomMember(ctx, priv.ID, alice.ID, "moderator"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddPrivateRoomMember(ctx, priv.ID, alice.ID, bob.ID); err != nil {
		t.Fatal(err)
	}
	persona, _ := st.CreatePersona(ctx, sv.ID, alice.ID, "helper-"+suf, "Helper", "", "claude")
	rawKey, _ := st.MintPersonaKey(ctx, persona.ID, "k1")

	aliceTok, _ := st.CreateSession(ctx, alice.ID)
	bobTok, _ := st.CreateSession(ctx, bob.ID)
	coraTok, _ := st.CreateSession(ctx, cora.ID)

	// Fake LiveKit server.
	lk := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/twirp/livekit.RoomService/") {
			_, _ = w.Write([]byte(`{}`))
			return
		}
		if r.URL.Path == "/rtc/validate" {
			if r.Header.Get("Cookie") != "" || r.Header.Get("Authorization") != "" || r.Header.Get("X-Forwarded-For") != "" {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte("leaked header"))
				return
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("ok"))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer lk.Close()

	authSvc := auth.NewService(st, auth.NewAuthenticator("dev", ""), "", false)
	api := New(st, "dev", dnd.New("", ""))
	mgr := call.NewManager(call.ManagerConfig{
		URL:    lk.URL,
		Key:    "k1",
		Secret: "secret-0123456789abcdef0123456789",
	}, st, nil, nil)
	mgr.PollOnce(ctx)
	proxy := call.NewProxy(mgr, authSvc.UserFromRequest)
	authSvc.OnLogout = func(lctx context.Context, userID string) {
		mgr.KickUserEverywhere(lctx, userID, "signed_out", "You signed out.")
	}
	api.SetCallService(mgr, nil, proxy)

	protected := http.NewServeMux()
	api.Register(protected)
	root := http.NewServeMux()
	root.HandleFunc("GET /api/config", api.ConfigHandler)
	root.HandleFunc("POST /api/auth/logout", authSvc.LogoutHandler)
	api.RegisterCallPublic(root)
	root.Handle("/api/", authSvc.Required(protected))

	doJSON := func(method, path, sess, apiKey string, body any) *httptest.ResponseRecorder {
		var buf bytes.Buffer
		if body != nil {
			_ = json.NewEncoder(&buf).Encode(body)
		}
		req := httptest.NewRequest(method, "http://chat.test"+path, &buf)
		if sess != "" {
			req.Header.Set("Cookie", "chattermax_session="+sess)
		}
		if apiKey != "" {
			req.Header.Set("Authorization", "Bearer "+apiKey)
		}
		req.Header.Set("Origin", "http://chat.test")
		rr := httptest.NewRecorder()
		root.ServeHTTP(rr, req)
		return rr
	}

	// 1. Persona key is refused (401 on protected /api/ or 403 if combined with cookie).
	if rr := doJSON("POST", "/api/rooms/"+priv.ID+"/call/join", "", rawKey, nil); rr.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for persona-only join, got %d", rr.Code)
	}
	if rr := doJSON("POST", "/api/rooms/"+priv.ID+"/call/join", aliceTok, rawKey, nil); rr.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for persona header join, got %d", rr.Code)
	}

	// 2. Non-member Cora gets 404.
	if rr := doJSON("POST", "/api/rooms/"+priv.ID+"/call/join", coraTok, "", nil); rr.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for outsider Cora, got %d", rr.Code)
	}

	// 3. Alice & Bob join; Bob's /call/rtc/validate passes cleanly.
	rA := doJSON("POST", "/api/rooms/"+priv.ID+"/call/join", aliceTok, "", map[string]any{"clientId": "a1"})
	if rA.Code != 200 {
		t.Fatalf("Alice join failed: %d %s", rA.Code, rA.Body.String())
	}
	rB := doJSON("POST", "/api/rooms/"+priv.ID+"/call/join", bobTok, "", map[string]any{"clientId": "b1"})
	if rB.Code != 200 {
		t.Fatalf("Bob join failed: %d %s", rB.Code, rB.Body.String())
	}
	var joinA, joinB call.JoinResult
	_ = json.Unmarshal(rA.Body.Bytes(), &joinA)
	_ = json.Unmarshal(rB.Body.Bytes(), &joinB)

	valReq := httptest.NewRequest("GET", "http://chat.test/call/rtc/validate?access_token="+joinB.Token, nil)
	valReq.Header.Set("Cookie", "chattermax_session="+bobTok)
	valReq.Header.Set("Origin", "http://chat.test")
	valReq.Header.Set("X-Forwarded-For", "198.51.100.1")
	valRR := httptest.NewRecorder()
	root.ServeHTTP(valRR, valReq)
	if valRR.Code != 200 {
		t.Fatalf("Bob /call/rtc/validate failed: %d %s", valRR.Code, valRR.Body.String())
	}

	// 4. Alice removes Bob from the locked room -> Bob is kicked immediately and his ticket is refused at /call/rtc/validate!
	rmRR := doJSON("DELETE", "/api/rooms/"+priv.ID+"/members/"+bob.ID, aliceTok, "", nil)
	if rmRR.Code != http.StatusNoContent {
		t.Fatalf("removeRoomMember failed: %d %s", rmRR.Code, rmRR.Body.String())
	}
	valRR2 := httptest.NewRecorder()
	root.ServeHTTP(valRR2, valReq)
	if valRR2.Code != http.StatusForbidden {
		t.Fatalf("expected kicked Bob's ticket to be refused at /call/rtc/validate, got %d", valRR2.Code)
	}
	if len(mgr.State(priv.ID).Participants) != 1 {
		t.Fatalf("expected only Alice remaining in call, got %+v", mgr.State(priv.ID).Participants)
	}

	// 5. Alice signs out -> kicked out immediately, call ends (last person left), and her ticket is refused!
	loRR := doJSON("POST", "/api/auth/logout", aliceTok, "", nil)
	if loRR.Code != http.StatusNoContent {
		t.Fatalf("logout failed: %d", loRR.Code)
	}
	if mgr.State(priv.ID).Active {
		t.Fatalf("expected call to end when last participant signed out")
	}
	valA := httptest.NewRequest("GET", "http://chat.test/call/rtc/validate?access_token="+joinA.Token, nil)
	valA.Header.Set("Cookie", "chattermax_session="+aliceTok)
	valA.Header.Set("Origin", "http://chat.test")
	valARR := httptest.NewRecorder()
	root.ServeHTTP(valARR, valA)
	if valARR.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 after sign-out, got %d", valARR.Code)
	}
}
