package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"testing"
	"time"

	"github.com/cpuchip/ai-chattermax/internal/auth"
	"github.com/cpuchip/ai-chattermax/internal/db"
	"github.com/cpuchip/ai-chattermax/internal/dnd"
	"github.com/cpuchip/ai-chattermax/internal/store"
)

type spyPictureBroadcaster struct {
	notifs []struct {
		userID string
		n      store.Notification
	}
}

func (s *spyPictureBroadcaster) BroadcastPictureNote(roomID, attachmentID string, note store.PictureNote) {
}
func (s *spyPictureBroadcaster) BroadcastRoomMessage(roomID string, msg store.Message, addressed []string) {
}
func (s *spyPictureBroadcaster) IsSubscribed(channel, id string) bool { return false }
func (s *spyPictureBroadcaster) SendNotification(userID string, n store.Notification) {
	s.notifs = append(s.notifs, struct {
		userID string
		n      store.Notification
	}{userID: userID, n: n})
}
func (s *spyPictureBroadcaster) SendNotice(userID, channel, code, message string, names []string) {}

func TestPictureNoteAlertsFollowRoomAccess(t *testing.T) {
	dsn := os.Getenv("CHATTERMAX_TEST_DSN")
	if dsn == "" {
		t.Skip("set CHATTERMAX_TEST_DSN to run picture note room access tests")
	}
	ctx := context.Background()
	pool, err := db.Open(ctx, dsn)
	if err != nil {
		t.Fatalf("open: %v", err)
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
		sql, _ := os.ReadFile(f)
		if _, err := conn.Exec(ctx, string(sql)); err != nil {
			_, _ = conn.Exec(ctx, `SELECT pg_advisory_unlock(7384001)`)
			conn.Release()
			t.Fatalf("apply %s: %v", f, err)
		}
	}
	_, _ = conn.Exec(ctx, `SELECT pg_advisory_unlock(7384001)`)
	conn.Release()

	st := store.New(pool)
	suf := fmt.Sprintf("pnra-%d", time.Now().UnixNano())

	alice, _ := st.UpsertUserBySubject(ctx, "a-"+suf, "Alice", "a-"+suf+"@example.com", "")
	bob, _ := st.UpsertUserBySubject(ctx, "b-"+suf, "Bob", "b-"+suf+"@example.com", "")
	cora, _ := st.UpsertUserBySubject(ctx, "c-"+suf, "Cora", "c-"+suf+"@example.com", "")
	sv, _ := st.CreateServer(ctx, "sv-"+suf, "Pic Note Access "+suf, alice.ID)
	_ = st.AddServerMember(ctx, sv.ID, bob.ID, "member")
	_ = st.AddServerMember(ctx, sv.ID, cora.ID, "member")

	priv, err := st.CreateRoom(ctx, sv.ID, "priv-"+suf, "private-pic", "private", "", alice.ID)
	if err != nil {
		t.Fatalf("priv: %v", err)
	}
	_ = st.AddRoomMember(ctx, priv.ID, alice.ID, "moderator")
	_ = st.AddRoomMember(ctx, priv.ID, bob.ID, "member")

	att, err := st.CreatePendingAttachment(ctx, store.PendingAttachmentInput{
		RoomID:         priv.ID,
		UploaderUserID: &alice.ID,
		Kind:           "image",
		Name:           "chart.png",
		MIME:           "image/png",
		SizeBytes:      1024,
		StorageKey:     "k/" + suf,
		ThumbKey:       "k/thumb-" + suf,
		SHA256:         "deadbeef",
		Width:          100,
		Height:         100,
	})
	if err != nil {
		t.Fatalf("pending att: %v", err)
	}
	if _, err := st.InsertRoomMessageWithAttachments(ctx, priv.ID, &alice.ID, nil, nil, "Private chart", []string{att.ID}, nil); err != nil {
		t.Fatalf("pic msg: %v", err)
	}

	aliceTok, err := st.CreateSession(ctx, alice.ID)
	if err != nil {
		t.Fatalf("session: %v", err)
	}
	authSvc := auth.NewService(st, auth.NewAuthenticator("dev", ""), "", false)
	api := New(st, "dev", dnd.New("", ""))
	spy := &spyPictureBroadcaster{}
	api.SetPictureNoteBroadcaster(spy)

	mux := http.NewServeMux()
	api.Register(mux)
	handler := authSvc.Required(mux)

	body, _ := json.Marshal(map[string]any{"xPct": 25, "yPct": 50, "body": "Look @Bob and @Cora at this spot"})
	req := httptest.NewRequest(http.MethodPost, "/api/rooms/"+priv.ID+"/attachments/"+att.ID+"/notes", bytes.NewReader(body))
	req.AddCookie(&http.Cookie{Name: "chattermax_session", Value: aliceTok})
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	if rr.Code != http.StatusCreated {
		t.Fatalf("POST note status=%d body=%s", rr.Code, rr.Body.String())
	}

	// Bob (room member) gets 1 live alert and 1 listed alert; Cora (not in room) gets 0 and 0.
	bobLive, coraLive := 0, 0
	for _, ev := range spy.notifs {
		if ev.userID == bob.ID {
			bobLive++
		}
		if ev.userID == cora.ID {
			coraLive++
		}
	}
	if bobLive != 1 {
		t.Errorf("Bob live picture note alerts = %d, want 1", bobLive)
	}
	if coraLive != 0 {
		t.Errorf("Cora without private room access got %d live picture note alerts, want 0", coraLive)
	}
	if bobList, err := st.ListNotifications(ctx, bob.ID, 50); err != nil || len(bobList) != 1 {
		t.Errorf("Bob listed alerts = %d (err=%v), want 1", len(bobList), err)
	}
	if coraList, err := st.ListNotifications(ctx, cora.ID, 50); err != nil || len(coraList) != 0 {
		t.Errorf("Cora listed alerts = %d (err=%v), want 0", len(coraList), err)
	}
}
