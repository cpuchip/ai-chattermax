package main

import (
	"bytes"
	"context"
	"encoding/json"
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
	"github.com/cpuchip/ai-chattermax/internal/httpapi"
	"github.com/cpuchip/ai-chattermax/internal/store"
	"github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5/pgxpool"
)

type accessTestEnv struct {
	pool    *pgxpool.Pool
	st      *store.Store
	hub     *gateway.Hub
	gw      *gateway.Handler
	srv     *httptest.Server
	wsBase  string
	httpCli *http.Client
}

func setupAccessTestEnv(t *testing.T) *accessTestEnv {
	t.Helper()
	dsn := os.Getenv("CHATTERMAX_TEST_DSN")
	if dsn == "" {
		t.Skip("set CHATTERMAX_TEST_DSN to run persona access integration tests")
	}
	ctx := context.Background()
	pool, err := db.Open(ctx, dsn)
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(pool.Close)

	conn, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire conn: %v", err)
	}
	if _, err := conn.Exec(ctx, `SELECT pg_advisory_lock(7384001)`); err != nil {
		conn.Release()
		t.Fatalf("advisory lock: %v", err)
	}
	err = db.Migrate(ctx, pool, static.Migrations)
	_, _ = conn.Exec(ctx, `SELECT pg_advisory_unlock(7384001)`)
	conn.Release()
	if err != nil {
		t.Fatalf("migrate: %v", err)
	}

	st := store.New(pool)
	authSvc := auth.NewService(st, auth.NewAuthenticator("dev", ""), "", false)
	dndCli := dnd.New("", "")
	api := httpapi.New(st, "dev", dndCli)
	hub := gateway.NewHub()
	api.SetAccessSyncer(hub)
	gw := gateway.NewHandler(hub, st, authSvc.UserFromRequest, dndCli)

	protected := http.NewServeMux()
	api.Register(protected)
	protected.HandleFunc("GET /api/me", authSvc.MeHandler)

	root := http.NewServeMux()
	root.HandleFunc("GET /api/persona/rooms", api.PersonaRoomsHandler)
	root.HandleFunc("GET /api/persona/messages/{num}", api.PersonaMessageByNumHandler)
	root.HandleFunc("POST /api/auth/login", authSvc.LoginHandler)
	root.Handle("GET /gateway", gw)
	root.Handle("/api/", authSvc.Required(protected))

	srv := httptest.NewServer(root)
	t.Cleanup(srv.Close)

	return &accessTestEnv{
		pool:    pool,
		st:      st,
		hub:     hub,
		gw:      gw,
		srv:     srv,
		wsBase:  "ws" + strings.TrimPrefix(srv.URL, "http"),
		httpCli: srv.Client(),
	}
}

func (e *accessTestEnv) sessionCookie(t *testing.T, userID string) *http.Cookie {
	t.Helper()
	tok, err := e.st.CreateSession(context.Background(), userID)
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	return &http.Cookie{Name: "chattermax_session", Value: tok}
}

func (e *accessTestEnv) doJSON(t *testing.T, method, path string, cookie *http.Cookie, body any) *http.Response {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			t.Fatalf("encode body: %v", err)
		}
	}
	req, err := http.NewRequest(method, e.srv.URL+path, &buf)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	if cookie != nil {
		req.AddCookie(cookie)
	}
	resp, err := e.httpCli.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	return resp
}

type frameStream struct {
	conn   *websocket.Conn
	frames chan []byte
	closed chan struct{}
}

func startFrameStream(t *testing.T, c *websocket.Conn) *frameStream {
	t.Helper()
	fs := &frameStream{
		conn:   c,
		frames: make(chan []byte, 64),
		closed: make(chan struct{}),
	}
	go func() {
		defer close(fs.closed)
		for {
			_, raw, err := c.ReadMessage()
			if err != nil {
				return
			}
			cp := make([]byte, len(raw))
			copy(cp, raw)
			fs.frames <- cp
		}
	}()
	return fs
}

func (e *accessTestEnv) dialPersona(t *testing.T, key string) *frameStream {
	t.Helper()
	c, _, err := websocket.DefaultDialer.Dial(e.wsBase+"/gateway?key="+key, nil)
	if err != nil {
		t.Fatalf("dial persona: %v", err)
	}
	t.Cleanup(func() { _ = c.Close() })
	fs := startFrameStream(t, c)
	fs.waitFrameType(t, "ready", 2*time.Second)
	return fs
}

func (e *accessTestEnv) dialHuman(t *testing.T, cookie *http.Cookie) *frameStream {
	t.Helper()
	hdr := http.Header{}
	hdr.Set("Cookie", cookie.String())
	c, _, err := websocket.DefaultDialer.Dial(e.wsBase+"/gateway", hdr)
	if err != nil {
		t.Fatalf("dial human: %v", err)
	}
	t.Cleanup(func() { _ = c.Close() })
	fs := startFrameStream(t, c)
	fs.waitFrameType(t, "ready", 2*time.Second)
	return fs
}

func (fs *frameStream) writeJSON(t *testing.T, v any) {
	t.Helper()
	if err := fs.conn.WriteJSON(v); err != nil {
		t.Fatalf("write json: %v", err)
	}
}

func (fs *frameStream) subscribe(t *testing.T, channels ...string) {
	t.Helper()
	fs.writeJSON(t, map[string]any{"type": "subscribe", "channels": channels})
	for range channels {
		fs.waitFrameType(t, "history", 2*time.Second)
	}
}

func (fs *frameStream) waitFrameType(t *testing.T, want string, timeout time.Duration) map[string]any {
	t.Helper()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	for {
		select {
		case raw := <-fs.frames:
			var m map[string]any
			if json.Unmarshal(raw, &m) == nil && m["type"] == want {
				return m
			}
		case <-fs.closed:
			t.Fatalf("connection closed while waiting for %q frame", want)
		case <-timer.C:
			t.Fatalf("timed out waiting for %q frame", want)
		}
	}
}

func (fs *frameStream) waitMessageBody(t *testing.T, roomID, wantBody string, timeout time.Duration) {
	t.Helper()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	for {
		select {
		case raw := <-fs.frames:
			var f struct {
				Type    string `json:"type"`
				Channel string `json:"channel"`
				Message struct {
					Body string `json:"body"`
				} `json:"message"`
			}
			if json.Unmarshal(raw, &f) == nil && f.Type == "message" && f.Channel == roomID && f.Message.Body == wantBody {
				return
			}
		case <-fs.closed:
			t.Fatalf("connection closed while waiting for message %q in room %s", wantBody, roomID)
		case <-timer.C:
			t.Fatalf("timed out waiting for message %q in room %s", wantBody, roomID)
		}
	}
}

func (fs *frameStream) assertClosedSoon(t *testing.T, timeout time.Duration) {
	t.Helper()
	select {
	case <-fs.closed:
		return
	case <-time.After(timeout):
		t.Fatalf("expected connection to close within %v, still open", timeout)
	}
}

func (fs *frameStream) assertNoMessageBody(t *testing.T, roomID, forbiddenBody string, dur time.Duration) {
	t.Helper()
	timer := time.NewTimer(dur)
	defer timer.Stop()
	for {
		select {
		case raw := <-fs.frames:
			var f struct {
				Type    string `json:"type"`
				Channel string `json:"channel"`
				Message struct {
					Body string `json:"body"`
				} `json:"message"`
			}
			if json.Unmarshal(raw, &f) == nil && f.Type == "message" && f.Channel == roomID && f.Message.Body == forbiddenBody {
				t.Fatalf("received unexpected message %q on channel %s", forbiddenBody, roomID)
			}
		case <-fs.closed:
			return
		case <-timer.C:
			return
		}
	}
}

func TestPersonaAccessSyncOnOpenConnections(t *testing.T) {
	env := setupAccessTestEnv(t)
	ctx := context.Background()
	uniq := func(s string) string { return fmt.Sprintf("%s-%d", s, time.Now().UnixNano()) }

	owner, err := env.st.UpsertUserBySubject(ctx, uniq("dev:owner"), "Owner", "", "")
	if err != nil {
		t.Fatalf("owner: %v", err)
	}
	ownerCookie := env.sessionCookie(t, owner.ID)
	sv, err := env.st.CreateServer(ctx, uniq("sv"), "Test Server", owner.ID)
	if err != nil {
		t.Fatalf("server: %v", err)
	}
	r1, err := env.st.CreateRoom(ctx, sv.ID, "room-one", "room-one", "public", "", owner.ID)
	if err != nil {
		t.Fatalf("r1: %v", err)
	}
	r2, err := env.st.CreateRoom(ctx, sv.ID, "room-two", "room-two", "public", "", owner.ID)
	if err != nil {
		t.Fatalf("r2: %v", err)
	}

	pA, err := env.st.CreatePersona(ctx, sv.ID, owner.ID, "agent-a", "Agent A", "", "")
	if err != nil {
		t.Fatalf("pA: %v", err)
	}
	pB, err := env.st.CreatePersona(ctx, sv.ID, owner.ID, "agent-b", "Agent B", "", "")
	if err != nil {
		t.Fatalf("pB: %v", err)
	}
	_ = env.st.GrantPersonaRoom(ctx, pA.ID, r1.ID, owner.ID)
	_ = env.st.GrantPersonaRoom(ctx, pA.ID, r2.ID, owner.ID)
	_ = env.st.GrantPersonaRoom(ctx, pB.ID, r1.ID, owner.ID)

	t.Run("key_removal_closes_only_that_key_socket", func(t *testing.T) {
		k1, err := env.st.MintPersonaKey(ctx, pA.ID, "k1")
		if err != nil {
			t.Fatalf("mint k1: %v", err)
		}
		k2, err := env.st.MintPersonaKey(ctx, pA.ID, "k2")
		if err != nil {
			t.Fatalf("mint k2: %v", err)
		}
		kB, err := env.st.MintPersonaKey(ctx, pB.ID, "kb")
		if err != nil {
			t.Fatalf("mint kB: %v", err)
		}
		keys, err := env.st.ListPersonaKeys(ctx, pA.ID)
		if err != nil {
			t.Fatalf("list keys: %v", err)
		}
		var k1ID string
		for _, k := range keys {
			if k.Label == "k1" {
				k1ID = k.ID
			}
		}
		if k1ID == "" {
			t.Fatal("missing k1 id")
		}

		wsK1 := env.dialPersona(t, k1)
		wsK2 := env.dialPersona(t, k2)
		wsB := env.dialPersona(t, kB)
		wsHuman := env.dialHuman(t, ownerCookie)
		wsK1.subscribe(t, r1.ID)
		wsK2.subscribe(t, r1.ID)
		wsB.subscribe(t, r1.ID)
		wsHuman.subscribe(t, r1.ID)

		resp := env.doJSON(t, http.MethodDelete, fmt.Sprintf("/api/personas/%s/keys/%s", pA.ID, k1ID), ownerCookie, nil)
		resp.Body.Close()
		if resp.StatusCode != http.StatusNoContent {
			t.Fatalf("delete key status = %d, want 204", resp.StatusCode)
		}

		// Revoked key socket closes promptly and cannot write.
		wsK1.assertClosedSoon(t, 1500*time.Millisecond)
		_ = wsK1.conn.WriteJSON(map[string]any{"type": "message", "channel": r1.ID, "body": "after-key-remove"})
		time.Sleep(150 * time.Millisecond)
		msgs, _ := env.st.ListRoomMessages(ctx, r1.ID, 20)
		for _, m := range msgs {
			if m.Body == "after-key-remove" {
				t.Fatal("removed key socket was still able to write a message")
			}
		}

		// Unaffected key, other persona, and human stay live.
		wsHuman.writeJSON(t, map[string]any{"type": "message", "channel": r1.ID, "body": "still-live-after-key"})
		wsK2.waitMessageBody(t, r1.ID, "still-live-after-key", 2*time.Second)
		wsB.waitMessageBody(t, r1.ID, "still-live-after-key", 2*time.Second)
		wsK2.writeJSON(t, map[string]any{"type": "message", "channel": r1.ID, "body": "k2-still-writes"})
		wsHuman.waitMessageBody(t, r1.ID, "k2-still-writes", 2*time.Second)
	})

	t.Run("channel_ungrant_stops_read_and_write_on_that_channel_only", func(t *testing.T) {
		kA, _ := env.st.MintPersonaKey(ctx, pA.ID, "ch-a")
		kB, _ := env.st.MintPersonaKey(ctx, pB.ID, "ch-b")
		wsA := env.dialPersona(t, kA)
		wsB := env.dialPersona(t, kB)
		wsHuman := env.dialHuman(t, ownerCookie)
		wsA.subscribe(t, r1.ID, r2.ID)
		wsB.subscribe(t, r1.ID)
		wsHuman.subscribe(t, r1.ID, r2.ID)

		resp := env.doJSON(t, http.MethodDelete, fmt.Sprintf("/api/personas/%s/grants/%s", pA.ID, r1.ID), ownerCookie, nil)
		resp.Body.Close()
		if resp.StatusCode != http.StatusNoContent {
			t.Fatalf("delete grant status = %d, want 204", resp.StatusCode)
		}

		// Room 1 message reaches B, NOT A.
		wsHuman.writeJSON(t, map[string]any{"type": "message", "channel": r1.ID, "body": "r1-after-ungrant"})
		wsB.waitMessageBody(t, r1.ID, "r1-after-ungrant", 2*time.Second)
		wsA.assertNoMessageBody(t, r1.ID, "r1-after-ungrant", 300*time.Millisecond)

		// A cannot write to r1 or re-subscribe to r1, but CAN still read and write on r2.
		_ = wsA.conn.WriteJSON(map[string]any{"type": "subscribe", "channels": []string{r1.ID}})
		_ = wsA.conn.WriteJSON(map[string]any{"type": "message", "channel": r1.ID, "body": "a-write-r1-denied"})
		time.Sleep(150 * time.Millisecond)
		wsHuman.writeJSON(t, map[string]any{"type": "message", "channel": r1.ID, "body": "r1-after-resub-attempt"})
		wsB.waitMessageBody(t, r1.ID, "r1-after-resub-attempt", 2*time.Second)
		wsA.assertNoMessageBody(t, r1.ID, "r1-after-resub-attempt", 250*time.Millisecond)
		msgs, _ := env.st.ListRoomMessages(ctx, r1.ID, 20)
		for _, m := range msgs {
			if m.Body == "a-write-r1-denied" {
				t.Fatal("persona wrote to channel after grant removal")
			}
		}

		wsHuman.writeJSON(t, map[string]any{"type": "message", "channel": r2.ID, "body": "r2-still-works"})
		wsA.waitMessageBody(t, r2.ID, "r2-still-works", 2*time.Second)
		wsA.writeJSON(t, map[string]any{"type": "message", "channel": r2.ID, "body": "a-still-writes-r2"})
		wsHuman.waitMessageBody(t, r2.ID, "a-still-writes-r2", 2*time.Second)
	})

	t.Run("persona_removal_closes_all_its_sockets_only", func(t *testing.T) {
		pDel, err := env.st.CreatePersona(ctx, sv.ID, owner.ID, "agent-del", "Agent Del", "", "")
		if err != nil {
			t.Fatalf("pDel: %v", err)
		}
		_ = env.st.GrantPersonaRoom(ctx, pDel.ID, r1.ID, owner.ID)
		kD1, _ := env.st.MintPersonaKey(ctx, pDel.ID, "d1")
		kD2, _ := env.st.MintPersonaKey(ctx, pDel.ID, "d2")
		kB, _ := env.st.MintPersonaKey(ctx, pB.ID, "b-stay")

		wsD1 := env.dialPersona(t, kD1)
		wsD2 := env.dialPersona(t, kD2)
		wsB := env.dialPersona(t, kB)
		wsHuman := env.dialHuman(t, ownerCookie)
		wsD1.subscribe(t, r1.ID)
		wsD2.subscribe(t, r1.ID)
		wsB.subscribe(t, r1.ID)
		wsHuman.subscribe(t, r1.ID)

		resp := env.doJSON(t, http.MethodDelete, fmt.Sprintf("/api/personas/%s", pDel.ID), ownerCookie, nil)
		resp.Body.Close()
		if resp.StatusCode != http.StatusNoContent {
			t.Fatalf("delete persona status = %d, want 204", resp.StatusCode)
		}

		wsD1.assertClosedSoon(t, 1500*time.Millisecond)
		wsD2.assertClosedSoon(t, 1500*time.Millisecond)
		_ = wsD1.conn.WriteJSON(map[string]any{"type": "message", "channel": r1.ID, "body": "after-persona-delete"})
		time.Sleep(150 * time.Millisecond)
		msgs, _ := env.st.ListRoomMessages(ctx, r1.ID, 20)
		for _, m := range msgs {
			if m.Body == "after-persona-delete" {
				t.Fatal("removed persona socket wrote after deletion")
			}
		}

		wsHuman.writeJSON(t, map[string]any{"type": "message", "channel": r1.ID, "body": "others-unaffected"})
		wsB.waitMessageBody(t, r1.ID, "others-unaffected", 2*time.Second)
	})

	t.Run("grant_requires_caller_room_access", func(t *testing.T) {
		member, err := env.st.UpsertUserBySubject(ctx, uniq("dev:member"), "Member", "", "")
		if err != nil {
			t.Fatalf("member: %v", err)
		}
		if err := env.st.AddServerMember(ctx, sv.ID, member.ID, "member"); err != nil {
			t.Fatalf("add member: %v", err)
		}
		memberCookie := env.sessionCookie(t, member.ID)

		privRoom, err := env.st.CreateRoom(ctx, sv.ID, "priv-room", "priv-room", "private", "", owner.ID)
		if err != nil {
			t.Fatalf("priv room: %v", err)
		}
		_ = env.st.AddRoomMember(ctx, privRoom.ID, owner.ID, "moderator")

		pM, err := env.st.CreatePersona(ctx, sv.ID, member.ID, "member-agent", "Member Agent", "", "")
		if err != nil {
			t.Fatalf("member persona: %v", err)
		}

		// Member cannot see privRoom -> grant must be refused (403).
		respPriv := env.doJSON(t, http.MethodPost, fmt.Sprintf("/api/personas/%s/grants", pM.ID), memberCookie, map[string]string{"roomId": privRoom.ID})
		respPriv.Body.Close()
		if respPriv.StatusCode != http.StatusForbidden {
			t.Fatalf("grant on inaccessible private room = %d, want 403", respPriv.StatusCode)
		}

		// Member CAN see public r1 -> grant succeeds (200).
		respPub := env.doJSON(t, http.MethodPost, fmt.Sprintf("/api/personas/%s/grants", pM.ID), memberCookie, map[string]string{"roomId": r1.ID})
		respPub.Body.Close()
		if respPub.StatusCode != http.StatusOK {
			t.Fatalf("grant on accessible public room = %d, want 200", respPub.StatusCode)
		}

		// Even after being added to privRoom, a plain member cannot grant a persona
		// into a locked room (403); only a server owner or admin in that room may (200).
		_ = env.st.AddRoomMember(ctx, privRoom.ID, member.ID, "member")
		respPrivDenied := env.doJSON(t, http.MethodPost, fmt.Sprintf("/api/personas/%s/grants", pM.ID), memberCookie, map[string]string{"roomId": privRoom.ID})
		respPrivDenied.Body.Close()
		if respPrivDenied.StatusCode != http.StatusForbidden {
			t.Fatalf("plain member grant on private room = %d, want 403", respPrivDenied.StatusCode)
		}
		respPrivOK := env.doJSON(t, http.MethodPost, fmt.Sprintf("/api/personas/%s/grants", pM.ID), ownerCookie, map[string]string{"roomId": privRoom.ID})
		respPrivOK.Body.Close()
		if respPrivOK.StatusCode != http.StatusOK {
			t.Fatalf("owner in private room grant = %d, want 200", respPrivOK.StatusCode)
		}
	})
}
