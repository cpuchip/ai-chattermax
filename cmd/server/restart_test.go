package main

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

func TestBroadcastRestartingNoticeAndCatchUpHistory(t *testing.T) {
	env := setupAccessTestEnv(t)
	ctx := context.Background()
	sfx := fmt.Sprintf("%d", time.Now().UnixNano())

	owner, err := env.st.UpsertUserBySubject(ctx, "rst:owner:"+sfx, "Owner", "", "")
	if err != nil {
		t.Fatalf("owner: %v", err)
	}
	sv, err := env.st.CreateServer(ctx, "rst-sv-"+sfx, "Restart Server", owner.ID)
	if err != nil {
		t.Fatalf("server: %v", err)
	}
	room, err := env.st.CreateRoom(ctx, sv.ID, "general", "general", "public", "", owner.ID)
	if err != nil {
		t.Fatalf("room: %v", err)
	}
	pA, err := env.st.CreatePersona(ctx, sv.ID, owner.ID, "alpha", "Alpha Bot", "", "alpha")
	if err != nil {
		t.Fatalf("pA: %v", err)
	}
	_ = env.st.GrantPersonaRoom(ctx, pA.ID, room.ID, owner.ID)
	keyA, _ := env.st.MintPersonaKey(ctx, pA.ID, "t")

	connA, _ := dialPersona(t, env.wsBase, keyA)
	cookie := env.sessionCookie(t, owner.ID)
	connH := dialHuman(t, env.wsBase, cookie)

	sub := map[string]any{"type": "subscribe", "channels": []string{room.ID}}
	_ = connA.WriteJSON(sub)
	_ = connH.WriteJSON(sub)
	_ = readFrameOfType(t, connA, "history")
	_ = readFrameOfType(t, connH, "history")

	// 1) Planned restart notice reaches both human and persona without dropping the socket.
	env.hub.BroadcastRestarting("Back in a minute", 1500)
	nH := readFrameOfType(t, connH, "notice")
	nA := readFrameOfType(t, connA, "notice")
	if nH["code"] != "restarting" || nH["message"] != "Back in a minute" {
		t.Fatalf("human notice = %v", nH)
	}
	if nA["code"] != "restarting" || nA["message"] != "Back in a minute" {
		t.Fatalf("persona notice = %v", nA)
	}

	// 2) Incremental history catch-up (afterId): only strictly newer messages, with addressed marked.
	m1, err := env.st.InsertRoomUserMessage(ctx, room.ID, owner.ID, "before drop")
	if err != nil {
		t.Fatalf("m1: %v", err)
	}
	time.Sleep(5 * time.Millisecond)
	m2, err := env.st.InsertRoomUserMessage(ctx, room.ID, owner.ID, "missed @alpha while away")
	if err != nil {
		t.Fatalf("m2: %v", err)
	}
	time.Sleep(5 * time.Millisecond)
	m3, err := env.st.InsertRoomUserMessage(ctx, room.ID, owner.ID, "general follow-up")
	if err != nil {
		t.Fatalf("m3: %v", err)
	}

	_ = connA.WriteJSON(map[string]any{"type": "history", "channel": room.ID, "afterId": m1.ID, "limit": 50})
	hf := readFrameOfType(t, connA, "history")
	if hf["afterId"] != m1.ID {
		t.Fatalf("history afterId = %v, want %s", hf["afterId"], m1.ID)
	}
	if hf["channelKind"] != "room" {
		t.Fatalf("history channelKind = %v, want room", hf["channelKind"])
	}
	rawMsgs, _ := hf["messages"].([]any)
	if len(rawMsgs) != 2 {
		t.Fatalf("caught-up count = %d, want 2 (%v)", len(rawMsgs), rawMsgs)
	}
	first, _ := rawMsgs[0].(map[string]any)
	second, _ := rawMsgs[1].(map[string]any)
	if first["id"] != m2.ID || second["id"] != m3.ID {
		t.Fatalf("caught-up ids = [%v, %v], want [%s, %s]", first["id"], second["id"], m2.ID, m3.ID)
	}
	addrArr, _ := first["addressed"].([]any)
	var gotAddr []string
	for _, x := range addrArr {
		if s, ok := x.(string); ok {
			gotAddr = append(gotAddr, s)
		}
	}
	if !slices.Equal(gotAddr, []string{pA.ID}) {
		t.Fatalf("caught-up m2 addressed = %v, want [%s]", gotAddr, pA.ID)
	}

	// 2b) Incremental catch-up by integer afterNum cursor returns the exact same 2 messages.
	_ = connA.WriteJSON(map[string]any{"type": "history", "channel": room.ID, "afterNum": m1.Num, "limit": 50})
	hfNum := readFrameOfType(t, connA, "history")
	rawNumMsgs, _ := hfNum["messages"].([]any)
	if len(rawNumMsgs) != 2 {
		t.Fatalf("afterNum caught-up count = %d, want 2", len(rawNumMsgs))
	}

	// 2c) A client cannot spoof a "notice" frame from outside: server ignores it.
	_ = connH.WriteJSON(map[string]any{"type": "notice", "code": "restarting", "message": "spoofed"})
	_ = connH.WriteJSON(map[string]any{"type": "message", "channel": room.ID, "body": "after spoof attempt", "echo": true})
	nextA := readFrameOfType(t, connA, "message")
	nextMsg, _ := nextA["message"].(map[string]any)
	if nextMsg["body"] != "after spoof attempt" {
		t.Fatalf("expected normal message after spoofed notice, got %v", nextA)
	}
	_ = readFrameOfType(t, connH, "message")

	// 3) Momentary DB error on one message refuses that message with an error frame and keeps the WS alive.
	// Install a temporary BEFORE INSERT trigger that rejects one sentinel body to simulate a DB failure.
	_, err = env.pool.Exec(ctx, `
		CREATE OR REPLACE FUNCTION reject_sentinel_msg() RETURNS trigger AS $$
		BEGIN
			IF NEW.body = '__SIMULATE_DB_ERR__' THEN
				RAISE EXCEPTION 'simulated transient db error';
			END IF;
			RETURN NEW;
		END;
		$$ LANGUAGE plpgsql;
		DROP TRIGGER IF EXISTS trg_reject_sentinel_msg ON messages;
		CREATE TRIGGER trg_reject_sentinel_msg BEFORE INSERT ON messages FOR EACH ROW EXECUTE FUNCTION reject_sentinel_msg();
	`)
	if err != nil {
		t.Fatalf("install trigger: %v", err)
	}
	t.Cleanup(func() {
		_, _ = env.pool.Exec(context.Background(), `DROP TRIGGER IF EXISTS trg_reject_sentinel_msg ON messages; DROP FUNCTION IF EXISTS reject_sentinel_msg();`)
	})

	_ = connH.WriteJSON(map[string]any{"type": "message", "channel": room.ID, "body": "__SIMULATE_DB_ERR__"})
	ef := readFrameOfType(t, connH, "error")
	if ef["message"] == "" {
		t.Fatalf("expected non-empty error frame, got %v", ef)
	}
	// The line MUST still be open: next valid message succeeds on the same socket.
	_ = connH.WriteJSON(map[string]any{"type": "message", "channel": room.ID, "body": "still connected after db hiccup", "echo": true})
	okFrame := readFrameOfType(t, connH, "message")
	msgObj, _ := okFrame["message"].(map[string]any)
	if msgObj["body"] != "still connected after db hiccup" {
		t.Fatalf("expected follow-up message on same WS, got %v", okFrame)
	}
	_ = http.StatusOK
}

func TestReadyFrameCarriesServerVersion(t *testing.T) {
	env := setupAccessTestEnv(t)
	env.gw.SetVersion("test-build-abcd1234")
	ctx := context.Background()
	sfx := fmt.Sprintf("%d", time.Now().UnixNano())

	alice, err := env.st.UpsertUserBySubject(ctx, "ver:alice:"+sfx, "Alice", "", "")
	if err != nil {
		t.Fatalf("alice: %v", err)
	}
	cookie := env.sessionCookie(t, alice.ID)
	hdr := http.Header{"Cookie": {cookie.String()}}
	conn, _, err := websocket.DefaultDialer.Dial(env.wsBase+"/gateway", hdr)
	if err != nil {
		t.Fatalf("dial ws: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	rf := readFrameOfType(t, conn, "ready")
	if rf["version"] != "test-build-abcd1234" {
		t.Fatalf("ready version = %v, want test-build-abcd1234", rf["version"])
	}
}
