package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"testing"
	"time"

	static "github.com/cpuchip/ai-chattermax"
	"github.com/cpuchip/ai-chattermax/internal/db"
	"github.com/cpuchip/ai-chattermax/internal/store"
)

func TestHandleReactionCustomEmojiValidation(t *testing.T) {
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

	alice, err := st.UpsertUserBySubject(ctx, "gwr-a-"+tag, "Alice", "", "")
	if err != nil {
		t.Fatalf("alice: %v", err)
	}
	bob, err := st.UpsertUserBySubject(ctx, "gwr-b-"+tag, "Bob", "", "")
	if err != nil {
		t.Fatalf("bob: %v", err)
	}
	s1, err := st.CreateServer(ctx, "gwr-s1-"+tag, "Server One", alice.ID)
	if err != nil {
		t.Fatalf("s1: %v", err)
	}
	if err := st.AddServerMember(ctx, s1.ID, bob.ID, "member"); err != nil {
		t.Fatalf("add bob to s1: %v", err)
	}
	s2, err := st.CreateServer(ctx, "gwr-s2-"+tag, "Server Two", alice.ID)
	if err != nil {
		t.Fatalf("s2: %v", err)
	}
	r1, err := st.CreateRoom(ctx, s1.ID, "general", "General", "public", "", alice.ID)
	if err != nil {
		t.Fatalf("r1: %v", err)
	}
	r2, err := st.CreateRoom(ctx, s2.ID, "other", "Other", "public", "", alice.ID)
	if err != nil {
		t.Fatalf("r2: %v", err)
	}
	dm, err := st.OpenDMWithUser(ctx, s1.ID, alice.ID, bob.ID)
	if err != nil {
		t.Fatalf("dm: %v", err)
	}
	msg1, err := st.InsertRoomUserMessage(ctx, r1.ID, alice.ID, "hello")
	if err != nil {
		t.Fatalf("msg1: %v", err)
	}
	msg2, err := st.InsertRoomUserMessage(ctx, r2.ID, alice.ID, "other")
	if err != nil {
		t.Fatalf("msg2: %v", err)
	}
	dmMsg, err := st.InsertDMUserMessage(ctx, dm.ID, alice.ID, "hi")
	if err != nil {
		t.Fatalf("dmMsg: %v", err)
	}

	ce, err := st.InsertCustomEmoji(ctx, store.CustomEmojiInsertInput{
		ServerID: s1.ID, Name: "yay-fox", MIME: "image/png", SizeBytes: 400,
		Width: 64, Height: 64, StorageKey: "custom-emoji/gw1.png", CreatedBy: alice.ID,
	}, store.CustomEmojiLimits{MaxPerServer: 10})
	if err != nil {
		t.Fatalf("insert custom emoji: %v", err)
	}

	hub := NewHub()
	h := NewHandler(hub, st, func(*http.Request) (store.User, bool) { return alice, true }, nil)
	c := &Client{
		send: make(chan []byte, 16),
		who:  Participant{ID: alice.ID, Name: "Alice", Kind: "human"},
		subs: make(map[string]bool),
	}
	hub.subscribe(c, r1.ID)
	hub.subscribe(c, r2.ID)
	hub.subscribe(c, dm.ID)

	drainFrame := func() (map[string]any, bool) {
		select {
		case raw := <-c.send:
			var m map[string]any
			if err := json.Unmarshal(raw, &m); err != nil {
				t.Fatalf("unmarshal frame: %v", err)
			}
			return m, true
		default:
			return nil, false
		}
	}

	// 1. Valid custom emoji reaction in owning room succeeds and broadcasts emojiName.
	h.handleReaction(c, clientFrame{Type: "reaction", Channel: r1.ID, MessageID: msg1.ID, Emoji: "custom:" + ce.ID, Op: "add"}, &alice, nil)
	fr, ok := drainFrame()
	if !ok || fr["emoji"] != "custom:"+ce.ID || fr["emojiName"] != "yay-fox" || fr["op"] != "add" {
		t.Fatalf("expected custom reaction broadcast with emojiName=yay-fox, got ok=%v fr=%+v", ok, fr)
	}

	// 2. Cross-server custom emoji reaction is refused.
	h.handleReaction(c, clientFrame{Type: "reaction", Channel: r2.ID, MessageID: msg2.ID, Emoji: "custom:" + ce.ID, Op: "add"}, &alice, nil)
	if fr, ok := drainFrame(); ok {
		t.Fatalf("cross-server custom reaction must be refused, got %+v", fr)
	}

	// 3. DM custom emoji reaction is refused.
	h.handleReaction(c, clientFrame{Type: "reaction", Channel: dm.ID, MessageID: dmMsg.ID, Emoji: "custom:" + ce.ID, Op: "add"}, &alice, nil)
	if fr, ok := drainFrame(); ok {
		t.Fatalf("DM custom reaction must be refused, got %+v", fr)
	}

	// 4. Malformed custom: prefix is refused.
	h.handleReaction(c, clientFrame{Type: "reaction", Channel: r1.ID, MessageID: msg1.ID, Emoji: "custom:bad", Op: "add"}, &alice, nil)
	if fr, ok := drainFrame(); ok {
		t.Fatalf("malformed custom reaction must be refused, got %+v", fr)
	}

	// 5. After removal from server: adding is refused, removing own existing reaction still works.
	if _, err := st.MarkCustomEmojiRemoved(ctx, s1.ID, ce.ID); err != nil {
		t.Fatalf("mark removed: %v", err)
	}
	h.handleReaction(c, clientFrame{Type: "reaction", Channel: r1.ID, MessageID: msg1.ID, Emoji: "custom:" + ce.ID, Op: "add"}, &bob, nil)
	if fr, ok := drainFrame(); ok {
		t.Fatalf("adding removed custom emoji reaction must be refused, got %+v", fr)
	}
	h.handleReaction(c, clientFrame{Type: "reaction", Channel: r1.ID, MessageID: msg1.ID, Emoji: "custom:" + ce.ID, Op: "remove"}, &alice, nil)
	fr, ok = drainFrame()
	if !ok || fr["op"] != "remove" || fr["emoji"] != "custom:"+ce.ID || fr["emojiName"] != nil {
		t.Fatalf("removing own stale custom reaction must succeed without emojiName, got ok=%v fr=%+v", ok, fr)
	}
}
