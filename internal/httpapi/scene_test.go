package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	static "github.com/cpuchip/ai-chattermax"
	"github.com/cpuchip/ai-chattermax/internal/auth"
	"github.com/cpuchip/ai-chattermax/internal/db"
	"github.com/cpuchip/ai-chattermax/internal/gateway"
	"github.com/cpuchip/ai-chattermax/internal/store"
	"github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5/pgxpool"
)

type sceneEnv struct {
	pool      *pgxpool.Pool
	st        *store.Store
	hub       *gateway.Hub
	srv       *httptest.Server
	tokens    map[string]string
	sv        store.Server
	room      store.Room
	alice     store.User
	erin      store.User
	bob       store.User
	cora      store.User
	helper    store.Persona
	helperKey string
}

func setupSceneEnv(t *testing.T) (*sceneEnv, func()) {
	t.Helper()
	dsn := os.Getenv("CHATTERMAX_TEST_DSN")
	if dsn == "" {
		t.Skip("CHATTERMAX_TEST_DSN not set")
	}
	ctx := context.Background()
	pool, err := db.Open(ctx, dsn)
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	if err := db.Migrate(ctx, pool, static.Migrations); err != nil {
		pool.Close()
		t.Fatalf("migrate: %v", err)
	}
	st := store.New(pool)
	tag := fmt.Sprintf("%d", time.Now().UnixNano())

	alice, err := st.UpsertUserBySubject(ctx, "sc-owner-"+tag, "Alice", "", "")
	if err != nil {
		t.Fatal(err)
	}
	erin, err := st.UpsertUserBySubject(ctx, "sc-admin-"+tag, "Erin", "", "")
	if err != nil {
		t.Fatal(err)
	}
	bob, err := st.UpsertUserBySubject(ctx, "sc-member-"+tag, "Bob", "", "")
	if err != nil {
		t.Fatal(err)
	}
	cora, err := st.UpsertUserBySubject(ctx, "sc-stranger-"+tag, "Cora", "", "")
	if err != nil {
		t.Fatal(err)
	}

	sv, err := st.CreateServer(ctx, "sc-sv-"+tag, "Scene Hall", alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.AddServerMember(ctx, sv.ID, erin.ID, "admin"); err != nil {
		t.Fatal(err)
	}
	if err := st.AddServerMember(ctx, sv.ID, bob.ID, "member"); err != nil {
		t.Fatal(err)
	}
	if err := st.AddServerMember(ctx, sv.ID, cora.ID, "member"); err != nil {
		t.Fatal(err)
	}

	room, err := st.CreateRoom(ctx, sv.ID, "bridge-"+tag, "Bridge", "private", "", alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.AddRoomMember(ctx, room.ID, alice.ID, "moderator"); err != nil {
		t.Fatal(err)
	}
	if err := st.AddRoomMember(ctx, room.ID, erin.ID, "member"); err != nil {
		t.Fatal(err)
	}
	if err := st.AddRoomMember(ctx, room.ID, bob.ID, "member"); err != nil {
		t.Fatal(err)
	}
	// Cora is intentionally NOT a member of this private room.

	helper, err := st.CreatePersona(ctx, sv.ID, alice.ID, "helper-"+tag, "Helper", "", "host")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.GrantPersonaRoom(ctx, helper.ID, room.ID, alice.ID); err != nil {
		t.Fatal(err)
	}
	helperKey, err := st.MintPersonaKey(ctx, helper.ID, "k1")
	if err != nil {
		t.Fatal(err)
	}

	tokens := map[string]string{}
	for k, u := range map[string]store.User{"alice": alice, "erin": erin, "bob": bob, "cora": cora} {
		tok, err := st.CreateSession(ctx, u.ID)
		if err != nil {
			t.Fatal(err)
		}
		tokens[k] = tok
	}

	hub := gateway.NewHub()
	hub.SetRoomAccessChecker(func(ctx context.Context, roomID string, who gateway.Participant) (bool, error) {
		if who.Kind == "human" {
			return st.UserCanAccessRoom(ctx, roomID, who.ID)
		}
		if who.Kind == "persona" {
			return st.PersonaCanAccessRoom(ctx, who.ID, roomID)
		}
		return false, nil
	})
	hub.SetRoomPeopleOnlyChecker(func(ctx context.Context, roomID string) (bool, error) {
		rm, err := st.GetRoom(ctx, roomID)
		if err != nil {
			return false, err
		}
		return rm.PeopleOnly, nil
	})
	authSvc := auth.NewService(st, auth.NewAuthenticator("google", ""), "", false)
	api := New(st, "google", nil)
	api.SetAccessSyncer(hub)
	api.SetSceneHub(hub)
	api.SetCardUserResolver(authSvc.UserFromRequest)
	gw := gateway.NewHandler(hub, st, authSvc.UserFromRequest, nil)

	protected := http.NewServeMux()
	api.Register(protected)
	root := http.NewServeMux()
	api.RegisterSceneRoutes(root)
	root.Handle("/gateway", gw)
	root.Handle("/api/", authSvc.Required(protected))

	srv := httptest.NewServer(root)
	cleanup := func() {
		srv.Close()
		pool.Close()
	}
	return &sceneEnv{
		pool: pool, st: st, hub: hub, srv: srv, tokens: tokens,
		sv: sv, room: room, alice: alice, erin: erin, bob: bob, cora: cora,
		helper: helper, helperKey: helperKey,
	}, cleanup
}

func doSceneHTTP(t *testing.T, srv *httptest.Server, method, path, cookieTok, bearer, origin string, body any) *http.Response {
	t.Helper()
	var raw []byte
	if body != nil {
		raw, _ = json.Marshal(body)
	}
	req, err := http.NewRequest(method, srv.URL+path, bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	if cookieTok != "" {
		req.AddCookie(&http.Cookie{Name: "chattermax_session", Value: cookieTok})
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

func TestSceneHTTPRolesConcurrencyAndRemovedMember(t *testing.T) {
	env, cleanup := setupSceneEnv(t)
	defer cleanup()
	st, srv, tokens, room, alice, bob, helper, helperKey := env.st, env.srv, env.tokens, env.room, env.alice, env.bob, env.helper, env.helperKey
	ctx := context.Background()

	// Unauthenticated -> 401
	resp := doSceneHTTP(t, srv, "GET", "/api/rooms/"+room.ID+"/scene", "", "", "", nil)
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauth GET scene: got %d want 401", resp.StatusCode)
	}

	// Stranger (Cora) -> 404
	resp = doSceneHTTP(t, srv, "GET", "/api/rooms/"+room.ID+"/scene", tokens["cora"], "", "", nil)
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("stranger GET scene: got %d want 404", resp.StatusCode)
	}

	// Granted agent -> 200 (canEdit: false)
	resp = doSceneHTTP(t, srv, "GET", "/api/rooms/"+room.ID+"/scene", "", helperKey, "", nil)
	var agentGet map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&agentGet)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || agentGet["canEdit"] != false {
		t.Fatalf("agent GET scene: status=%d body=%v", resp.StatusCode, agentGet)
	}

	// Bad origin PUT -> 403
	baseScene := store.SceneDefinition{
		Version: 1, Width: 1600, Height: 900,
		Layers: []store.SceneLayer{{Name: "room-base", File: "", Z: 1}},
		Places: []store.ScenePlace{
			{Name: "chair-1", Kind: "chair", X: 295, Y: 555, W: 270, H: 290, Z: 20, Label: "Chair 1"},
			{Name: "chair-2", Kind: "chair", X: 400, Y: 410, W: 195, H: 215, Z: 20, Label: "Chair 2"},
			{Name: "figure-1", Kind: "figure", X: 520, Y: 310, W: 110, H: 150, Z: 18, Label: "Helper", PersonaID: helper.ID},
		},
	}
	resp = doSceneHTTP(t, srv, "PUT", "/api/rooms/"+room.ID+"/scene", tokens["alice"], "", "https://evil.example", baseScene)
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("bad origin PUT: got %d want 403", resp.StatusCode)
	}

	// Agent PUT -> 403
	resp = doSceneHTTP(t, srv, "PUT", "/api/rooms/"+room.ID+"/scene", "", helperKey, srv.URL, baseScene)
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("agent PUT: got %d want 403", resp.StatusCode)
	}

	// Member (Bob) PUT -> 403
	resp = doSceneHTTP(t, srv, "PUT", "/api/rooms/"+room.ID+"/scene", tokens["bob"], "", srv.URL, baseScene)
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("member PUT: got %d want 403", resp.StatusCode)
	}

	// Stranger (Cora) PUT -> 404
	resp = doSceneHTTP(t, srv, "PUT", "/api/rooms/"+room.ID+"/scene", tokens["cora"], "", srv.URL, baseScene)
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("stranger PUT: got %d want 404", resp.StatusCode)
	}

	// Unsent pending image upload rejected with 400
	pendingAtt, err := st.ReservePendingAttachment(ctx, store.PendingAttachmentInput{
		RoomID: room.ID, UploaderUserID: &alice.ID, Kind: "image", Name: "draft.png", MIME: "image/png", SizeBytes: 42, StorageKey: "draft-" + room.ID,
	}, store.AttachmentReserveLimits{})
	if err != nil {
		t.Fatal(err)
	}
	badScene := baseScene
	badScene.Layers = []store.SceneLayer{{Name: "room-base", File: pendingAtt.ID, Z: 1}}
	resp = doSceneHTTP(t, srv, "PUT", "/api/rooms/"+room.ID+"/scene", tokens["alice"], "", srv.URL, badScene)
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("unsent image PUT: got %d want 400", resp.StatusCode)
	}

	// Sent image in this channel succeeds for Admin (Erin) and Owner (Alice)
	sentAtt, err := st.ReservePendingAttachment(ctx, store.PendingAttachmentInput{
		RoomID: room.ID, UploaderUserID: &alice.ID, Kind: "image", Name: "bg.png", MIME: "image/png", SizeBytes: 64, StorageKey: "bg-" + room.ID,
	}, store.AttachmentReserveLimits{})
	if err != nil {
		t.Fatal(err)
	}
	sentMsg, err := st.InsertRoomMessageWithAttachmentsThread(ctx, room.ID, &alice.ID, nil, nil, nil, nil, "scene layer", []string{sentAtt.ID}, nil)
	if err != nil {
		t.Fatal(err)
	}
	goodScene := baseScene
	goodScene.Layers = []store.SceneLayer{{Name: "room-base", File: sentAtt.ID, Z: 1}}

	resp = doSceneHTTP(t, srv, "PUT", "/api/rooms/"+room.ID+"/scene", tokens["erin"], "", srv.URL, goodScene)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("admin PUT valid scene: got %d want 200", resp.StatusCode)
	}

	// Delete the message carrying the layer picture: owner sees missingReason, member does not.
	if _, err := st.DeleteRoomMessageByUser(ctx, room.ID, sentMsg.ID, alice.ID); err != nil {
		t.Fatal(err)
	}
	var ownerView, memberView struct {
		LayerStatuses []store.SceneLayerStatus `json:"layerStatuses"`
	}
	resp = doSceneHTTP(t, srv, "GET", "/api/rooms/"+room.ID+"/scene", tokens["alice"], "", "", nil)
	_ = json.NewDecoder(resp.Body).Decode(&ownerView)
	resp.Body.Close()
	resp = doSceneHTTP(t, srv, "GET", "/api/rooms/"+room.ID+"/scene", tokens["bob"], "", "", nil)
	_ = json.NewDecoder(resp.Body).Decode(&memberView)
	resp.Body.Close()
	if len(ownerView.LayerStatuses) != 1 || !ownerView.LayerStatuses[0].Missing || ownerView.LayerStatuses[0].MissingReason == "" {
		t.Fatalf("owner should see missingReason: %+v", ownerView.LayerStatuses)
	}
	if len(memberView.LayerStatuses) != 1 || !memberView.LayerStatuses[0].Missing || memberView.LayerStatuses[0].MissingReason != "" {
		t.Fatalf("member should NOT see missingReason: %+v", memberView.LayerStatuses)
	}

	// Agent sit refused (403); stranger sit refused (404); unknown chair -> 400.
	resp = doSceneHTTP(t, srv, "POST", "/api/rooms/"+room.ID+"/scene/sit", "", helperKey, srv.URL, map[string]string{"chair": "chair-1"})
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("agent sit: got %d want 403", resp.StatusCode)
	}
	resp = doSceneHTTP(t, srv, "POST", "/api/rooms/"+room.ID+"/scene/sit", tokens["cora"], "", srv.URL, map[string]string{"chair": "chair-1"})
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("stranger sit: got %d want 404", resp.StatusCode)
	}
	resp = doSceneHTTP(t, srv, "POST", "/api/rooms/"+room.ID+"/scene/sit", tokens["alice"], "", srv.URL, map[string]string{"chair": "chair-99"})
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("unknown chair sit: got %d want 400", resp.StatusCode)
	}

	// Two concurrent taps on chair-1: exactly one 200 and one 409.
	start := make(chan struct{})
	codes := make([]int, 2)
	var wg sync.WaitGroup
	for i, who := range []string{"alice", "bob"} {
		wg.Add(1)
		go func(idx int, tok string) {
			defer wg.Done()
			<-start
			r := doSceneHTTP(t, srv, "POST", "/api/rooms/"+room.ID+"/scene/sit", tok, "", srv.URL, map[string]string{"chair": "chair-1"})
			codes[idx] = r.StatusCode
			r.Body.Close()
		}(i, tokens[who])
	}
	close(start)
	wg.Wait()
	okCount, conflictCount := 0, 0
	for _, c := range codes {
		if c == http.StatusOK {
			okCount++
		} else if c == http.StatusConflict {
			conflictCount++
		}
	}
	if okCount != 1 || conflictCount != 1 {
		t.Fatalf("concurrent sit codes=%v, want one 200 and one 409", codes)
	}

	// Stand up clears immediately.
	resp = doSceneHTTP(t, srv, "POST", "/api/rooms/"+room.ID+"/scene/stand", tokens["alice"], "", srv.URL, nil)
	resp.Body.Close()
	resp = doSceneHTTP(t, srv, "POST", "/api/rooms/"+room.ID+"/scene/stand", tokens["bob"], "", srv.URL, nil)
	resp.Body.Close()

	// Removed member (Bob removed from room_members) gets 404 on GET/sit/stand.
	if _, err := env.pool.Exec(ctx, `DELETE FROM room_members WHERE room_id = $1 AND user_id = $2`, room.ID, bob.ID); err != nil {
		t.Fatal(err)
	}
	resp = doSceneHTTP(t, srv, "GET", "/api/rooms/"+room.ID+"/scene", tokens["bob"], "", "", nil)
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("removed member GET scene: got %d want 404", resp.StatusCode)
	}
	resp = doSceneHTTP(t, srv, "POST", "/api/rooms/"+room.ID+"/scene/sit", tokens["bob"], "", srv.URL, map[string]string{"chair": "chair-1"})
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("removed member sit: got %d want 404", resp.StatusCode)
	}

	// Member/agent cannot DELETE scene; owner can.
	resp = doSceneHTTP(t, srv, "DELETE", "/api/rooms/"+room.ID+"/scene", "", helperKey, srv.URL, nil)
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("agent DELETE scene: got %d want 403", resp.StatusCode)
	}
	resp = doSceneHTTP(t, srv, "DELETE", "/api/rooms/"+room.ID+"/scene", tokens["alice"], "", srv.URL, nil)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("owner DELETE scene: got %d want 200", resp.StatusCode)
	}
}

func dialSceneWS(t *testing.T, srv *httptest.Server, cookieTok, bearer string) *websocket.Conn {
	t.Helper()
	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/gateway"
	hdr := http.Header{}
	if cookieTok != "" {
		hdr.Set("Cookie", "chattermax_session="+cookieTok)
	}
	if bearer != "" {
		hdr.Set("Authorization", "Bearer "+bearer)
	}
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, hdr)
	if err != nil {
		t.Fatalf("dial gateway: %v", err)
	}
	return conn
}

func readFramesUntil(t *testing.T, conn *websocket.Conn, timeout time.Duration, pred func(map[string]any) bool) (map[string]any, bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		_ = conn.SetReadDeadline(deadline)
		_, data, err := conn.ReadMessage()
		if err != nil {
			return nil, false
		}
		var m map[string]any
		if json.Unmarshal(data, &m) == nil && pred(m) {
			return m, true
		}
	}
	return nil, false
}

func TestSceneGatewayPresenceGraceTwoTabsAwayAccessLossAndRestart(t *testing.T) {
	env, cleanup := setupSceneEnv(t)
	defer cleanup()
	st, hub, srv, tokens, room, alice, bob, helper, helperKey := env.st, env.hub, env.srv, env.tokens, env.room, env.alice, env.bob, env.helper, env.helperKey
	ctx := context.Background()
	hub.SetSeatGrace(180 * time.Millisecond)

	// Save scene with two chairs.
	_, err := st.SetRoomScene(ctx, room.ID, alice.ID, store.SceneDefinition{
		Version: 1, Width: 1600, Height: 900,
		Layers: []store.SceneLayer{{Name: "room-base", File: "", Z: 1}},
		Places: []store.ScenePlace{
			{Name: "chair-1", Kind: "chair", X: 295, Y: 555, W: 270, H: 290, Z: 20, Label: "Chair 1"},
			{Name: "chair-2", Kind: "chair", X: 400, Y: 410, W: 195, H: 215, Z: 20, Label: "Chair 2"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	subscribe := func(c *websocket.Conn) {
		if err := c.WriteJSON(map[string]any{"type": "subscribe", "channel": room.ID}); err != nil {
			t.Fatal(err)
		}
		if _, ok := readFramesUntil(t, c, 2*time.Second, func(m map[string]any) bool {
			return m["type"] == "scene.state"
		}); !ok {
			t.Fatalf("did not receive initial scene.state")
		}
	}

	// Observer Alice + Bob on two tabs.
	aliceWS := dialSceneWS(t, srv, tokens["alice"], "")
	defer aliceWS.Close()
	subscribe(aliceWS)

	bobTab1 := dialSceneWS(t, srv, tokens["bob"], "")
	subscribe(bobTab1)
	bobTab2 := dialSceneWS(t, srv, tokens["bob"], "")
	subscribe(bobTab2)

	// Bob sits in chair-1 via WS.
	if err := bobTab1.WriteJSON(map[string]any{"type": "scene.sit", "channel": room.ID, "chair": "chair-1"}); err != nil {
		t.Fatal(err)
	}
	if _, ok := readFramesUntil(t, aliceWS, 2*time.Second, func(m map[string]any) bool {
		if m["type"] != "scene.state" {
			return false
		}
		chairs, _ := m["chairs"].([]any)
		return len(chairs) == 1 && chairs[0].(map[string]any)["userId"] == bob.ID && chairs[0].(map[string]any)["state"] == "sitting"
	}); !ok {
		t.Fatalf("alice did not see bob sitting in chair-1")
	}

	// Closing tab 1 of 2 must NOT empty chair or enter reconnecting grace.
	_ = bobTab1.Close()
	time.Sleep(60 * time.Millisecond)
	chairs, _ := hub.RoomScenePresence(ctx, room.ID)
	if len(chairs) != 1 || chairs[0].State != "sitting" || chairs[0].UserID != bob.ID {
		t.Fatalf("closing 1 of 2 tabs altered chair: %+v", chairs)
	}

	// Hidden tab sets away=true when all of Bob's tabs are hidden.
	if err := bobTab2.WriteJSON(map[string]any{"type": "scene.away", "channel": room.ID, "away": true}); err != nil {
		t.Fatal(err)
	}
	if _, ok := readFramesUntil(t, aliceWS, 2*time.Second, func(m map[string]any) bool {
		if m["type"] != "scene.state" {
			return false
		}
		chairs, _ := m["chairs"].([]any)
		return len(chairs) == 1 && chairs[0].(map[string]any)["away"] == true
	}); !ok {
		t.Fatalf("alice did not see bob away=true")
	}

	// Closing Bob's last tab starts 180ms reconnecting grace (chair kept, state=reconnecting).
	_ = bobTab2.Close()
	if _, ok := readFramesUntil(t, aliceWS, 2*time.Second, func(m map[string]any) bool {
		if m["type"] != "scene.state" {
			return false
		}
		chairs, _ := m["chairs"].([]any)
		return len(chairs) == 1 && chairs[0].(map[string]any)["state"] == "reconnecting"
	}); !ok {
		t.Fatalf("alice did not see bob reconnecting grace")
	}

	// While in grace, Alice cannot steal Bob's chair.
	resp := doSceneHTTP(t, srv, "POST", "/api/rooms/"+room.ID+"/scene/sit", tokens["alice"], "", srv.URL, map[string]string{"chair": "chair-1"})
	resp.Body.Close()
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("chair during grace must stay reserved (409): got %d", resp.StatusCode)
	}

	// Reconnecting within grace restores state="sitting".
	bobTab3 := dialSceneWS(t, srv, tokens["bob"], "")
	subscribe(bobTab3)
	chairs, _ = hub.RoomScenePresence(ctx, room.ID)
	if len(chairs) != 1 || chairs[0].State != "sitting" {
		t.Fatalf("reconnecting within grace should restore sitting: %+v", chairs)
	}

	// Dropping again and waiting past grace empties chair automatically.
	_ = bobTab3.Close()
	if _, ok := readFramesUntil(t, aliceWS, 2*time.Second, func(m map[string]any) bool {
		if m["type"] != "scene.state" {
			return false
		}
		chairs, _ := m["chairs"].([]any)
		return len(chairs) == 0
	}); !ok {
		t.Fatalf("chair did not empty after grace expired")
	}

	// Agent WS connect appears in here; agent scene.sit is refused; DisconnectPersona removes agent immediately.
	agentWS := dialSceneWS(t, srv, "", helperKey)
	defer agentWS.Close()
	subscribe(agentWS)
	_, here := hub.RoomScenePresence(ctx, room.ID)
	foundAgent := false
	for _, h := range here {
		if h.ID == helper.ID && h.Kind == "persona" {
			foundAgent = true
		}
	}
	if !foundAgent {
		t.Fatalf("connected agent missing from scene presence: %+v", here)
	}
	if err := agentWS.WriteJSON(map[string]any{"type": "scene.sit", "channel": room.ID, "chair": "chair-1"}); err != nil {
		t.Fatal(err)
	}
	if _, ok := readFramesUntil(t, agentWS, 2*time.Second, func(m map[string]any) bool {
		return m["type"] == "error"
	}); !ok {
		t.Fatalf("agent scene.sit should receive error frame")
	}
	chairs, _ = hub.RoomScenePresence(ctx, room.ID)
	if len(chairs) != 0 {
		t.Fatalf("agent sit must leave 0 chairs: %+v", chairs)
	}
	hub.DisconnectPersona(helper.ID)
	_, here = hub.RoomScenePresence(ctx, room.ID)
	for _, h := range here {
		if h.ID == helper.ID {
			t.Fatalf("disconnected agent must leave scene immediately: %+v", here)
		}
	}

	// Bob reconnects, sits in chair-1, then loses channel access -> immediate empty chair + unsubscribed + zero further frames.
	bobTab4 := dialSceneWS(t, srv, tokens["bob"], "")
	defer bobTab4.Close()
	subscribe(bobTab4)
	if err := bobTab4.WriteJSON(map[string]any{"type": "scene.sit", "channel": room.ID, "chair": "chair-1"}); err != nil {
		t.Fatal(err)
	}
	if _, ok := readFramesUntil(t, bobTab4, 2*time.Second, func(m map[string]any) bool {
		if m["type"] != "scene.state" {
			return false
		}
		chairs, _ := m["chairs"].([]any)
		return len(chairs) == 1 && chairs[0].(map[string]any)["userId"] == bob.ID
	}); !ok {
		t.Fatalf("bobTab4 did not see self sitting")
	}

	// Remove Bob from private room_members, then Alice sends a message.
	if _, err := env.pool.Exec(ctx, `DELETE FROM room_members WHERE room_id = $1 AND user_id = $2`, room.ID, bob.ID); err != nil {
		t.Fatal(err)
	}
	if err := aliceWS.WriteJSON(map[string]any{"type": "message", "channel": room.ID, "body": "SECRET_AFTER_REMOVAL"}); err != nil {
		t.Fatal(err)
	}

	// Bob must receive unsubscribed and NEVER receive SECRET_AFTER_REMOVAL.
	sawUnsub := false
	deadline := time.Now().Add(400 * time.Millisecond)
	for time.Now().Before(deadline) {
		_ = bobTab4.SetReadDeadline(deadline)
		_, data, err := bobTab4.ReadMessage()
		if err != nil {
			break
		}
		if strings.Contains(string(data), "SECRET_AFTER_REMOVAL") {
			t.Fatalf("removed member received post-removal message frame: %s", string(data))
		}
		var m map[string]any
		if json.Unmarshal(data, &m) == nil && m["type"] == "unsubscribed" && m["channel"] == room.ID {
			sawUnsub = true
		}
	}
	if !sawUnsub {
		t.Fatalf("removed member did not receive unsubscribed frame")
	}
	chairs, _ = hub.RoomScenePresence(ctx, room.ID)
	if len(chairs) != 0 {
		t.Fatalf("removed member chair must be empty immediately with zero grace: %+v", chairs)
	}

	// Server restart (fresh Hub on same DB): all chairs start empty, saved scene remains intact.
	if err := aliceWS.WriteJSON(map[string]any{"type": "scene.sit", "channel": room.ID, "chair": "chair-2"}); err != nil {
		t.Fatal(err)
	}
	if _, ok := readFramesUntil(t, aliceWS, 2*time.Second, func(m map[string]any) bool {
		if m["type"] != "scene.state" {
			return false
		}
		chairs, _ := m["chairs"].([]any)
		return len(chairs) == 1
	}); !ok {
		t.Fatalf("alice did not sit in chair-2")
	}
	restartedHub := gateway.NewHub()
	restartedChairs, restartedHere := restartedHub.RoomScenePresence(ctx, room.ID)
	if len(restartedChairs) != 0 || len(restartedHere) != 0 {
		t.Fatalf("fresh hub after restart must start empty: chairs=%+v here=%+v", restartedChairs, restartedHere)
	}
	saved, exists, err := st.GetRoomScene(ctx, room.ID, true)
	if err != nil || !exists || len(saved.Scene.Places) != 2 {
		t.Fatalf("saved scene must survive restart: exists=%v err=%v", exists, err)
	}
}

func TestSceneLockedRoomRemovalPausedAgentPeopleOnlyAndWriteMode(t *testing.T) {
	env, cleanup := setupSceneEnv(t)
	defer cleanup()
	st, hub, srv, tokens, sv, room, alice, _, bob, _, helper, helperKey := env.st, env.hub, env.srv, env.tokens, env.sv, env.room, env.alice, env.erin, env.bob, env.cora, env.helper, env.helperKey
	ctx := context.Background()

	// Create Bob's own agent granted into the locked room so we can verify
	// removing Bob from the locked room removes BOTH Bob and Bob's agent.
	bobBot, err := st.CreatePersona(ctx, sv.ID, bob.ID, "bob-bot-"+room.ID[:8], "BobBot", "", "host")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.GrantPersonaRoom(ctx, bobBot.ID, room.ID, alice.ID); err != nil {
		t.Fatal(err)
	}
	bobBotKey, err := st.MintPersonaKey(ctx, bobBot.ID, "k1")
	if err != nil {
		t.Fatal(err)
	}

	// Save a room scene with two chairs.
	_, err = st.SetRoomScene(ctx, room.ID, alice.ID, store.SceneDefinition{
		Version: 1, Width: 1600, Height: 900,
		Layers: []store.SceneLayer{{Name: "room-base", File: "", Z: 1}},
		Places: []store.ScenePlace{
			{Name: "chair-1", Kind: "chair", X: 353, Y: 588, W: 235, H: 245, Z: 24, Label: "Chair 1"},
			{Name: "chair-2", Kind: "chair", X: 1012, Y: 588, W: 235, H: 245, Z: 24, Label: "Chair 2"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	subscribe := func(c *websocket.Conn) {
		if err := c.WriteJSON(map[string]any{"type": "subscribe", "channel": room.ID}); err != nil {
			t.Fatal(err)
		}
		if _, ok := readFramesUntil(t, c, 2*time.Second, func(m map[string]any) bool {
			return m["type"] == "scene.state"
		}); !ok {
			t.Fatalf("did not receive initial scene.state")
		}
	}

	aliceWS := dialSceneWS(t, srv, tokens["alice"], "")
	defer aliceWS.Close()
	subscribe(aliceWS)

	bobWS := dialSceneWS(t, srv, tokens["bob"], "")
	defer bobWS.Close()
	subscribe(bobWS)

	bobBotWS := dialSceneWS(t, srv, "", bobBotKey)
	defer bobBotWS.Close()
	subscribe(bobBotWS)

	helperWS := dialSceneWS(t, srv, "", helperKey)
	defer helperWS.Close()
	subscribe(helperWS)

	// 1. Agent without write access (write_mode = read) changes nothing in the scene.
	if _, err := env.pool.Exec(ctx, `UPDATE persona_room_grants SET write_mode = 'read' WHERE persona_id = $1 AND room_id = $2`, helper.ID, room.ID); err != nil {
		t.Fatal(err)
	}
	resp := doSceneHTTP(t, srv, "PUT", "/api/rooms/"+room.ID+"/scene", "", helperKey, srv.URL, store.SceneDefinition{Version: 1, Width: 1600, Height: 900})
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("read-only agent PUT scene: got %d want 403", resp.StatusCode)
	}
	resp = doSceneHTTP(t, srv, "POST", "/api/rooms/"+room.ID+"/scene/sit", "", helperKey, srv.URL, map[string]string{"chair": "chair-1"})
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("read-only agent sit: got %d want 403", resp.StatusCode)
	}

	// 2. Paused agent does NOT show as here in scene presence (admin pause via HTTP).
	_, here := hub.RoomScenePresence(ctx, room.ID)
	hasID := func(list []gateway.ScenePerson, id string) bool {
		for _, p := range list {
			if p.ID == id {
				return true
			}
		}
		return false
	}
	if !hasID(here, helper.ID) || !hasID(here, bobBot.ID) {
		t.Fatalf("expected both active connected agents in here before pause: %+v", here)
	}
	resp = doSceneHTTP(t, srv, "PATCH", "/api/personas/"+helper.ID+"/pause", tokens["alice"], "", srv.URL, map[string]any{"paused": true})
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("admin pause helper: got %d want 200", resp.StatusCode)
	}
	_, here = hub.RoomScenePresence(ctx, room.ID)
	if hasID(here, helper.ID) {
		t.Fatalf("paused agent must NOT show as here: %+v", here)
	}
	// Unpause restores helper to here.
	resp = doSceneHTTP(t, srv, "PATCH", "/api/personas/"+helper.ID+"/pause", tokens["alice"], "", srv.URL, map[string]any{"paused": false})
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("admin unpause helper: got %d want 200", resp.StatusCode)
	}
	_, here = hub.RoomScenePresence(ctx, room.ID)
	if !hasID(here, helper.ID) {
		t.Fatalf("unpaused agent should return to here: %+v", here)
	}

	// 3. People-only room stays one: flipping peopleOnly ON removes ALL agents from here immediately.
	resp = doSceneHTTP(t, srv, "PATCH", "/api/rooms/"+room.ID+"/work", tokens["alice"], "", srv.URL, map[string]any{"peopleOnly": true})
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("enable peopleOnly: got %d want 200", resp.StatusCode)
	}
	_, here = hub.RoomScenePresence(ctx, room.ID)
	for _, p := range here {
		if p.Kind == "persona" {
			t.Fatalf("people-only room must exclude all agents from here: %+v", here)
		}
	}
	// Turn peopleOnly back OFF so we can verify locked-room removal of Bob + BobBot.
	resp = doSceneHTTP(t, srv, "PATCH", "/api/rooms/"+room.ID+"/work", tokens["alice"], "", srv.URL, map[string]any{"peopleOnly": false})
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("disable peopleOnly: got %d want 200", resp.StatusCode)
	}

	// 4. Removing Bob from the locked room (DELETE /api/rooms/{id}/members/{userId})
	//    empties Bob's chair immediately (zero grace), removes Bob's agent too,
	//    and returns 404 to both Bob and Bob's agent on GET /scene.
	resp = doSceneHTTP(t, srv, "POST", "/api/rooms/"+room.ID+"/scene/sit", tokens["bob"], "", srv.URL, map[string]string{"chair": "chair-1"})
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("bob sit before removal: got %d want 200", resp.StatusCode)
	}
	resp = doSceneHTTP(t, srv, "DELETE", "/api/rooms/"+room.ID+"/members/"+bob.ID, tokens["alice"], "", srv.URL, nil)
	resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("remove bob from locked room: got %d want 204", resp.StatusCode)
	}
	chairs, here := hub.RoomScenePresence(ctx, room.ID)
	if len(chairs) != 0 {
		t.Fatalf("bob chair must be empty immediately after locked-room removal: %+v", chairs)
	}
	if hasID(here, bob.ID) || hasID(here, bobBot.ID) {
		t.Fatalf("neither removed member nor their agent may stay in here: %+v", here)
	}
	resp = doSceneHTTP(t, srv, "GET", "/api/rooms/"+room.ID+"/scene", tokens["bob"], "", "", nil)
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("removed locked-room member GET scene: got %d want 404", resp.StatusCode)
	}
	resp = doSceneHTTP(t, srv, "GET", "/api/rooms/"+room.ID+"/scene", "", bobBotKey, "", nil)
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("removed member's agent GET scene: got %d want 404", resp.StatusCode)
	}
}
