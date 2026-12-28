package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	static "github.com/cpuchip/ai-chattermax"
	"github.com/cpuchip/ai-chattermax/internal/auth"
	"github.com/cpuchip/ai-chattermax/internal/db"
	"github.com/cpuchip/ai-chattermax/internal/dnd"
	"github.com/cpuchip/ai-chattermax/internal/gateway"
	"github.com/cpuchip/ai-chattermax/internal/store"
)

func TestDeletedThreadReplyBroadcastsLiveThreadCount(t *testing.T) {
	dsn := os.Getenv("CHATTERMAX_TEST_DSN")
	if dsn == "" {
		t.Skip("CHATTERMAX_TEST_DSN not set")
	}
	ctx := context.Background()
	pool, err := db.Open(ctx, dsn)
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer pool.Close()
	if err := db.Migrate(ctx, pool, static.Migrations); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	st := store.New(pool)
	tag := fmt.Sprintf("%d", time.Now().UnixNano())

	alice, err := st.UpsertUserBySubject(ctx, "tdel-a-"+tag, "Alice", "", "")
	if err != nil {
		t.Fatal(err)
	}
	bob, err := st.UpsertUserBySubject(ctx, "tdel-b-"+tag, "Bob", "", "")
	if err != nil {
		t.Fatal(err)
	}
	sv, err := st.CreateServer(ctx, "tdel-sv-"+tag, "Thread Delete", alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.AddServerMember(ctx, sv.ID, bob.ID, "member"); err != nil {
		t.Fatal(err)
	}
	room, err := st.CreateRoom(ctx, sv.ID, "ops-"+tag, "ops", "public", "", alice.ID)
	if err != nil {
		t.Fatal(err)
	}

	root, err := st.InsertRoomUserMessage(ctx, room.ID, alice.ID, "Root topic")
	if err != nil {
		t.Fatal(err)
	}
	rep1, err := st.InsertRoomUserMessageInThread(ctx, room.ID, alice.ID, "Reply one", nil, &root.ID)
	if err != nil {
		t.Fatal(err)
	}
	rep2, err := st.InsertRoomUserMessageInThread(ctx, room.ID, bob.ID, "Reply two", nil, &root.ID)
	if err != nil {
		t.Fatal(err)
	}

	aliceTok, err := st.CreateSession(ctx, alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	bobTok, err := st.CreateSession(ctx, bob.ID)
	if err != nil {
		t.Fatal(err)
	}

	authSvc := auth.NewService(st, auth.NewAuthenticator("dev", ""), "", false)
	hub := gateway.NewHub()
	api := New(st, "dev", dnd.New("", ""))
	api.SetMessageActionBroadcaster(hub)
	gw := gateway.NewHandler(hub, st, authSvc.UserFromRequest, dnd.New("", ""))

	protected := http.NewServeMux()
	api.Register(protected)
	rootMux := http.NewServeMux()
	rootMux.Handle("GET /gateway", gw)
	rootMux.Handle("/api/", authSvc.Required(protected))

	srv := httptest.NewServer(rootMux)
	defer srv.Close()

	// Bob connects and subscribes to room WITHOUT opening the thread.
	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/gateway"
	hdr := http.Header{}
	hdr.Set("Cookie", "chattermax_session="+bobTok)
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, hdr)
	if err != nil {
		t.Fatalf("ws dial: %v", err)
	}
	defer conn.Close()
	if err := conn.WriteJSON(map[string]any{"type": "subscribe", "channel": room.ID, "threaded": true}); err != nil {
		t.Fatal(err)
	}

	waitDeleted := func(wantID string) map[string]any {
		t.Helper()
		_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
		for {
			_, raw, err := conn.ReadMessage()
			if err != nil {
				t.Fatalf("read ws waiting for delete %s: %v", wantID, err)
			}
			var f map[string]any
			if json.Unmarshal(raw, &f) == nil && f["type"] == "message.deleted" && f["messageId"] == wantID {
				return f
			}
		}
	}

	doDelete := func(tok, msgID string) {
		t.Helper()
		req, _ := http.NewRequest("DELETE", srv.URL+"/api/rooms/"+room.ID+"/messages/"+msgID, nil)
		req.AddCookie(&http.Cookie{Name: "chattermax_session", Value: tok})
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("delete %s: %v", msgID, err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("delete %s: status %d", msgID, resp.StatusCode)
		}
	}

	// Delete rep1 -> Bob's socket receives message.deleted with threadRootId=root.ID and thread.count=1!
	doDelete(aliceTok, rep1.ID)
	f1 := waitDeleted(rep1.ID)
	if f1["threadRootId"] != root.ID {
		t.Fatalf("first delete missing threadRootId: %+v", f1)
	}
	th1, _ := f1["thread"].(map[string]any)
	if th1 == nil || int(th1["count"].(float64)) != 1 || th1["lastSender"] != "Bob" {
		t.Fatalf("first delete thread summary wrong: %+v", f1)
	}

	// Delete rep2 -> Bob's socket receives message.deleted with threadRootId=root.ID and thread: null!
	doDelete(bobTok, rep2.ID)
	f2 := waitDeleted(rep2.ID)
	if f2["threadRootId"] != root.ID {
		t.Fatalf("second delete missing threadRootId: %+v", f2)
	}
	th2, hasThread := f2["thread"]
	if !hasThread || th2 != nil {
		t.Fatalf("second delete should send explicit thread:null when 0 live replies remain, got hasThread=%v thread=%#v", hasThread, th2)
	}
}
