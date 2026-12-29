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
)

func TestPersonaAdminPauseEnforcementAndNoDetours(t *testing.T) {
	dsn := os.Getenv("CHATTERMAX_TEST_DSN")
	if dsn == "" {
		t.Skip("set CHATTERMAX_TEST_DSN to run persona admin-pause integration test")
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
		t.Fatalf("acquire migration conn: %v", err)
	}
	if _, err := conn.Exec(ctx, `SELECT pg_advisory_lock(7384001)`); err != nil {
		conn.Release()
		t.Fatalf("advisory lock: %v", err)
	}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			_, _ = conn.Exec(ctx, `SELECT pg_advisory_unlock(7384001)`)
			conn.Release()
			t.Fatalf("read %s: %v", f, err)
		}
		if _, err := conn.Exec(ctx, string(b)); err != nil {
			_, _ = conn.Exec(ctx, `SELECT pg_advisory_unlock(7384001)`)
			conn.Release()
			t.Fatalf("apply %s: %v", f, err)
		}
	}
	_, _ = conn.Exec(ctx, `SELECT pg_advisory_unlock(7384001)`)
	conn.Release()

	st := store.New(pool)
	uniq := func(p string) string { return fmt.Sprintf("%s-%d", p, time.Now().UnixNano()) }

	srvOwner, err := st.UpsertUserBySubject(ctx, uniq("dev:owner"), "Owner One", "", "")
	if err != nil {
		t.Fatalf("owner: %v", err)
	}
	adminOne, err := st.UpsertUserBySubject(ctx, uniq("dev:admin1"), "Casey", "", "")
	if err != nil {
		t.Fatalf("admin1: %v", err)
	}
	adminTwo, err := st.UpsertUserBySubject(ctx, uniq("dev:admin2"), "Riley", "", "")
	if err != nil {
		t.Fatalf("admin2: %v", err)
	}
	member, err := st.UpsertUserBySubject(ctx, uniq("dev:member"), "Morgan", "", "")
	if err != nil {
		t.Fatalf("member: %v", err)
	}
	otherMember, err := st.UpsertUserBySubject(ctx, uniq("dev:other"), "Avery", "", "")
	if err != nil {
		t.Fatalf("other: %v", err)
	}

	sv, err := st.CreateServer(ctx, uniq("srv-pause"), "Shared Server", srvOwner.ID)
	if err != nil {
		t.Fatalf("server: %v", err)
	}
	_ = st.AddServerMember(ctx, sv.ID, adminOne.ID, "admin")
	_ = st.AddServerMember(ctx, sv.ID, adminTwo.ID, "admin")
	_ = st.AddServerMember(ctx, sv.ID, member.ID, "member")
	_ = st.AddServerMember(ctx, sv.ID, otherMember.ID, "member")

	room1, err := st.CreateRoom(ctx, sv.ID, uniq("lobby"), "Lobby", "public", "", srvOwner.ID)
	if err != nil {
		t.Fatalf("room1: %v", err)
	}
	room2, err := st.CreateRoom(ctx, sv.ID, uniq("workshop"), "Workshop", "public", "", srvOwner.ID)
	if err != nil {
		t.Fatalf("room2: %v", err)
	}
	privRoom, err := st.CreateRoom(ctx, sv.ID, uniq("vault"), "Private Plan", "private", "secret topic", member.ID)
	if err != nil {
		t.Fatalf("privRoom: %v", err)
	}
	_ = st.AddRoomMember(ctx, privRoom.ID, member.ID, "moderator")

	scout, err := st.CreatePersona(ctx, sv.ID, member.ID, uniq("scout"), "Scout", "", "agent-a")
	if err != nil {
		t.Fatalf("scout: %v", err)
	}
	adminBot, err := st.CreatePersona(ctx, sv.ID, adminOne.ID, uniq("helper"), "Helper", "", "agent-b")
	if err != nil {
		t.Fatalf("adminBot: %v", err)
	}
	if err := st.GrantPersonaRoom(ctx, scout.ID, room1.ID, member.ID); err != nil {
		t.Fatalf("grant room1: %v", err)
	}
	if err := st.GrantPersonaRoom(ctx, scout.ID, privRoom.ID, member.ID); err != nil {
		t.Fatalf("grant privRoom: %v", err)
	}
	scoutKey1, err := st.MintPersonaKey(ctx, scout.ID, "k1")
	if err != nil {
		t.Fatalf("mint k1: %v", err)
	}

	ownerTok, _ := st.CreateSession(ctx, srvOwner.ID)
	admin1Tok, _ := st.CreateSession(ctx, adminOne.ID)
	admin2Tok, _ := st.CreateSession(ctx, adminTwo.ID)
	memberTok, _ := st.CreateSession(ctx, member.ID)
	otherTok, _ := st.CreateSession(ctx, otherMember.ID)

	authSvc := auth.NewService(st, auth.NewAuthenticator("dev", ""), "", false)
	hub := gateway.NewHub()
	api := New(st, "dev", dnd.New("", ""))
	api.SetAccessSyncer(hub)
	gw := gateway.NewHandler(hub, st, authSvc.UserFromRequest, dnd.New("", ""))

	protected := http.NewServeMux()
	api.Register(protected)
	root := http.NewServeMux()
	root.HandleFunc("GET /api/persona/rooms", api.PersonaRoomsHandler)
	root.Handle("GET /gateway", gw)
	root.Handle("/api/", authSvc.Required(protected))
	ts := httptest.NewServer(root)
	defer ts.Close()
	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") + "/gateway"

	doReq := func(method, path, tok string, body any) *http.Response {
		t.Helper()
		var rdr *bytes.Reader
		if body != nil {
			b, _ := json.Marshal(body)
			rdr = bytes.NewReader(b)
		} else {
			rdr = bytes.NewReader(nil)
		}
		req, _ := http.NewRequest(method, ts.URL+path, rdr)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		if tok != "" {
			req.AddCookie(&http.Cookie{Name: "chattermax_session", Value: tok})
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		return resp
	}

	decodePersona := func(resp *http.Response) store.Persona {
		t.Helper()
		defer resp.Body.Close()
		var p store.Persona
		if err := json.NewDecoder(resp.Body).Decode(&p); err != nil {
			t.Fatalf("decode persona: %v", err)
		}
		return p
	}

	// Connect Scout and Member on WS so we verify live persona.paused frames and enforcement.
	wsScout := dialTestWS(t, wsURL+"?key="+scoutKey1, nil)
	readFrameMatching(t, wsScout, 3*time.Second, func(f map[string]any) bool { return f["type"] == "ready" })
	_ = wsScout.WriteJSON(map[string]any{"type": "subscribe", "channels": []string{room1.ID}})
	readFrameMatching(t, wsScout, 3*time.Second, func(f map[string]any) bool { return f["type"] == "history" })

	wsMember := dialTestWS(t, wsURL, &http.Cookie{Name: "chattermax_session", Value: memberTok})
	readFrameMatching(t, wsMember, 3*time.Second, func(f map[string]any) bool { return f["type"] == "ready" })
	_ = wsMember.WriteJSON(map[string]any{"type": "subscribe", "channels": []string{room1.ID}})
	readFrameMatching(t, wsMember, 3*time.Second, func(f map[string]any) bool { return f["type"] == "history" })

	// 1. One's OWN pause: Member pauses Scout -> Member CAN resume; OtherMember MUST NOT.
	resp := doReq("PATCH", "/api/personas/"+scout.ID+"/pause", memberTok, map[string]any{"paused": true})
	if resp.StatusCode != 200 {
		t.Fatalf("member self-pause = %d", resp.StatusCode)
	}
	p := decodePersona(resp)
	if !p.Paused || p.PausedByAdmin || p.PausedByUserID != member.ID || p.PausedByName != "Morgan" {
		t.Fatalf("member self-pause state = %+v", p)
	}
	// MUST NOT: unrelated non-admin member cannot resume or pause Scout.
	resp = doReq("PATCH", "/api/personas/"+scout.ID+"/pause", otherTok, map[string]any{"paused": false})
	resp.Body.Close()
	if resp.StatusCode != 403 {
		t.Fatalf("unrelated member resume status = %d, want 403", resp.StatusCode)
	}
	// TWIN: Member lifts their own pause via /pause.
	resp = doReq("PATCH", "/api/personas/"+scout.ID+"/pause", memberTok, map[string]any{"paused": false})
	if resp.StatusCode != 200 {
		t.Fatalf("member self-resume = %d", resp.StatusCode)
	}
	p = decodePersona(resp)
	if p.Paused || p.PausedByAdmin || p.PausedByUserID != "" || p.PausedByName != "" {
		t.Fatalf("after self-resume state = %+v", p)
	}
	// TWIN: Member pauses own agent -> server admin can lift it too.
	resp = doReq("PATCH", "/api/personas/"+scout.ID, memberTok, map[string]any{"paused": true})
	if resp.StatusCode != 200 {
		t.Fatalf("member self-pause via PATCH /personas/{id} = %d", resp.StatusCode)
	}
	resp.Body.Close()
	resp = doReq("PATCH", "/api/personas/"+scout.ID+"/pause", admin1Tok, map[string]any{"paused": false})
	if resp.StatusCode != 200 {
		t.Fatalf("admin lifting member self-pause = %d", resp.StatusCode)
	}
	resp.Body.Close()

	// 2. Admin pause on somebody else's agent -> records pauser, broadcasts metadata,
	// blocks agent owner on BOTH routes AND downgrade attempt.
	resp = doReq("PATCH", "/api/personas/"+scout.ID+"/pause", admin1Tok, map[string]any{"paused": true})
	if resp.StatusCode != 200 {
		t.Fatalf("admin pause = %d", resp.StatusCode)
	}
	p = decodePersona(resp)
	if !p.Paused || !p.PausedByAdmin || p.PausedByUserID != adminOne.ID || p.PausedByName != "Casey" || p.PausedAt == nil {
		t.Fatalf("admin pause state = %+v", p)
	}
	// Live observer receives persona.paused with pauser metadata.
	pFrame := readFrameMatching(t, wsMember, 3*time.Second, func(f map[string]any) bool {
		return f["type"] == "persona.paused" && f["personaId"] == scout.ID && f["paused"] == true && f["pausedByAdmin"] == true
	})
	if pFrame["pausedByName"] != "Casey" || pFrame["pausedByUserId"] != adminOne.ID {
		t.Fatalf("unexpected persona.paused observer frame: %+v", pFrame)
	}

	// MUST NOT (route 1): Member cannot resume via PATCH /api/personas/{id}/pause.
	resp = doReq("PATCH", "/api/personas/"+scout.ID+"/pause", memberTok, map[string]any{"paused": false})
	resp.Body.Close()
	if resp.StatusCode != 403 {
		t.Fatalf("member resume admin-paused via /pause = %d, want 403", resp.StatusCode)
	}

	// MUST NOT (route 2 + atomicity): Member cannot resume via PATCH /api/personas/{id},
	// and accompanying fields (dmEnabled) must not be modified on 403.
	resp = doReq("PATCH", "/api/personas/"+scout.ID, memberTok, map[string]any{"paused": false, "dmEnabled": true})
	resp.Body.Close()
	if resp.StatusCode != 403 {
		t.Fatalf("member resume admin-paused via PATCH /personas/{id} = %d, want 403", resp.StatusCode)
	}
	afterDenied, _ := st.GetPersona(ctx, scout.ID)
	if !afterDenied.Paused || !afterDenied.PausedByAdmin || afterDenied.DMEnabled {
		t.Fatalf("denied PATCH /personas/{id} mutated persona: %+v", afterDenied)
	}

	// MUST NOT (downgrade detour): Member re-sending paused=true must not clear pausedByAdmin.
	resp = doReq("PATCH", "/api/personas/"+scout.ID+"/pause", memberTok, map[string]any{"paused": true})
	pDown := decodePersona(resp)
	if !pDown.Paused || !pDown.PausedByAdmin || pDown.PausedByName != "Casey" {
		t.Fatalf("member re-pause overwrote admin pause: %+v", pDown)
	}
	resp = doReq("PATCH", "/api/personas/"+scout.ID+"/pause", memberTok, map[string]any{"paused": false})
	resp.Body.Close()
	if resp.StatusCode != 403 {
		t.Fatalf("member resume after re-pause = %d, want 403", resp.StatusCode)
	}

	// 3. NO DETOUR: new key, new grant, and reconnect all keep Scout paused and silent.
	// Detour A: mint a brand-new key.
	resp = doReq("POST", "/api/personas/"+scout.ID+"/keys", memberTok, map[string]any{"label": "detour-key"})
	if resp.StatusCode != 201 {
		t.Fatalf("mint detour key = %d", resp.StatusCode)
	}
	var keyResp struct {
		Key string `json:"key"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&keyResp)
	resp.Body.Close()

	// Detour B: grant Scout into a new room (room2).
	resp = doReq("POST", "/api/personas/"+scout.ID+"/grants", memberTok, map[string]any{"roomId": room2.ID})
	if resp.StatusCode != 200 {
		t.Fatalf("grant room2 = %d", resp.StatusCode)
	}
	resp.Body.Close()

	// Persona rooms bootstrap endpoint with new key still reports paused=true.
	resp = doReq("GET", "/api/persona/rooms?key="+keyResp.Key, "", nil)
	if resp.StatusCode != 200 {
		t.Fatalf("persona rooms with new key = %d", resp.StatusCode)
	}
	var prBody map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&prBody)
	resp.Body.Close()
	if prBody["persona"].(map[string]any)["paused"] != true {
		t.Fatalf("persona/rooms after new key + new grant = %+v, want paused=true", prBody["persona"])
	}

	// Detour C: reconnect WS with the brand-new key and subscribe to room2.
	wsScoutNew := dialTestWS(t, wsURL+"?key="+keyResp.Key, nil)
	readyNew := readFrameMatching(t, wsScoutNew, 3*time.Second, func(f map[string]any) bool { return f["type"] == "ready" })
	if readyNew["session"].(map[string]any)["paused"] != true {
		t.Fatalf("reconnect ready.session.paused = %v, want true", readyNew["session"])
	}
	_ = wsScoutNew.WriteJSON(map[string]any{"type": "subscribe", "channels": []string{room2.ID}})
	readFrameMatching(t, wsScoutNew, 3*time.Second, func(f map[string]any) bool { return f["type"] == "history" })

	// MUST NOT: paused Scout trying to send a message over WS in room2 is rejected!
	_ = wsScoutNew.WriteJSON(map[string]any{"type": "message", "channel": room2.ID, "body": "sneak past pause"})
	errFrame := readFrameMatching(t, wsScoutNew, 3*time.Second, func(f map[string]any) bool { return f["type"] == "error" })
	if !strings.Contains(strings.ToLower(fmt.Sprint(errFrame["message"])), "paused") {
		t.Fatalf("expected paused error frame, got %+v", errFrame)
	}
	// MUST NOT: human @Scout in newly granted room2 still strips Scout from addressed!
	_ = wsMember.WriteJSON(map[string]any{"type": "subscribe", "channels": []string{room2.ID}})
	readFrameMatching(t, wsMember, 3*time.Second, func(f map[string]any) bool { return f["type"] == "history" && f["channel"] == room2.ID })
	_ = wsMember.WriteJSON(map[string]any{"type": "message", "channel": room2.ID, "body": "@Scout wake up in room2", "echo": true})
	r2Msg := readFrameMatching(t, wsScoutNew, 3*time.Second, func(f map[string]any) bool {
		if f["type"] != "message" || f["channel"] != room2.ID {
			return false
		}
		m, _ := f["message"].(map[string]any)
		return m != nil && strings.Contains(fmt.Sprint(m["body"]), "wake up in room2")
	})
	if r2Msg["addressed"] != nil {
		t.Fatalf("paused Scout must not be addressed in newly granted room2, got %v", r2Msg["addressed"])
	}

	// 4. Departed admin: remove AdminOne from server_members; Member STILL cannot lift,
	// AdminTwo (another admin) CAN lift (and server Owner can too).
	if _, err := pool.Exec(ctx, `DELETE FROM server_members WHERE server_id = $1 AND user_id = $2`, sv.ID, adminOne.ID); err != nil {
		t.Fatalf("remove admin1: %v", err)
	}
	// Verify pausedByName and pausedByAdmin remain intact in GET /api/servers/{id}/personas.
	resp = doReq("GET", "/api/servers/"+sv.ID+"/personas", memberTok, nil)
	var listAfterLeave []store.Persona
	_ = json.NewDecoder(resp.Body).Decode(&listAfterLeave)
	resp.Body.Close()
	var foundScout store.Persona
	for _, item := range listAfterLeave {
		if item.ID == scout.ID {
			foundScout = item
		}
	}
	if !foundScout.Paused || !foundScout.PausedByAdmin || foundScout.PausedByName != "Casey" {
		t.Fatalf("after pausing admin left, persona = %+v", foundScout)
	}
	// MUST NOT: Member STILL cannot resume on either route after AdminOne left.
	resp = doReq("PATCH", "/api/personas/"+scout.ID+"/pause", memberTok, map[string]any{"paused": false})
	resp.Body.Close()
	if resp.StatusCode != 403 {
		t.Fatalf("member resume after admin left (/pause) = %d, want 403", resp.StatusCode)
	}
	resp = doReq("PATCH", "/api/personas/"+scout.ID, memberTok, map[string]any{"paused": false})
	resp.Body.Close()
	if resp.StatusCode != 403 {
		t.Fatalf("member resume after admin left (PATCH) = %d, want 403", resp.StatusCode)
	}
	// TWIN: AdminTwo (a different server admin) CAN lift the pause via PATCH /api/personas/{id}.
	resp = doReq("PATCH", "/api/personas/"+scout.ID, admin2Tok, map[string]any{"paused": false})
	if resp.StatusCode != 200 {
		t.Fatalf("other admin resume after pauser left = %d, want 200", resp.StatusCode)
	}
	pResumed := decodePersona(resp)
	if pResumed.Paused || pResumed.PausedByAdmin || pResumed.PausedByName != "" {
		t.Fatalf("after other admin resume = %+v", pResumed)
	}

	// TWIN for WS send after resume: Scout can now send a message in room2!
	_ = wsScoutNew.WriteJSON(map[string]any{"type": "message", "channel": room2.ID, "body": "back online in room2"})
	backMsg := readFrameMatching(t, wsMember, 3*time.Second, func(f map[string]any) bool {
		if f["type"] != "message" || f["channel"] != room2.ID {
			return false
		}
		m, _ := f["message"].(map[string]any)
		return m != nil && strings.Contains(fmt.Sprint(m["body"]), "back online in room2")
	})
	if backMsg["message"] == nil {
		t.Fatalf("expected resumed Scout message to broadcast")
	}

	// 5. Admin pausing their OWN agent is one's own pause (pausedByAdmin=false):
	// if that user is later demoted to member, they can still resume their own pause.
	_ = st.AddServerMember(ctx, sv.ID, adminOne.ID, "admin")
	resp = doReq("PATCH", "/api/personas/"+adminBot.ID+"/pause", admin1Tok, map[string]any{"paused": true})
	if resp.StatusCode != 200 {
		t.Fatalf("admin self-pause own bot = %d", resp.StatusCode)
	}
	pOwnAdmin := decodePersona(resp)
	if !pOwnAdmin.Paused || pOwnAdmin.PausedByAdmin {
		t.Fatalf("admin pausing own bot must set pausedByAdmin=false, got %+v", pOwnAdmin)
	}
	_, _ = pool.Exec(ctx, `UPDATE server_members SET role = 'member' WHERE server_id = $1 AND user_id = $2`, sv.ID, adminOne.ID)
	resp = doReq("PATCH", "/api/personas/"+adminBot.ID+"/pause", admin1Tok, map[string]any{"paused": false})
	if resp.StatusCode != 200 {
		t.Fatalf("demoted owner resuming own pause = %d, want 200", resp.StatusCode)
	}
	resp.Body.Close()

	// 6. Escalation: Member pauses own agent, then Server Owner pauses it -> becomes admin pause;
	// Member cannot lift, Server Owner can.
	resp = doReq("PATCH", "/api/personas/"+scout.ID+"/pause", memberTok, map[string]any{"paused": true})
	resp.Body.Close()
	resp = doReq("PATCH", "/api/personas/"+scout.ID, ownerTok, map[string]any{"paused": true})
	pEsc := decodePersona(resp)
	if !pEsc.Paused || !pEsc.PausedByAdmin || pEsc.PausedByName != "Owner One" {
		t.Fatalf("admin escalation over owner pause = %+v", pEsc)
	}
	resp = doReq("PATCH", "/api/personas/"+scout.ID+"/pause", memberTok, map[string]any{"paused": false})
	resp.Body.Close()
	if resp.StatusCode != 403 {
		t.Fatalf("member resume after admin escalation = %d, want 403", resp.StatusCode)
	}

	// 7. Old-binary rollback compatibility: old binary executes UPDATE personas SET paused = false
	// without knowing about paused_by_* columns -> reads immediately treat it as cleanly unpaused.
	if _, err := pool.Exec(ctx, `UPDATE personas SET paused = false WHERE id = $1`, scout.ID); err != nil {
		t.Fatalf("simulate old binary unpause: %v", err)
	}
	pOldUnpause, err := st.GetPersona(ctx, scout.ID)
	if err != nil {
		t.Fatalf("get after old unpause: %v", err)
	}
	if pOldUnpause.Paused || pOldUnpause.PausedByAdmin || pOldUnpause.PausedByName != "" || pOldUnpause.PausedByUserID != "" {
		t.Fatalf("old binary unpause leaked stale metadata: %+v", pOldUnpause)
	}

	// 8. Admin Rooms list & Take out keeps hidden private room nameless, and non-admin cannot inspect/revoke.
	// MUST NOT: unrelated member gets 403 on GET /grants and DELETE /grants/{roomId}.
	resp = doReq("GET", "/api/personas/"+scout.ID+"/grants", otherTok, nil)
	resp.Body.Close()
	if resp.StatusCode != 403 {
		t.Fatalf("other member GET grants = %d, want 403", resp.StatusCode)
	}
	resp = doReq("DELETE", "/api/personas/"+scout.ID+"/grants/"+room1.ID, otherTok, nil)
	resp.Body.Close()
	if resp.StatusCode != 403 {
		t.Fatalf("other member DELETE grant = %d, want 403", resp.StatusCode)
	}

	// TWIN: AdminTwo sees visible rooms by name and privRoom masked as "a room you can't see" (empty slug).
	resp = doReq("GET", "/api/personas/"+scout.ID+"/grants", admin2Tok, nil)
	if resp.StatusCode != 200 {
		t.Fatalf("admin2 GET grants = %d", resp.StatusCode)
	}
	var adminGrants []store.Room
	_ = json.NewDecoder(resp.Body).Decode(&adminGrants)
	resp.Body.Close()
	if len(adminGrants) != 3 {
		t.Fatalf("admin2 grants count = %d, want 3", len(adminGrants))
	}
	for _, gr := range adminGrants {
		if gr.ID == privRoom.ID {
			if gr.Name != "a room you can't see" || gr.Slug != "" || gr.Topic != "" {
				t.Fatalf("hidden private room leaked details to admin: %+v", gr)
			}
		}
	}
	// AdminTwo revokes hidden private room grant.
	resp = doReq("DELETE", "/api/personas/"+scout.ID+"/grants/"+privRoom.ID, admin2Tok, nil)
	resp.Body.Close()
	if resp.StatusCode != 204 {
		t.Fatalf("admin2 revoke hidden room = %d, want 204", resp.StatusCode)
	}
}
