package store_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"testing"
	"time"

	static "github.com/cpuchip/ai-chattermax"
	"github.com/cpuchip/ai-chattermax/internal/db"
	"github.com/cpuchip/ai-chattermax/internal/store"
)

func TestCustomEmojiStoreQuotasAndLifecycle(t *testing.T) {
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

	u, err := st.UpsertUserBySubject(ctx, "ce-u-"+tag, "Tester "+tag, "", "")
	if err != nil {
		t.Fatalf("user: %v", err)
	}
	sv, err := st.CreateServer(ctx, "ce-s-"+tag, "Emoji Server", u.ID)
	if err != nil {
		t.Fatalf("server: %v", err)
	}

	// Default policy is members
	pol, err := st.GetCustomEmojiPolicy(ctx, sv.ID)
	if err != nil || pol != store.CustomEmojiPolicyMembers {
		t.Fatalf("default policy = %q err=%v, want members", pol, err)
	}

	_, _, baseBytes, err := st.AttachmentUsageTotals(ctx, &u.ID, nil, time.Now().Add(-time.Hour))
	if err != nil {
		t.Fatalf("baseline AttachmentUsageTotals: %v", err)
	}
	quota := baseBytes + 5000

	// Insert first emoji
	e1, err := st.InsertCustomEmoji(ctx, store.CustomEmojiInsertInput{
		ServerID: sv.ID, Name: "yay-fox", MIME: "image/png", SizeBytes: 1000,
		Width: 64, Height: 64, StorageKey: "custom-emoji/k1.png", CreatedBy: u.ID,
	}, store.CustomEmojiLimits{MaxPerServer: 2, UserHourlyLimit: 2, ServerQuotaBytes: quota})
	if err != nil {
		t.Fatalf("insert e1: %v", err)
	}

	// Duplicate active name fails with ErrCustomEmojiNameTaken
	if _, err := st.InsertCustomEmoji(ctx, store.CustomEmojiInsertInput{
		ServerID: sv.ID, Name: "yay-fox", MIME: "image/png", SizeBytes: 1000,
		Width: 64, Height: 64, StorageKey: "custom-emoji/k2.png", CreatedBy: u.ID,
	}, store.CustomEmojiLimits{MaxPerServer: 2, UserHourlyLimit: 2, ServerQuotaBytes: quota}); !errors.Is(err, store.ErrCustomEmojiNameTaken) {
		t.Fatalf("duplicate name = %v, want ErrCustomEmojiNameTaken", err)
	}

	// Remove e1 -> name becomes reusable, storage key stays until cleared, counts for hourly!
	marked, err := st.MarkCustomEmojiRemoved(ctx, sv.ID, e1.ID)
	if err != nil || marked.RemovedAt == nil || marked.StorageKey != "custom-emoji/k1.png" {
		t.Fatalf("mark removed: %+v err=%v", marked, err)
	}
	swept, err := st.SweepRemovedCustomEmoji(ctx, 10)
	if err != nil || len(swept) == 0 {
		t.Fatalf("sweep expected marked row, got len=%d err=%v", len(swept), err)
	}
	if err := st.ClearCustomEmojiStorageKeys(ctx, e1.ID); err != nil {
		t.Fatalf("clear keys: %v", err)
	}

	// Reusing name works (counts as 2nd of 2 hourly uploads)
	if _, err := st.InsertCustomEmoji(ctx, store.CustomEmojiInsertInput{
		ServerID: sv.ID, Name: "yay-fox", MIME: "image/png", SizeBytes: 1000,
		Width: 64, Height: 64, StorageKey: "custom-emoji/k3.png", CreatedBy: u.ID,
	}, store.CustomEmojiLimits{MaxPerServer: 2, UserHourlyLimit: 2, ServerQuotaBytes: quota}); err != nil {
		t.Fatalf("reuse removed name: %v", err)
	}

	// 3rd upload in same hour MUST fail even though 1st was removed!
	if _, err := st.InsertCustomEmoji(ctx, store.CustomEmojiInsertInput{
		ServerID: sv.ID, Name: "third-one", MIME: "image/png", SizeBytes: 1000,
		Width: 64, Height: 64, StorageKey: "custom-emoji/k4.png", CreatedBy: u.ID,
	}, store.CustomEmojiLimits{MaxPerServer: 10, UserHourlyLimit: 2, ServerQuotaBytes: quota}); !errors.Is(err, store.ErrHourlyLimitReached) {
		t.Fatalf("removed emoji bypassed hourly limit! got %v", err)
	}

	// AttachmentUsageTotals also counts the removed custom emoji in hourly count
	_, hourly, serverBytes, err := st.AttachmentUsageTotals(ctx, &u.ID, nil, time.Now().Add(-time.Hour))
	if err != nil {
		t.Fatalf("AttachmentUsageTotals: %v", err)
	}
	if hourly != 2 || serverBytes-baseBytes != 1000 {
		t.Fatalf("AttachmentUsageTotals = hourly:%d deltaBytes:%d, want 2 and 1000", hourly, serverBytes-baseBytes)
	}

	// Active per-server cap check
	if _, err := st.InsertCustomEmoji(ctx, store.CustomEmojiInsertInput{
		ServerID: sv.ID, Name: "over-cap", MIME: "image/png", SizeBytes: 500,
		Width: 64, Height: 64, StorageKey: "custom-emoji/k5.png", CreatedBy: u.ID,
	}, store.CustomEmojiLimits{MaxPerServer: 1, UserHourlyLimit: 10, ServerQuotaBytes: quota}); !errors.Is(err, store.ErrCustomEmojiLimitReached) {
		t.Fatalf("expected ErrCustomEmojiLimitReached, got %v", err)
	}

	// Server storage quota includes custom emoji bytes
	if _, err := st.InsertCustomEmoji(ctx, store.CustomEmojiInsertInput{
		ServerID: sv.ID, Name: "over-bytes", MIME: "image/png", SizeBytes: 4500,
		Width: 64, Height: 64, StorageKey: "custom-emoji/k6.png", CreatedBy: u.ID,
	}, store.CustomEmojiLimits{MaxPerServer: 10, UserHourlyLimit: 10, ServerQuotaBytes: quota}); !errors.Is(err, store.ErrServerQuotaReached) {
		t.Fatalf("expected ErrServerQuotaReached, got %v", err)
	}
}

func TestCustomEmojiReactionsLookupAndAttach(t *testing.T) {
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

	u, err := st.UpsertUserBySubject(ctx, "cer-u-"+tag, "Alice", "", "")
	if err != nil {
		t.Fatalf("user: %v", err)
	}
	s1, err := st.CreateServer(ctx, "cer-s1-"+tag, "Server One", u.ID)
	if err != nil {
		t.Fatalf("server 1: %v", err)
	}
	s2, err := st.CreateServer(ctx, "cer-s2-"+tag, "Server Two", u.ID)
	if err != nil {
		t.Fatalf("server 2: %v", err)
	}
	r1, err := st.CreateRoom(ctx, s1.ID, "general", "General", "public", "", u.ID)
	if err != nil {
		t.Fatalf("room 1: %v", err)
	}
	r2, err := st.CreateRoom(ctx, s2.ID, "other", "Other", "public", "", u.ID)
	if err != nil {
		t.Fatalf("room 2: %v", err)
	}

	if _, ok := store.ParseCustomEmojiReaction("custom:not-a-uuid"); ok {
		t.Fatal("malformed custom reaction should be rejected")
	}
	ce, err := st.InsertCustomEmoji(ctx, store.CustomEmojiInsertInput{
		ServerID: s1.ID, Name: "yay-fox", MIME: "image/png", SizeBytes: 512,
		Width: 64, Height: 64, StorageKey: "custom-emoji/r1.png", CreatedBy: u.ID,
	}, store.CustomEmojiLimits{MaxPerServer: 10})
	if err != nil {
		t.Fatalf("insert emoji: %v", err)
	}
	if gotID, ok := store.ParseCustomEmojiReaction("custom:" + ce.ID); !ok || gotID != ce.ID {
		t.Fatalf("ParseCustomEmojiReaction = %q %v, want %q true", gotID, ok, ce.ID)
	}
	name, active, exists, err := st.LookupCustomEmojiForRoom(ctx, ce.ID, r1.ID)
	if err != nil || !active || !exists || name != "yay-fox" {
		t.Fatalf("own room lookup = name:%q active:%v exists:%v err:%v", name, active, exists, err)
	}
	if _, active2, exists2, err2 := st.LookupCustomEmojiForRoom(ctx, ce.ID, r2.ID); err2 != nil || active2 || exists2 {
		t.Fatalf("cross-server lookup must miss: active:%v exists:%v err:%v", active2, exists2, err2)
	}

	msg, err := st.InsertRoomUserMessage(ctx, r1.ID, u.ID, "hello")
	if err != nil {
		t.Fatalf("insert message: %v", err)
	}
	if err := st.AddReaction(ctx, msg.ID, &u.ID, nil, "custom:"+ce.ID); err != nil {
		t.Fatalf("add custom reaction: %v", err)
	}
	hist, err := st.ListRoomMessages(ctx, r1.ID, 10)
	if err != nil {
		t.Fatalf("history: %v", err)
	}
	if len(hist) != 1 || len(hist[0].Reactions) != 1 || hist[0].Reactions[0].EmojiName != "yay-fox" {
		t.Fatalf("expected active emojiName yay-fox in history, got %+v", hist)
	}

	// After removal, lookup reports exists=true active=false and emojiName clears.
	if _, err := st.MarkCustomEmojiRemoved(ctx, s1.ID, ce.ID); err != nil {
		t.Fatalf("remove emoji: %v", err)
	}
	name, active, exists, err = st.LookupCustomEmojiForRoom(ctx, ce.ID, r1.ID)
	if err != nil || active || !exists || name != "" {
		t.Fatalf("removed lookup = name:%q active:%v exists:%v err:%v", name, active, exists, err)
	}
	hist, err = st.ListRoomMessages(ctx, r1.ID, 10)
	if err != nil {
		t.Fatalf("history after removal: %v", err)
	}
	if len(hist[0].Reactions) != 1 || hist[0].Reactions[0].EmojiName != "" {
		t.Fatalf("expected empty emojiName after removal, got %+v", hist[0].Reactions)
	}
}
