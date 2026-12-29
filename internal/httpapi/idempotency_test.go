package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"testing"
	"time"

	static "github.com/cpuchip/ai-chattermax"
	"github.com/cpuchip/ai-chattermax/internal/auth"
	"github.com/cpuchip/ai-chattermax/internal/db"
	"github.com/cpuchip/ai-chattermax/internal/filestore"
	"github.com/cpuchip/ai-chattermax/internal/store"
)

func makeTestPNGBytes(t *testing.T, r, g, b uint8) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 16, 16))
	for y := 0; y < 16; y++ {
		for x := 0; x < 16; x++ {
			img.Set(x, y, color.RGBA{R: r, G: g, B: b, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	return buf.Bytes()
}

func TestIdempotencyTasksNotesUploadsCardsAndExpiry(t *testing.T) {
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

	alice, err := st.UpsertUserBySubject(ctx, "idem-a-"+tag, "Alice", "", "")
	if err != nil {
		t.Fatal(err)
	}
	bob, err := st.UpsertUserBySubject(ctx, "idem-b-"+tag, "Bob", "", "")
	if err != nil {
		t.Fatal(err)
	}
	sv, err := st.CreateServer(ctx, "idem-sv-"+tag, "Idem Server", alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.AddServerMember(ctx, sv.ID, bob.ID, "member"); err != nil {
		t.Fatal(err)
	}
	room, err := st.CreateRoom(ctx, sv.ID, "idem-room-"+tag, "general", "public", "", alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	persona, err := st.CreatePersona(ctx, sv.ID, alice.ID, "idem-bot-"+tag, "Cora", "", "host")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.GrantPersonaRoom(ctx, persona.ID, room.ID, alice.ID); err != nil {
		t.Fatal(err)
	}
	pKey, err := st.MintPersonaKey(ctx, persona.ID, "test")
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
	api := New(st, "dev", nil)
	api.SetCardUserResolver(authSvc.UserFromRequest)
	protected := http.NewServeMux()
	api.Register(protected)
	root := http.NewServeMux()
	root.HandleFunc("POST /api/persona/tasks", api.PersonaCreateTaskHandler)
	root.HandleFunc("POST /api/persona/cards", api.PersonaCreateCardHandler)

	fs, err := filestore.NewDisk(t.TempDir(), 0)
	if err != nil {
		t.Fatal(err)
	}
	fh := NewFileHandlers(st, fs, authSvc.UserFromRequest, FileLimits{
		MaxFileBytes:      5 * 1024 * 1024,
		MaxFilesPerUpload: 4,
		UserHourlyLimit:   20,
		UserQuotaBytes:    50 * 1024 * 1024,
		ServerQuotaBytes:  100 * 1024 * 1024,
	})
	fh.Register(root)

	eh := NewCustomEmojiHandlers(st, fs, authSvc.UserFromRequest, CustomEmojiLimits{
		MaxPerServer:     100,
		UserHourlyLimit:  20,
		ServerQuotaBytes: 100 * 1024 * 1024,
	}, fh.Slots())
	eh.Register(root)
	root.Handle("/api/", authSvc.Required(protected))

	tokFor := func(u store.User) string {
		if u.ID == bob.ID {
			return bobTok
		}
		return aliceTok
	}

	doHuman := func(u store.User, method, path string, body any, idemKey string) *httptest.ResponseRecorder {
		var buf bytes.Buffer
		if body != nil {
			_ = json.NewEncoder(&buf).Encode(body)
		}
		req := httptest.NewRequest(method, path, &buf)
		req.AddCookie(&http.Cookie{Name: "chattermax_session", Value: tokFor(u)})
		req.Header.Set("Content-Type", "application/json")
		if idemKey != "" {
			req.Header.Set("Idempotency-Key", idemKey)
		}
		rec := httptest.NewRecorder()
		root.ServeHTTP(rec, req)
		return rec
	}

	doPersona := func(method, path string, body any, idemKey string) *httptest.ResponseRecorder {
		var buf bytes.Buffer
		if body != nil {
			_ = json.NewEncoder(&buf).Encode(body)
		}
		req := httptest.NewRequest(method, path, &buf)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+pKey)
		if idemKey != "" {
			req.Header.Set("Idempotency-Key", idemKey)
		}
		rec := httptest.NewRecorder()
		root.ServeHTTP(rec, req)
		return rec
	}

	// 1. Human task create: sequential replay returns same task, different body with same key -> 409, other user same key succeeds.
	tKey := "task-key-" + tag
	r1 := doHuman(alice, "POST", "/api/rooms/"+room.ID+"/tasks", map[string]any{"title": "Check pump", "reason": "leaking"}, tKey)
	if r1.Code != http.StatusCreated {
		t.Fatalf("first task create: status %d body=%s", r1.Code, r1.Body.String())
	}
	var t1 store.TaskView
	_ = json.Unmarshal(r1.Body.Bytes(), &t1)

	r2 := doHuman(alice, "POST", "/api/rooms/"+room.ID+"/tasks", map[string]any{"title": "Check pump", "reason": "leaking"}, tKey)
	if r2.Code != http.StatusCreated {
		t.Fatalf("replay task create: status %d body=%s", r2.Code, r2.Body.String())
	}
	var t2 store.TaskView
	_ = json.Unmarshal(r2.Body.Bytes(), &t2)
	if t1.ID != t2.ID {
		t.Fatalf("expected identical task ID on replay, got %s vs %s", t1.ID, t2.ID)
	}

	// Same key, different content -> 409 refusal (never silent old answer).
	rDiff := doHuman(alice, "POST", "/api/rooms/"+room.ID+"/tasks", map[string]any{"title": "Different task", "reason": "other"}, tKey)
	if rDiff.Code != http.StatusConflict {
		t.Fatalf("expected 409 on same key with different content, got %d body=%s", rDiff.Code, rDiff.Body.String())
	}

	// Different person (Bob) with the exact same key succeeds with a distinct task.
	rBob := doHuman(bob, "POST", "/api/rooms/"+room.ID+"/tasks", map[string]any{"title": "Bob task"}, tKey)
	if rBob.Code != http.StatusCreated {
		t.Fatalf("bob task with same key: status %d body=%s", rBob.Code, rBob.Body.String())
	}
	var tBob store.TaskView
	_ = json.Unmarshal(rBob.Body.Bytes(), &tBob)
	if tBob.ID == t1.ID {
		t.Fatalf("bob should get distinct task ID, got %s", tBob.ID)
	}

	// 2. Concurrent same-key task creation arriving at once: both get 201 and identical task ID, only 1 DB row created.
	concKey := "task-conc-" + tag
	const N = 4
	results := make([]*httptest.ResponseRecorder, N)
	var wg sync.WaitGroup
	startCh := make(chan struct{})
	for i := 0; i < N; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-startCh
			results[idx] = doHuman(alice, "POST", "/api/rooms/"+room.ID+"/tasks", map[string]any{"title": "Concurrent task"}, concKey)
		}(i)
	}
	close(startCh)
	wg.Wait()
	var concID string
	for i, rr := range results {
		if rr.Code != http.StatusCreated {
			t.Fatalf("concurrent[%d]: status %d body=%s", i, rr.Code, rr.Body.String())
		}
		var tv store.TaskView
		_ = json.Unmarshal(rr.Body.Bytes(), &tv)
		if concID == "" {
			concID = tv.ID
		} else if tv.ID != concID {
			t.Fatalf("concurrent[%d]: got duplicate task %s vs %s", i, tv.ID, concID)
		}
	}

	// 3. Persona task & card creation with Idempotency-Key.
	pTaskKey := "ptask-key-" + tag
	pt1 := doPersona("POST", "/api/persona/tasks", map[string]any{"roomId": room.ID, "title": "Agent task"}, pTaskKey)
	pt2 := doPersona("POST", "/api/persona/tasks", map[string]any{"roomId": room.ID, "title": "Agent task"}, pTaskKey)
	if pt1.Code != http.StatusCreated || pt2.Code != http.StatusCreated {
		t.Fatalf("persona tasks: %d / %d", pt1.Code, pt2.Code)
	}
	var ptv1, ptv2 store.TaskView
	_ = json.Unmarshal(pt1.Body.Bytes(), &ptv1)
	_ = json.Unmarshal(pt2.Body.Bytes(), &ptv2)
	if ptv1.ID != ptv2.ID {
		t.Fatalf("persona task duplicate: %s vs %s", ptv1.ID, ptv2.ID)
	}

	pCardKey := "pcard-key-" + tag
	cardPayload := map[string]any{
		"roomId":       room.ID,
		"title":        "Agent question",
		"text":         "Pick one",
		"choices":      []string{"Yes", "No"},
		"waitingOnIds": []string{alice.ID},
	}
	pc1 := doPersona("POST", "/api/persona/cards", cardPayload, pCardKey)
	pc2 := doPersona("POST", "/api/persona/cards", cardPayload, pCardKey)
	if pc1.Code != http.StatusCreated || pc2.Code != http.StatusCreated {
		t.Fatalf("persona cards: %d / %d body=%s", pc1.Code, pc2.Code, pc1.Body.String())
	}
	var pcv1, pcv2 store.CardView
	_ = json.Unmarshal(pc1.Body.Bytes(), &pcv1)
	_ = json.Unmarshal(pc2.Body.Bytes(), &pcv2)
	if pcv1.ID != pcv2.ID {
		t.Fatalf("persona card duplicate: %s vs %s", pcv1.ID, pcv2.ID)
	}

	// 4. File upload with Idempotency-Key: replay returns same attachment, does not consume extra quota, different bytes -> 409.
	pngA := makeTestPNGBytes(t, 200, 40, 40)
	pngB := makeTestPNGBytes(t, 40, 40, 200)
	doUpload := func(raw []byte, filename, idemKey string) *httptest.ResponseRecorder {
		var body bytes.Buffer
		mw := multipart.NewWriter(&body)
		fw, _ := mw.CreateFormFile("files", filename)
		_, _ = fw.Write(raw)
		_ = mw.Close()
		req := httptest.NewRequest("POST", "/api/rooms/"+room.ID+"/files", &body)
		req.AddCookie(&http.Cookie{Name: "chattermax_session", Value: aliceTok})
		req.Header.Set("Content-Type", mw.FormDataContentType())
		if idemKey != "" {
			req.Header.Set("Idempotency-Key", idemKey)
		}
		rec := httptest.NewRecorder()
		root.ServeHTTP(rec, req)
		return rec
	}

	upKey := "upload-key-" + tag
	u1 := doUpload(pngA, "photo.png", upKey)
	u2 := doUpload(pngA, "photo.png", upKey)
	if u1.Code != http.StatusCreated || u2.Code != http.StatusCreated {
		t.Fatalf("upload: %d / %d body=%s", u1.Code, u2.Code, u1.Body.String())
	}
	var ur1, ur2 struct {
		Attachments []store.Attachment `json:"attachments"`
	}
	_ = json.Unmarshal(u1.Body.Bytes(), &ur1)
	_ = json.Unmarshal(u2.Body.Bytes(), &ur2)
	if len(ur1.Attachments) != 1 || len(ur2.Attachments) != 1 || ur1.Attachments[0].ID != ur2.Attachments[0].ID {
		t.Fatalf("upload duplicate: %+v vs %+v", ur1.Attachments, ur2.Attachments)
	}
	// Different image bytes with same upload key -> 409.
	uDiff := doUpload(pngB, "photo.png", upKey)
	if uDiff.Code != http.StatusConflict {
		t.Fatalf("expected 409 on upload key reuse with different file, got %d", uDiff.Code)
	}

	// Attach the uploaded image to a room message so we can test picture note idempotency.
	attID := ur1.Attachments[0].ID
	if _, err := st.InsertRoomMessageWithAttachments(ctx, room.ID, &alice.ID, nil, nil, "pic", []string{attID}, nil); err != nil {
		t.Fatalf("attach msg: %v", err)
	}

	// 5. Picture note with Idempotency-Key: replay creates 1 note & 1 chat message, different text -> 409.
	pnKey := "picnote-key-" + tag
	pn1 := doHuman(alice, "POST", "/api/rooms/"+room.ID+"/attachments/"+attID+"/notes", map[string]any{"xPct": 42.5, "yPct": 55.0, "body": "Look here"}, pnKey)
	pn2 := doHuman(alice, "POST", "/api/rooms/"+room.ID+"/attachments/"+attID+"/notes", map[string]any{"xPct": 42.5, "yPct": 55.0, "body": "Look here"}, pnKey)
	if pn1.Code != http.StatusCreated || pn2.Code != http.StatusCreated {
		t.Fatalf("picture notes: %d / %d body=%s", pn1.Code, pn2.Code, pn1.Body.String())
	}
	var pnr1, pnr2 struct {
		Note    store.PictureNote `json:"note"`
		Message store.Message     `json:"message"`
	}
	_ = json.Unmarshal(pn1.Body.Bytes(), &pnr1)
	_ = json.Unmarshal(pn2.Body.Bytes(), &pnr2)
	if pnr1.Note.ID != pnr2.Note.ID || pnr1.Message.ID != pnr2.Message.ID {
		t.Fatalf("picture note duplicate: %s/%s vs %s/%s", pnr1.Note.ID, pnr1.Message.ID, pnr2.Note.ID, pnr2.Message.ID)
	}
	pnDiff := doHuman(alice, "POST", "/api/rooms/"+room.ID+"/attachments/"+attID+"/notes", map[string]any{"xPct": 42.5, "yPct": 55.0, "body": "Changed note"}, pnKey)
	if pnDiff.Code != http.StatusConflict {
		t.Fatalf("expected 409 on picture note key reuse with different body, got %d", pnDiff.Code)
	}

	// 6. Custom emoji with Idempotency-Key: replay returns 201 with same emoji instead of 409 name taken.
	doEmoji := func(name string, raw []byte, idemKey string) *httptest.ResponseRecorder {
		var body bytes.Buffer
		mw := multipart.NewWriter(&body)
		_ = mw.WriteField("name", name)
		fw, _ := mw.CreateFormFile("file", name+".png")
		_, _ = fw.Write(raw)
		_ = mw.Close()
		req := httptest.NewRequest("POST", "/api/servers/"+sv.ID+"/emoji", &body)
		req.AddCookie(&http.Cookie{Name: "chattermax_session", Value: aliceTok})
		req.Header.Set("Content-Type", mw.FormDataContentType())
		if idemKey != "" {
			req.Header.Set("Idempotency-Key", idemKey)
		}
		rec := httptest.NewRecorder()
		root.ServeHTTP(rec, req)
		return rec
	}
	eKey := "emoji-key-" + tag
	e1 := doEmoji("idemfox", pngA, eKey)
	e2 := doEmoji("idemfox", pngA, eKey)
	if e1.Code != http.StatusCreated || e2.Code != http.StatusCreated {
		t.Fatalf("custom emoji: %d / %d body=%s / %s", e1.Code, e2.Code, e1.Body.String(), e2.Body.String())
	}
	var em1, em2 store.CustomEmoji
	_ = json.Unmarshal(e1.Body.Bytes(), &em1)
	_ = json.Unmarshal(e2.Body.Bytes(), &em2)
	if em1.ID != em2.ID {
		t.Fatalf("custom emoji duplicate: %s vs %s", em1.ID, em2.ID)
	}

	// 7. Keys are cleared after a day (expired key is pruned and no longer blocks/replays).
	if _, err := pool.Exec(ctx, `UPDATE idempotency_keys SET expires_at = now() - interval '1 minute' WHERE idem_key = $1`, tKey); err != nil {
		t.Fatalf("expire key: %v", err)
	}
	pruned, err := st.PruneExpiredIdempotencyKeys(ctx)
	if err != nil {
		t.Fatalf("prune expired: %v", err)
	}
	if pruned < 1 {
		t.Fatalf("expected >= 1 pruned key, got %d", pruned)
	}
	rAfterExpiry := doHuman(alice, "POST", "/api/rooms/"+room.ID+"/tasks", map[string]any{"title": "Fresh after 24h"}, tKey)
	if rAfterExpiry.Code != http.StatusCreated {
		t.Fatalf("expected 201 after 24h expiry, got %d body=%s", rAfterExpiry.Code, rAfterExpiry.Body.String())
	}

	// 8. Invalid Idempotency-Key -> 400; server/room/persona create replay cleanly; DB counts confirm zero doubles.
	rBad := doHuman(alice, "POST", "/api/rooms/"+room.ID+"/tasks", map[string]any{"title": "Bad key"}, "bad key with spaces!")
	if rBad.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for malformed Idempotency-Key, got %d", rBad.Code)
	}
	var concCount int
	if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM tasks WHERE room_id = $1 AND title = 'Concurrent task'`, room.ID).Scan(&concCount); err != nil {
		t.Fatal(err)
	}
	if concCount != 1 {
		t.Fatalf("expected exactly 1 task row for concurrent key, got %d", concCount)
	}
	var noteCount int
	if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM picture_notes WHERE attachment_id = $1`, attID).Scan(&noteCount); err != nil {
		t.Fatal(err)
	}
	if noteCount != 1 {
		t.Fatalf("expected exactly 1 picture_note row on replay, got %d", noteCount)
	}
	rmKey := "room-key-" + tag
	rm1 := doHuman(alice, "POST", "/api/servers/"+sv.ID+"/rooms", map[string]any{"name": "idem-chan", "visibility": "private"}, rmKey)
	rm2 := doHuman(alice, "POST", "/api/servers/"+sv.ID+"/rooms", map[string]any{"name": "idem-chan", "visibility": "private"}, rmKey)
	if rm1.Code != http.StatusCreated || rm2.Code != http.StatusCreated {
		t.Fatalf("room create replay: %d / %d", rm1.Code, rm2.Code)
	}
	var room1, room2 store.Room
	_ = json.Unmarshal(rm1.Body.Bytes(), &room1)
	_ = json.Unmarshal(rm2.Body.Bytes(), &room2)
	if room1.ID != room2.ID {
		t.Fatalf("room create duplicate: %s vs %s", room1.ID, room2.ID)
	}
}
