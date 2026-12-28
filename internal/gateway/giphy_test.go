package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/cpuchip/ai-chattermax/internal/db"
	"github.com/cpuchip/ai-chattermax/internal/giphy"
	"github.com/cpuchip/ai-chattermax/internal/store"
)

func TestGatewayGIFMessages(t *testing.T) {
	dsn := os.Getenv("CHATTERMAX_TEST_DSN")
	if dsn == "" {
		t.Skip("set CHATTERMAX_TEST_DSN to run gateway GIF integration tests")
	}
	ctx := context.Background()
	pool, err := db.Open(ctx, dsn)
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer pool.Close()

	files, _ := filepath.Glob("../../migrations/*.sql")
	sort.Strings(files)
	conn, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire conn: %v", err)
	}
	if _, err := conn.Exec(ctx, `SELECT pg_advisory_lock(7384630)`); err != nil {
		conn.Release()
		t.Fatalf("advisory lock: %v", err)
	}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			_, _ = conn.Exec(ctx, `SELECT pg_advisory_unlock(7384630)`)
			conn.Release()
			t.Fatalf("read %s: %v", f, err)
		}
		if _, err := conn.Exec(ctx, string(b)); err != nil {
			_, _ = conn.Exec(ctx, `SELECT pg_advisory_unlock(7384630)`)
			conn.Release()
			t.Fatalf("apply %s: %v", f, err)
		}
	}
	_, _ = conn.Exec(ctx, `SELECT pg_advisory_unlock(7384630)`)
	conn.Release()

	st := store.New(pool)
	uniq := func(p string) string { return fmt.Sprintf("%s-%d", p, time.Now().UnixNano()) }

	owner, err := st.UpsertUserBySubject(ctx, uniq("dev:gwgif-owner"), "Alice", "", "")
	if err != nil {
		t.Fatalf("owner: %v", err)
	}
	peer, err := st.UpsertUserBySubject(ctx, uniq("dev:gwgif-peer"), "Bob", "", "")
	if err != nil {
		t.Fatalf("peer: %v", err)
	}
	sv, err := st.CreateServer(ctx, uniq("srv-gwgif"), "GIF Server", owner.ID)
	if err != nil {
		t.Fatalf("server: %v", err)
	}
	if err := st.AddServerMember(ctx, sv.ID, peer.ID, "member"); err != nil {
		t.Fatalf("add peer: %v", err)
	}
	room, err := st.CreateRoom(ctx, sv.ID, "general", "general", "public", "", owner.ID)
	if err != nil {
		t.Fatalf("room: %v", err)
	}
	dm, err := st.OpenDMWithUser(ctx, sv.ID, owner.ID, peer.ID)
	if err != nil {
		t.Fatalf("dm: %v", err)
	}

	hub := NewHub()
	h := NewHandler(hub, st, nil, nil)
	client := &Client{
		hub:  hub,
		send: make(chan []byte, 32),
		who:  Participant{ID: owner.ID, Name: owner.DisplayName, Kind: "human"},
		subs: make(map[string]bool),
	}
	hub.register(client)
	hub.subscribe(client, room.ID)
	hub.subscribe(client, dm.ID)

	drain := func() []map[string]any {
		var out []map[string]any
		for {
			select {
			case raw := <-client.send:
				var m map[string]any
				if err := json.Unmarshal(raw, &m); err == nil {
					out = append(out, m)
				}
			default:
				return out
			}
		}
	}

	// 1. Valid GIF-only message (empty body) persists, echoes back to sender,
	//    strips control/bidi chars, caps title to 100 runes, and stores no URL.
	longTitle := "wave\n\u202e" + strings.Repeat("a", 130)
	h.handleMessage(client, clientFrame{
		Type:    "message",
		Channel: room.ID,
		Body:    "",
		Gifs: []giphy.GIF{
			{Provider: "giphy", ExternalID: "abc_123-XYZ", Title: longTitle},
		},
	}, &owner, nil)

	frames := drain()
	if len(frames) != 1 || frames[0]["type"] != "message" {
		t.Fatalf("expected 1 echoed message frame for GIF-only send, got %#v", frames)
	}
	msgs, err := st.ListRoomMessages(ctx, room.ID, 20)
	if err != nil {
		t.Fatalf("list room messages: %v", err)
	}
	if len(msgs) != 1 {
		t.Fatalf("expected 1 stored message, got %d", len(msgs))
	}
	if len(msgs[0].Attachments) != 1 {
		t.Fatalf("expected 1 GIF attachment on stored message, got %d", len(msgs[0].Attachments))
	}
	att := msgs[0].Attachments[0]
	if att.Kind != "gif" || att.Provider != "giphy" || att.ExternalID != "abc_123-XYZ" {
		t.Fatalf("unexpected GIF attachment fields: %#v", att)
	}
	if att.URL != "" || att.ThumbURL != "" {
		t.Fatalf("GIF attachment must never store/expose a media URL: %#v", att)
	}
	if strings.ContainsRune(att.Title, '\n') || strings.ContainsRune(att.Title, '\u202e') {
		t.Fatalf("GIF title must strip control/bidi chars: %q", att.Title)
	}
	if utf8.RuneCountInString(att.Title) > giphy.MaxTitleRunes {
		t.Fatalf("GIF title exceeded %d runes: %d", giphy.MaxTitleRunes, utf8.RuneCountInString(att.Title))
	}

	// Verify DB row itself has empty storage_key / thumb_key and no URL anywhere.
	var storageKey, thumbKey string
	if err := pool.QueryRow(ctx, `SELECT storage_key, thumb_key FROM message_attachments WHERE id = $1`, att.ID).Scan(&storageKey, &thumbKey); err != nil {
		t.Fatalf("check raw row: %v", err)
	}
	if storageKey != "" || thumbKey != "" {
		t.Fatalf("GIF row must not store keys: storage=%q thumb=%q", storageKey, thumbKey)
	}

	// 2. Invalid provider or bad id with empty body must NOT persist an empty message
	//    and must send an error frame back.
	h.handleMessage(client, clientFrame{
		Type:    "message",
		Channel: room.ID,
		Body:    "",
		Gifs: []giphy.GIF{
			{Provider: "tenor", ExternalID: "good1", Title: "nope"},
			{Provider: "giphy", ExternalID: "https://evil.example/x.gif", Title: "url"},
		},
	}, &owner, nil)
	frames = drain()
	if len(frames) != 1 || frames[0]["type"] != "error" {
		t.Fatalf("expected error frame for invalid GIF-only send, got %#v", frames)
	}
	msgs, _ = st.ListRoomMessages(ctx, room.ID, 20)
	if len(msgs) != 1 {
		t.Fatalf("invalid GIF-only send must not persist a message; got %d", len(msgs))
	}

	// 3. DM strips GIFs just like uploaded attachments.
	h.handleMessage(client, clientFrame{
		Type:    "message",
		Channel: dm.ID,
		Body:    "",
		Gifs: []giphy.GIF{
			{Provider: "giphy", ExternalID: "dmGif1", Title: "hi"},
		},
	}, &owner, nil)
	frames = drain()
	if len(frames) != 0 {
		t.Fatalf("DM GIF-only send should be ignored, got %#v", frames)
	}

	// 4. More than 4 GIFs in one message must be refused with a plain error sentence (never silently dropped).
	many := make([]giphy.GIF, 5)
	for i := range many {
		many[i] = giphy.GIF{Provider: "giphy", ExternalID: fmt.Sprintf("cap_%d", i), Title: "x"}
	}
	h.handleMessage(client, clientFrame{
		Type:    "message",
		Channel: room.ID,
		Body:    "lots",
		Gifs:    many,
	}, &owner, nil)
	frames = drain()
	if len(frames) != 1 || frames[0]["type"] != "error" || !strings.Contains(fmt.Sprint(frames[0]["message"]), "at most 4") {
		t.Fatalf("expected error frame refusing 5 GIFs, got %#v", frames)
	}
	msgs, _ = st.ListRoomMessages(ctx, room.ID, 20)
	if len(msgs) != 1 {
		t.Fatalf("expected 5-GIF message to be refused without persisting; got %d messages", len(msgs))
	}

	// 5. Empty message with forged/broken attachment IDs must NOT persist or broadcast.
	h.handleMessage(client, clientFrame{
		Type:          "message",
		Channel:       room.ID,
		Body:          "",
		AttachmentIDs: []string{"11111111-1111-1111-1111-111111111111", "nonsense"},
	}, &owner, nil)
	frames = drain()
	if len(frames) != 1 || frames[0]["type"] != "error" {
		t.Fatalf("expected error frame for forged attachment IDs, got %#v", frames)
	}
	msgs, _ = st.ListRoomMessages(ctx, room.ID, 20)
	if len(msgs) != 1 {
		t.Fatalf("forged attachment IDs must not persist an empty message; got %d messages", len(msgs))
	}

	// 6. Non-empty body with ONE valid GIF and ONE invalid GIF must be refused completely.
	h.handleMessage(client, clientFrame{
		Type:    "message",
		Channel: room.ID,
		Body:    "mixed",
		Gifs: []giphy.GIF{
			{Provider: "giphy", ExternalID: "goodMix1", Title: "ok"},
			{Provider: "tenor", ExternalID: "badMix2", Title: "no"},
		},
	}, &owner, nil)
	frames = drain()
	if len(frames) != 1 || frames[0]["type"] != "error" {
		t.Fatalf("expected error frame when any GIF is invalid, got %#v", frames)
	}
	msgs, _ = st.ListRoomMessages(ctx, room.ID, 20)
	if len(msgs) != 1 {
		t.Fatalf("invalid GIF must refuse entire message; got %d messages", len(msgs))
	}
}
