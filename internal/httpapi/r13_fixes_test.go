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
	"github.com/cpuchip/ai-chattermax/internal/dnd"
	"github.com/cpuchip/ai-chattermax/internal/gateway"
	"github.com/cpuchip/ai-chattermax/internal/store"
	"github.com/gorilla/websocket"
)

func TestRelease13Fixes(t *testing.T) {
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

	owner, err := st.UpsertUserBySubject(ctx, "r13f-own-"+tag, "Alice", "", "")
	if err != nil {
		t.Fatal(err)
	}
	sv, err := st.CreateServer(ctx, "r13f-sv-"+tag, "Fix Ship", owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	room, err := st.CreateRoom(ctx, sv.ID, "r13f-rm-"+tag, "ops", "public", "", owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	botOne, err := st.CreatePersona(ctx, sv.ID, owner.ID, "bone-"+tag, "BotOne", "", "host")
	if err != nil {
		t.Fatal(err)
	}
	botTwo, err := st.CreatePersona(ctx, sv.ID, owner.ID, "btwo-"+tag, "BotTwo", "", "host")
	if err != nil {
		t.Fatal(err)
	}
	_ = st.GrantPersonaRoom(ctx, botOne.ID, room.ID, owner.ID)
	_ = st.GrantPersonaRoom(ctx, botTwo.ID, room.ID, owner.ID)
	keyOne, _ := st.MintPersonaKey(ctx, botOne.ID, "k1")
	keyTwo, _ := st.MintPersonaKey(ctx, botTwo.ID, "k2")
	ownerSess, _ := st.CreateSession(ctx, owner.ID)

	authSvc := auth.NewService(st, auth.NewAuthenticator("dev", ""), "", false)
	hub := gateway.NewHub()
	api := New(st, "google", dnd.New("", ""))
	api.SetMessageActionBroadcaster(hub)
	api.SetAccessSyncer(hub)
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

	// 1. Edited-in @mention NEVER counts as addressed on reconnect history.
	mPlain, err := st.InsertRoomUserMessage(ctx, room.ID, owner.ID, "plain start")
	if err != nil {
		t.Fatal(err)
	}
	r := doReq("PATCH", "/api/rooms/"+room.ID+"/messages/"+mPlain.ID, ownerSess, "", map[string]string{
		"body": "edited in @" + botTwo.Slug + " check later",
	})
	r.Body.Close()
	if r.StatusCode != 200 {
		t.Fatalf("human edit = %d", r.StatusCode)
	}
	mBotPlain, err := st.InsertRoomPersonaMessage(ctx, room.ID, botOne.ID, nil, "agent plain")
	if err != nil {
		t.Fatal(err)
	}
	r = doReq("PATCH", "/api/persona/messages/"+mBotPlain.ID, "", keyOne, map[string]string{
		"body": "agent edited in @" + botTwo.Slug,
	})
	r.Body.Close()
	if r.StatusCode != 200 {
		t.Fatalf("agent edit = %d", r.StatusCode)
	}

	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") + "/gateway"
	wsTwo, _, err := websocket.DefaultDialer.Dial(wsURL+"?key="+keyTwo, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer wsTwo.Close()
	readFrameMatching(t, wsTwo, 3*time.Second, func(f map[string]any) bool { return f["type"] == "ready" })
	_ = wsTwo.WriteJSON(map[string]any{"type": "subscribe", "channel": room.ID})
	hist := readFrameMatching(t, wsTwo, 3*time.Second, func(f map[string]any) bool { return f["type"] == "history" })
	for _, raw := range hist["messages"].([]any) {
		m := raw.(map[string]any)
		if m["id"] == mPlain.ID || m["id"] == mBotPlain.ID {
			if m["addressed"] != nil {
				t.Errorf("edited-in mention leaked into reconnect history addressed for %v: %v", m["id"], m["addressed"])
			}
		}
	}

	// 2. Deleting a message empties message_attachments.name and title.
	att, err := st.CreatePendingAttachment(ctx, store.PendingAttachmentInput{
		RoomID:         room.ID,
		UploaderUserID: &owner.ID,
		Kind:           "image",
		Name:           "private-photo-name.png",
		MIME:           "image/png",
		SizeBytes:      10,
		StorageKey:     "r13f-key-" + tag,
		SHA256:         "def",
	})
	if err != nil {
		t.Fatal(err)
	}
	mPic, err := st.InsertRoomMessageWithAttachments(ctx, room.ID, &owner.ID, nil, nil, "pic caption", []string{att.ID}, nil)
	if err != nil {
		t.Fatal(err)
	}
	r = doReq("DELETE", "/api/rooms/"+room.ID+"/messages/"+mPic.ID, ownerSess, "", nil)
	r.Body.Close()
	if r.StatusCode != 200 {
		t.Fatalf("delete pic msg = %d", r.StatusCode)
	}
	var attName, attTitle string
	if err := pool.QueryRow(ctx, `SELECT name, title FROM message_attachments WHERE id = $1`, att.ID).Scan(&attName, &attTitle); err != nil {
		t.Fatal(err)
	}
	if attName != "" || attTitle != "" {
		t.Errorf("deleted attachment still has name=%q title=%q, want empty", attName, attTitle)
	}

	// 3. Thread summary kept on root edit + /messages/around excludes thread replies from main list.
	mRoot, err := st.InsertRoomUserMessage(ctx, room.ID, owner.ID, "thread root")
	if err != nil {
		t.Fatal(err)
	}
	_, err = st.InsertRoomUserMessageInThread(ctx, room.ID, owner.ID, "thread reply 1", &mRoot.ID, &mRoot.ID)
	if err != nil {
		t.Fatal(err)
	}
	_, err = st.InsertRoomUserMessageInThread(ctx, room.ID, owner.ID, "thread reply 2", &mRoot.ID, &mRoot.ID)
	if err != nil {
		t.Fatal(err)
	}
	r = doReq("PATCH", "/api/rooms/"+room.ID+"/messages/"+mRoot.ID, ownerSess, "", map[string]string{
		"body": "thread root edited",
	})
	var editedRoot store.Message
	_ = json.NewDecoder(r.Body).Decode(&editedRoot)
	r.Body.Close()
	if r.StatusCode != 200 {
		t.Fatalf("edit root = %d", r.StatusCode)
	}
	if editedRoot.Thread == nil || editedRoot.Thread.Count != 2 {
		t.Errorf("edited root thread summary = %+v, want count=2", editedRoot.Thread)
	}
	r = doReq("GET", "/api/rooms/"+room.ID+"/messages/around/"+mRoot.ID, ownerSess, "", nil)
	var around store.AroundMessagesResult
	_ = json.NewDecoder(r.Body).Decode(&around)
	r.Body.Close()
	if r.StatusCode != 200 {
		t.Fatalf("around = %d", r.StatusCode)
	}
	foundRoot := false
	for _, m := range around.Messages {
		if m.ThreadRootID != "" {
			t.Errorf("/messages/around leaked thread reply %s into main list", m.ID)
		}
		if m.ID == mRoot.ID {
			foundRoot = true
			if m.Thread == nil || m.Thread.Count != 2 {
				t.Errorf("/messages/around root thread summary = %+v, want count=2", m.Thread)
			}
		}
	}
	if !foundRoot {
		t.Errorf("/messages/around did not contain root %s", mRoot.ID)
	}

	// 4. Concurrent PATCH /api/rooms/{id}/work never loses a STOP.
	r = doReq("PATCH", "/api/rooms/"+room.ID+"/work", ownerSess, "", map[string]any{"roomKind": "working", "durationHours": 2})
	r.Body.Close()
	if r.StatusCode != 200 {
		t.Fatalf("enable working = %d", r.StatusCode)
	}
	for i := 0; i < 20; i++ {
		if _, _, err := st.UpdateRoomWork(ctx, room.ID, store.RoomWorkPatch{ActorUserID: owner.ID, WorkingPaused: ptrBool(false)}, time.Now().UTC()); err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			resp := doReq("PATCH", "/api/rooms/"+room.ID+"/work", ownerSess, "", map[string]any{"workingPaused": true})
			resp.Body.Close()
		}()
		go func() {
			defer wg.Done()
			resp := doReq("PATCH", "/api/rooms/"+room.ID+"/work", ownerSess, "", map[string]any{"extendHours": 1})
			resp.Body.Close()
		}()
		wg.Wait()
		got, err := st.GetRoom(ctx, room.ID)
		if err != nil {
			t.Fatal(err)
		}
		if !got.WorkingPaused {
			t.Fatalf("iteration %d: concurrent extendHours lost workingPaused=true", i)
		}
	}

	// 5. STOP survives expiry, switching back to people, and fresh store ("restart").
	past := time.Now().UTC().Add(-time.Minute)
	if _, err := st.SetRoomWorkState(ctx, room.ID, "working", &past, true); err != nil {
		t.Fatal(err)
	}
	if n := gateway.ExpireWorkingRoomsOnce(ctx, st, hub, time.Now().UTC()); n != 1 {
		t.Fatalf("ExpireWorkingRoomsOnce = %d, want 1", n)
	}
	reloaded := store.New(pool)
	afterExp, err := reloaded.GetRoom(ctx, room.ID)
	if err != nil {
		t.Fatal(err)
	}
	if afterExp.RoomKind != "people" || !afterExp.WorkingPaused {
		t.Errorf("after expiry: roomKind=%q workingPaused=%v, want people + true", afterExp.RoomKind, afterExp.WorkingPaused)
	}
	// Enabling working again without workingPaused leaves stop intact; explicit people also leaves stop intact.
	r = doReq("PATCH", "/api/rooms/"+room.ID+"/work", ownerSess, "", map[string]any{"roomKind": "working", "durationHours": 2})
	r.Body.Close()
	r = doReq("PATCH", "/api/rooms/"+room.ID+"/work", ownerSess, "", map[string]any{"roomKind": "people"})
	r.Body.Close()
	afterSwitch, err := reloaded.GetRoom(ctx, room.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !afterSwitch.WorkingPaused {
		t.Errorf("switching to people cleared workingPaused, want true")
	}

	// 6. room.resting rate limit caps bursty reports (<= 6/hr per persona/room).
	until := time.Now().UTC().Add(4 * time.Hour)
	_, err = st.SetRoomWorkState(ctx, room.ID, "working", &until, false)
	if err != nil {
		t.Fatal(err)
	}
	wsOne, _, err := websocket.DefaultDialer.Dial(wsURL+"?key="+keyOne, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer wsOne.Close()
	readFrameMatching(t, wsOne, 3*time.Second, func(f map[string]any) bool { return f["type"] == "ready" })
	for i := 0; i < 15; i++ {
		_ = st.ClearRoomResting(ctx, room.ID)
		_ = wsOne.WriteJSON(map[string]any{"type": "room.resting", "channel": room.ID})
		time.Sleep(15 * time.Millisecond)
	}
	time.Sleep(150 * time.Millisecond)
	var restCount int
	if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM notifications WHERE room_id = $1 AND kind = 'room_resting'`, room.ID).Scan(&restCount); err != nil {
		t.Fatal(err)
	}
	if restCount > 6 {
		t.Errorf("room_resting notifications = %d after 15 alternating reports, want <= 6", restCount)
	}

	// 7. history changeSeq cap: 230 changes -> first page sends 200 and cursor stops at item 200, second gets remaining 30.
	baseSeq, _ := st.ChannelChangeSeq(ctx, room.ID, "room")
	for i := 0; i < 230; i++ {
		m, merr := st.InsertRoomUserMessage(ctx, room.ID, owner.ID, fmt.Sprintf("chg %d", i))
		if merr != nil {
			t.Fatal(merr)
		}
		if _, err := st.EditRoomMessageByUser(ctx, room.ID, m.ID, owner.ID, fmt.Sprintf("chg %d edited", i)); err != nil {
			t.Fatal(err)
		}
	}
	_ = wsTwo.WriteJSON(map[string]any{"type": "history", "channel": room.ID, "afterChangeSeq": baseSeq, "limit": 5})
	p1 := readFrameMatching(t, wsTwo, 3*time.Second, func(f map[string]any) bool { return f["type"] == "history" })
	upd1, _ := p1["updated"].([]any)
	if len(upd1) != 200 {
		t.Fatalf("history page 1 updated len = %d, want 200", len(upd1))
	}
	seq1 := int64(p1["changeSeq"].(float64))
	last1 := int64(upd1[199].(map[string]any)["changeSeq"].(float64))
	if seq1 != last1 {
		t.Fatalf("history page 1 changeSeq=%d, want %d (last returned item)", seq1, last1)
	}
	_ = wsTwo.WriteJSON(map[string]any{"type": "history", "channel": room.ID, "afterChangeSeq": seq1, "limit": 5})
	p2 := readFrameMatching(t, wsTwo, 3*time.Second, func(f map[string]any) bool { return f["type"] == "history" })
	upd2, _ := p2["updated"].([]any)
	if len(upd2) != 30 {
		t.Fatalf("history page 2 updated len = %d, want 30", len(upd2))
	}
}

func ptrBool(v bool) *bool { return &v }
