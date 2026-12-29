package httpapi

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/cpuchip/ai-chattermax/internal/auth"
	"github.com/cpuchip/ai-chattermax/internal/dnd"
	"github.com/cpuchip/ai-chattermax/internal/gateway"
)

func TestRevokePersonaGrantRequiresSameServer(t *testing.T) {
	st, closeDB := openDNDTestStore(t)
	defer closeDB()
	ctx := context.Background()

	suf := fmt.Sprintf("gr%d", time.Now().UnixNano())
	alice, err := st.UpsertUserBySubject(ctx, suf+"-alice", "Alice", suf+"-alice@example.test", "")
	if err != nil {
		t.Fatalf("alice: %v", err)
	}
	aliceTok, err := st.CreateSession(ctx, alice.ID)
	if err != nil {
		t.Fatalf("alice session: %v", err)
	}
	erin, err := st.UpsertUserBySubject(ctx, suf+"-erin", "Erin", suf+"-erin@example.test", "")
	if err != nil {
		t.Fatalf("erin: %v", err)
	}
	erinTok, err := st.CreateSession(ctx, erin.ID)
	if err != nil {
		t.Fatalf("erin session: %v", err)
	}

	s1, err := st.CreateServer(ctx, suf+"-s1", "Server One", alice.ID)
	if err != nil {
		t.Fatalf("s1: %v", err)
	}
	s1Priv, err := st.CreateRoom(ctx, s1.ID, "secret", "Secret", "private", "", alice.ID)
	if err != nil {
		t.Fatalf("s1Priv: %v", err)
	}
	_ = st.AddRoomMember(ctx, s1Priv.ID, alice.ID, "moderator")
	s1Pub, err := st.CreateRoom(ctx, s1.ID, "general", "General", "public", "", alice.ID)
	if err != nil {
		t.Fatalf("s1Pub: %v", err)
	}
	aliceAgent, err := st.CreatePersona(ctx, s1.ID, alice.ID, suf+"-a1", "AliceAgent", "", "external")
	if err != nil {
		t.Fatalf("aliceAgent: %v", err)
	}
	_ = st.GrantPersonaRoom(ctx, aliceAgent.ID, s1Priv.ID, alice.ID)

	s2, err := st.CreateServer(ctx, suf+"-s2", "Server Two", erin.ID)
	if err != nil {
		t.Fatalf("s2: %v", err)
	}
	erinAgent, err := st.CreatePersona(ctx, s2.ID, erin.ID, suf+"-e2", "ErinAgent", "", "external")
	if err != nil {
		t.Fatalf("erinAgent: %v", err)
	}

	authSvc := auth.NewService(st, auth.NewAuthenticator("google", ""), "", false)
	api := New(st, "google", dnd.New("", ""))
	hub := gateway.NewHub()
	api.SetAccessSyncer(hub)
	gw := gateway.NewHandler(hub, st, authSvc.UserFromRequest, dnd.New("", ""))
	gw.SetStrictOrigin(true)
	protected := http.NewServeMux()
	api.Register(protected)
	root := http.NewServeMux()
	root.Handle("GET /gateway", gw)
	root.Handle("/api/", authSvc.Required(protected))
	srv := httptest.NewServer(root)
	defer srv.Close()

	// Alice subscribes to s1Priv to detect any unwanted room.members broadcast.
	wsAlice := dialDNDWS(t, srv, aliceTok, "")
	defer wsAlice.conn.Close()
	_ = wsAlice.conn.WriteJSON(map[string]any{"type": "subscribe", "channel": s1Priv.ID})
	_ = wsAlice.drain(150 * time.Millisecond)

	// Cross-server revoke for private room: must return 404 and send NO broadcast.
	if code, body := dndDoReq(t, srv, "DELETE", "/api/personas/"+erinAgent.ID+"/grants/"+s1Priv.ID, erinTok, ""); code != http.StatusNotFound {
		t.Errorf("cross-server private grant revoke: got %d (%s), want 404", code, body)
	}
	for _, f := range wsAlice.drain(250 * time.Millisecond) {
		if f["type"] == "room.members" {
			t.Errorf("cross-server grant revoke triggered room.members broadcast: %v", f)
		}
	}

	// Cross-server revoke for public room: must also return 404.
	if code, body := dndDoReq(t, srv, "DELETE", "/api/personas/"+erinAgent.ID+"/grants/"+s1Pub.ID, erinTok, ""); code != http.StatusNotFound {
		t.Errorf("cross-server public grant revoke: got %d (%s), want 404", code, body)
	}

	// Control: same-server owner revoking their own persona from s1Priv still returns 204 and broadcasts room.members.
	if code, body := dndDoReq(t, srv, "DELETE", "/api/personas/"+aliceAgent.ID+"/grants/"+s1Priv.ID, aliceTok, ""); code != http.StatusNoContent {
		t.Fatalf("same-server grant revoke: got %d (%s), want 204", code, body)
	}
	sawMembers := false
	for _, f := range wsAlice.drain(250 * time.Millisecond) {
		if f["type"] == "room.members" && f["channel"] == s1Priv.ID {
			sawMembers = true
		}
	}
	if !sawMembers {
		t.Errorf("same-server private grant revoke did not broadcast room.members")
	}
}
