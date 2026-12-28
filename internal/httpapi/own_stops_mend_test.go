package httpapi

import (
	"context"
	"fmt"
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
	"github.com/cpuchip/ai-chattermax/internal/gateway"
	"github.com/cpuchip/ai-chattermax/internal/store"
	"github.com/gorilla/websocket"
)

func TestOwnStopsMendRestartAndEmptyList(t *testing.T) {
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

	alice, _ := st.UpsertUserBySubject(ctx, "osm-ali-"+tag, "Alice", "", "")
	admin, _ := st.UpsertUserBySubject(ctx, "osm-adm-"+tag, "Bob", "", "")
	cora, _ := st.UpsertUserBySubject(ctx, "osm-cor-"+tag, "Cora", "", "")
	sv, _ := st.CreateServer(ctx, "osm-sv-"+tag, "Mend Ship", alice.ID)
	_ = st.AddServerMember(ctx, sv.ID, admin.ID, "admin")
	_ = st.AddServerMember(ctx, sv.ID, cora.ID, "member")
	room, _ := st.CreateRoom(ctx, sv.ID, "osm-rm-"+tag, "ops", "public", "", alice.ID)
	until := time.Now().UTC().Add(2 * time.Hour)
	_, _ = st.SetRoomWorkState(ctx, room.ID, "working", &until, false)
	aliceSess, _ := st.CreateSession(ctx, alice.ID)
	adminSess, _ := st.CreateSession(ctx, admin.ID)

	authSvc := auth.NewService(st, auth.NewAuthenticator("dev", ""), "", false)
	hub := gateway.NewHub()
	api := New(st, "google", dnd.New("", ""))
	api.SetAccessSyncer(hub)
	gw := gateway.NewHandler(hub, st, authSvc.UserFromRequest, dnd.New("", ""))
	protected := http.NewServeMux()
	api.Register(protected)
	root := http.NewServeMux()
	root.Handle("GET /gateway", gw)
	root.Handle("/api/", authSvc.Required(protected))
	ts := httptest.NewServer(root)
	defer ts.Close()

	// Subscribe Alice to room over WebSocket.
	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") + "/gateway"
	wsAlice := dialTestWS(t, wsURL, &http.Cookie{Name: "chattermax_session", Value: aliceSess})
	defer wsAlice.Close()
	readFrameMatching(t, wsAlice, 3*time.Second, func(f map[string]any) bool { return f["type"] == "ready" })
	_ = wsAlice.WriteJSON(map[string]any{"type": "subscribe", "channel": room.ID})
	readFrameMatching(t, wsAlice, 3*time.Second, func(f map[string]any) bool { return f["type"] == "history" })

	// Cora sets the only stop.
	if _, _, _, err := st.SetRoomStopByUser(ctx, room.ID, cora.ID, true, false); err != nil {
		t.Fatal(err)
	}
	// Remove Cora from server and run sweep.
	if _, err := pool.Exec(ctx, `DELETE FROM server_members WHERE server_id = $1 AND user_id = $2`, sv.ID, cora.ID); err != nil {
		t.Fatal(err)
	}
	gateway.ExpireWorkingRoomsOnce(ctx, st, hub, time.Now().UTC())

	// Bug 2: room.updated frame MUST include "stops": [] (not omitted, not null).
	upd := readFrameMatching(t, wsAlice, 3*time.Second, func(f map[string]any) bool {
		return f["type"] == "room.updated" && f["channel"] == room.ID
	})
	rawStops, hasStops := upd["stops"]
	if !hasStops || rawStops == nil {
		t.Fatalf("room.updated frame missing stops=[]; got %+v", upd)
	}
	stopsSlice, ok := rawStops.([]any)
	if !ok || len(stopsSlice) != 0 {
		t.Fatalf("room.updated stops = %#v, want []", rawStops)
	}

	// Bug 1: Simulate server restart via ReconcileRoomStops -> must NOT write Alice's name in!
	if err := st.ReconcileRoomStops(ctx); err != nil {
		t.Fatal(err)
	}
	afterRestart, err := st.GetRoom(ctx, room.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !afterRestart.WorkingPaused {
		t.Fatalf("after restart workingPaused=false, want true")
	}
	if len(afterRestart.Stops) != 0 {
		t.Fatalf("after restart ReconcileRoomStops invented stop(s): %+v", afterRestart.Stops)
	}
	// Admin Bob MUST be able to lift the orphaned stop after restart.
	req, _ := http.NewRequest("PATCH", ts.URL+"/api/rooms/"+room.ID+"/work", strings.NewReader(`{"workingPaused":false}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", ts.URL)
	req.AddCookie(&http.Cookie{Name: "chattermax_session", Value: adminSess})
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("admin lifting orphaned stop after restart = %d, want 200", resp.StatusCode)
	}
	_ = websocket.CloseNormalClosure
}
