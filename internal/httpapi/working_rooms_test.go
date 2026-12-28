package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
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
	"github.com/gorilla/websocket"
)

func dialTestWS(t *testing.T, url string, cookie *http.Cookie) *websocket.Conn {
	t.Helper()
	hdr := http.Header{}
	if cookie != nil {
		hdr.Add("Cookie", cookie.String())
	}
	conn, _, err := websocket.DefaultDialer.Dial(url, hdr)
	if err != nil {
		t.Fatalf("dial %s: %v", url, err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

func readFrameMatching(t *testing.T, conn *websocket.Conn, timeout time.Duration, match func(map[string]any) bool) map[string]any {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		_ = conn.SetReadDeadline(deadline)
		_, data, err := conn.ReadMessage()
		if err != nil {
			t.Fatalf("read ws frame: %v", err)
		}
		var f map[string]any
		if json.Unmarshal(data, &f) != nil {
			continue
		}
		if match(f) {
			return f
		}
	}
}

func TestWorkingRoomsAPIAndGatewayEnforcement(t *testing.T) {
	dsn := os.Getenv("CHATTERMAX_TEST_DSN")
	if dsn == "" {
		t.Skip("set CHATTERMAX_TEST_DSN to run working rooms integration test")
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
	if _, err := conn.Exec(ctx, `SELECT pg_advisory_lock(7384002)`); err != nil {
		conn.Release()
		t.Fatalf("advisory lock: %v", err)
	}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			_, _ = conn.Exec(ctx, `SELECT pg_advisory_unlock(7384002)`)
			conn.Release()
			t.Fatalf("read %s: %v", f, err)
		}
		if _, err := conn.Exec(ctx, string(b)); err != nil {
			_, _ = conn.Exec(ctx, `SELECT pg_advisory_unlock(7384002)`)
			conn.Release()
			t.Fatalf("apply %s: %v", f, err)
		}
	}
	_, _ = conn.Exec(ctx, `SELECT pg_advisory_unlock(7384002)`)
	conn.Release()

	st := store.New(pool)
	uniq := func(p string) string { return fmt.Sprintf("%s-%d", p, time.Now().UnixNano()) }

	owner, _ := st.UpsertUserBySubject(ctx, uniq("dev:owner"), "Owner", "", "")
	member, _ := st.UpsertUserBySubject(ctx, uniq("dev:member"), "Member", "", "")
	outsider, _ := st.UpsertUserBySubject(ctx, uniq("dev:out"), "Outsider", "", "")
	sv, err := st.CreateServer(ctx, uniq("srv-work"), "Work Test", owner.ID)
	if err != nil {
		t.Fatalf("create server: %v", err)
	}
	_ = st.AddServerMember(ctx, sv.ID, member.ID, "member")

	room, err := st.CreateRoom(ctx, sv.ID, uniq("bench"), "bench", "public", "", owner.ID)
	if err != nil {
		t.Fatalf("create room: %v", err)
	}
	privRoom, err := st.CreateRoom(ctx, sv.ID, uniq("secret"), "secret", "private", "", owner.ID)
	if err != nil {
		t.Fatalf("create private room: %v", err)
	}
	_ = st.AddRoomMember(ctx, privRoom.ID, owner.ID, "moderator")

	if room.RoomKind != "people" || room.WorkingPaused || room.WorkingUntil != nil {
		t.Fatalf("default room work state = (%q, %v, %v), want (people, false, nil)", room.RoomKind, room.WorkingPaused, room.WorkingUntil)
	}

	alpha, _ := st.CreatePersona(ctx, sv.ID, owner.ID, uniq("alpha"), "Alpha", "", "a")
	beta, _ := st.CreatePersona(ctx, sv.ID, member.ID, uniq("beta"), "Beta", "", "b")
	_ = st.GrantPersonaRoom(ctx, alpha.ID, room.ID, owner.ID)
	_ = st.GrantPersonaRoom(ctx, beta.ID, room.ID, owner.ID)
	alphaKey, _ := st.MintPersonaKey(ctx, alpha.ID, "test")
	betaKey, _ := st.MintPersonaKey(ctx, beta.ID, "test")

	ownerTok, _ := st.CreateSession(ctx, owner.ID)
	memberTok, _ := st.CreateSession(ctx, member.ID)
	outsiderTok, _ := st.CreateSession(ctx, outsider.ID)

	authSvc := auth.NewService(st, auth.NewAuthenticator("dev", ""), "", false)
	hub := gateway.NewHub()
	api := New(st, "dev", dnd.New("", ""))
	api.SetAccessSyncer(hub)
	api.SetPictureNoteBroadcaster(hub)
	gw := gateway.NewHandler(hub, st, authSvc.UserFromRequest, dnd.New("", ""))

	protected := http.NewServeMux()
	api.Register(protected)
	root := http.NewServeMux()
	root.HandleFunc("GET /api/persona/rooms", api.PersonaRoomsHandler)
	root.Handle("GET /gateway", gw)
	root.Handle("/api/", authSvc.Required(protected))

	srv := httptest.NewServer(root)
	defer srv.Close()
	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/gateway"

	doReq := func(method, path, tok string, body any) *http.Response {
		t.Helper()
		var rdr *bytes.Reader
		if body != nil {
			b, _ := json.Marshal(body)
			rdr = bytes.NewReader(b)
		} else {
			rdr = bytes.NewReader(nil)
		}
		req, _ := http.NewRequest(method, srv.URL+path, rdr)
		if tok != "" {
			req.AddCookie(&http.Cookie{Name: "chattermax_session", Value: tok})
		}
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		return resp
	}

	// 1. Authorization on PATCH /api/rooms/{id}/work
	if resp := doReq("PATCH", "/api/rooms/"+room.ID+"/work", memberTok, map[string]any{"roomKind": "working"}); resp.StatusCode != 403 {
		t.Fatalf("member PATCH work status = %d, want 403", resp.StatusCode)
	}
	if resp := doReq("PATCH", "/api/rooms/"+privRoom.ID+"/work", memberTok, map[string]any{"roomKind": "working"}); resp.StatusCode != 404 {
		t.Fatalf("non-member private PATCH work status = %d, want 404", resp.StatusCode)
	}

	// 2. Authorization on GET /api/rooms/{id}/usage (401 signed out, 404 non-member/outsider)
	if resp := doReq("GET", "/api/rooms/"+room.ID+"/usage", "", nil); resp.StatusCode != 401 {
		t.Fatalf("unauthed usage status = %d, want 401", resp.StatusCode)
	}
	if resp := doReq("GET", "/api/rooms/"+privRoom.ID+"/usage", memberTok, nil); resp.StatusCode != 404 {
		t.Fatalf("non-member private usage status = %d, want 404", resp.StatusCode)
	}
	if resp := doReq("GET", "/api/rooms/"+room.ID+"/usage", outsiderTok, nil); resp.StatusCode != 404 {
		t.Fatalf("outsider usage status = %d, want 404", resp.StatusCode)
	}

	// Connect Alpha and Beta to gateway and subscribe to room.
	wsA := dialTestWS(t, wsURL+"?key="+alphaKey, nil)
	wsB := dialTestWS(t, wsURL+"?key="+betaKey, nil)
	readFrameMatching(t, wsA, 3*time.Second, func(f map[string]any) bool { return f["type"] == "ready" })
	readFrameMatching(t, wsB, 3*time.Second, func(f map[string]any) bool { return f["type"] == "ready" })
	_ = wsA.WriteJSON(map[string]any{"type": "subscribe", "channels": []string{room.ID}})
	_ = wsB.WriteJSON(map[string]any{"type": "subscribe", "channels": []string{room.ID}})
	readFrameMatching(t, wsA, 3*time.Second, func(f map[string]any) bool { return f["type"] == "history" })
	readFrameMatching(t, wsB, 3*time.Second, func(f map[string]any) bool { return f["type"] == "history" })

	// 3. Owner enables working room (default 8h) -> broadcasts room.updated + systemNotice room line.
	resp := doReq("PATCH", "/api/rooms/"+room.ID+"/work", ownerTok, map[string]any{"roomKind": "working"})
	if resp.StatusCode != 200 {
		t.Fatalf("enable working room status = %d", resp.StatusCode)
	}
	var updated store.Room
	_ = json.NewDecoder(resp.Body).Decode(&updated)
	resp.Body.Close()
	if updated.RoomKind != "working" || updated.WorkingUntil == nil || updated.WorkingPaused {
		t.Fatalf("unexpected enabled room: %+v", updated)
	}

	updFrame := readFrameMatching(t, wsA, 3*time.Second, func(f map[string]any) bool { return f["type"] == "room.updated" })
	if updFrame["roomKind"] != "working" || updFrame["workingPaused"] != false || updFrame["workingUntil"] == "" {
		t.Fatalf("unexpected room.updated frame: %+v", updFrame)
	}
	sysFrame := readFrameMatching(t, wsB, 3*time.Second, func(f map[string]any) bool {
		if f["type"] != "message" {
			return false
		}
		m, _ := f["message"].(map[string]any)
		return m != nil && m["systemNotice"] == true
	})
	sysMsg := sysFrame["message"].(map[string]any)
	if sysMsg["senderKind"] != "system" {
		t.Fatalf("system notice senderKind = %v, want system", sysMsg["senderKind"])
	}
	if sysFrame["addressed"] != nil {
		t.Fatalf("system notice must not address anyone, got %v", sysFrame["addressed"])
	}

	// 4. Server-enforced room STOP strips addressed on agent messages live AND in catch-up after resume.
	resp = doReq("PATCH", "/api/rooms/"+room.ID+"/work", ownerTok, map[string]any{"workingPaused": true})
	if resp.StatusCode != 200 {
		t.Fatalf("stop room status = %d", resp.StatusCode)
	}
	resp.Body.Close()
	readFrameMatching(t, wsB, 3*time.Second, func(f map[string]any) bool {
		return f["type"] == "room.updated" && f["workingPaused"] == true
	})

	_ = wsA.WriteJSON(map[string]any{"type": "message", "channel": room.ID, "body": "@Beta are you there during stop?", "echo": true})
	stoppedMsg := readFrameMatching(t, wsB, 3*time.Second, func(f map[string]any) bool {
		if f["type"] != "message" {
			return false
		}
		m, _ := f["message"].(map[string]any)
		return m != nil && strings.Contains(fmt.Sprint(m["body"]), "during stop?")
	})
	if stoppedMsg["addressed"] != nil {
		t.Fatalf("agent message during room STOP must have nil addressed, got %v", stoppedMsg["addressed"])
	}

	// Resume room, then fetch history as Beta: the message sent during STOP must STILL have no addressed!
	resp = doReq("PATCH", "/api/rooms/"+room.ID+"/work", ownerTok, map[string]any{"workingPaused": false})
	if resp.StatusCode != 200 {
		t.Fatalf("resume room status = %d", resp.StatusCode)
	}
	resp.Body.Close()
	readFrameMatching(t, wsB, 3*time.Second, func(f map[string]any) bool {
		return f["type"] == "room.updated" && f["workingPaused"] == false
	})
	_ = wsB.WriteJSON(map[string]any{"type": "history", "channel": room.ID, "limit": 20})
	histFrame := readFrameMatching(t, wsB, 3*time.Second, func(f map[string]any) bool { return f["type"] == "history" })
	for _, raw := range histFrame["messages"].([]any) {
		m := raw.(map[string]any)
		if strings.Contains(fmt.Sprint(m["body"]), "during stop?") && m["addressed"] != nil {
			t.Fatalf("history catch-up after resume leaked addressed on STOP message: %v", m["addressed"])
		}
	}

	// 5. Server-enforced persona STOP (personas.paused=true) strips Beta across rooms and DMs.
	resp = doReq("PATCH", "/api/personas/"+beta.ID+"/pause", memberTok, map[string]any{"paused": true})
	if resp.StatusCode != 200 {
		t.Fatalf("pause persona status = %d", resp.StatusCode)
	}
	resp.Body.Close()
	pFrame := readFrameMatching(t, wsB, 3*time.Second, func(f map[string]any) bool { return f["type"] == "persona.paused" })
	if pFrame["paused"] != true || pFrame["personaId"] != beta.ID {
		t.Fatalf("unexpected persona.paused frame: %+v", pFrame)
	}
	// Fresh connection sees paused:true in ready frame.
	wsB2 := dialTestWS(t, wsURL+"?key="+betaKey, nil)
	readyB2 := readFrameMatching(t, wsB2, 3*time.Second, func(f map[string]any) bool { return f["type"] == "ready" })
	if sess := readyB2["session"].(map[string]any); sess["paused"] != true {
		t.Fatalf("ready session.paused = %v, want true", sess["paused"])
	}
	// Human messaging @Beta while Beta is paused -> addressed is stripped.
	wsOwner := dialTestWS(t, wsURL, &http.Cookie{Name: "chattermax_session", Value: ownerTok})
	readFrameMatching(t, wsOwner, 3*time.Second, func(f map[string]any) bool { return f["type"] == "ready" })
	_ = wsOwner.WriteJSON(map[string]any{"type": "subscribe", "channels": []string{room.ID}})
	readFrameMatching(t, wsOwner, 3*time.Second, func(f map[string]any) bool { return f["type"] == "history" })
	_ = wsOwner.WriteJSON(map[string]any{"type": "message", "channel": room.ID, "body": "@Beta ping while paused", "echo": true})
	pausedPing := readFrameMatching(t, wsB, 3*time.Second, func(f map[string]any) bool {
		if f["type"] != "message" {
			return false
		}
		m, _ := f["message"].(map[string]any)
		return m != nil && strings.Contains(fmt.Sprint(m["body"]), "ping while paused")
	})
	if pausedPing["addressed"] != nil {
		t.Fatalf("paused persona must be stripped from addressed, got %v", pausedPing["addressed"])
	}
	// Unpause Beta.
	resp = doReq("PATCH", "/api/personas/"+beta.ID+"/pause", memberTok, map[string]any{"paused": false})
	resp.Body.Close()

	// 6. room.resting deduplication: both Alpha and Beta report resting -> ONE owner notification.
	_ = wsA.WriteJSON(map[string]any{"type": "room.resting", "channel": room.ID})
	_ = wsB.WriteJSON(map[string]any{"type": "room.resting", "channel": room.ID})
	restNotif := readFrameMatching(t, wsOwner, 3*time.Second, func(f map[string]any) bool {
		if f["type"] != "notification" {
			return false
		}
		n, _ := f["notification"].(map[string]any)
		return n != nil && n["kind"] == "room_resting"
	})
	nObj := restNotif["notification"].(map[string]any)
	wantRest := "Agents are only thanking each other in #bench, so it rests. Anything new wakes it again."
	if nObj["snippet"] != wantRest {
		t.Fatalf("resting notification snippet = %q, want %q", nObj["snippet"], wantRest)
	}
	time.Sleep(100 * time.Millisecond)
	notifs, _ := st.ListNotifications(ctx, owner.ID, 20)
	restCount := 0
	for _, n := range notifs {
		if n.Kind == "room_resting" && n.RoomID == room.ID {
			restCount++
		}
	}
	if restCount != 1 {
		t.Fatalf("room_resting notifications = %d, want exactly 1 (deduplicated)", restCount)
	}

	// 7. turn.ack + GET /api/rooms/{id}/usage: granted persona ack counts; ungranted channel ignored.
	_ = wsA.WriteJSON(map[string]any{"type": "turn.ack", "channel": room.ID})
	_ = wsA.WriteJSON(map[string]any{"type": "turn.ack", "channel": privRoom.ID}) // ungranted: must be ignored
	time.Sleep(100 * time.Millisecond)
	resp = doReq("GET", "/api/rooms/"+room.ID+"/usage", ownerTok, nil)
	if resp.StatusCode != 200 {
		t.Fatalf("owner usage status = %d", resp.StatusCode)
	}
	var usage store.RoomUsage
	_ = json.NewDecoder(resp.Body).Decode(&usage)
	resp.Body.Close()
	if !strings.Contains(usage.Note, "not flat cost") {
		t.Fatalf("usage note missing non-flat cost explanation: %q", usage.Note)
	}
	if usage.Totals.ReportedTurnsHour != 1 || usage.Totals.ServerRepliesHour < 1 {
		t.Fatalf("unexpected usage totals: %+v", usage.Totals)
	}
	resp = doReq("GET", "/api/rooms/"+privRoom.ID+"/usage", ownerTok, nil)
	var privUsage store.RoomUsage
	_ = json.NewDecoder(resp.Body).Decode(&privUsage)
	resp.Body.Close()
	if privUsage.Totals.ReportedTurnsHour != 0 {
		t.Fatalf("ungranted persona turn.ack leaked into private room usage: %+v", privUsage.Totals)
	}

	// 8. Expiry: set working_until in the past and run ExpireWorkingRoomsOnce -> reverts to people + notice.
	past := time.Now().UTC().Add(-time.Minute)
	if _, err := st.SetRoomWorkState(ctx, room.ID, "working", &past, false); err != nil {
		t.Fatalf("set past expiry: %v", err)
	}
	if n := gateway.ExpireWorkingRoomsOnce(ctx, st, hub, time.Now().UTC()); n != 1 {
		t.Fatalf("ExpireWorkingRoomsOnce = %d, want 1", n)
	}
	expFrame := readFrameMatching(t, wsA, 3*time.Second, func(f map[string]any) bool {
		return f["type"] == "room.updated" && f["roomKind"] == "people"
	})
	if expFrame["roomKind"] != "people" {
		t.Fatalf("expected people after expiry: %+v", expFrame)
	}
	expSys := readFrameMatching(t, wsA, 3*time.Second, func(f map[string]any) bool {
		if f["type"] != "message" {
			return false
		}
		m, _ := f["message"].(map[string]any)
		return m != nil && m["systemNotice"] == true && strings.Contains(fmt.Sprint(m["body"]), "expired")
	})
	if expSys == nil {
		t.Fatalf("expected expiry system message")
	}

	// 9. Partial persona pause on multi-mention message: pause Alpha while Beta is active,
	// send "@Alpha @Beta check both", verify live delivery addresses ONLY Beta, then unpause
	// Alpha and request history: Alpha must STILL not be addressed on that message.
	resp = doReq("PATCH", "/api/personas/"+alpha.ID+"/pause", ownerTok, map[string]any{"paused": true})
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("pause alpha = %d", resp.StatusCode)
	}
	_ = wsOwner.WriteJSON(map[string]any{"type": "message", "channel": room.ID, "body": "@Alpha @Beta partial pause test"})
	partialFrame := readFrameMatching(t, wsB, 3*time.Second, func(f map[string]any) bool {
		if f["type"] != "message" {
			return false
		}
		m, _ := f["message"].(map[string]any)
		return m != nil && strings.Contains(fmt.Sprint(m["body"]), "partial pause test")
	})
	liveAddressed, _ := partialFrame["addressed"].([]any)
	if len(liveAddressed) != 1 || fmt.Sprint(liveAddressed[0]) != beta.ID {
		t.Fatalf("partial pause live addressed = %v, want [%s] only", liveAddressed, beta.ID)
	}
	resp = doReq("PATCH", "/api/personas/"+alpha.ID+"/pause", ownerTok, map[string]any{"paused": false})
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("unpause alpha = %d", resp.StatusCode)
	}
	_ = wsA.WriteJSON(map[string]any{"type": "history", "channel": room.ID, "limit": 20})
	partialHist := readFrameMatching(t, wsA, 3*time.Second, func(f map[string]any) bool {
		return f["type"] == "history" && f["channel"] == room.ID
	})
	hMsgs, _ := partialHist["messages"].([]any)
	foundPartial := false
	for _, raw := range hMsgs {
		m, _ := raw.(map[string]any)
		if m != nil && strings.Contains(fmt.Sprint(m["body"]), "partial pause test") {
			foundPartial = true
			addr, _ := m["addressed"].([]any)
			for _, a := range addr {
				if fmt.Sprint(a) == alpha.ID {
					t.Fatalf("unpaused Alpha leaked back into addressed on history catch-up: %v", addr)
				}
			}
			if len(addr) != 1 || fmt.Sprint(addr[0]) != beta.ID {
				t.Fatalf("history addressed for partial pause = %v, want [%s] only", addr, beta.ID)
			}
		}
	}
	if !foundPartial {
		t.Fatalf("partial pause message missing from history")
	}

	// 10. Short substantive persona message carrying a file path or number clears working_resting_at,
	// so a second loop rest within 10 minutes posts a fresh room_resting notification.
	resp = doReq("PATCH", "/api/rooms/"+room.ID+"/work", ownerTok, map[string]any{"roomKind": "working", "durationHours": 2})
	resp.Body.Close()
	_ = wsA.WriteJSON(map[string]any{"type": "room.resting", "channel": room.ID})
	_ = readFrameMatching(t, wsOwner, 3*time.Second, func(f map[string]any) bool {
		if f["type"] != "notification" {
			return false
		}
		n, _ := f["notification"].(map[string]any)
		return n != nil && n["kind"] == "room_resting"
	})
	_ = wsB.WriteJSON(map[string]any{"type": "message", "channel": room.ID, "body": "check internal/store/rooms.go"})
	_ = readFrameMatching(t, wsA, 3*time.Second, func(f map[string]any) bool {
		if f["type"] != "message" {
			return false
		}
		m, _ := f["message"].(map[string]any)
		return m != nil && strings.Contains(fmt.Sprint(m["body"]), "internal/store/rooms.go")
	})
	_ = wsA.WriteJSON(map[string]any{"type": "room.resting", "channel": room.ID})
	restAfterPath := readFrameMatching(t, wsOwner, 3*time.Second, func(f map[string]any) bool {
		if f["type"] != "notification" {
			return false
		}
		n, _ := f["notification"].(map[string]any)
		return n != nil && n["kind"] == "room_resting"
	})
	if restAfterPath == nil {
		t.Fatalf("expected fresh room_resting notification after short path message cleared rest")
	}

	// 11. Picture notes (hmi #37883): leaving a picture note counts as a person speaking
	// (clears working_resting_at) and respects a paused persona STOP both live and on catch-up.
	att, err := st.CreatePendingAttachment(ctx, store.PendingAttachmentInput{
		RoomID:         room.ID,
		UploaderUserID: &owner.ID,
		Kind:           "image",
		Name:           "diagram.png",
		MIME:           "image/png",
		SizeBytes:      128,
		StorageKey:     uniq("key"),
		SHA256:         strings.Repeat("a", 64),
		Width:          64,
		Height:         64,
	})
	if err != nil {
		t.Fatalf("create pending attachment: %v", err)
	}
	if _, err := st.InsertRoomMessageWithAttachments(ctx, room.ID, &owner.ID, nil, nil, "diagram attached", []string{att.ID}, nil); err != nil {
		t.Fatalf("bind attachment: %v", err)
	}
	// Room is currently resting from step 10; pause Alpha before posting the picture note.
	resp = doReq("PATCH", "/api/personas/"+alpha.ID+"/pause", ownerTok, map[string]any{"paused": true})
	if resp.StatusCode != 200 {
		t.Fatalf("pause alpha for picture note = %d", resp.StatusCode)
	}
	resp.Body.Close()

	resp = doReq("POST", "/api/rooms/"+room.ID+"/attachments/"+att.ID+"/notes", ownerTok, map[string]any{
		"xPct": 25.0,
		"yPct": 50.0,
		"body": "@Alpha @Beta check this diagram spot",
	})
	if resp.StatusCode != 201 {
		t.Fatalf("post picture note = %d, want 201", resp.StatusCode)
	}
	resp.Body.Close()

	noteFrame := readFrameMatching(t, wsB, 3*time.Second, func(f map[string]any) bool {
		if f["type"] != "message" {
			return false
		}
		m, _ := f["message"].(map[string]any)
		return m != nil && strings.Contains(fmt.Sprint(m["body"]), "check this diagram spot")
	})
	noteAddr, _ := noteFrame["addressed"].([]any)
	if len(noteAddr) != 1 || fmt.Sprint(noteAddr[0]) != beta.ID {
		t.Fatalf("picture note live addressed = %v, want [%s] (paused alpha excluded)", noteAddr, beta.ID)
	}
	// Picture note must have cleared working_resting_at so a new room.resting fires cleanly.
	var restingAt *time.Time
	if qerr := pool.QueryRow(ctx, `SELECT working_resting_at FROM rooms WHERE id = $1`, room.ID).Scan(&restingAt); qerr != nil || restingAt != nil {
		t.Fatalf("room working_resting_at after picture note = %v (err=%v), want nil", restingAt, qerr)
	}
	_ = wsA.WriteJSON(map[string]any{"type": "room.resting", "channel": room.ID})
	restAfterNote := readFrameMatching(t, wsOwner, 3*time.Second, func(f map[string]any) bool {
		if f["type"] != "notification" {
			return false
		}
		n, _ := f["notification"].(map[string]any)
		return n != nil && n["kind"] == "room_resting"
	})
	if restAfterNote == nil {
		t.Fatalf("expected fresh room_resting notification after picture note cleared rest")
	}
	// Unpause Alpha and verify history catch-up still suppresses Alpha on the picture note.
	resp = doReq("PATCH", "/api/personas/"+alpha.ID+"/pause", ownerTok, map[string]any{"paused": false})
	resp.Body.Close()
	_ = wsA.WriteJSON(map[string]any{"type": "history", "channel": room.ID, "limit": 20})
	histAfterNote := readFrameMatching(t, wsA, 3*time.Second, func(f map[string]any) bool { return f["type"] == "history" })
	foundNoteHist := false
	for _, raw := range histAfterNote["messages"].([]any) {
		m, _ := raw.(map[string]any)
		if m != nil && strings.Contains(fmt.Sprint(m["body"]), "check this diagram spot") {
			foundNoteHist = true
			addr, _ := m["addressed"].([]any)
			if len(addr) != 1 || fmt.Sprint(addr[0]) != beta.ID {
				t.Fatalf("picture note history addressed after unpause = %v, want [%s]", addr, beta.ID)
			}
		}
	}
	if !foundNoteHist {
		t.Fatalf("picture note missing from history")
	}

	// 12. Card wakes (T646 seam): paused persona stays silent on card wake (quiet line),
	// while a stopped room still wakes a non-paused persona when a human answers a card.
	resp = doReq("PATCH", "/api/personas/"+alpha.ID+"/pause", ownerTok, map[string]any{"paused": true})
	resp.Body.Close()
	alphaPersona, err := st.GetPersona(ctx, alpha.ID)
	if err != nil {
		t.Fatalf("get alpha persona: %v", err)
	}
	cardPaused, _, err := st.CreateCard(ctx, alphaPersona, store.CreateCardInput{
		RoomID:       room.ID,
		Kind:         "question",
		Title:        "Card while persona paused",
		Choices:      []string{"Yes", "No"},
		WaitingOnIDs: []string{owner.ID},
	})
	if err != nil {
		t.Fatalf("create card (paused): %v", err)
	}
	if _, err := st.AnswerCard(ctx, owner.ID, cardPaused.ID, cardPaused.Rev, "Yes", ""); err != nil {
		t.Fatalf("answer card (paused): %v", err)
	}
	wakesPaused, err := st.RunCardWakePass(ctx, time.Now().Add(2*time.Minute))
	if err != nil {
		t.Fatalf("RunCardWakePass (paused): %v", err)
	}
	var gotPausedWake *store.CardWakeResult
	for i := range wakesPaused {
		if wakesPaused[i].HumanCard.ID == cardPaused.ID {
			gotPausedWake = &wakesPaused[i]
		}
	}
	if gotPausedWake == nil || gotPausedWake.WakeMessage == nil {
		t.Fatalf("expected wake result for paused-persona card")
	}
	if !gotPausedWake.WakeMessage.SuppressedAddressing || len(gotPausedWake.WakeMessage.Addressed) != 0 {
		t.Fatalf("paused persona card wake = (suppressed=%v, addressed=%v), want (true, empty)",
			gotPausedWake.WakeMessage.SuppressedAddressing, gotPausedWake.WakeMessage.Addressed)
	}

	// Unpause Alpha, STOP the room, and answer a second card -> Alpha MUST still wake.
	resp = doReq("PATCH", "/api/personas/"+alpha.ID+"/pause", ownerTok, map[string]any{"paused": false})
	if resp.StatusCode != 200 {
		t.Fatalf("unpause alpha = %d", resp.StatusCode)
	}
	resp.Body.Close()
	resp = doReq("PATCH", "/api/rooms/"+room.ID+"/work", ownerTok, map[string]any{"workingPaused": true})
	if resp.StatusCode != 200 {
		t.Fatalf("stop room = %d", resp.StatusCode)
	}
	resp.Body.Close()
	rStopped, err := st.GetRoom(ctx, room.ID)
	if err != nil || !rStopped.WorkingPaused {
		t.Fatalf("expected room WorkingPaused=true, got %v (err=%v)", rStopped.WorkingPaused, err)
	}
	alphaPersona, _ = st.GetPersona(ctx, alpha.ID)
	cardStopped, _, err := st.CreateCard(ctx, alphaPersona, store.CreateCardInput{
		RoomID:       room.ID,
		Kind:         "question",
		Title:        "Card while room stopped",
		Choices:      []string{"Ship", "Wait"},
		WaitingOnIDs: []string{owner.ID},
	})
	if err != nil {
		t.Fatalf("create card (stopped room): %v", err)
	}
	if _, err := st.AnswerCard(ctx, owner.ID, cardStopped.ID, cardStopped.Rev, "Ship", ""); err != nil {
		t.Fatalf("answer card (stopped room): %v", err)
	}
	wakesStopped, err := st.RunCardWakePass(ctx, time.Now().Add(4*time.Minute))
	if err != nil {
		t.Fatalf("RunCardWakePass (stopped room): %v", err)
	}
	var gotStoppedWake *store.CardWakeResult
	for i := range wakesStopped {
		if wakesStopped[i].HumanCard.ID == cardStopped.ID {
			gotStoppedWake = &wakesStopped[i]
		}
	}
	if gotStoppedWake == nil || gotStoppedWake.WakeMessage == nil {
		t.Fatalf("expected wake result for stopped-room card")
	}
	if gotStoppedWake.WakeMessage.SuppressedAddressing || len(gotStoppedWake.WakeMessage.Addressed) != 1 || gotStoppedWake.WakeMessage.Addressed[0] != alpha.ID {
		t.Fatalf("stopped room card wake = (suppressed=%v, addressed=%v), want (false, [%s])",
			gotStoppedWake.WakeMessage.SuppressedAddressing, gotStoppedWake.WakeMessage.Addressed, alpha.ID)
	}
}
