package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"
)

func TestDMLivePushToRecipientAndIsolation(t *testing.T) {
	st, srv, _, cleanup := setupLockedRoomsEnv(t)
	defer cleanup()

	ctx := context.Background()
	uniq := func(p string) string { return fmt.Sprintf("%s-%d", p, time.Now().UnixNano()) }

	alice, err := st.UpsertUserBySubject(ctx, uniq("dev:alice"), "Alice", "", "")
	if err != nil {
		t.Fatalf("alice: %v", err)
	}
	bob, err := st.UpsertUserBySubject(ctx, uniq("dev:bob"), "Bob", "", "")
	if err != nil {
		t.Fatalf("bob: %v", err)
	}
	charlie, err := st.UpsertUserBySubject(ctx, uniq("dev:charlie"), "Charlie", "", "")
	if err != nil {
		t.Fatalf("charlie: %v", err)
	}

	sv, err := st.CreateServer(ctx, uniq("srv-dm"), "DM Ship", alice.ID)
	if err != nil {
		t.Fatalf("create server: %v", err)
	}
	if err := st.AddServerMember(ctx, sv.ID, bob.ID, "member"); err != nil {
		t.Fatalf("add bob: %v", err)
	}
	if err := st.AddServerMember(ctx, sv.ID, charlie.ID, "member"); err != nil {
		t.Fatalf("add charlie: %v", err)
	}

	aliceTok, _ := st.CreateSession(ctx, alice.ID)
	bobTok, _ := st.CreateSession(ctx, bob.ID)
	charlieTok, _ := st.CreateSession(ctx, charlie.ID)

	aliceWS := dialGateway(t, srv, aliceTok, "")
	defer aliceWS.Close()
	bobWS := dialGateway(t, srv, bobTok, "")
	defer bobWS.Close()
	charlieWS := dialGateway(t, srv, charlieTok, "")
	defer charlieWS.Close()

	// 1. Alice opens a brand-new DM with Bob. Bob is NOT subscribed to it.
	openBody := fmt.Sprintf(`{"kind":"user_user","serverId":%q,"userId":%q}`, sv.ID, bob.ID)
	resp := doLockedReq(t, srv, http.MethodPost, "/api/dms", aliceTok, "", "", "", openBody)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("open DM status=%d", resp.StatusCode)
	}
	var opened struct {
		ID string `json:"id"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&opened); err != nil {
		t.Fatalf("decode open DM: %v", err)
	}
	resp.Body.Close()
	if opened.ID == "" {
		t.Fatalf("expected non-empty DM id")
	}

	// Bob immediately receives dm.added with Alice as the other party and hasUnread=false.
	bobOpenFrame := bobWS.waitType(t, "dm.added", 3*time.Second)
	dmObj, _ := bobOpenFrame["dm"].(map[string]any)
	if dmObj["id"] != opened.ID || dmObj["otherId"] != alice.ID || dmObj["otherName"] != "Alice" || dmObj["otherKind"] != "human" {
		t.Fatalf("unexpected bob dm.added on open: %+v", bobOpenFrame)
	}
	if hasUnread, ok := bobOpenFrame["hasUnread"].(bool); !ok || hasUnread {
		t.Fatalf("expected explicit hasUnread=false on open, got %#v", bobOpenFrame["hasUnread"])
	}

	// Drain Alice's open frame too.
	_ = aliceWS.waitType(t, "dm.added", 3*time.Second)

	// 2. Alice subscribes to the DM and sends a message while Bob is still unsubscribed.
	if err := aliceWS.WriteJSON(map[string]any{"type": "subscribe", "channel": opened.ID}); err != nil {
		t.Fatalf("alice subscribe: %v", err)
	}
	aliceWS.waitType(t, "history", 3*time.Second)

	if err := aliceWS.WriteJSON(map[string]any{"type": "message", "channel": opened.ID, "body": "first hello"}); err != nil {
		t.Fatalf("alice send dm: %v", err)
	}

	bobMsgFrame := bobWS.waitType(t, "dm.added", 3*time.Second)
	dmObj2, _ := bobMsgFrame["dm"].(map[string]any)
	if dmObj2["id"] != opened.ID || dmObj2["otherName"] != "Alice" {
		t.Fatalf("unexpected bob dm.added on message: %+v", bobMsgFrame)
	}
	if hasUnread, ok := bobMsgFrame["hasUnread"].(bool); !ok || !hasUnread {
		t.Fatalf("expected hasUnread=true for recipient on DM message, got %#v", bobMsgFrame["hasUnread"])
	}

	// Alice must not get hasUnread=true for her own DM message.
	aliceMsgFrame := aliceWS.waitType(t, "dm.added", 3*time.Second)
	if hasUnread, ok := aliceMsgFrame["hasUnread"].(bool); !ok || hasUnread {
		t.Fatalf("expected hasUnread=false for sender on own DM message, got %#v", aliceMsgFrame["hasUnread"])
	}

	// Outsider Charlie (same server, not in DM) must receive zero dm.added frames.
	for _, f := range charlieWS.drain(250 * time.Millisecond) {
		if f["type"] == "dm.added" {
			t.Fatalf("outsider Charlie received dm.added: %+v", f)
		}
	}

	// 3. Alice deletes the DM, then Bob opens a fresh DM with Alice and sends a message.
	delResp := doLockedReq(t, srv, http.MethodDelete, "/api/dms/"+opened.ID, aliceTok, "", "", "", "")
	if delResp.StatusCode != http.StatusNoContent {
		t.Fatalf("delete DM status=%d", delResp.StatusCode)
	}
	delResp.Body.Close()

	reopenBody := fmt.Sprintf(`{"kind":"user_user","serverId":%q,"userId":%q}`, sv.ID, alice.ID)
	reResp := doLockedReq(t, srv, http.MethodPost, "/api/dms", bobTok, "", "", "", reopenBody)
	if reResp.StatusCode != http.StatusOK {
		t.Fatalf("reopen DM status=%d", reResp.StatusCode)
	}
	var reopened struct {
		ID string `json:"id"`
	}
	if err := json.NewDecoder(reResp.Body).Decode(&reopened); err != nil {
		t.Fatalf("decode reopen DM: %v", err)
	}
	reResp.Body.Close()
	if reopened.ID == "" || reopened.ID == opened.ID {
		t.Fatalf("expected fresh DM id after delete, got %q (old %q)", reopened.ID, opened.ID)
	}

	aliceReopen := aliceWS.waitType(t, "dm.added", 3*time.Second)
	reDMObj, _ := aliceReopen["dm"].(map[string]any)
	if reDMObj["id"] != reopened.ID || reDMObj["otherName"] != "Bob" {
		t.Fatalf("unexpected alice dm.added on reopen: %+v", aliceReopen)
	}
	_ = bobWS.waitType(t, "dm.added", 3*time.Second)

	if err := bobWS.WriteJSON(map[string]any{"type": "subscribe", "channel": reopened.ID}); err != nil {
		t.Fatalf("bob subscribe: %v", err)
	}
	bobWS.waitType(t, "history", 3*time.Second)
	if err := bobWS.WriteJSON(map[string]any{"type": "message", "channel": reopened.ID, "body": "back again"}); err != nil {
		t.Fatalf("bob send dm: %v", err)
	}

	aliceMsg := aliceWS.waitType(t, "dm.added", 3*time.Second)
	if hasUnread, ok := aliceMsg["hasUnread"].(bool); !ok || !hasUnread {
		t.Fatalf("expected alice hasUnread=true on bob's DM message, got %#v", aliceMsg["hasUnread"])
	}
}
