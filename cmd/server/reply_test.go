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

func TestMessageNumReplyQuoteAndReadByNum(t *testing.T) {
	env := setupAccessTestEnv(t)
	ctx := context.Background()
	sfx := fmt.Sprintf("%d", time.Now().UnixNano())

	owner, err := env.st.UpsertUserBySubject(ctx, "rep:owner:"+sfx, "Alex", "", "")
	if err != nil {
		t.Fatalf("owner: %v", err)
	}
	sv, err := env.st.CreateServer(ctx, "rep-sv-"+sfx, "Reply Server", owner.ID)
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
	_ = readFrameOfType(t, connA, "presence")
	_ = readFrameOfType(t, connH, "presence")

	// Persona sends a message (echo: true) and gets a monotonic positive num.
	_ = connA.WriteJSON(map[string]any{
		"type":    "message",
		"channel": room.ID,
		"body":    "Should we deploy the new gateway build tonight?",
		"echo":    true,
	})
	f1 := readFrameOfType(t, connA, "message")
	m1, _ := f1["message"].(map[string]any)
	num1Float, _ := m1["num"].(float64)
	num1 := int64(num1Float)
	if num1 <= 0 {
		t.Fatalf("expected positive message num, got %v", m1["num"])
	}
	_ = readFrameOfType(t, connH, "message")

	// Human replies with "Yes" by #num (no @mention!) -> carries replyTo quote AND addresses Alpha Bot!
	_ = connH.WriteJSON(map[string]any{
		"type":    "message",
		"channel": room.ID,
		"body":    "Yes",
		"replyTo": fmt.Sprintf("#%d", num1),
		"echo":    true,
	})
	f2A := readFrameOfType(t, connA, "message")
	m2, _ := f2A["message"].(map[string]any)
	rep, _ := m2["replyTo"].(map[string]any)
	if rep == nil {
		t.Fatalf("expected replyTo quote on reply message, got %v", m2)
	}
	if int64(rep["num"].(float64)) != num1 || rep["sender"] != "Alpha Bot" {
		t.Fatalf("unexpected replyTo: %v", rep)
	}
	if rep["quote"] != "Should we deploy the new gateway build tonight?" {
		t.Fatalf("unexpected replyTo quote: %v", rep["quote"])
	}
	addrArr, _ := f2A["addressed"].([]any)
	var gotAddr []string
	for _, x := range addrArr {
		if s, ok := x.(string); ok {
			gotAddr = append(gotAddr, s)
		}
	}
	if !slices.Equal(gotAddr, []string{pA.ID}) {
		t.Fatalf("reply to persona must address %s without @mention, got %v", pA.ID, gotAddr)
	}

	// Read message by number via human API and persona API.
	resp := env.doJSON(t, http.MethodGet, fmt.Sprintf("/api/messages/by-num/%d", num1), cookie, nil)
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("GET /api/messages/by-num/%d status = %d", num1, resp.StatusCode)
	}
	var gotMsg map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&gotMsg); err != nil {
		t.Fatalf("decode by-num: %v", err)
	}
	if gotMsg["body"] != "Should we deploy the new gateway build tonight?" {
		t.Fatalf("by-num body = %v", gotMsg["body"])
	}

	reqP, _ := http.NewRequest(http.MethodGet, fmt.Sprintf("%s/api/persona/messages/%d", env.srv.URL, num1), nil)
	reqP.Header.Set("Authorization", "Bearer "+keyA)
	respP, err := env.httpCli.Do(reqP)
	if err != nil {
		t.Fatalf("persona by-num: %v", err)
	}
	defer respP.Body.Close()
	if respP.StatusCode != 200 {
		t.Fatalf("GET /api/persona/messages/%d status = %d", num1, respP.StatusCode)
	}
}
