package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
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

	// Replayed PDF upload with Idempotency-Key must keep its hidden-data warning.
	pdfBytes := []byte("%PDF-1.4\n1 0 obj<<>>endobj\n%%EOF\n")
	pdfKey := "upload-pdf-" + tag
	p1 := doUpload(pdfBytes, "notes.pdf", pdfKey)
	p2 := doUpload(pdfBytes, "notes.pdf", pdfKey)
	if p1.Code != http.StatusCreated || p2.Code != http.StatusCreated {
		t.Fatalf("pdf upload: %d / %d body=%s", p1.Code, p2.Code, p1.Body.String())
	}
	var pr1, pr2 struct {
		Attachments []store.Attachment `json:"attachments"`
		Warnings    []string           `json:"warnings"`
	}
	_ = json.Unmarshal(p1.Body.Bytes(), &pr1)
	_ = json.Unmarshal(p2.Body.Bytes(), &pr2)
	if len(pr1.Attachments) != 1 || len(pr2.Attachments) != 1 || pr1.Attachments[0].ID != pr2.Attachments[0].ID {
		t.Fatalf("pdf replay attachment mismatch: %+v vs %+v", pr1.Attachments, pr2.Attachments)
	}
	if len(pr1.Warnings) != 1 || len(pr2.Warnings) != 1 || pr1.Warnings[0] != pr2.Warnings[0] {
		t.Fatalf("pdf replay lost hidden-data warning: first=%v replay=%v", pr1.Warnings, pr2.Warnings)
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

type hookStore struct {
	filestore.Store
	mu        sync.Mutex
	delay     time.Duration
	afterPut  func()
	failDel   bool
	keys      map[string]bool
	inPutCh   chan struct{}
}

func (s *hookStore) Put(ctx context.Context, k string, r io.Reader, n int64, m string) error {
	s.mu.Lock()
	d, a, ch := s.delay, s.afterPut, s.inPutCh
	s.delay, s.afterPut, s.inPutCh = 0, nil, nil
	s.mu.Unlock()
	if ch != nil {
		close(ch)
	}
	if d > 0 {
		time.Sleep(d)
	}
	err := s.Store.Put(ctx, k, r, n, m)
	if err == nil {
		s.mu.Lock()
		s.keys[k] = true
		s.mu.Unlock()
	}
	if a != nil {
		a()
	}
	return err
}

func (s *hookStore) Delete(ctx context.Context, k string) error {
	s.mu.Lock()
	fail := s.failDel
	s.mu.Unlock()
	if fail {
		return fmt.Errorf("simulated delete failure")
	}
	err := s.Store.Delete(ctx, k)
	if err == nil {
		s.mu.Lock()
		delete(s.keys, k)
		s.mu.Unlock()
	}
	return err
}

func TestIdempotencyHardeningAndPoolOfOne(t *testing.T) {
	dsn := os.Getenv("CHATTERMAX_TEST_DSN")
	if dsn == "" {
		t.Skip("CHATTERMAX_TEST_DSN not set")
	}
	ctx := context.Background()
	sep := "&"
	if !strings.Contains(dsn, "?") {
		sep = "?"
	}

	// Part A: pool_max_conns=4 — 12 concurrent keyed notes, slow store, dropped line after Put,
	// deleted words, redacted task goal, removed locked-room member, early hourly cap.
	t.Run("pool4_hardening", func(t *testing.T) {
		pool, err := db.Open(ctx, dsn+sep+"pool_max_conns=4")
		if err != nil {
			t.Fatal(err)
		}
		defer pool.Close()
		if err := db.Migrate(ctx, pool, static.Migrations); err != nil {
			t.Fatal(err)
		}
		st := store.New(pool)
		tag := fmt.Sprintf("h4-%d", time.Now().UnixNano())

		alice, err := st.UpsertUserBySubject(ctx, "h-a-"+tag, "Alice", "", "")
		if err != nil {
			t.Fatal(err)
		}
		bob, err := st.UpsertUserBySubject(ctx, "h-b-"+tag, "Bob", "", "")
		if err != nil {
			t.Fatal(err)
		}
		sv, err := st.CreateServer(ctx, "h-sv-"+tag, "S", alice.ID)
		if err != nil {
			t.Fatal(err)
		}
		if err := st.AddServerMember(ctx, sv.ID, bob.ID, "member"); err != nil {
			t.Fatal(err)
		}
		room, err := st.CreateRoom(ctx, sv.ID, "h-r-"+tag, "general", "public", "", alice.ID)
		if err != nil {
			t.Fatal(err)
		}
		lk, err := st.CreateRoom(ctx, sv.ID, "h-l-"+tag, "locked", "private", "", alice.ID)
		if err != nil {
			t.Fatal(err)
		}
		if err := st.AddRoomMember(ctx, lk.ID, alice.ID, "moderator"); err != nil {
			t.Fatal(err)
		}
		if _, err := st.AddPrivateRoomMember(ctx, lk.ID, alice.ID, bob.ID); err != nil {
			t.Fatal(err)
		}
		at, err := st.CreateSession(ctx, alice.ID)
		if err != nil {
			t.Fatal(err)
		}
		bt, err := st.CreateSession(ctx, bob.ID)
		if err != nil {
			t.Fatal(err)
		}

		authSvc := auth.NewService(st, auth.NewAuthenticator("dev", ""), "", false)
		api := New(st, "dev", nil)
		api.SetCardUserResolver(authSvc.UserFromRequest)
		prot := http.NewServeMux()
		api.Register(prot)
		root := http.NewServeMux()
		disk, err := filestore.NewDisk(t.TempDir(), 0)
		if err != nil {
			t.Fatal(err)
		}
		fs := &hookStore{Store: disk, keys: map[string]bool{}}
		fh := NewFileHandlers(st, fs, authSvc.UserFromRequest, FileLimits{
			MaxFileBytes: 5 << 20, MaxFilesPerUpload: 4,
			UserHourlyLimit: 200, UserQuotaBytes: 50 << 20, ServerQuotaBytes: 100 << 20,
		})
		fh.Register(root)
		eh := NewCustomEmojiHandlers(st, fs, authSvc.UserFromRequest, CustomEmojiLimits{
			MaxPerServer: 100, UserHourlyLimit: 20, ServerQuotaBytes: 100 << 20,
		}, fh.Slots())
		eh.Register(root)
		root.Handle("/api/", authSvc.Required(prot))

		do := func(c context.Context, tok, method, path string, body any, key string) *httptest.ResponseRecorder {
			var b bytes.Buffer
			if body != nil {
				_ = json.NewEncoder(&b).Encode(body)
			}
			r := httptest.NewRequest(method, path, &b).WithContext(c)
			r.AddCookie(&http.Cookie{Name: "chattermax_session", Value: tok})
			r.Header.Set("Content-Type", "application/json")
			if key != "" {
				r.Header.Set("Idempotency-Key", key)
			}
			w := httptest.NewRecorder()
			root.ServeHTTP(w, r)
			return w
		}
		up := func(c context.Context, tok, key string, col uint8) *httptest.ResponseRecorder {
			var b bytes.Buffer
			mw := multipart.NewWriter(&b)
			fw, _ := mw.CreateFormFile("files", "p.png")
			_, _ = fw.Write(makeTestPNGBytes(t, col, 1, 1))
			_ = mw.Close()
			r := httptest.NewRequest("POST", "/api/rooms/"+room.ID+"/files", &b).WithContext(c)
			r.AddCookie(&http.Cookie{Name: "chattermax_session", Value: tok})
			r.Header.Set("Content-Type", mw.FormDataContentType())
			if key != "" {
				r.Header.Set("Idempotency-Key", key)
			}
			w := httptest.NewRecorder()
			root.ServeHTTP(w, r)
			return w
		}

		u := up(ctx, at, "", 9)
		if u.Code != http.StatusCreated {
			t.Fatalf("seed upload: %d %s", u.Code, u.Body.String())
		}
		var ur struct {
			Attachments []store.Attachment `json:"attachments"`
		}
		_ = json.Unmarshal(u.Body.Bytes(), &ur)
		att := ur.Attachments[0].ID
		if _, err := st.InsertRoomMessageWithAttachments(ctx, room.ID, &alice.ID, nil, nil, "pic", []string{att}, nil); err != nil {
			t.Fatal(err)
		}

		// 1. 12 concurrent keyed picture notes on pool of 4: zero deadlock, SELECT 1 succeeds.
		var wg sync.WaitGroup
		start := make(chan struct{})
		codes := make([]int, 12)
		for i := range codes {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				<-start
				c, cancel := context.WithTimeout(ctx, 5*time.Second)
				defer cancel()
				codes[idx] = do(c, at, "POST", "/api/rooms/"+room.ID+"/attachments/"+att+"/notes",
					map[string]any{"xPct": 10, "yPct": 10, "body": fmt.Sprintf("n %d", idx)},
					fmt.Sprintf("note-%s-%d", tag, idx)).Code
			}(i)
		}
		close(start)
		time.Sleep(100 * time.Millisecond)
		cPing, cancelPing := context.WithTimeout(ctx, 2*time.Second)
		var one int
		if err := pool.QueryRow(cPing, "SELECT 1").Scan(&one); err != nil {
			cancelPing()
			t.Fatalf("pool frozen during concurrent keyed picture notes: %v", err)
		}
		cancelPing()
		wg.Wait()
		for i, code := range codes {
			if code != http.StatusCreated {
				t.Fatalf("note[%d] expected 201, got %d (all=%v)", i, code, codes)
			}
		}

		// 2. Slow store during keyed upload: Bob's upload does NOT wait and 0 DB conns held during Put.
		inPut := make(chan struct{})
		fs.mu.Lock()
		fs.delay = 1500 * time.Millisecond
		fs.inPutCh = inPut
		fs.mu.Unlock()
		aliceDone := make(chan int, 1)
		go func() { aliceDone <- up(ctx, at, "slow-up-"+tag, 50).Code }()
		<-inPut
		held := pool.Stat().AcquiredConns()
		t0 := time.Now()
		bobCode := up(ctx, bt, "", 60).Code
		bobDur := time.Since(t0)
		aliceCode := <-aliceDone
		if held != 0 {
			t.Fatalf("expected 0 DB conns held during keyed fs.Put, got %d", held)
		}
		if bobCode != http.StatusCreated || aliceCode != http.StatusCreated {
			t.Fatalf("slow store uploads failed: bob=%d alice=%d", bobCode, aliceCode)
		}
		if bobDur > 800*time.Millisecond {
			t.Fatalf("Bob waited %v behind Alice's slow keyed upload (expected < 800ms)", bobDur)
		}

		// 2b. Slow store during keyed custom emoji upload: 0 DB conns held during Put.
		inEmojiPut := make(chan struct{})
		fs.mu.Lock()
		fs.delay = 800 * time.Millisecond
		fs.inPutCh = inEmojiPut
		fs.mu.Unlock()
		emojiDone := make(chan int, 1)
		go func() {
			var b bytes.Buffer
			mw := multipart.NewWriter(&b)
			_ = mw.WriteField("name", "slowfox")
			fw, _ := mw.CreateFormFile("file", "f.png")
			_, _ = fw.Write(makeTestPNGBytes(t, 12, 34, 56))
			_ = mw.Close()
			r := httptest.NewRequest("POST", "/api/servers/"+sv.ID+"/emoji", &b).WithContext(ctx)
			r.AddCookie(&http.Cookie{Name: "chattermax_session", Value: at})
			r.Header.Set("Content-Type", mw.FormDataContentType())
			r.Header.Set("Idempotency-Key", "slow-em-"+tag)
			w := httptest.NewRecorder()
			root.ServeHTTP(w, r)
			emojiDone <- w.Code
		}()
		<-inEmojiPut
		if heldEmoji := pool.Stat().AcquiredConns(); heldEmoji != 0 {
			t.Fatalf("expected 0 DB conns held during keyed emoji fs.Put, got %d", heldEmoji)
		}
		if code := <-emojiDone; code != http.StatusCreated {
			t.Fatalf("slow keyed emoji expected 201, got %d", code)
		}

		// 3. Line gone right after Put (keyed and unkeyed): zero orphan objects left behind.
		for _, k := range []string{"", "gone-up-" + tag} {
			c, cancel := context.WithCancel(ctx)
			fs.mu.Lock()
			before := len(fs.keys)
			fs.afterPut = cancel
			fs.mu.Unlock()
			var r0, r1 int
			_ = pool.QueryRow(ctx, "SELECT count(*) FROM message_attachments").Scan(&r0)
			_ = up(c, at, k, 70)
			_ = pool.QueryRow(ctx, "SELECT count(*) FROM message_attachments").Scan(&r1)
			fs.mu.Lock()
			after := len(fs.keys)
			fs.mu.Unlock()
			if after-before != 0 || r1-r0 != 0 {
				t.Fatalf("disconnect after Put (key=%q): objects delta=%d rows delta=%d (expected 0/0)", k, after-before, r1-r0)
			}
		}

		// 3b. If blob Delete fails during disconnect rollback, keep the DB row so the sweeper cleans it.
		{
			c, cancel := context.WithCancel(ctx)
			fs.mu.Lock()
			before := len(fs.keys)
			fs.afterPut = cancel
			fs.failDel = true
			fs.mu.Unlock()
			var r0, r1 int
			_ = pool.QueryRow(ctx, "SELECT count(*) FROM message_attachments").Scan(&r0)
			_ = up(c, at, "gone-faildel-"+tag, 71)
			_ = pool.QueryRow(ctx, "SELECT count(*) FROM message_attachments").Scan(&r1)
			fs.mu.Lock()
			after := len(fs.keys)
			fs.failDel = false
			fs.mu.Unlock()
			if after-before != 1 || r1-r0 != 1 {
				t.Fatalf("failed delete rollback must leave row for sweeper: objects delta=%d rows delta=%d", after-before, r1-r0)
			}
		}

		// 4. Deleted picture note words: zero copies in DB, replay returns 404 without secret words.
		secret := "word-that-goes-away-" + tag
		wNote := do(ctx, at, "POST", "/api/rooms/"+room.ID+"/attachments/"+att+"/notes",
			map[string]any{"xPct": 20, "yPct": 20, "body": secret}, "del-note-"+tag)
		if wNote.Code != http.StatusCreated {
			t.Fatalf("create note: %d %s", wNote.Code, wNote.Body.String())
		}
		var nr struct {
			Message store.Message `json:"message"`
		}
		_ = json.Unmarshal(wNote.Body.Bytes(), &nr)
		wDel := do(ctx, at, "DELETE", "/api/rooms/"+room.ID+"/messages/"+nr.Message.ID, nil, "")
		if wDel.Code != http.StatusOK {
			t.Fatalf("delete note message: %d %s", wDel.Code, wDel.Body.String())
		}
		var inMsgs, inNotes int
		_ = pool.QueryRow(ctx, "SELECT count(*) FROM messages WHERE body LIKE '%'||$1||'%'", secret).Scan(&inMsgs)
		_ = pool.QueryRow(ctx, "SELECT count(*) FROM picture_notes WHERE body LIKE '%'||$1||'%'", secret).Scan(&inNotes)
		if inMsgs != 0 || inNotes != 0 {
			t.Fatalf("deleted secret still in DB: msgs=%d notes=%d", inMsgs, inNotes)
		}
		reNote := do(ctx, at, "POST", "/api/rooms/"+room.ID+"/attachments/"+att+"/notes",
			map[string]any{"xPct": 20, "yPct": 20, "body": secret}, "del-note-"+tag)
		if reNote.Code != http.StatusNotFound || strings.Contains(reNote.Body.String(), secret) {
			t.Fatalf("replay of deleted note leaked or wrong status: code=%d body=%s", reNote.Code, reNote.Body.String())
		}

		// 4b. Redacted task goal: replay returns fresh redacted task without old secret goal text.
		goalSecret := "redacted-secret-goal-" + tag
		wTask := do(ctx, at, "POST", "/api/rooms/"+room.ID+"/tasks", map[string]any{
			"title": "Secret task",
			"goal": map[string]any{
				"outcome": goalSecret,
				"criteria": []map[string]any{
					{"name": "done", "text": "it is verified"},
				},
			},
		}, "redact-task-"+tag)
		if wTask.Code != http.StatusCreated {
			t.Fatalf("create task with goal: %d %s", wTask.Code, wTask.Body.String())
		}
		var tv store.TaskView
		_ = json.Unmarshal(wTask.Body.Bytes(), &tv)
		wRed := do(ctx, at, "POST", "/api/tasks/"+tv.ID+"/goal/redact", map[string]any{"goalVersion": tv.GoalVersion, "reason": "remove"}, "")
		if wRed.Code != http.StatusOK {
			t.Fatalf("redact goal: %d %s", wRed.Code, wRed.Body.String())
		}
		reTask := do(ctx, at, "POST", "/api/rooms/"+room.ID+"/tasks", map[string]any{
			"title": "Secret task",
			"goal": map[string]any{
				"outcome": goalSecret,
				"criteria": []map[string]any{
					{"name": "done", "text": "it is verified"},
				},
			},
		}, "redact-task-"+tag)
		if reTask.Code != http.StatusCreated || strings.Contains(reTask.Body.String(), goalSecret) {
			t.Fatalf("replayed task leaked redacted goal: code=%d body=%s", reTask.Code, reTask.Body.String())
		}

		// 5. Removed from locked room: Bob's same-key replay returns 404 without task title.
		b1 := do(ctx, bt, "POST", "/api/rooms/"+lk.ID+"/tasks", map[string]any{"title": "from inside"}, "lk-task-"+tag)
		if b1.Code != http.StatusCreated {
			t.Fatalf("bob task in locked room: %d %s", b1.Code, b1.Body.String())
		}
		if _, err := st.RemovePrivateRoomMember(ctx, lk.ID, alice.ID, bob.ID); err != nil {
			t.Fatal(err)
		}
		b2 := do(ctx, bt, "POST", "/api/rooms/"+lk.ID+"/tasks", map[string]any{"title": "from inside"}, "lk-task-"+tag)
		b3 := do(ctx, bt, "POST", "/api/rooms/"+lk.ID+"/tasks", map[string]any{"title": "from inside"}, "lk-task2-"+tag)
		if b2.Code != http.StatusNotFound || strings.Contains(b2.Body.String(), "from inside") || b3.Code != http.StatusNotFound {
			t.Fatalf("removed member replay leaked task: sameKey=%d(%s) newKey=%d", b2.Code, b2.Body.String(), b3.Code)
		}

		// 6. Early hourly limit check: new key at hourly cap fails fast (429) BEFORE reading body,
		// while replay of an already-committed key still returns 201.
		carol, err := st.UpsertUserBySubject(ctx, "h-c-"+tag, "Carol", "", "")
		if err != nil {
			t.Fatal(err)
		}
		if err := st.AddServerMember(ctx, sv.ID, carol.ID, "member"); err != nil {
			t.Fatal(err)
		}
		ct, err := st.CreateSession(ctx, carol.ID)
		if err != nil {
			t.Fatal(err)
		}
		fhCap := NewFileHandlers(st, fs, authSvc.UserFromRequest, FileLimits{
			MaxFileBytes: 5 << 20, MaxFilesPerUpload: 4,
			UserHourlyLimit: 1, UserQuotaBytes: 50 << 20, ServerQuotaBytes: 100 << 20,
		})
		capMux := http.NewServeMux()
		fhCap.Register(capMux)
		upCap := func(key string, rawBody io.Reader, contentType string) *httptest.ResponseRecorder {
			r := httptest.NewRequest("POST", "/api/rooms/"+room.ID+"/files", rawBody).WithContext(ctx)
			r.AddCookie(&http.Cookie{Name: "chattermax_session", Value: ct})
			r.Header.Set("Content-Type", contentType)
			if key != "" {
				r.Header.Set("Idempotency-Key", key)
			}
			w := httptest.NewRecorder()
			capMux.ServeHTTP(w, r)
			return w
		}
		makePNGForm := func() (bytes.Buffer, string) {
			var b bytes.Buffer
			mw := multipart.NewWriter(&b)
			fw, _ := mw.CreateFormFile("files", "cap.png")
			_, _ = fw.Write(makeTestPNGBytes(t, 80, 90, 100))
			_ = mw.Close()
			return b, mw.FormDataContentType()
		}
		capKey := "cap-key-" + tag
		b1Form, ct1 := makePNGForm()
		c1 := upCap(capKey, &b1Form, ct1)
		if c1.Code != http.StatusCreated {
			t.Fatalf("cap initial upload: %d %s", c1.Code, c1.Body.String())
		}
		// New key with invalid multipart body MUST fail fast with 429 BEFORE parsing body (not 400!).
		cNew := upCap("cap-new-"+tag, strings.NewReader("not-even-multipart"), "multipart/form-data; boundary=broken")
		if cNew.Code != http.StatusTooManyRequests {
			t.Fatalf("expected early 429 before body read for new key at hourly cap, got %d %s", cNew.Code, cNew.Body.String())
		}
		// Replay of already-committed key STILL returns 201 even while at hourly cap.
		b2Form, ct2 := makePNGForm()
		cReplay := upCap(capKey, &b2Form, ct2)
		if cReplay.Code != http.StatusCreated {
			t.Fatalf("expected 201 replay for committed key at hourly cap, got %d %s", cReplay.Code, cReplay.Body.String())
		}
	})

	// Part B: pool_max_conns=1 across EVERY single keyed endpoint (all 12 roads).
	t.Run("pool1_all_keyed_roads", func(t *testing.T) {
		pool, err := db.Open(ctx, dsn+sep+"pool_max_conns=1")
		if err != nil {
			t.Fatal(err)
		}
		defer pool.Close()
		if err := db.Migrate(ctx, pool, static.Migrations); err != nil {
			t.Fatal(err)
		}
		st := store.New(pool)
		tag := fmt.Sprintf("p1-%d", time.Now().UnixNano())

		alice, err := st.UpsertUserBySubject(ctx, "p1-a-"+tag, "Alice", "", "")
		if err != nil {
			t.Fatal(err)
		}
		bob, err := st.UpsertUserBySubject(ctx, "p1-b-"+tag, "Bob", "", "")
		if err != nil {
			t.Fatal(err)
		}
		sv, err := st.CreateServer(ctx, "p1-sv-"+tag, "S", alice.ID)
		if err != nil {
			t.Fatal(err)
		}
		if err := st.AddServerMember(ctx, sv.ID, bob.ID, "member"); err != nil {
			t.Fatal(err)
		}
		room, err := st.CreateRoom(ctx, sv.ID, "p1-r-"+tag, "general", "public", "", alice.ID)
		if err != nil {
			t.Fatal(err)
		}
		at, err := st.CreateSession(ctx, alice.ID)
		if err != nil {
			t.Fatal(err)
		}
		bt, err := st.CreateSession(ctx, bob.ID)
		if err != nil {
			t.Fatal(err)
		}
		pe, err := st.CreatePersona(ctx, sv.ID, alice.ID, "p1-p-"+tag, "Cora", "", "host")
		if err != nil {
			t.Fatal(err)
		}
		if err := st.GrantPersonaRoom(ctx, pe.ID, room.ID, alice.ID); err != nil {
			t.Fatal(err)
		}
		pk, err := st.MintPersonaKey(ctx, pe.ID, "k")
		if err != nil {
			t.Fatal(err)
		}

		authSvc := auth.NewService(st, auth.NewAuthenticator("dev", ""), "", false)
		api := New(st, "dev", nil)
		api.SetCardUserResolver(authSvc.UserFromRequest)
		prot := http.NewServeMux()
		api.Register(prot)
		root := http.NewServeMux()
		disk, err := filestore.NewDisk(t.TempDir(), 0)
		if err != nil {
			t.Fatal(err)
		}
		fh := NewFileHandlers(st, disk, authSvc.UserFromRequest, FileLimits{
			MaxFileBytes: 5 << 20, MaxFilesPerUpload: 4,
			UserHourlyLimit: 200, UserQuotaBytes: 50 << 20, ServerQuotaBytes: 100 << 20,
		})
		fh.Register(root)
		root.HandleFunc("POST /api/tasks/{id}/check", api.CheckTaskHandler)
		root.HandleFunc("POST /api/persona/tasks", api.PersonaCreateTaskHandler)
		root.HandleFunc("POST /api/persona/cards", api.PersonaCreateCardHandler)
		eh := NewCustomEmojiHandlers(st, disk, authSvc.UserFromRequest, CustomEmojiLimits{
			MaxPerServer: 100, UserHourlyLimit: 20, ServerQuotaBytes: 100 << 20,
		}, fh.Slots())
		eh.Register(root)
		root.Handle("/api/", authSvc.Required(prot))

		doTok := func(c context.Context, tok, method, path string, body any, key string) *httptest.ResponseRecorder {
			var b bytes.Buffer
			_ = json.NewEncoder(&b).Encode(body)
			r := httptest.NewRequest(method, path, &b).WithContext(c)
			r.AddCookie(&http.Cookie{Name: "chattermax_session", Value: tok})
			r.Header.Set("Content-Type", "application/json")
			if key != "" {
				r.Header.Set("Idempotency-Key", key)
			}
			w := httptest.NewRecorder()
			root.ServeHTTP(w, r)
			return w
		}
		do := func(c context.Context, method, path string, body any, key string) *httptest.ResponseRecorder {
			return doTok(c, at, method, path, body, key)
		}
		doP := func(c context.Context, path string, body any, key string) *httptest.ResponseRecorder {
			var b bytes.Buffer
			_ = json.NewEncoder(&b).Encode(body)
			r := httptest.NewRequest("POST", path, &b).WithContext(c)
			r.Header.Set("Content-Type", "application/json")
			r.Header.Set("Authorization", "Bearer "+pk)
			if key != "" {
				r.Header.Set("Idempotency-Key", key)
			}
			w := httptest.NewRecorder()
			root.ServeHTTP(w, r)
			return w
		}
		up := func(c context.Context, key string, col uint8) *httptest.ResponseRecorder {
			var b bytes.Buffer
			mw := multipart.NewWriter(&b)
			fw, _ := mw.CreateFormFile("files", "p.png")
			_, _ = fw.Write(makeTestPNGBytes(t, col, 1, 1))
			_ = mw.Close()
			r := httptest.NewRequest("POST", "/api/rooms/"+room.ID+"/files", &b).WithContext(c)
			r.AddCookie(&http.Cookie{Name: "chattermax_session", Value: at})
			r.Header.Set("Content-Type", mw.FormDataContentType())
			if key != "" {
				r.Header.Set("Idempotency-Key", key)
			}
			w := httptest.NewRecorder()
			root.ServeHTTP(w, r)
			return w
		}
		emo := func(c context.Context, key string) *httptest.ResponseRecorder {
			var b bytes.Buffer
			mw := multipart.NewWriter(&b)
			_ = mw.WriteField("name", "e"+tag[len(tag)-6:])
			fw, _ := mw.CreateFormFile("file", "e.png")
			_, _ = fw.Write(makeTestPNGBytes(t, 3, 3, 3))
			_ = mw.Close()
			r := httptest.NewRequest("POST", "/api/servers/"+sv.ID+"/emoji", &b).WithContext(c)
			r.AddCookie(&http.Cookie{Name: "chattermax_session", Value: at})
			r.Header.Set("Content-Type", mw.FormDataContentType())
			r.Header.Set("Idempotency-Key", key)
			w := httptest.NewRecorder()
			root.ServeHTTP(w, r)
			return w
		}

		u := up(ctx, "", 9)
		var ur struct {
			Attachments []store.Attachment `json:"attachments"`
		}
		_ = json.Unmarshal(u.Body.Bytes(), &ur)
		att := ur.Attachments[0].ID
		if _, err := st.InsertRoomMessageWithAttachments(ctx, room.ID, &alice.ID, nil, nil, "pic", []string{att}, nil); err != nil {
			t.Fatal(err)
		}
		tk := do(ctx, "POST", "/api/rooms/"+room.ID+"/tasks", map[string]any{
			"title": "t",
			"goal": map[string]any{
				"outcome": "ship it",
				"criteria": []map[string]any{
					{"name": "works", "text": "everything passes", "personDecides": true},
				},
			},
		}, "")
		if tk.Code != http.StatusCreated {
			t.Fatalf("seed task: %d %s", tk.Code, tk.Body.String())
		}
		var tv store.TaskView
		_ = json.Unmarshal(tk.Body.Bytes(), &tv)
		tk2 := do(ctx, "POST", "/api/rooms/"+room.ID+"/tasks", map[string]any{"title": "t2"}, "")
		var tv2 store.TaskView
		_ = json.Unmarshal(tk2.Body.Bytes(), &tv2)

		assertOK := func(name string, want int, fn func(c context.Context) *httptest.ResponseRecorder) *httptest.ResponseRecorder {
			t.Helper()
			c, cancel := context.WithTimeout(ctx, 3*time.Second)
			defer cancel()
			w := fn(c)
			if w.Code != want {
				t.Fatalf("pool=1 %s: want %d, got %d body=%s", name, want, w.Code, w.Body.String())
			}
			// Also verify immediate replay works cleanly on pool=1.
			c2, cancel2 := context.WithTimeout(ctx, 3*time.Second)
			defer cancel2()
			w2 := fn(c2)
			if w2.Code != want {
				t.Fatalf("pool=1 %s replay: want %d, got %d body=%s", name, want, w2.Code, w2.Body.String())
			}
			return w
		}

		assertOK("note", http.StatusCreated, func(c context.Context) *httptest.ResponseRecorder {
			return do(c, "POST", "/api/rooms/"+room.ID+"/attachments/"+att+"/notes", map[string]any{"xPct": 1, "yPct": 1, "body": "x"}, "one-note-"+tag)
		})
		assertOK("task", http.StatusCreated, func(c context.Context) *httptest.ResponseRecorder {
			return do(c, "POST", "/api/rooms/"+room.ID+"/tasks", map[string]any{"title": "k"}, "one-task-"+tag)
		})
		assertOK("task by agent", http.StatusCreated, func(c context.Context) *httptest.ResponseRecorder {
			return doP(c, "/api/persona/tasks", map[string]any{"roomId": room.ID, "title": "k"}, "one-ptask-"+tag)
		})
		assertOK("card by agent", http.StatusCreated, func(c context.Context) *httptest.ResponseRecorder {
			return doP(c, "/api/persona/cards", map[string]any{"roomId": room.ID, "title": "q", "text": "x", "choices": []string{"Yes", "No"}, "waitingOnIds": []string{alice.ID}}, "one-card-"+tag)
		})
		assertOK("task link", http.StatusOK, func(c context.Context) *httptest.ResponseRecorder {
			return do(c, "POST", "/api/tasks/"+tv.ID+"/links", map[string]any{"relation": "part_of", "targetKind": "task", "targetId": tv2.ID}, "one-link-"+tag)
		})
		hiW := assertOK("hand-in", http.StatusOK, func(c context.Context) *httptest.ResponseRecorder {
			return doTok(c, bt, "POST", "/api/tasks/"+tv.ID+"/handin", map[string]any{
				"summary": "done",
				"answers": []map[string]any{{"criterion": "works", "answer": "verified", "evidence": "all tests green"}},
			}, "one-hand-"+tag)
		})
		var tvAfterHandin store.TaskView
		_ = json.Unmarshal(hiW.Body.Bytes(), &tvAfterHandin)
		assertOK("check", http.StatusOK, func(c context.Context) *httptest.ResponseRecorder {
			return do(c, "POST", "/api/tasks/"+tv.ID+"/check", map[string]any{
				"goalVersion":   tvAfterHandin.GoalVersion,
				"handinVersion": tvAfterHandin.HandinVersion,
				"rev":           tvAfterHandin.Rev,
				"verdict":       "passed",
				"criteria":      []string{"works"},
				"note":          "ok",
			}, "one-check-"+tag)
		})
		assertOK("upload", http.StatusCreated, func(c context.Context) *httptest.ResponseRecorder {
			return up(c, "one-up-"+tag, 33)
		})
		assertOK("emoji", http.StatusCreated, func(c context.Context) *httptest.ResponseRecorder {
			return emo(c, "one-emoji-"+tag)
		})
		assertOK("room", http.StatusCreated, func(c context.Context) *httptest.ResponseRecorder {
			return do(c, "POST", "/api/servers/"+sv.ID+"/rooms", map[string]any{"name": "zone" + tag, "visibility": "private"}, "one-room-"+tag)
		})
		assertOK("server", http.StatusCreated, func(c context.Context) *httptest.ResponseRecorder {
			return do(c, "POST", "/api/servers", map[string]any{"name": "zsrv" + tag}, "one-srv-"+tag)
		})
		assertOK("agent", http.StatusCreated, func(c context.Context) *httptest.ResponseRecorder {
			return do(c, "POST", "/api/servers/"+sv.ID+"/personas", map[string]any{"displayName": "Dora" + tag}, "one-pers-"+tag)
		})
	})
}
