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
	"testing"
	"time"

	static "github.com/cpuchip/ai-chattermax"
	"github.com/cpuchip/ai-chattermax/internal/auth"
	"github.com/cpuchip/ai-chattermax/internal/db"
	"github.com/cpuchip/ai-chattermax/internal/dnd"
	"github.com/cpuchip/ai-chattermax/internal/gateway"
	"github.com/cpuchip/ai-chattermax/internal/store"
	"github.com/gorilla/websocket"
)

func TestEditAndDeleteWorkingUpdateGate(t *testing.T) {
	dsn := os.Getenv("CHATTERMAX_TEST_DSN")
	if dsn == "" {
		t.Skip("CHATTERMAX_TEST_DSN not set")
	}
	ctx := context.Background()
	pool, err := db.Open(ctx, dsn)
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer pool.Close()
	if err := db.Migrate(ctx, pool, static.Migrations); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	st := store.New(pool)
	tag := fmt.Sprintf("%d", time.Now().UnixNano())

	owner, err := st.UpsertUserBySubject(ctx, "eg-own-"+tag, "Alice", "", "")
	if err != nil {
		t.Fatal(err)
	}
	sv, err := st.CreateServer(ctx, "eg-sv-"+tag, "Gate Ship", owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	room, err := st.CreateRoom(ctx, sv.ID, "eg-rm-"+tag, "lab", "public", "", owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	botOne, err := st.CreatePersona(ctx, sv.ID, owner.ID, "botone-"+tag, "BotOne", "", "host")
	if err != nil {
		t.Fatal(err)
	}
	botTwo, err := st.CreatePersona(ctx, sv.ID, owner.ID, "bottwo-"+tag, "BotTwo", "", "host")
	if err != nil {
		t.Fatal(err)
	}
	_ = st.GrantPersonaRoom(ctx, botOne.ID, room.ID, owner.ID)
	_ = st.GrantPersonaRoom(ctx, botTwo.ID, room.ID, owner.ID)
	keyOne, err := st.MintPersonaKey(ctx, botOne.ID, "k1")
	if err != nil {
		t.Fatal(err)
	}
	keyTwo, err := st.MintPersonaKey(ctx, botTwo.ID, "k2")
	if err != nil {
		t.Fatal(err)
	}
	ownerSess, err := st.CreateSession(ctx, owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetPersonaDMEnabled(ctx, botTwo.ID, true); err != nil {
		t.Fatal(err)
	}
	dm, err := st.OpenDMWithPersona(ctx, owner.ID, botTwo.ID)
	if err != nil {
		t.Fatal(err)
	}

	authSvc := auth.NewService(st, auth.NewAuthenticator("dev", ""), "", false)
	hub := gateway.NewHub()
	api := New(st, "google", dnd.New("", ""))
	api.SetMessageActionBroadcaster(hub)
	gw := gateway.NewHandler(hub, st, authSvc.UserFromRequest, dnd.New("", ""))

	protected := http.NewServeMux()
	api.Register(protected)
	root := http.NewServeMux()
	root.HandleFunc("PATCH /api/persona/messages/{messageId}", api.PersonaEditMessageHandler)
	root.HandleFunc("DELETE /api/persona/messages/{messageId}", api.PersonaDeleteMessageHandler)
	root.Handle("GET /gateway", gw)
	root.Handle("/api/", authSvc.Required(protected))

	ts := httptest.NewServer(root)
	defer ts.Close()

	doReq := func(method, path, sess, bearer string, body any) *http.Response {
		t.Helper()
		var rd *bytes.Reader
		if body != nil {
			b, _ := json.Marshal(body)
			rd = bytes.NewReader(b)
		} else {
			rd = bytes.NewReader(nil)
		}
		req, err := http.NewRequest(method, ts.URL+path, rd)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", ts.URL)
		if sess != "" {
			req.AddCookie(&http.Cookie{Name: "chattermax_session", Value: sess})
		}
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}

	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") + "/gateway"
	dialPersona := func(key string, channels ...string) *websocket.Conn {
		c, _, err := websocket.DefaultDialer.Dial(wsURL+"?key="+key, nil)
		if err != nil {
			t.Fatalf("dial persona: %v", err)
		}
		t.Cleanup(func() { _ = c.Close() })
		var f map[string]any
		_ = c.SetReadDeadline(time.Now().Add(3 * time.Second))
		if err := c.ReadJSON(&f); err != nil {
			t.Fatalf("read ready: %v", err)
		}
		if err := c.WriteJSON(map[string]any{"type": "subscribe", "channels": channels}); err != nil {
			t.Fatal(err)
		}
		for range channels {
			readFrameMatching(t, c, 3*time.Second, func(fr map[string]any) bool { return fr["type"] == "history" })
		}
		return c
	}

	cTwo := dialPersona(keyTwo, room.ID, dm.ID)
	if err := cTwo.WriteJSON(map[string]any{"type": "status", "state": "working"}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && !hub.IsPersonaWorking(botTwo.ID) {
		time.Sleep(15 * time.Millisecond)
	}
	if !hub.IsPersonaWorking(botTwo.ID) {
		t.Fatal("BotTwo did not become working")
	}

	expectEditWU := func(msgID string, want bool, label string) {
		t.Helper()
		f := readFrameMatching(t, cTwo, 3*time.Second, func(fr map[string]any) bool {
			if fr["type"] != "message.edited" {
				return false
			}
			m, _ := fr["message"].(map[string]any)
			return m != nil && m["id"] == msgID
		})
		got := f["workingUpdate"] == true
		if got != want {
			t.Errorf("%s: message.edited workingUpdate=%v, want %v (frame=%v)", label, got, want, f)
		}
	}
	expectDelWU := func(msgID string, want bool, label string) {
		t.Helper()
		f := readFrameMatching(t, cTwo, 3*time.Second, func(fr map[string]any) bool {
			return fr["type"] == "message.deleted" && fr["messageId"] == msgID
		})
		got := f["workingUpdate"] == true
		if got != want {
			t.Errorf("%s: message.deleted workingUpdate=%v, want %v (frame=%v)", label, got, want, f)
		}
	}

	// Enable working room (8h).
	until := time.Now().UTC().Add(8 * time.Hour)
	if _, err := st.SetRoomWorkState(ctx, room.ID, "working", &until, false); err != nil {
		t.Fatal(err)
	}

	// Seed agent message addressing BotTwo while room is running, plus a human message.
	mAgent, err := st.InsertRoomPersonaMessage(ctx, room.ID, botOne.ID, nil, "@"+botTwo.Slug+" step 1")
	if err != nil {
		t.Fatal(err)
	}
	mHuman, err := st.InsertRoomUserMessage(ctx, room.ID, owner.ID, "@"+botTwo.Slug+" check this")
	if err != nil {
		t.Fatal(err)
	}
	mDMHuman, err := st.InsertDMUserMessage(ctx, dm.ID, owner.ID, "dm task")
	if err != nil {
		t.Fatal(err)
	}
	// Seed a human message sent while BotTwo was paused (suppressed).
	mSuppressed, err := st.InsertRoomUserMessage(ctx, room.ID, owner.ID, "@"+botTwo.Slug+" sent while paused")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.MarkMessageSuppressedPersonas(ctx, mSuppressed.ID, []string{botTwo.ID}); err != nil {
		t.Fatal(err)
	}

	// 1. RUNNING room:
	// - Agent edit must NOT set workingUpdate.
	// - Human edit MUST set workingUpdate.
	// - Human edit of a previously-suppressed message must NOT set workingUpdate.
	r := doReq("PATCH", "/api/persona/messages/"+mAgent.ID, "", keyOne, map[string]string{"body": "@" + botTwo.Slug + " agent edit running"})
	r.Body.Close()
	if r.StatusCode != 200 {
		t.Fatalf("running agent edit = %d", r.StatusCode)
	}
	expectEditWU(mAgent.ID, false, "running/agent-edit")

	r = doReq("PATCH", "/api/rooms/"+room.ID+"/messages/"+mHuman.ID, ownerSess, "", map[string]string{"body": "@" + botTwo.Slug + " human edit running"})
	r.Body.Close()
	if r.StatusCode != 200 {
		t.Fatalf("running human edit = %d", r.StatusCode)
	}
	expectEditWU(mHuman.ID, true, "running/human-edit")

	r = doReq("PATCH", "/api/rooms/"+room.ID+"/messages/"+mSuppressed.ID, ownerSess, "", map[string]string{"body": "@" + botTwo.Slug + " human edit suppressed"})
	r.Body.Close()
	if r.StatusCode != 200 {
		t.Fatalf("running suppressed edit = %d", r.StatusCode)
	}
	expectEditWU(mSuppressed.ID, false, "running/human-edit-previously-suppressed")

	// 2. STOPPED room (workingPaused=true):
	// - Agent edit must NOT set workingUpdate.
	// - Human edit matches human new message (non-paused working BotTwo still receives workingUpdate).
	if _, err := st.SetRoomWorkState(ctx, room.ID, "working", &until, true); err != nil {
		t.Fatal(err)
	}
	r = doReq("PATCH", "/api/persona/messages/"+mAgent.ID, "", keyOne, map[string]string{"body": "@" + botTwo.Slug + " agent edit stopped"})
	r.Body.Close()
	expectEditWU(mAgent.ID, false, "stopped/agent-edit")

	r = doReq("PATCH", "/api/rooms/"+room.ID+"/messages/"+mHuman.ID, ownerSess, "", map[string]string{"body": "@" + botTwo.Slug + " human edit stopped"})
	r.Body.Close()
	expectEditWU(mHuman.ID, true, "stopped/human-edit-nonpaused")

	// 3. PAUSED agent (BotTwo.paused=true):
	// - Agent edit, human room edit, AND human DM edit must ALL NOT set workingUpdate.
	if _, err := st.SetRoomWorkState(ctx, room.ID, "working", &until, false); err != nil {
		t.Fatal(err)
	}
	if err := st.SetPersonaPaused(ctx, botTwo.ID, true); err != nil {
		t.Fatal(err)
	}
	r = doReq("PATCH", "/api/persona/messages/"+mAgent.ID, "", keyOne, map[string]string{"body": "@" + botTwo.Slug + " agent edit paused"})
	r.Body.Close()
	expectEditWU(mAgent.ID, false, "paused/agent-edit")

	r = doReq("PATCH", "/api/rooms/"+room.ID+"/messages/"+mHuman.ID, ownerSess, "", map[string]string{"body": "@" + botTwo.Slug + " human edit paused"})
	r.Body.Close()
	expectEditWU(mHuman.ID, false, "paused/human-room-edit")

	r = doReq("PATCH", "/api/dms/"+dm.ID+"/messages/"+mDMHuman.ID, ownerSess, "", map[string]string{"body": "dm edit paused"})
	r.Body.Close()
	expectEditWU(mDMHuman.ID, false, "paused/human-dm-edit")

	// Unpause BotTwo for remaining states.
	if err := st.SetPersonaPaused(ctx, botTwo.ID, false); err != nil {
		t.Fatal(err)
	}

	// 4. RESTING room (working_resting_at IS NOT NULL):
	// - Agent edit must NOT set workingUpdate and must leave working_resting_at set.
	if _, newlyResting, err := st.MarkRoomRestingIfNew(ctx, room.ID, time.Now().UTC()); err != nil || !newlyResting {
		t.Fatalf("mark resting: newlyResting=%v err=%v", newlyResting, err)
	}
	r = doReq("PATCH", "/api/persona/messages/"+mAgent.ID, "", keyOne, map[string]string{"body": "@" + botTwo.Slug + " agent edit resting"})
	r.Body.Close()
	expectEditWU(mAgent.ID, false, "resting/agent-edit")
	var restingAt *time.Time
	if err := pool.QueryRow(ctx, `SELECT working_resting_at FROM rooms WHERE id = $1`, room.ID).Scan(&restingAt); err != nil || restingAt == nil {
		t.Errorf("resting/agent-edit cleared working_resting_at: %v (err=%v)", restingAt, err)
	}
	r = doReq("PATCH", "/api/rooms/"+room.ID+"/messages/"+mHuman.ID, ownerSess, "", map[string]string{"body": "@" + botTwo.Slug + " human edit resting"})
	r.Body.Close()
	expectEditWU(mHuman.ID, true, "resting/human-edit")

	// 5. LIMIT USED UP (125 turn events in last hour):
	// - Agent edit and delete must NOT set workingUpdate.
	for i := 0; i < 125; i++ {
		if err := st.RecordRoomTurnEvent(ctx, room.ID, botTwo.ID, "delivery"); err != nil {
			t.Fatal(err)
		}
	}
	r = doReq("PATCH", "/api/persona/messages/"+mAgent.ID, "", keyOne, map[string]string{"body": "@" + botTwo.Slug + " agent edit limit"})
	r.Body.Close()
	expectEditWU(mAgent.ID, false, "limit/agent-edit")

	// 6. Deletes:
	// - Agent delete must NOT set workingUpdate.
	// - Owner deleting an agent's message must NOT set workingUpdate.
	// - Human delete of own message while BotTwo is paused must NOT set workingUpdate.
	// - Human delete of own message while BotTwo is running+unpaused MUST set workingUpdate.
	r = doReq("DELETE", "/api/persona/messages/"+mAgent.ID, "", keyOne, nil)
	r.Body.Close()
	if r.StatusCode != 200 {
		t.Fatalf("agent delete = %d", r.StatusCode)
	}
	expectDelWU(mAgent.ID, false, "limit/agent-delete")

	mAgent2, err := st.InsertRoomPersonaMessage(ctx, room.ID, botOne.ID, nil, "@"+botTwo.Slug+" another agent msg")
	if err != nil {
		t.Fatal(err)
	}
	r = doReq("DELETE", "/api/rooms/"+room.ID+"/messages/"+mAgent2.ID, ownerSess, "", nil)
	r.Body.Close()
	if r.StatusCode != 200 {
		t.Fatalf("owner delete agent msg = %d", r.StatusCode)
	}
	expectDelWU(mAgent2.ID, false, "running/owner-delete-agent-msg")

	if err := st.SetPersonaPaused(ctx, botTwo.ID, true); err != nil {
		t.Fatal(err)
	}
	r = doReq("DELETE", "/api/dms/"+dm.ID+"/messages/"+mDMHuman.ID, ownerSess, "", nil)
	r.Body.Close()
	expectDelWU(mDMHuman.ID, false, "paused/human-dm-delete")

	if err := st.SetPersonaPaused(ctx, botTwo.ID, false); err != nil {
		t.Fatal(err)
	}
	r = doReq("DELETE", "/api/rooms/"+room.ID+"/messages/"+mHuman.ID, ownerSess, "", nil)
	r.Body.Close()
	if r.StatusCode != 200 {
		t.Fatalf("human delete = %d", r.StatusCode)
	}
	expectDelWU(mHuman.ID, true, "running/human-delete")
}
