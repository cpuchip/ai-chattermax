package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"testing"
	"time"

	"github.com/cpuchip/ai-chattermax/internal/auth"
	"github.com/cpuchip/ai-chattermax/internal/db"
	"github.com/cpuchip/ai-chattermax/internal/dnd"
	"github.com/cpuchip/ai-chattermax/internal/store"
)

func TestNotificationsExactUnreadHeader(t *testing.T) {
	dsn := os.Getenv("CHATTERMAX_TEST_DSN")
	if dsn == "" {
		t.Skip("set CHATTERMAX_TEST_DSN to run bell count httpapi test")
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
		t.Fatalf("acquire: %v", err)
	}
	if _, err := conn.Exec(ctx, `SELECT pg_advisory_lock(7384001)`); err != nil {
		conn.Release()
		t.Fatalf("lock: %v", err)
	}
	for _, f := range files {
		sqlBytes, rerr := os.ReadFile(f)
		if rerr != nil {
			_, _ = conn.Exec(ctx, `SELECT pg_advisory_unlock(7384001)`)
			conn.Release()
			t.Fatalf("read %s: %v", f, rerr)
		}
		if _, err := conn.Exec(ctx, string(sqlBytes)); err != nil {
			_, _ = conn.Exec(ctx, `SELECT pg_advisory_unlock(7384001)`)
			conn.Release()
			t.Fatalf("migration %s: %v", filepath.Base(f), err)
		}
	}
	_, _ = conn.Exec(ctx, `SELECT pg_advisory_unlock(7384001)`)
	conn.Release()

	st := store.New(pool)
	suf := strconv.FormatInt(time.Now().UnixNano(), 36)
	alice, err := st.UpsertUserBySubject(ctx, "bell-alice-"+suf, "Alice Bell "+suf, "", "")
	if err != nil {
		t.Fatal(err)
	}
	bob, err := st.UpsertUserBySubject(ctx, "bell-bob-"+suf, "Bob Bell "+suf, "", "")
	if err != nil {
		t.Fatal(err)
	}
	sv, err := st.CreateServer(ctx, "bell-sv-"+suf, "Bell Server "+suf, alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.AddServerMember(ctx, sv.ID, bob.ID, "member"); err != nil {
		t.Fatal(err)
	}
	rm, err := st.CreateRoom(ctx, sv.ID, "bell-room-"+suf, "Bell Room", "public", "", alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	aliceTok, err := st.CreateSession(ctx, alice.ID)
	if err != nil {
		t.Fatal(err)
	}

	// Seed 48 unread quiet room_resting rows + 2 real unread mentions (50 rows total; row #50 is unread).
	msg1, err := st.InsertRoomUserMessage(ctx, rm.ID, bob.ID, "@Alice first ping")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.CreateMentionNotification(ctx, alice.ID, msg1.ID, rm.ID); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 48; i++ {
		if _, _, err := st.CreateRoomRestingNotification(ctx, alice.ID, rm.ID, fmt.Sprintf("quiet rest %d", i)); err != nil {
			t.Fatal(err)
		}
	}
	msg2, err := st.InsertRoomUserMessage(ctx, rm.ID, bob.ID, "@Alice second ping")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.CreateMentionNotification(ctx, alice.ID, msg2.ID, rm.ID); err != nil {
		t.Fatal(err)
	}

	authSvc := auth.NewService(st, auth.NewAuthenticator("dev", ""), "", false)
	api := New(st, "dev", dnd.New("", ""))
	regMux := http.NewServeMux()
	api.Register(regMux)
	root := authSvc.Required(regMux)

	getNotifs := func() (string, []store.Notification) {
		req := httptest.NewRequest("GET", "/api/notifications", nil)
		req.AddCookie(&http.Cookie{Name: "chattermax_session", Value: aliceTok})
		rec := httptest.NewRecorder()
		root.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /api/notifications = %d body=%s", rec.Code, rec.Body.String())
		}
		var list []store.Notification
		if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
			t.Fatalf("decode notifications: %v", err)
		}
		return rec.Header().Get("X-Unread-Count"), list
	}

	hdr, list := getNotifs()
	if len(list) != 50 {
		t.Fatalf("expected 50 notifications returned, got %d", len(list))
	}
	if hdr != "2" {
		t.Fatalf("X-Unread-Count = %q, want %q when only 2 ringing notifications wait among 50 rows", hdr, "2")
	}

	// Add 50 more real unread mentions (52 total ringing unread) -> header reports exact 52.
	for i := 0; i < 50; i++ {
		m, err := st.InsertRoomUserMessage(ctx, rm.ID, bob.ID, fmt.Sprintf("@Alice extra %d", i))
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := st.CreateMentionNotification(ctx, alice.ID, m.ID, rm.ID); err != nil {
			t.Fatal(err)
		}
	}
	hdr2, list2 := getNotifs()
	if len(list2) != 50 {
		t.Fatalf("expected 50 capped notifications returned, got %d", len(list2))
	}
	if hdr2 != "52" {
		t.Fatalf("X-Unread-Count = %q, want %q when 52 ringing notifications wait", hdr2, "52")
	}
}
