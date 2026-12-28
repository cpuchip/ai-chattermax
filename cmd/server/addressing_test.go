package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

func dialPersona(t *testing.T, wsBase, key string) (*websocket.Conn, map[string]any) {
	t.Helper()
	conn, _, err := websocket.DefaultDialer.Dial(wsBase+"/gateway?key="+key, nil)
	if err != nil {
		t.Fatalf("dial persona: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	_, data, err := conn.ReadMessage()
	if err != nil {
		t.Fatalf("read ready: %v", err)
	}
	var ready map[string]any
	if err := json.Unmarshal(data, &ready); err != nil {
		t.Fatalf("unmarshal ready: %v", err)
	}
	if ready["type"] != "ready" {
		t.Fatalf("first frame = %v, want ready", ready["type"])
	}
	return conn, ready
}

func dialHuman(t *testing.T, wsBase string, cookie *http.Cookie) *websocket.Conn {
	t.Helper()
	hdr := http.Header{"Cookie": {cookie.String()}}
	conn, _, err := websocket.DefaultDialer.Dial(wsBase+"/gateway", hdr)
	if err != nil {
		t.Fatalf("dial human: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	_, _, err = conn.ReadMessage() // ready
	if err != nil {
		t.Fatalf("read human ready: %v", err)
	}
	return conn
}

func readFrameOfType(t *testing.T, conn *websocket.Conn, wantType string) map[string]any {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		_ = conn.SetReadDeadline(deadline)
		_, data, err := conn.ReadMessage()
		if err != nil {
			t.Fatalf("waiting for %q frame: %v", wantType, err)
		}
		var f map[string]any
		if json.Unmarshal(data, &f) != nil {
			continue
		}
		if f["type"] == wantType {
			return f
		}
	}
	t.Fatalf("timed out waiting for %q frame", wantType)
	return nil
}

func TestGatewayAddressingAndPolicySync(t *testing.T) {
	env := setupAccessTestEnv(t)
	ctx := context.Background()
	sfx := fmt.Sprintf("%d", time.Now().UnixNano())

	owner, err := env.st.UpsertUserBySubject(ctx, "addr:owner:"+sfx, "Owner", "", "")
	if err != nil {
		t.Fatalf("owner: %v", err)
	}
	sv, err := env.st.CreateServer(ctx, "addr-sv-"+sfx, "Addr Server", owner.ID)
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
	pB, err := env.st.CreatePersona(ctx, sv.ID, owner.ID, "beta", "Beta Bot", "", "beta")
	if err != nil {
		t.Fatalf("pB: %v", err)
	}
	if pA.RespondPolicy != "mentioned" || pB.RespondPolicy != "mentioned" {
		t.Fatalf("new personas must default to mentioned, got %q / %q", pA.RespondPolicy, pB.RespondPolicy)
	}
	_ = env.st.GrantPersonaRoom(ctx, pA.ID, room.ID, owner.ID)
	_ = env.st.GrantPersonaRoom(ctx, pB.ID, room.ID, owner.ID)
	_ = env.st.SetPersonaDMEnabled(ctx, pA.ID, true)
	keyA, _ := env.st.MintPersonaKey(ctx, pA.ID, "t")
	keyB, _ := env.st.MintPersonaKey(ctx, pB.ID, "t")

	connA, readyA := dialPersona(t, env.wsBase, keyA)
	connB, _ := dialPersona(t, env.wsBase, keyB)
	sessA, _ := readyA["session"].(map[string]any)
	if sessA["respondPolicy"] != "mentioned" {
		t.Fatalf("ready.session.respondPolicy = %v, want mentioned", sessA["respondPolicy"])
	}

	cookie := env.sessionCookie(t, owner.ID)
	connH := dialHuman(t, env.wsBase, cookie)

	sub := map[string]any{"type": "subscribe", "channels": []string{room.ID}}
	_ = connA.WriteJSON(sub)
	_ = connB.WriteJSON(sub)
	_ = connH.WriteJSON(sub)
	_ = readFrameOfType(t, connA, "presence")
	_ = readFrameOfType(t, connB, "presence")
	_ = readFrameOfType(t, connH, "presence")

	// Human mentions @alpha only: both receive the room message frame, but addressed names ONLY pA.
	_ = connH.WriteJSON(map[string]any{"type": "message", "channel": room.ID, "body": "Hey @alpha check this"})
	fA := readFrameOfType(t, connA, "message")
	fB := readFrameOfType(t, connB, "message")
	if fA["channelKind"] != "room" {
		t.Fatalf("channelKind = %v, want room", fA["channelKind"])
	}
	toStrs := func(v any) []string {
		arr, _ := v.([]any)
		var out []string
		for _, x := range arr {
			if s, ok := x.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	if got := toStrs(fA["addressed"]); !slices.Equal(got, []string{pA.ID}) {
		t.Fatalf("fA addressed = %v, want [%s]", got, pA.ID)
	}
	if got := toStrs(fB["addressed"]); !slices.Equal(got, []string{pA.ID}) {
		t.Fatalf("fB addressed = %v, want [%s]", got, pA.ID)
	}

	// DM to pA automatically addresses pA with channelKind=dm.
	dm, err := env.st.OpenDMWithPersona(ctx, owner.ID, pA.ID)
	if err != nil {
		t.Fatalf("open dm: %v", err)
	}
	_ = connA.WriteJSON(map[string]any{"type": "subscribe", "channels": []string{dm.ID}})
	_ = connH.WriteJSON(map[string]any{"type": "subscribe", "channels": []string{dm.ID}})
	_ = readFrameOfType(t, connA, "presence")
	_ = readFrameOfType(t, connH, "presence")
	_ = connH.WriteJSON(map[string]any{"type": "message", "channel": dm.ID, "body": "hello directly"})
	fDM := readFrameOfType(t, connA, "message")
	if fDM["channelKind"] != "dm" {
		t.Fatalf("DM channelKind = %v, want dm", fDM["channelKind"])
	}
	if got := toStrs(fDM["addressed"]); !slices.Equal(got, []string{pA.ID}) {
		t.Fatalf("DM addressed = %v, want [%s]", got, pA.ID)
	}

	// Owner flips pB's respondPolicy to "all" via PATCH -> pB receives a live policy frame.
	resp := env.doJSON(t, http.MethodPatch, "/api/personas/"+pB.ID, cookie, map[string]string{"respondPolicy": "all"})
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("PATCH persona status = %d", resp.StatusCode)
	}
	pf := readFrameOfType(t, connB, "policy")
	if pf["respondPolicy"] != "all" {
		t.Fatalf("live policy frame = %v, want all", pf["respondPolicy"])
	}
}
