package httpapi

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"mime/multipart"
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
	"github.com/cpuchip/ai-chattermax/internal/filestore"
	"github.com/cpuchip/ai-chattermax/internal/gateway"
	"github.com/cpuchip/ai-chattermax/internal/store"
	"github.com/gorilla/websocket"
)

func TestPeopleOnlyHTTPAndWebSocket(t *testing.T) {
	dsn := os.Getenv("CHATTERMAX_TEST_DSN")
	if dsn == "" {
		t.Skip("CHATTERMAX_TEST_DSN not set")
	}
	ctx := context.Background()
	pool, err := db.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if err := db.Migrate(ctx, pool, static.Migrations); err != nil {
		t.Fatal(err)
	}
	st := store.New(pool)
	tag := fmt.Sprintf("%d", time.Now().UnixNano())

	alice, _ := st.UpsertUserBySubject(ctx, "po-ali-"+tag, "Alice", "", "")
	bob, _ := st.UpsertUserBySubject(ctx, "po-bob-"+tag, "Bob", "", "")
	sv, _ := st.CreateServer(ctx, "po-sv-"+tag, "People Only", alice.ID)
	_ = st.AddServerMember(ctx, sv.ID, bob.ID, "member")
	room, _ := st.CreateRoom(ctx, sv.ID, "po-rm-"+tag, "chat", "public", "", alice.ID)
	cora, _ := st.CreatePersona(ctx, sv.ID, alice.ID, "po-cora-"+tag, "Cora", "", "host")
	_ = st.GrantPersonaRoom(ctx, cora.ID, room.ID, alice.ID)
	coraKey, err := st.MintPersonaKey(ctx, cora.ID, "test")
	if err != nil {
		t.Fatal(err)
	}
	aliceSess, _ := st.CreateSession(ctx, alice.ID)
	bobSess, _ := st.CreateSession(ctx, bob.ID)

	// Seed agent messages while switch is off so edit-refused / delete-allowed can be tested.
	msgEdit, err := st.InsertRoomPersonaMessage(ctx, room.ID, cora.ID, nil, "agent initial")
	if err != nil {
		t.Fatal(err)
	}
	msgDelete, err := st.InsertRoomPersonaMessage(ctx, room.ID, cora.ID, nil, "agent removable")
	if err != nil {
		t.Fatal(err)
	}
	humanMsg, err := st.InsertRoomUserMessage(ctx, room.ID, alice.ID, "alice seed")
	if err != nil {
		t.Fatal(err)
	}

	authSvc := auth.NewService(st, auth.NewAuthenticator("dev", ""), "", false)
	hub := gateway.NewHub()
	api := New(st, "dev", dnd.New("", ""))
	api.SetAccessSyncer(hub)
	api.SetMessageActionBroadcaster(hub)
	gw := gateway.NewHandler(hub, st, authSvc.UserFromRequest, dnd.New("", ""))
	fs, err := filestore.NewDisk(t.TempDir(), 0)
	if err != nil {
		t.Fatal(err)
	}
	fh := NewFileHandlers(st, fs, authSvc.UserFromRequest, FileLimits{})
	protected := http.NewServeMux()
	api.Register(protected)
	root := http.NewServeMux()
	root.Handle("GET /gateway", gw)
	root.HandleFunc("POST /api/persona/cards", api.PersonaCreateCardHandler)
	root.HandleFunc("PATCH /api/persona/cards/{id}", api.PersonaUpdateCardHandler)
	root.HandleFunc("POST /api/persona/tasks", api.PersonaCreateTaskHandler)
	root.HandleFunc("PATCH /api/persona/messages/{messageId}", api.PersonaEditMessageHandler)
	root.HandleFunc("DELETE /api/persona/messages/{messageId}", api.PersonaDeleteMessageHandler)
	fh.Register(root)
	root.Handle("/api/", authSvc.Required(protected))
	ts := httptest.NewServer(root)
	defer ts.Close()

	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") + "/gateway"
	wsAlice := dialTestWS(t, wsURL, &http.Cookie{Name: "chattermax_session", Value: aliceSess})
	defer wsAlice.Close()
	readFrameMatching(t, wsAlice, 3*time.Second, func(f map[string]any) bool { return f["type"] == "ready" })
	_ = wsAlice.WriteJSON(map[string]any{"type": "subscribe", "channel": room.ID})
	readFrameMatching(t, wsAlice, 3*time.Second, func(f map[string]any) bool { return f["type"] == "history" })

	wsCora := dialTestWSWithHeader(t, wsURL, http.Header{"Authorization": {"Bearer " + coraKey}})
	defer wsCora.Close()
	readFrameMatching(t, wsCora, 3*time.Second, func(f map[string]any) bool { return f["type"] == "ready" })
	_ = wsCora.WriteJSON(map[string]any{"type": "subscribe", "channel": room.ID})
	readFrameMatching(t, wsCora, 3*time.Second, func(f map[string]any) bool { return f["type"] == "history" })

	// Non-admin member cannot flip peopleOnly.
	status, _ := doJSONReq(t, http.MethodPatch, ts.URL+"/api/rooms/"+room.ID+"/work", `{"peopleOnly":true}`, bobSess, "")
	if status != http.StatusForbidden {
		t.Fatalf("member PATCH peopleOnly status=%d, want 403", status)
	}

	// Admin flips peopleOnly on -> receives room.updated with peopleOnly=true.
	status, _ = doJSONReq(t, http.MethodPatch, ts.URL+"/api/rooms/"+room.ID+"/work", `{"peopleOnly":true}`, aliceSess, "")
	if status != http.StatusOK {
		t.Fatalf("admin PATCH peopleOnly status=%d, want 200", status)
	}
	upd := readFrameMatching(t, wsAlice, 3*time.Second, func(f map[string]any) bool {
		return f["type"] == "room.updated" && f["channel"] == room.ID && f["peopleOnly"] == true
	})
	if upd["peopleOnly"] != true {
		t.Fatalf("expected room.updated peopleOnly=true, got %+v", upd)
	}

	// Simultaneous working + peopleOnly returns 400.
	status, _ = doJSONReq(t, http.MethodPatch, ts.URL+"/api/rooms/"+room.ID+"/work", `{"roomKind":"working","durationHours":4,"peopleOnly":true}`, aliceSess, "")
	if status != http.StatusBadRequest {
		t.Fatalf("simultaneous working+peopleOnly status=%d, want 400", status)
	}

	// HTTP agent write roads return 403 with clear message.
	status, body := doJSONReq(t, http.MethodPatch, ts.URL+"/api/persona/messages/"+msgEdit.ID, `{"body":"edited"}`, "", coraKey)
	if status != http.StatusForbidden || !strings.Contains(body, "only people write in this room") {
		t.Fatalf("agent edit status=%d body=%s, want 403 only people write", status, body)
	}
	status, body = doJSONReq(t, http.MethodPost, ts.URL+"/api/persona/cards",
		fmt.Sprintf(`{"roomId":%q,"kind":"question","title":"Q","text":"T","choices":["A","B"],"waitingOnIds":[%q]}`, room.ID, alice.ID), "", coraKey)
	if status != http.StatusForbidden || !strings.Contains(body, "only people write in this room") {
		t.Fatalf("agent create card status=%d body=%s, want 403", status, body)
	}
	status, body = doJSONReq(t, http.MethodPost, ts.URL+"/api/persona/tasks",
		fmt.Sprintf(`{"roomId":%q,"title":"T"}`, room.ID), "", coraKey)
	if status != http.StatusForbidden || !strings.Contains(body, "only people write in this room") {
		t.Fatalf("agent create task status=%d body=%s, want 403", status, body)
	}

	// Agent file upload returns 403; human twin returns 201.
	status, body = uploadTinyPNG(t, ts.URL+"/api/rooms/"+room.ID+"/files", "", coraKey)
	if status != http.StatusForbidden || !strings.Contains(body, "only people write in this room") {
		t.Fatalf("agent upload status=%d body=%s, want 403", status, body)
	}
	status, body = uploadTinyPNG(t, ts.URL+"/api/rooms/"+room.ID+"/files", aliceSess, "")
	if status != http.StatusCreated {
		t.Fatalf("human upload twin status=%d body=%s, want 201", status, body)
	}

	// Agent delete own message stays ALLOWED (200).
	status, body = doJSONReq(t, http.MethodDelete, ts.URL+"/api/persona/messages/"+msgDelete.ID, "", "", coraKey)
	if status != http.StatusOK {
		t.Fatalf("agent delete own message status=%d body=%s, want 200", status, body)
	}

	// WS: agent message returns final error frame with code=people_only.
	_ = wsCora.WriteJSON(map[string]any{"type": "message", "channel": room.ID, "body": "blocked ws", "echo": true})
	errFrame := readFrameMatching(t, wsCora, 3*time.Second, func(f map[string]any) bool { return f["type"] == "error" })
	if errFrame["code"] != "people_only" || errFrame["channel"] != room.ID || errFrame["message"] != "only people write in this room" {
		t.Fatalf("unexpected WS message error frame: %+v", errFrame)
	}

	// Part 3: in a people_only room, reactions from a write-granted agent SUCCEED (quiet, max 3).
	var notifsBefore int
	_ = pool.QueryRow(ctx, `SELECT count(*) FROM notifications WHERE room_id = $1`, room.ID).Scan(&notifsBefore)
	for _, em := range []string{"👀", "👍", "🎉"} {
		_ = wsCora.WriteJSON(map[string]any{"type": "reaction", "channel": room.ID, "messageId": humanMsg.ID, "emoji": em, "op": "add"})
		readFrameMatching(t, wsAlice, 3*time.Second, func(f map[string]any) bool {
			return f["type"] == "reaction" && f["emoji"] == em && f["op"] == "add"
		})
	}
	var notifsAfter int
	_ = pool.QueryRow(ctx, `SELECT count(*) FROM notifications WHERE room_id = $1`, room.ID).Scan(&notifsAfter)
	if notifsAfter != notifsBefore {
		t.Fatalf("agent reaction created notifications: before=%d after=%d", notifsBefore, notifsAfter)
	}
	// 4th distinct emoji is refused with reaction_limit.
	_ = wsCora.WriteJSON(map[string]any{"type": "reaction", "channel": room.ID, "messageId": humanMsg.ID, "emoji": "🔥", "op": "add"})
	errFrame = readFrameMatching(t, wsCora, 3*time.Second, func(f map[string]any) bool { return f["type"] == "error" })
	if errFrame["code"] != "reaction_limit" {
		t.Fatalf("expected reaction_limit on 4th emoji, got %+v", errFrame)
	}

	// WS: agent typing broadcasts nothing (verify via sentinel human typing frame).
	wsBob := dialTestWS(t, wsURL, &http.Cookie{Name: "chattermax_session", Value: bobSess})
	defer wsBob.Close()
	readFrameMatching(t, wsBob, 3*time.Second, func(f map[string]any) bool { return f["type"] == "ready" })
	_ = wsBob.WriteJSON(map[string]any{"type": "subscribe", "channel": room.ID})
	readFrameMatching(t, wsBob, 3*time.Second, func(f map[string]any) bool { return f["type"] == "history" })

	_ = wsCora.WriteJSON(map[string]any{"type": "typing", "channel": room.ID})
	_ = wsBob.WriteJSON(map[string]any{"type": "typing", "channel": room.ID})
	for {
		var f map[string]any
		_ = wsAlice.SetReadDeadline(time.Now().Add(3 * time.Second))
		if err := wsAlice.ReadJSON(&f); err != nil {
			t.Fatalf("expected sentinel human typing frame: %v", err)
		}
		if f["type"] == "typing" && f["whoKind"] == "persona" {
			t.Fatalf("agent typing leaked into people_only room: %+v", f)
		}
		if f["type"] == "typing" && f["whoKind"] == "human" {
			break
		}
	}
	_ = wsAlice.SetReadDeadline(time.Time{})

	// Read-only grant blocks reactions too.
	status, body = doJSONReq(t, http.MethodPatch, ts.URL+"/api/personas/"+cora.ID+"/grants/"+room.ID, `{"writeMode":"read"}`, aliceSess, "")
	if status != http.StatusOK {
		t.Fatalf("PATCH grant read status=%d body=%s", status, body)
	}
	_ = wsCora.WriteJSON(map[string]any{"type": "reaction", "channel": room.ID, "messageId": humanMsg.ID, "emoji": "❤️", "op": "add"})
	errFrame = readFrameMatching(t, wsCora, 3*time.Second, func(f map[string]any) bool { return f["type"] == "error" })
	if errFrame["code"] != "read_only" || errFrame["channel"] != room.ID {
		t.Fatalf("unexpected read-only reaction error frame: %+v", errFrame)
	}
	// Restore Cora to write.
	status, _ = doJSONReq(t, http.MethodPatch, ts.URL+"/api/personas/"+cora.ID+"/grants/"+room.ID, `{"writeMode":"write"}`, aliceSess, "")
	if status != http.StatusOK {
		t.Fatalf("PATCH grant write status=%d", status)
	}

	// Human message naming @Cora must NOT wake Cora and must mark suppressed.
	_ = wsAlice.WriteJSON(map[string]any{"type": "message", "channel": room.ID, "body": "hey @Cora just fyi", "echo": true})
	msgFrame := readFrameMatching(t, wsAlice, 3*time.Second, func(f map[string]any) bool {
		if f["type"] != "message" || f["channel"] != room.ID {
			return false
		}
		m, _ := f["message"].(map[string]any)
		return m != nil && m["body"] == "hey @Cora just fyi"
	})
	if addr, ok := msgFrame["addressed"].([]any); ok && len(addr) > 0 {
		t.Fatalf("expected no addressed personas in people_only room, got %+v", addr)
	}
	m, _ := msgFrame["message"].(map[string]any)
	msgID, _ := m["id"].(string)
	var suppressed bool
	if err := pool.QueryRow(ctx, `SELECT suppressed_addressing FROM messages WHERE id = $1`, msgID).Scan(&suppressed); err != nil || !suppressed {
		t.Fatalf("expected suppressed_addressing=true on mention in people_only room, got %v err=%v", suppressed, err)
	}

	// Switch OFF -> agent message succeeds again.
	status, _ = doJSONReq(t, http.MethodPatch, ts.URL+"/api/rooms/"+room.ID+"/work", `{"peopleOnly":false}`, aliceSess, "")
	if status != http.StatusOK {
		t.Fatalf("disable peopleOnly status=%d, want 200", status)
	}
	readFrameMatching(t, wsAlice, 3*time.Second, func(f map[string]any) bool {
		return f["type"] == "room.updated" && f["channel"] == room.ID && f["peopleOnly"] == false
	})
	_ = wsCora.WriteJSON(map[string]any{"type": "message", "channel": room.ID, "body": "cora is back", "echo": true})
	readFrameMatching(t, wsCora, 3*time.Second, func(f map[string]any) bool {
		if f["type"] != "message" || f["channel"] != room.ID {
			return false
		}
		msg, _ := f["message"].(map[string]any)
		return msg != nil && msg["body"] == "cora is back"
	})
}

func doJSONReq(t *testing.T, method, url, body, sessCookie, bearerKey string) (int, string) {
	t.Helper()
	var r io.Reader
	if body != "" {
		r = strings.NewReader(body)
	}
	req, err := http.NewRequest(method, url, r)
	if err != nil {
		t.Fatal(err)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if sessCookie != "" {
		req.AddCookie(&http.Cookie{Name: "chattermax_session", Value: sessCookie})
	}
	if bearerKey != "" {
		req.Header.Set("Authorization", "Bearer "+bearerKey)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(raw)
}

func uploadTinyPNG(t *testing.T, url, sessCookie, bearerKey string) (int, string) {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 2, 2))
	img.Set(0, 0, color.RGBA{255, 0, 0, 255})
	var pngBuf bytes.Buffer
	if err := png.Encode(&pngBuf, img); err != nil {
		t.Fatal(err)
	}
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	fw, err := mw.CreateFormFile("files", "dot.png")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = fw.Write(pngBuf.Bytes())
	_ = mw.Close()
	req, err := http.NewRequest(http.MethodPost, url, &body)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	if sessCookie != "" {
		req.AddCookie(&http.Cookie{Name: "chattermax_session", Value: sessCookie})
	}
	if bearerKey != "" {
		req.Header.Set("Authorization", "Bearer "+bearerKey)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(raw)
}

func dialTestWSWithHeader(t *testing.T, url string, hdr http.Header) *websocket.Conn {
	t.Helper()
	conn, _, err := websocket.DefaultDialer.Dial(url, hdr)
	if err != nil {
		t.Fatalf("dial ws: %v", err)
	}
	return conn
}

func TestPassiveServerEnforcedAndAdminLockHTTP(t *testing.T) {
	dsn := os.Getenv("CHATTERMAX_TEST_DSN")
	if dsn == "" {
		t.Skip("CHATTERMAX_TEST_DSN not set")
	}
	ctx := context.Background()
	pool, err := db.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if err := db.Migrate(ctx, pool, static.Migrations); err != nil {
		t.Fatal(err)
	}
	st := store.New(pool)
	tag := fmt.Sprintf("%d", time.Now().UnixNano())

	alice, _ := st.UpsertUserBySubject(ctx, "psv-ali-"+tag, "Alice", "", "")
	bob, _ := st.UpsertUserBySubject(ctx, "psv-bob-"+tag, "Bob", "", "")
	sv, _ := st.CreateServer(ctx, "psv-sv-"+tag, "Passive Ship", alice.ID)
	_ = st.AddServerMember(ctx, sv.ID, bob.ID, "member")
	room, _ := st.CreateRoom(ctx, sv.ID, "psv-rm-"+tag, "ops", "public", "", alice.ID)
	cora, _ := st.CreatePersona(ctx, sv.ID, alice.ID, "psv-cora-"+tag, "Cora", "", "host")
	erin, _ := st.CreatePersona(ctx, sv.ID, bob.ID, "psv-erin-"+tag, "Erin", "", "host")
	_ = st.GrantPersonaRoom(ctx, cora.ID, room.ID, alice.ID)
	_ = st.GrantPersonaRoom(ctx, erin.ID, room.ID, bob.ID)

	allPol := "all"
	passivePol := "passive"
	if _, err := st.UpdatePersonaRoomGrant(ctx, store.RoomGrantPatch{
		PersonaID: cora.ID, RoomID: room.ID, ActorUserID: alice.ID, ActorName: "Alice", ActorIsAdmin: true,
		RespondPolicySet: true, RespondPolicy: &allPol,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.UpdatePersonaRoomGrant(ctx, store.RoomGrantPatch{
		PersonaID: erin.ID, RoomID: room.ID, ActorUserID: alice.ID, ActorName: "Alice", ActorIsAdmin: true,
		RespondPolicySet: true, RespondPolicy: &passivePol,
	}); err != nil {
		t.Fatal(err)
	}

	coraKey, _ := st.MintPersonaKey(ctx, cora.ID, "test")
	erinKey, _ := st.MintPersonaKey(ctx, erin.ID, "test")
	aliceSess, _ := st.CreateSession(ctx, alice.ID)
	bobSess, _ := st.CreateSession(ctx, bob.ID)

	// Non-admin owner Bob cannot widen Erin out of admin-set passive.
	authSvc := auth.NewService(st, auth.NewAuthenticator("dev", ""), "", false)
	hub := gateway.NewHub()
	api := New(st, "dev", dnd.New("", ""))
	api.SetAccessSyncer(hub)
	gw := gateway.NewHandler(hub, st, authSvc.UserFromRequest, dnd.New("", ""))
	protected := http.NewServeMux()
	api.Register(protected)
	root := http.NewServeMux()
	root.Handle("GET /gateway", gw)
	root.Handle("GET /api/persona/rooms", http.HandlerFunc(api.PersonaRoomsHandler))
	root.Handle("/api/", authSvc.Required(protected))
	ts := httptest.NewServer(root)
	defer ts.Close()

	// Legacy client sees respondPolicy="mentioned" while effectiveRespondPolicy="passive".
	status, body := doJSONReq(t, http.MethodGet, ts.URL+"/api/persona/rooms", "", "", erinKey)
	if status != http.StatusOK || !strings.Contains(body, `"respondPolicy":"mentioned"`) || !strings.Contains(body, `"effectiveRespondPolicy":"passive"`) {
		t.Fatalf("persona rooms unexpected: status=%d body=%s", status, body)
	}

	status, _ = doJSONReq(t, http.MethodPatch, ts.URL+"/api/personas/"+erin.ID+"/grants/"+room.ID, `{"respondPolicy":"mentioned"}`, bobSess, "")
	if status != http.StatusForbidden {
		t.Fatalf("Bob widening admin-set passive: status=%d, want 403", status)
	}

	// Seed a room message before subscribing.
	_, _ = st.InsertRoomUserMessage(ctx, room.ID, alice.ID, "before subscribe")

	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") + "/gateway"
	wsAlice := dialTestWS(t, wsURL, &http.Cookie{Name: "chattermax_session", Value: aliceSess})
	defer wsAlice.Close()
	readFrameMatching(t, wsAlice, 3*time.Second, func(f map[string]any) bool { return f["type"] == "ready" })
	_ = wsAlice.WriteJSON(map[string]any{"type": "subscribe", "channel": room.ID})
	readFrameMatching(t, wsAlice, 3*time.Second, func(f map[string]any) bool { return f["type"] == "history" })

	wsCora := dialTestWSWithHeader(t, wsURL, http.Header{"Authorization": {"Bearer " + coraKey}})
	defer wsCora.Close()
	readFrameMatching(t, wsCora, 3*time.Second, func(f map[string]any) bool { return f["type"] == "ready" })
	_ = wsCora.WriteJSON(map[string]any{"type": "subscribe", "channel": room.ID})
	readFrameMatching(t, wsCora, 3*time.Second, func(f map[string]any) bool { return f["type"] == "history" })

	wsErin := dialTestWSWithHeader(t, wsURL, http.Header{"Authorization": {"Bearer " + erinKey}})
	defer wsErin.Close()
	readyErin := readFrameMatching(t, wsErin, 3*time.Second, func(f map[string]any) bool { return f["type"] == "ready" })
	if sess, _ := readyErin["session"].(map[string]any); sess["respondPolicy"] == "passive" {
		t.Fatalf("ready frame leaked passive to legacy client: %+v", sess)
	}
	_ = wsErin.WriteJSON(map[string]any{"type": "subscribe", "channel": room.ID})
	// Passive room MUST send presence only, NO history push!
	_ = wsErin.WriteJSON(map[string]any{"type": "ping"})
	for {
		var f map[string]any
		_ = wsErin.SetReadDeadline(time.Now().Add(3 * time.Second))
		if err := wsErin.ReadJSON(&f); err != nil {
			t.Fatalf("expected pong from wsErin: %v", err)
		}
		if f["type"] == "history" {
			t.Fatalf("passive room pushed history catch-up on subscribe: %+v", f)
		}
		if f["type"] == "pong" {
			break
		}
	}
	_ = wsErin.SetReadDeadline(time.Time{})

	// Human message naming @Erin: Cora wakes, Erin receives NOTHING.
	_ = wsAlice.WriteJSON(map[string]any{"type": "message", "channel": room.ID, "body": "hello @Erin and team", "echo": true})
	readFrameMatching(t, wsCora, 3*time.Second, func(f map[string]any) bool {
		m, _ := f["message"].(map[string]any)
		return f["type"] == "message" && m != nil && m["body"] == "hello @Erin and team"
	})
	_ = wsErin.WriteJSON(map[string]any{"type": "ping"})
	for {
		var f map[string]any
		_ = wsErin.SetReadDeadline(time.Now().Add(3 * time.Second))
		if err := wsErin.ReadJSON(&f); err != nil {
			t.Fatalf("expected pong from wsErin after message: %v", err)
		}
		if f["type"] == "message" {
			t.Fatalf("passive agent received live message push: %+v", f)
		}
		if f["type"] == "pong" {
			break
		}
	}
	_ = wsErin.SetReadDeadline(time.Time{})

	// Admin switches Erin from passive -> mentioned while connected.
	// Nothing old floods in; the NEXT message arrives.
	status, _ = doJSONReq(t, http.MethodPatch, ts.URL+"/api/personas/"+erin.ID+"/grants/"+room.ID, `{"respondPolicy":"mentioned"}`, aliceSess, "")
	if status != http.StatusOK {
		t.Fatalf("admin widening passive->mentioned: status=%d, want 200", status)
	}
	_ = wsAlice.WriteJSON(map[string]any{"type": "message", "channel": room.ID, "body": "@Erin now live", "echo": true})
	got := readFrameMatching(t, wsErin, 3*time.Second, func(f map[string]any) bool {
		return f["type"] == "message"
	})
	if m, _ := got["message"].(map[string]any); m == nil || m["body"] != "@Erin now live" {
		t.Fatalf("expected only new message after leaving passive, got %+v", got)
	}

	// Attach flow preserves roomGrants (writeMode=react, respondPolicy=passive).
	req, err := st.CreateAttachRequest(ctx, store.CreateAttachInput{
		AgentKind:   "claude",
		DeviceName:  "Laptop",
		RequesterIP: "127.0.0.1",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.LookupAttachRequest(ctx, req.ShortCode, alice.ID); err != nil {
		t.Fatal(err)
	}
	reactMode := "react"
	if _, err := st.ApproveAttachRequest(ctx, store.ApproveAttachInput{
		RequestID:    req.ID,
		UserID:       alice.ID,
		ServerID:     sv.ID,
		PersonaName:  "Scout",
		RoomIDs:      []string{room.ID},
		RoomGrants:   map[string]store.RoomGrantOptions{room.ID: {WriteMode: &reactMode, RespondPolicy: &passivePol}},
		TappedNumber: req.VerifyNumber,
	}); err != nil {
		t.Fatal(err)
	}
	claimed, err := st.ClaimAttachRequest(ctx, req.PollSecret)
	if err != nil {
		t.Fatal(err)
	}
	wm, pol, err := st.EffectiveGrantForPersonaRoom(ctx, claimed.Persona.ID, room.ID)
	if err != nil || wm != "react" || pol != "passive" {
		t.Fatalf("attach roomGrants lost: writeMode=%q policy=%q err=%v", wm, pol, err)
	}

	// grantPersona validates writeMode/respondPolicy BEFORE inserting a grant row.
	freshRoom, _ := st.CreateRoom(ctx, sv.ID, "psv-rm2-"+tag, "fresh", "public", "", alice.ID)
	status, _ = doJSONReq(t, http.MethodPost, ts.URL+"/api/personas/"+erin.ID+"/grants",
		fmt.Sprintf(`{"roomId":%q,"writeMode":"bogus"}`, freshRoom.ID), aliceSess, "")
	if status != http.StatusBadRequest {
		t.Fatalf("invalid writeMode on grantPersona: status=%d, want 400", status)
	}
	if ok, _ := st.PersonaCanAccessRoom(ctx, erin.ID, freshRoom.ID); ok {
		t.Fatalf("grantPersona inserted grant despite invalid writeMode")
	}
}

func TestOldClientPassiveRoomReceivesNoPushOrReconnectHistory(t *testing.T) {
	dsn := os.Getenv("CHATTERMAX_TEST_DSN")
	if dsn == "" {
		t.Skip("CHATTERMAX_TEST_DSN not set")
	}
	ctx := context.Background()
	pool, err := db.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if err := db.Migrate(ctx, pool, static.Migrations); err != nil {
		t.Fatal(err)
	}
	st := store.New(pool)
	tag := fmt.Sprintf("%d", time.Now().UnixNano())

	alice, _ := st.UpsertUserBySubject(ctx, "ocp-ali-"+tag, "Alice", "", "")
	sv, _ := st.CreateServer(ctx, "ocp-sv-"+tag, "Legacy Passive", alice.ID)
	room, _ := st.CreateRoom(ctx, sv.ID, "ocp-rm-"+tag, "people", "public", "", alice.ID)
	erin, _ := st.CreatePersona(ctx, sv.ID, alice.ID, "ocp-erin-"+tag, "Erin", "", "host")
	_ = st.GrantPersonaRoom(ctx, erin.ID, room.ID, alice.ID)
	passivePol := "passive"
	if _, err := st.UpdatePersonaRoomGrant(ctx, store.RoomGrantPatch{
		PersonaID: erin.ID, RoomID: room.ID, ActorUserID: alice.ID, ActorName: "Alice", ActorIsAdmin: true,
		RespondPolicySet: true, RespondPolicy: &passivePol,
	}); err != nil {
		t.Fatal(err)
	}
	seed, err := st.InsertRoomUserMessage(ctx, room.ID, alice.ID, "chat in people room")
	if err != nil {
		t.Fatal(err)
	}
	erinKey, _ := st.MintPersonaKey(ctx, erin.ID, "legacy")

	authSvc := auth.NewService(st, auth.NewAuthenticator("dev", ""), "", false)
	hub := gateway.NewHub()
	gw := gateway.NewHandler(hub, st, authSvc.UserFromRequest, dnd.New("", ""))
	root := http.NewServeMux()
	root.Handle("GET /gateway", gw)
	ts := httptest.NewServer(root)
	defer ts.Close()
	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") + "/gateway"

	ws := dialTestWSWithHeader(t, wsURL, http.Header{"Authorization": {"Bearer " + erinKey}})
	defer ws.Close()
	ready := readFrameMatching(t, ws, 3*time.Second, func(f map[string]any) bool { return f["type"] == "ready" })
	if sess, _ := ready["session"].(map[string]any); sess["respondPolicy"] == "passive" {
		t.Fatalf("legacy ready frame leaked passive: %+v", sess)
	}

	// Subscribe sends no history catch-up push.
	_ = ws.WriteJSON(map[string]any{"type": "subscribe", "channel": room.ID})
	_ = ws.WriteJSON(map[string]any{"type": "ping"})
	for {
		var f map[string]any
		_ = ws.SetReadDeadline(time.Now().Add(3 * time.Second))
		if err := ws.ReadJSON(&f); err != nil {
			t.Fatalf("expected pong: %v", err)
		}
		if f["type"] == "history" {
			t.Fatalf("subscribe pushed history in passive room: %+v", f)
		}
		if f["type"] == "pong" {
			break
		}
	}
	_ = ws.SetReadDeadline(time.Time{})

	// Cursored reconnect catch-up returns an empty history frame immediately.
	_ = ws.WriteJSON(map[string]any{"type": "history", "channel": room.ID, "afterNum": seed.Num - 1, "limit": 20})
	catchup := readFrameMatching(t, ws, 3*time.Second, func(f map[string]any) bool { return f["type"] == "history" })
	if msgs, _ := catchup["messages"].([]any); len(msgs) != 0 {
		t.Fatalf("cursored catch-up returned messages in passive room: %+v", catchup)
	}

	// Un-cursored explicit pull (chattermax_recent) DOES return the messages.
	_ = ws.WriteJSON(map[string]any{"type": "history", "channel": room.ID, "limit": 20})
	pull := readFrameMatching(t, ws, 3*time.Second, func(f map[string]any) bool { return f["type"] == "history" })
	msgs, _ := pull["messages"].([]any)
	if len(msgs) == 0 {
		t.Fatalf("un-cursored explicit pull returned empty in passive room: %+v", pull)
	}
}

func TestGrantPersonaAtomicWithOptions(t *testing.T) {
	dsn := os.Getenv("CHATTERMAX_TEST_DSN")
	if dsn == "" {
		t.Skip("CHATTERMAX_TEST_DSN not set")
	}
	ctx := context.Background()
	pool, err := db.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if err := db.Migrate(ctx, pool, static.Migrations); err != nil {
		t.Fatal(err)
	}
	st := store.New(pool)
	tag := fmt.Sprintf("%d", time.Now().UnixNano())

	alice, _ := st.UpsertUserBySubject(ctx, "atm-ali-"+tag, "Alice", "", "")
	bob, _ := st.UpsertUserBySubject(ctx, "atm-bob-"+tag, "Bob", "", "")
	sv, _ := st.CreateServer(ctx, "atm-sv-"+tag, "Atomic Ship", alice.ID)
	_ = st.AddServerMember(ctx, sv.ID, bob.ID, "member")
	openRoom, _ := st.CreateRoom(ctx, sv.ID, "atm-opn-"+tag, "deck", "public", "", alice.ID)
	lockRoom, _ := st.CreateRoom(ctx, sv.ID, "atm-lck-"+tag, "vault", "private", "", alice.ID)
	if err := st.AddRoomMember(ctx, lockRoom.ID, alice.ID, "moderator"); err != nil {
		t.Fatal(err)
	}
	if err := st.AddRoomMember(ctx, lockRoom.ID, bob.ID, "member"); err != nil {
		t.Fatal(err)
	}
	outsideAdmin, _ := st.UpsertUserBySubject(ctx, "atm-adm-"+tag, "Erin", "", "")
	_ = st.AddServerMember(ctx, sv.ID, outsideAdmin.ID, "admin")

	cora, _ := st.CreatePersona(ctx, sv.ID, bob.ID, "atm-cora-"+tag, "Cora", "", "host")
	coraKey, _ := st.MintPersonaKey(ctx, cora.ID, "test")
	aliceSess, _ := st.CreateSession(ctx, alice.ID)
	bobSess, _ := st.CreateSession(ctx, bob.ID)
	outsideAdminSess, _ := st.CreateSession(ctx, outsideAdmin.ID)

	authSvc := auth.NewService(st, auth.NewAuthenticator("dev", ""), "", false)
	hub := gateway.NewHub()
	api := New(st, "dev", dnd.New("", ""))
	api.SetAccessSyncer(hub)
	gw := gateway.NewHandler(hub, st, authSvc.UserFromRequest, dnd.New("", ""))
	protected := http.NewServeMux()
	api.Register(protected)
	root := http.NewServeMux()
	root.Handle("GET /gateway", gw)
	root.Handle("GET /api/persona/rooms", http.HandlerFunc(api.PersonaRoomsHandler))
	root.Handle("/api/", authSvc.Required(protected))
	ts := httptest.NewServer(root)
	defer ts.Close()

	// Install temporary trigger that fails whenever write_mode='read' is written on openRoom or lockRoom.
	fnName := "fail_read_grant_" + tag
	trigName := "trg_fail_read_grant_" + tag
	if _, err := pool.Exec(ctx, fmt.Sprintf(`
		CREATE FUNCTION %s() RETURNS trigger AS $$
		BEGIN
			IF NEW.write_mode = 'read' AND NEW.room_id IN ('%s'::uuid, '%s'::uuid) THEN
				RAISE EXCEPTION 'forced grant setting failure';
			END IF;
			RETURN NEW;
		END;
		$$ LANGUAGE plpgsql;
		CREATE TRIGGER %s BEFORE INSERT OR UPDATE ON persona_room_grants
		FOR EACH ROW EXECUTE FUNCTION %s();`, fnName, openRoom.ID, lockRoom.ID, trigName, fnName)); err != nil {
		t.Fatal(err)
	}
	dropTrig := func() {
		_, _ = pool.Exec(ctx, fmt.Sprintf(`DROP TRIGGER IF EXISTS %s ON persona_room_grants; DROP FUNCTION IF EXISTS %s();`, trigName, fnName))
	}
	defer dropTrig()

	assertNoGrant := func(roomID, label string) {
		t.Helper()
		var cnt int
		if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM persona_room_grants WHERE persona_id = $1 AND room_id = $2`, cora.ID, roomID).Scan(&cnt); err != nil {
			t.Fatal(err)
		}
		if cnt != 0 {
			t.Fatalf("%s: expected 0 grant rows after failed option, got %d", label, cnt)
		}
		_, body := doJSONReq(t, http.MethodGet, ts.URL+"/api/persona/rooms", "", "", coraKey)
		if strings.Contains(body, roomID) {
			t.Fatalf("%s: persona must not see rolled-back room in /api/persona/rooms: %s", label, body)
		}
		wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") + "/gateway"
		ws := dialTestWSWithHeader(t, wsURL, http.Header{"Authorization": {"Bearer " + coraKey}})
		defer ws.Close()
		readFrameMatching(t, ws, 3*time.Second, func(f map[string]any) bool { return f["type"] == "ready" })
		_ = ws.WriteJSON(map[string]any{"type": "subscribe", "channel": roomID})
		_ = ws.WriteJSON(map[string]any{"type": "message", "channel": roomID, "body": "sneak", "echo": true})
		_ = ws.WriteJSON(map[string]any{"type": "ping"})
		for {
			var f map[string]any
			_ = ws.SetReadDeadline(time.Now().Add(3 * time.Second))
			if err := ws.ReadJSON(&f); err != nil {
				t.Fatalf("%s: expected pong after blocked subscribe/message: %v", label, err)
			}
			if f["type"] == "history" || f["type"] == "message" {
				t.Fatalf("%s: ungranted persona must not read or write room, got frame %+v", label, f)
			}
			if f["type"] == "pong" {
				break
			}
		}
		var msgCnt int
		if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM messages WHERE room_id = $1`, roomID).Scan(&msgCnt); err != nil {
			t.Fatal(err)
		}
		if msgCnt != 0 {
			t.Fatalf("%s: expected 0 messages after rolled-back grant, got %d", label, msgCnt)
		}
	}

	// 1. Forced error on locked room: non-200, no grant row, agent cannot read or write.
	status, body := doJSONReq(t, http.MethodPost, ts.URL+"/api/personas/"+cora.ID+"/grants",
		fmt.Sprintf(`{"roomId":%q,"writeMode":"read"}`, lockRoom.ID), aliceSess, "")
	if status == http.StatusOK {
		t.Fatalf("locked room forced error returned 200: %s", body)
	}
	assertNoGrant(lockRoom.ID, "locked room")

	// 2. Forced error on open room: non-200, no grant row, agent cannot read or write.
	status, body = doJSONReq(t, http.MethodPost, ts.URL+"/api/personas/"+cora.ID+"/grants",
		fmt.Sprintf(`{"roomId":%q,"writeMode":"read"}`, openRoom.ID), aliceSess, "")
	if status == http.StatusOK {
		t.Fatalf("open room forced error returned 200: %s", body)
	}
	assertNoGrant(openRoom.ID, "open room")

	// 3. Drop trigger: grant with "read" succeeds on both locked and open rooms,
	//    and the very first write straight after is refused immediately.
	dropTrig()
	for _, tc := range []struct {
		name, roomID string
	}{
		{"locked", lockRoom.ID},
		{"open", openRoom.ID},
	} {
		status, body = doJSONReq(t, http.MethodPost, ts.URL+"/api/personas/"+cora.ID+"/grants",
			fmt.Sprintf(`{"roomId":%q,"writeMode":"read"}`, tc.roomID), aliceSess, "")
		if status != http.StatusOK {
			t.Fatalf("%s grant with read failed: status=%d body=%s", tc.name, status, body)
		}
		if err := st.CheckPersonaCanWriteRoom(ctx, tc.roomID, cora.ID); !errors.Is(err, store.ErrPersonaReadOnly) {
			t.Fatalf("%s first write check right after read grant: got %v, want ErrPersonaReadOnly", tc.name, err)
		}
		wm, _, _ := st.EffectiveGrantForPersonaRoom(ctx, cora.ID, tc.roomID)
		if wm != "read" {
			t.Fatalf("%s grant write_mode=%q, want read", tc.name, wm)
		}
		wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") + "/gateway"
		ws := dialTestWSWithHeader(t, wsURL, http.Header{"Authorization": {"Bearer " + coraKey}})
		readFrameMatching(t, ws, 3*time.Second, func(f map[string]any) bool { return f["type"] == "ready" })
		_ = ws.WriteJSON(map[string]any{"type": "subscribe", "channel": tc.roomID})
		readFrameMatching(t, ws, 3*time.Second, func(f map[string]any) bool { return f["type"] == "history" })
		_ = ws.WriteJSON(map[string]any{"type": "message", "channel": tc.roomID, "body": "first blocked write", "echo": true})
		errFrame := readFrameMatching(t, ws, 3*time.Second, func(f map[string]any) bool { return f["type"] == "error" })
		_ = ws.Close()
		if errFrame["code"] != "read_only" {
			t.Fatalf("%s first WS write after read grant: expected error code read_only, got %+v", tc.name, errFrame)
		}
	}

	// 4. Existing grant keeps its old setting when a non-admin owner tries to widen an admin-locked grant.
	status, body = doJSONReq(t, http.MethodPost, ts.URL+"/api/personas/"+cora.ID+"/grants",
		fmt.Sprintf(`{"roomId":%q,"writeMode":"write"}`, openRoom.ID), bobSess, "")
	if status != http.StatusForbidden {
		t.Fatalf("Bob widening admin-locked grant via POST /grants: status=%d body=%s, want 403", status, body)
	}
	if wm, _, _ := st.EffectiveGrantForPersonaRoom(ctx, cora.ID, openRoom.ID); wm != "read" {
		t.Fatalf("existing grant must stay read after 403, got %q", wm)
	}

	// 5. Locked-room ruling on PATCH /grants: outside non-owner admin gets 404.
	status, _ = doJSONReq(t, http.MethodPatch, ts.URL+"/api/personas/"+cora.ID+"/grants/"+lockRoom.ID,
		`{"writeMode":"write"}`, outsideAdminSess, "")
	if status != http.StatusNotFound {
		t.Fatalf("outside admin PATCH on locked room grant: status=%d, want 404", status)
	}
}

func TestAdminGrantLockOutlivesLeaveAndPassiveCardsQuiet(t *testing.T) {
	dsn := os.Getenv("CHATTERMAX_TEST_DSN")
	if dsn == "" {
		t.Skip("CHATTERMAX_TEST_DSN not set")
	}
	ctx := context.Background()
	pool, err := db.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if err := db.Migrate(ctx, pool, static.Migrations); err != nil {
		t.Fatal(err)
	}
	st := store.New(pool)
	tag := fmt.Sprintf("%d", time.Now().UnixNano())

	alice, _ := st.UpsertUserBySubject(ctx, "lck-ali-"+tag, "Alice", "", "")
	bob, _ := st.UpsertUserBySubject(ctx, "lck-bob-"+tag, "Bob", "", "")
	sv, _ := st.CreateServer(ctx, "lck-sv-"+tag, "Lock Ship", alice.ID)
	_ = st.AddServerMember(ctx, sv.ID, bob.ID, "member")
	openRoom, _ := st.CreateRoom(ctx, sv.ID, "lck-opn-"+tag, "deck", "public", "", alice.ID)
	lockRoom, _ := st.CreateRoom(ctx, sv.ID, "lck-prv-"+tag, "vault", "private", "", alice.ID)
	if err := st.AddRoomMember(ctx, lockRoom.ID, alice.ID, "moderator"); err != nil {
		t.Fatal(err)
	}
	if err := st.AddRoomMember(ctx, lockRoom.ID, bob.ID, "member"); err != nil {
		t.Fatal(err)
	}
	cora, _ := st.CreatePersona(ctx, sv.ID, bob.ID, "lck-cora-"+tag, "Cora", "", "host")
	_, _ = st.MintPersonaKey(ctx, cora.ID, "test")
	aliceSess, _ := st.CreateSession(ctx, alice.ID)
	bobSess, _ := st.CreateSession(ctx, bob.ID)

	authSvc := auth.NewService(st, auth.NewAuthenticator("dev", ""), "", false)
	hub := gateway.NewHub()
	api := New(st, "dev", dnd.New("", ""))
	api.SetAccessSyncer(hub)
	protected := http.NewServeMux()
	api.Register(protected)
	root := http.NewServeMux()
	root.Handle("/api/", authSvc.Required(protected))
	ts := httptest.NewServer(root)
	defer ts.Close()

	// 1. Open room: admin locks May=read and Responds to=passive; Bob removes and re-adds.
	status, body := doJSONReq(t, http.MethodPost, ts.URL+"/api/personas/"+cora.ID+"/grants",
		fmt.Sprintf(`{"roomId":%q,"writeMode":"read","respondPolicy":"passive"}`, openRoom.ID), aliceSess, "")
	if status != http.StatusOK {
		t.Fatalf("admin lock grant open room: status=%d body=%s", status, body)
	}
	status, _ = doJSONReq(t, http.MethodDelete, ts.URL+"/api/personas/"+cora.ID+"/grants/"+openRoom.ID, "", bobSess, "")
	if status != http.StatusOK && status != http.StatusNoContent {
		t.Fatalf("Bob remove cora from open room: status=%d", status)
	}
	// Explicit wider re-add must fail 403 and leave 0 grant rows.
	for _, payload := range []string{
		fmt.Sprintf(`{"roomId":%q,"writeMode":"write"}`, openRoom.ID),
		fmt.Sprintf(`{"roomId":%q,"respondPolicy":"mentioned"}`, openRoom.ID),
		fmt.Sprintf(`{"roomId":%q,"respondPolicy":null}`, openRoom.ID),
	} {
		status, body = doJSONReq(t, http.MethodPost, ts.URL+"/api/personas/"+cora.ID+"/grants", payload, bobSess, "")
		if status != http.StatusForbidden {
			t.Fatalf("Bob wider re-add %s: status=%d body=%s, want 403", payload, status, body)
		}
	}
	// Default re-add preserves both admin locks and surfaces attribution in the response.
	status, body = doJSONReq(t, http.MethodPost, ts.URL+"/api/personas/"+cora.ID+"/grants",
		fmt.Sprintf(`{"roomId":%q}`, openRoom.ID), bobSess, "")
	if status != http.StatusOK ||
		!strings.Contains(body, `"writeMode":"read"`) ||
		!strings.Contains(body, `"writeModeByAdmin":true`) ||
		!strings.Contains(body, `"writeModeByName":"Alice"`) ||
		!strings.Contains(body, `"respondPolicy":"passive"`) ||
		!strings.Contains(body, `"respondPolicyByAdmin":true`) {
		t.Fatalf("default re-add lost admin lock: status=%d body=%s", status, body)
	}
	if err := st.CheckPersonaCanWriteRoom(ctx, openRoom.ID, cora.ID); !errors.Is(err, store.ErrPersonaReadOnly) {
		t.Fatalf("re-added agent must still be read-only, got %v", err)
	}
	if wm, pol, err := st.EffectiveGrantForPersonaRoom(ctx, cora.ID, openRoom.ID); err != nil || wm != "read" || pol != "passive" {
		t.Fatalf("re-added grant=(%q,%q,%v), want (read,passive,nil)", wm, pol, err)
	}

	// Admin lifts lock -> cleared from persona_room_grant_locks and agent writes again.
	status, body = doJSONReq(t, http.MethodPatch, ts.URL+"/api/personas/"+cora.ID+"/grants/"+openRoom.ID,
		`{"writeMode":"write","respondPolicy":null}`, aliceSess, "")
	if status != http.StatusOK {
		t.Fatalf("admin lift lock: status=%d body=%s", status, body)
	}
	var lockCnt int
	_ = pool.QueryRow(ctx, `SELECT COUNT(*) FROM persona_room_grant_locks WHERE persona_id = $1 AND room_id = $2`, cora.ID, openRoom.ID).Scan(&lockCnt)
	if lockCnt != 0 {
		t.Fatalf("expected 0 lock rows after admin lift, got %d", lockCnt)
	}
	if err := st.CheckPersonaCanWriteRoom(ctx, openRoom.ID, cora.ID); err != nil {
		t.Fatalf("expected write allowed after admin lift, got %v", err)
	}

	// 2. Locked room: admin locks May=read and Responds to=passive; Bob removes; default re-add preserves lock.
	status, body = doJSONReq(t, http.MethodPost, ts.URL+"/api/personas/"+cora.ID+"/grants",
		fmt.Sprintf(`{"roomId":%q,"writeMode":"read","respondPolicy":"passive"}`, lockRoom.ID), aliceSess, "")
	if status != http.StatusOK {
		t.Fatalf("admin lock grant locked room: status=%d body=%s", status, body)
	}
	status, _ = doJSONReq(t, http.MethodDelete, ts.URL+"/api/personas/"+cora.ID+"/grants/"+lockRoom.ID, "", bobSess, "")
	if status != http.StatusOK && status != http.StatusNoContent {
		t.Fatalf("Bob remove cora from locked room: status=%d", status)
	}
	// Re-add via default GrantPersonaRoom (non-admin) and via admin default POST /grants both preserve the lock.
	if err := st.GrantPersonaRoom(ctx, cora.ID, lockRoom.ID, bob.ID); err != nil {
		t.Fatalf("default GrantPersonaRoom on locked room: %v", err)
	}
	if wm, pol, err := st.EffectiveGrantForPersonaRoom(ctx, cora.ID, lockRoom.ID); err != nil || wm != "read" || pol != "passive" {
		t.Fatalf("locked room GrantPersonaRoom lost lock: (%q,%q,%v)", wm, pol, err)
	}
	_ = st.RevokePersonaRoom(ctx, cora.ID, lockRoom.ID)
	status, body = doJSONReq(t, http.MethodPost, ts.URL+"/api/personas/"+cora.ID+"/grants",
		fmt.Sprintf(`{"roomId":%q}`, lockRoom.ID), aliceSess, "")
	if status != http.StatusOK || !strings.Contains(body, `"writeMode":"read"`) || !strings.Contains(body, `"respondPolicy":"passive"`) {
		t.Fatalf("admin default re-add in locked room lost lock: status=%d body=%s", status, body)
	}

	// 3. Delete agent & recreate twin: lock cascades away and new agent starts with write.
	if _, err := pool.Exec(ctx, `DELETE FROM personas WHERE id = $1`, cora.ID); err != nil {
		t.Fatal(err)
	}
	_ = pool.QueryRow(ctx, `SELECT COUNT(*) FROM persona_room_grant_locks WHERE persona_id = $1`, cora.ID).Scan(&lockCnt)
	if lockCnt != 0 {
		t.Fatalf("deleting persona should cascade lock rows, got %d", lockCnt)
	}
	cora2, _ := st.CreatePersona(ctx, sv.ID, bob.ID, "lck-cora-"+tag, "Cora", "", "host")
	if err := st.GrantPersonaRoom(ctx, cora2.ID, lockRoom.ID, alice.ID); err != nil {
		t.Fatal(err)
	}
	if wm, pol, err := st.EffectiveGrantForPersonaRoom(ctx, cora2.ID, lockRoom.ID); err != nil || wm != "write" || pol != "mentioned" {
		t.Fatalf("new recreated agent should start unlocked, got (%q,%q,%v)", wm, pol, err)
	}

	// 4. Passive card wake rule: 3 cards answered while passive settle quietly (0 wakes now, 0 delayed wakes after lift, 3 answers readable).
	cardRoom, _ := st.CreateRoom(ctx, sv.ID, "lck-crd-"+tag, "cards", "public", "", alice.ID)
	_, _ = st.MintPersonaKey(ctx, cora2.ID, "cards-key")
	_ = st.GrantPersonaRoom(ctx, cora2.ID, cardRoom.ID, alice.ID)
	var cids []string
	for i := 1; i <= 3; i++ {
		hv, _, err := st.CreateCard(ctx, cora2, store.CreateCardInput{
			RoomID: cardRoom.ID, Title: fmt.Sprintf("Passive Q %d", i), Choices: []string{"Yes", "No"}, WaitingOnIDs: []string{alice.ID},
		})
		if err != nil {
			t.Fatal(err)
		}
		cids = append(cids, hv.ID)
	}
	passivePol := "passive"
	if _, err := st.UpdatePersonaRoomGrant(ctx, store.RoomGrantPatch{
		PersonaID: cora2.ID, RoomID: cardRoom.ID, ActorUserID: alice.ID, ActorName: "Alice", ActorIsAdmin: true,
		RespondPolicySet: true, RespondPolicy: &passivePol,
	}); err != nil {
		t.Fatal(err)
	}
	for _, cid := range cids {
		cv, _ := st.GetCardForUser(ctx, alice.ID, cid)
		if _, err := st.AnswerCard(ctx, alice.ID, cid, cv.Rev, "Yes", ""); err != nil {
			t.Fatal(err)
		}
		// Advance undo window past 60 s so RunCardWakePass and GetCardForPersona both run at real now.
		if _, err := pool.Exec(ctx, `UPDATE cards SET pending_until = now() - interval '1 second' WHERE id = $1`, cid); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := st.RunCardWakePass(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	var wakeMsgs int
	_ = pool.QueryRow(ctx, `SELECT COUNT(*) FROM messages WHERE room_id = $1 AND sender_system = true`, cardRoom.ID).Scan(&wakeMsgs)
	if wakeMsgs != 0 {
		t.Fatalf("expected 0 wake messages while passive, got %d", wakeMsgs)
	}
	for _, cid := range cids {
		var ws string
		var notified bool
		if err := pool.QueryRow(ctx, `SELECT wake_status, notified_at IS NOT NULL FROM cards WHERE id = $1`, cid).Scan(&ws, &notified); err != nil {
			t.Fatal(err)
		}
		if ws != "quiet_passive" || !notified {
			t.Fatalf("card %s expected wake_status=quiet_passive notified=true, got (%q,%v)", cid, ws, notified)
		}
	}
	// Lift passive -> run wake pass again -> STILL 0 delayed wake messages!
	if _, err := st.UpdatePersonaRoomGrant(ctx, store.RoomGrantPatch{
		PersonaID: cora2.ID, RoomID: cardRoom.ID, ActorUserID: alice.ID, ActorName: "Alice", ActorIsAdmin: true,
		RespondPolicySet: true, RespondPolicy: nil,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.RunCardWakePass(ctx, time.Now().Add(5*time.Minute)); err != nil {
		t.Fatal(err)
	}
	_ = pool.QueryRow(ctx, `SELECT COUNT(*) FROM messages WHERE room_id = $1 AND sender_system = true`, cardRoom.ID).Scan(&wakeMsgs)
	if wakeMsgs != 0 {
		t.Fatalf("lifting passive fired %d delayed card wake(s), want 0", wakeMsgs)
	}
	// Agent still finds all 3 answers on request!
	for _, cid := range cids {
		pv, err := st.GetCardForPersona(ctx, cora2.ID, cid)
		if err != nil || len(pv.Answers) != 1 || pv.Answers[0].Choice != "Yes" {
			t.Fatalf("agent could not read passive card %s answer: pv=%+v err=%v", cid, pv, err)
		}
	}
}

func TestAdminFloorAttributionAndQuietModesNoDelayedWake(t *testing.T) {
	dsn := os.Getenv("CHATTERMAX_TEST_DSN")
	if dsn == "" {
		t.Skip("CHATTERMAX_TEST_DSN not set")
	}
	ctx := context.Background()
	pool, err := db.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if err := db.Migrate(ctx, pool, static.Migrations); err != nil {
		t.Fatal(err)
	}
	st := store.New(pool)
	tag := fmt.Sprintf("%d", time.Now().UnixNano())

	alice, _ := st.UpsertUserBySubject(ctx, "flr-ali-"+tag, "Alice", "", "")
	bob, _ := st.UpsertUserBySubject(ctx, "flr-bob-"+tag, "Bob", "", "")
	sv, _ := st.CreateServer(ctx, "flr-sv-"+tag, "Floor Ship", alice.ID)
	_ = st.AddServerMember(ctx, sv.ID, bob.ID, "member")
	rm, _ := st.CreateRoom(ctx, sv.ID, "flr-rm-"+tag, "deck", "public", "", alice.ID)
	cora, _ := st.CreatePersona(ctx, sv.ID, bob.ID, "flr-cora-"+tag, "Cora", "", "host")
	_, _ = st.MintPersonaKey(ctx, cora.ID, "test")
	_ = st.GrantPersonaRoom(ctx, cora.ID, rm.ID, alice.ID)

	aliceSess, _ := st.CreateSession(ctx, alice.ID)
	bobSess, _ := st.CreateSession(ctx, bob.ID)

	authSvc := auth.NewService(st, auth.NewAuthenticator("dev", ""), "", false)
	hub := gateway.NewHub()
	api := New(st, "dev", dnd.New("", ""))
	api.SetAccessSyncer(hub)
	protected := http.NewServeMux()
	api.Register(protected)
	root := http.NewServeMux()
	root.Handle("/api/", authSvc.Required(protected))
	ts := httptest.NewServer(root)
	defer ts.Close()

	// 1. Alice (admin) sets May=react and Responds to=mentioned.
	status, body := doJSONReq(t, http.MethodPatch, ts.URL+"/api/personas/"+cora.ID+"/grants/"+rm.ID,
		`{"writeMode":"react","respondPolicy":"mentioned"}`, aliceSess, "")
	if status != http.StatusOK || !strings.Contains(body, `"writeModeByName":"Alice"`) || !strings.Contains(body, `"respondPolicyByName":"Alice"`) {
		t.Fatalf("admin set floor: status=%d body=%s", status, body)
	}

	// Bob (owner) narrows further to read + passive -> attribution names Bob, admin floor stays Alice (react/mentioned).
	status, body = doJSONReq(t, http.MethodPatch, ts.URL+"/api/personas/"+cora.ID+"/grants/"+rm.ID,
		`{"writeMode":"read","respondPolicy":"passive"}`, bobSess, "")
	if status != http.StatusOK ||
		!strings.Contains(body, `"writeModeByName":"Bob"`) ||
		!strings.Contains(body, `"writeModeByAdmin":false`) && strings.Contains(body, `"writeModeByAdmin":true`) ||
		!strings.Contains(body, `"adminWriteModeLock":"react"`) ||
		!strings.Contains(body, `"respondPolicyByName":"Bob"`) ||
		!strings.Contains(body, `"adminRespondPolicyLock":"mentioned"`) {
		t.Fatalf("Bob narrower choice attribution wrong: status=%d body=%s", status, body)
	}

	// Bob tries to go wider than Alice's floor (write / all) -> 403.
	status, _ = doJSONReq(t, http.MethodPatch, ts.URL+"/api/personas/"+cora.ID+"/grants/"+rm.ID,
		`{"writeMode":"write"}`, bobSess, "")
	if status != http.StatusForbidden {
		t.Fatalf("Bob above admin write floor: status=%d, want 403", status)
	}
	status, _ = doJSONReq(t, http.MethodPatch, ts.URL+"/api/personas/"+cora.ID+"/grants/"+rm.ID,
		`{"respondPolicy":"all"}`, bobSess, "")
	if status != http.StatusForbidden {
		t.Fatalf("Bob above admin policy floor: status=%d, want 403", status)
	}

	// Bob returns back to Alice's own floor (react / mentioned) -> 200, attribution flips back to Alice!
	status, body = doJSONReq(t, http.MethodPatch, ts.URL+"/api/personas/"+cora.ID+"/grants/"+rm.ID,
		`{"writeMode":"react","respondPolicy":"mentioned"}`, bobSess, "")
	if status != http.StatusOK ||
		!strings.Contains(body, `"writeModeByName":"Alice"`) ||
		!strings.Contains(body, `"writeModeByAdmin":true`) ||
		!strings.Contains(body, `"respondPolicyByName":"Alice"`) ||
		!strings.Contains(body, `"respondPolicyByAdmin":true`) {
		t.Fatalf("Bob return to admin floor failed: status=%d body=%s", status, body)
	}

	// 2. Cards answered while room is people_only or agent is on "read" settle quietly (0 delayed wakes after lift).
	poRoom, _ := st.CreateRoom(ctx, sv.ID, "flr-po-"+tag, "lounge", "public", "", alice.ID)
	roRoom, _ := st.CreateRoom(ctx, sv.ID, "flr-ro-"+tag, "quiet", "public", "", alice.ID)
	_ = st.GrantPersonaRoom(ctx, cora.ID, poRoom.ID, alice.ID)
	_ = st.GrantPersonaRoom(ctx, cora.ID, roRoom.ID, alice.ID)

	poCard, _, err := st.CreateCard(ctx, cora, store.CreateCardInput{
		RoomID: poRoom.ID, Title: "PO quiet card", Choices: []string{"Ok"}, WaitingOnIDs: []string{alice.ID},
	})
	if err != nil {
		t.Fatal(err)
	}
	roCard, _, err := st.CreateCard(ctx, cora, store.CreateCardInput{
		RoomID: roRoom.ID, Title: "RO quiet card", Choices: []string{"Ok"}, WaitingOnIDs: []string{alice.ID},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Flip poRoom to people_only and roRoom grant to read.
	if _, err := pool.Exec(ctx, `UPDATE rooms SET people_only = true WHERE id = $1`, poRoom.ID); err != nil {
		t.Fatal(err)
	}
	readMode := "read"
	if _, err := st.UpdatePersonaRoomGrant(ctx, store.RoomGrantPatch{
		PersonaID: cora.ID, RoomID: roRoom.ID, ActorUserID: alice.ID, ActorName: "Alice", ActorIsAdmin: true, WriteMode: &readMode,
	}); err != nil {
		t.Fatal(err)
	}

	for _, cid := range []string{poCard.ID, roCard.ID} {
		cv, _ := st.GetCardForUser(ctx, alice.ID, cid)
		if _, err := st.AnswerCard(ctx, alice.ID, cid, cv.Rev, "Ok", ""); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `UPDATE cards SET pending_until = now() - interval '1 second' WHERE id = $1`, cid); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := st.RunCardWakePass(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}

	// Lift both restrictions and run wake pass again -> 0 delayed wakes, both answers readable!
	if _, err := pool.Exec(ctx, `UPDATE rooms SET people_only = false WHERE id = $1`, poRoom.ID); err != nil {
		t.Fatal(err)
	}
	writeMode := "write"
	if _, err := st.UpdatePersonaRoomGrant(ctx, store.RoomGrantPatch{
		PersonaID: cora.ID, RoomID: roRoom.ID, ActorUserID: alice.ID, ActorName: "Alice", ActorIsAdmin: true, WriteMode: &writeMode,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.RunCardWakePass(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		label, rid, cid string
	}{
		{"people_only", poRoom.ID, poCard.ID},
		{"read_only", roRoom.ID, roCard.ID},
	} {
		var wm int
		_ = pool.QueryRow(ctx, `SELECT COUNT(*) FROM messages WHERE room_id = $1 AND sender_system = true`, tc.rid).Scan(&wm)
		if wm != 0 {
			t.Fatalf("%s card fired %d delayed wake(s) after lift, want 0", tc.label, wm)
		}
		pv, err := st.GetCardForPersona(ctx, cora.ID, tc.cid)
		if err != nil || pv.WakeStatus != "quiet_passive" || len(pv.Answers) != 1 || pv.Answers[0].Choice != "Ok" {
			t.Fatalf("%s card expected quiet_passive with readable answer: pv=%+v err=%v", tc.label, pv, err)
		}
	}
}
