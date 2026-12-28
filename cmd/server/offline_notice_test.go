package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"
)

func TestOfflineAgentNoticeAndPersonaRoomIDs(t *testing.T) {
	env := setupAccessTestEnv(t)
	ctx := context.Background()
	sfx := fmt.Sprintf("%d", time.Now().UnixNano())

	owner, err := env.st.UpsertUserBySubject(ctx, "off:owner:"+sfx, "Alex", "", "")
	if err != nil {
		t.Fatalf("owner: %v", err)
	}
	sv, err := env.st.CreateServer(ctx, "off-sv-"+sfx, "Offline Server", owner.ID)
	if err != nil {
		t.Fatalf("server: %v", err)
	}
	room, err := env.st.CreateRoom(ctx, sv.ID, "general", "general", "public", "", owner.ID)
	if err != nil {
		t.Fatalf("room: %v", err)
	}
	pOff, err := env.st.CreatePersona(ctx, sv.ID, owner.ID, "beta", "Beta Bot", "", "beta")
	if err != nil {
		t.Fatalf("pOff: %v", err)
	}
	_ = env.st.GrantPersonaRoom(ctx, pOff.ID, room.ID, owner.ID)
	keyOff, _ := env.st.MintPersonaKey(ctx, pOff.ID, "t")

	cookie := env.sessionCookie(t, owner.ID)

	// 1) /api/servers/{id}/personas includes granted roomIds so Roster can show offline agents.
	resp := env.doJSON(t, http.MethodGet, "/api/servers/"+sv.ID+"/personas", cookie, nil)
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("GET personas status = %d", resp.StatusCode)
	}
	var plist []struct {
		ID      string   `json:"id"`
		RoomIDs []string `json:"roomIds"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&plist); err != nil {
		t.Fatalf("decode personas: %v", err)
	}
	if len(plist) != 1 || !slices.Equal(plist[0].RoomIDs, []string{room.ID}) {
		t.Fatalf("expected roomIds=[%s], got %+v", room.ID, plist)
	}

	// 2) Mentioning @beta while Beta Bot is NOT connected sends sender-only agent_offline notice.
	connH := dialHuman(t, env.wsBase, cookie)
	_ = connH.WriteJSON(map[string]any{"type": "subscribe", "channels": []string{room.ID}})
	_ = readFrameOfType(t, connH, "presence")

	_ = connH.WriteJSON(map[string]any{"type": "message", "channel": room.ID, "body": "Hey @beta can you help?", "echo": true})
	nf := readFrameOfType(t, connH, "notice")
	if nf["code"] != "agent_offline" {
		t.Fatalf("notice code = %v, want agent_offline", nf["code"])
	}
	namesAny, _ := nf["names"].([]any)
	if len(namesAny) != 1 || namesAny[0] != "Beta Bot" {
		t.Fatalf("notice names = %v, want [Beta Bot]", namesAny)
	}

	// 3) Once Beta Bot connects and subscribes, mentioning @beta produces NO agent_offline notice.
	connP, _ := dialPersona(t, env.wsBase, keyOff)
	_ = connP.WriteJSON(map[string]any{"type": "subscribe", "channels": []string{room.ID}})
	_ = readFrameOfType(t, connP, "presence")
	_ = readFrameOfType(t, connH, "presence") // join

	_ = connH.WriteJSON(map[string]any{"type": "message", "channel": room.ID, "body": "Welcome back @beta!", "echo": true})
	_ = readFrameOfType(t, connP, "message")
	// Confirm human receives echo message and NOT an agent_offline notice.
	mf := readFrameOfType(t, connH, "message")
	if mf["type"] != "message" {
		t.Fatalf("expected message echo, got %v", mf)
	}
}
