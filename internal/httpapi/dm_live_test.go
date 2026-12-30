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
	cora, err := st.UpsertUserBySubject(ctx, uniq("dev:cora"), "Cora", "", "")
	if err != nil {
		t.Fatalf("cora: %v", err)
	}

	sv, err := st.CreateServer(ctx, uniq("srv-dm"), "DM Ship", alice.ID)
	if err != nil {
		t.Fatalf("create server: %v", err)
	}
	if err := st.AddServerMember(ctx, sv.ID, bob.ID, "member"); err != nil {
		t.Fatalf("add bob: %v", err)
	}
	if err := st.AddServerMember(ctx, sv.ID, cora.ID, "member"); err != nil {
		t.Fatalf("add cora: %v", err)
	}

	aliceTok, _ := st.CreateSession(ctx, alice.ID)
	bobTok, _ := st.CreateSession(ctx, bob.ID)
	coraTok, _ := st.CreateSession(ctx, cora.ID)

	aliceWS := dialGateway(t, srv, aliceTok, "")
	defer aliceWS.Close()
	bobWS := dialGateway(t, srv, bobTok, "")
	defer bobWS.Close()
	coraWS := dialGateway(t, srv, coraTok, "")
	defer coraWS.Close()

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

	// Outsider Cora (same server, not in DM) must receive zero dm.added frames.
	for _, f := range coraWS.drain(250 * time.Millisecond) {
		if f["type"] == "dm.added" {
			t.Fatalf("outsider Cora received dm.added: %+v", f)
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

func TestListDMsIncludesLastMessageMetadata(t *testing.T) {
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
	sv, err := st.CreateServer(ctx, uniq("srv-dm-meta"), "DM Meta Ship", alice.ID)
	if err != nil {
		t.Fatalf("server: %v", err)
	}
	if err := st.AddServerMember(ctx, sv.ID, bob.ID, "member"); err != nil {
		t.Fatalf("add bob: %v", err)
	}
	aliceTok, _ := st.CreateSession(ctx, alice.ID)
	bobTok, _ := st.CreateSession(ctx, bob.ID)

	dm, err := st.OpenDMWithUser(ctx, sv.ID, alice.ID, bob.ID)
	if err != nil {
		t.Fatalf("open dm: %v", err)
	}

	fetchDM := func(tok string) map[string]any {
		t.Helper()
		resp := doLockedReq(t, srv, http.MethodGet, "/api/dms", tok, "", "", "", "")
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET /api/dms status=%d", resp.StatusCode)
		}
		var list []map[string]any
		if err := json.NewDecoder(resp.Body).Decode(&list); err != nil {
			t.Fatalf("decode /api/dms: %v", err)
		}
		for _, item := range list {
			if item["id"] == dm.ID {
				return item
			}
		}
		t.Fatalf("dm %s not found in /api/dms", dm.ID)
		return nil
	}

	// Empty DM: explicit empty lastMessageId, lastMessageNum=0, and lastMessageByOther=false.
	emptyBob := fetchDM(bobTok)
	if _, ok := emptyBob["lastMessageId"]; !ok {
		t.Fatalf("expected explicit lastMessageId field in GET /api/dms, got %+v", emptyBob)
	}
	if num, ok := emptyBob["lastMessageNum"].(float64); !ok || num != 0 {
		t.Fatalf("expected explicit lastMessageNum=0 on empty dm, got %#v", emptyBob["lastMessageNum"])
	}
	if emptyBob["lastMessageId"] != "" || emptyBob["lastMessageByOther"] != false {
		t.Fatalf("unexpected empty dm meta: %+v", emptyBob)
	}

	// Alice sends m1: Bob sees lastMessageByOther=true, Alice sees false.
	m1, err := st.InsertDMUserMessage(ctx, dm.ID, alice.ID, "hello while bob is away")
	if err != nil {
		t.Fatalf("insert m1: %v", err)
	}
	b1 := fetchDM(bobTok)
	a1 := fetchDM(aliceTok)
	if b1["lastMessageId"] != m1.ID || b1["lastMessageNum"] != float64(m1.Num) || b1["lastMessageByOther"] != true {
		t.Fatalf("bob after alice msg: got %+v, want id=%s num=%d byOther=true", b1, m1.ID, m1.Num)
	}
	if a1["lastMessageId"] != m1.ID || a1["lastMessageNum"] != float64(m1.Num) || a1["lastMessageByOther"] != false {
		t.Fatalf("alice after own msg: got %+v, want id=%s num=%d byOther=false", a1, m1.ID, m1.Num)
	}

	// Bob replies m2: Alice sees lastMessageByOther=true, Bob sees false.
	m2, err := st.InsertDMUserMessage(ctx, dm.ID, bob.ID, "back now")
	if err != nil {
		t.Fatalf("insert m2: %v", err)
	}
	b2 := fetchDM(bobTok)
	a2 := fetchDM(aliceTok)
	if b2["lastMessageId"] != m2.ID || b2["lastMessageNum"] != float64(m2.Num) || b2["lastMessageByOther"] != false {
		t.Fatalf("bob after own reply: got %+v, want id=%s num=%d byOther=false", b2, m2.ID, m2.Num)
	}
	if a2["lastMessageId"] != m2.ID || a2["lastMessageNum"] != float64(m2.Num) || a2["lastMessageByOther"] != true {
		t.Fatalf("alice after bob reply: got %+v, want id=%s num=%d byOther=true", a2, m2.ID, m2.Num)
	}

	// Deleting m2 falls back to m1 with m1.Num (never treats a deleted message as unread).
	delResp := doLockedReq(t, srv, http.MethodDelete, "/api/dms/"+dm.ID+"/messages/"+m2.ID, bobTok, "", "", "", "")
	delResp.Body.Close()
	if delResp.StatusCode != http.StatusOK {
		t.Fatalf("delete m2 status=%d", delResp.StatusCode)
	}
	b3 := fetchDM(bobTok)
	if b3["lastMessageId"] != m1.ID || b3["lastMessageNum"] != float64(m1.Num) || b3["lastMessageByOther"] != true {
		t.Fatalf("bob after m2 deleted: got %+v, want fallback id=%s num=%d byOther=true", b3, m1.ID, m1.Num)
	}
}
