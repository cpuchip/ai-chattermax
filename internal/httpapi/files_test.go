package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cpuchip/ai-chattermax/internal/filestore"
	"github.com/cpuchip/ai-chattermax/internal/store"
)

type failingDeleteStore struct {
	filestore.Store
	fail bool
}

func (f *failingDeleteStore) Delete(ctx context.Context, key string) error {
	if f.fail {
		return io.ErrUnexpectedEOF
	}
	return f.Store.Delete(ctx, key)
}

type fakeFileDB struct {
	users       map[string]store.User
	personas    map[string]store.Persona // key -> persona
	userRooms   map[string]bool          // userID:roomID
	personaRoom map[string]bool          // personaID:roomID
	peopleOnly  map[string]bool          // roomID -> people_only
	serverOwner map[string]string        // roomID -> ownerUserID
	atts        map[string]store.StoredAttachment
	seq         int
}

func newFakeFileDB() *fakeFileDB {
	return &fakeFileDB{
		users:       map[string]store.User{"u1": {ID: "u1", DisplayName: "Alice"}, "u2": {ID: "u2", DisplayName: "Bob"}},
		personas:    map[string]store.Persona{"key_active": {ID: "p1", DisplayName: "Helper"}},
		userRooms:   map[string]bool{"u1:r1": true},
		personaRoom: map[string]bool{"p1:r1": true},
		peopleOnly:  map[string]bool{},
		serverOwner: map[string]string{"r1": "u2"},
		atts:        map[string]store.StoredAttachment{},
	}
}

func (f *fakeFileDB) ValidatePersonaKey(_ context.Context, rawKey string) (store.Persona, bool, error) {
	p, ok := f.personas[rawKey]
	return p, ok, nil
}
func (f *fakeFileDB) UserCanAccessRoom(_ context.Context, roomID, userID string) (bool, error) {
	return f.userRooms[userID+":"+roomID], nil
}
func (f *fakeFileDB) PersonaCanAccessRoom(_ context.Context, personaID, roomID string) (bool, error) {
	return f.personaRoom[personaID+":"+roomID], nil
}
func (f *fakeFileDB) CheckPersonaCanWriteRoom(_ context.Context, roomID, _ string) error {
	if f.peopleOnly[roomID] {
		return store.ErrPeopleOnlyRoom
	}
	return nil
}
func (f *fakeFileDB) ReservePendingAttachment(_ context.Context, in store.PendingAttachmentInput, limits store.AttachmentReserveLimits) (store.Attachment, error) {
	ub, uc, sb, _ := f.AttachmentUsageTotals(context.Background(), in.UploaderUserID, in.UploaderPersonaID, time.Now().Add(-time.Hour))
	if limits.UserHourlyLimit > 0 && uc+1 > limits.UserHourlyLimit {
		return store.Attachment{}, store.ErrHourlyLimitReached
	}
	if limits.UserQuotaBytes > 0 && ub+in.SizeBytes > limits.UserQuotaBytes {
		return store.Attachment{}, store.ErrUserQuotaReached
	}
	if limits.ServerQuotaBytes > 0 && sb+in.SizeBytes > limits.ServerQuotaBytes {
		return store.Attachment{}, store.ErrServerQuotaReached
	}
	f.seq++
	id := "att-" + string(rune('0'+f.seq))
	sa := store.StoredAttachment{
		Attachment: store.Attachment{
			ID:     id,
			Kind:   in.Kind,
			Name:   in.Name,
			MIME:   in.MIME,
			Size:   in.SizeBytes,
			URL:    "/api/files/" + id,
			Width:  in.Width,
			Height: in.Height,
		},
		RoomID:            in.RoomID,
		UploaderUserID:    in.UploaderUserID,
		UploaderPersonaID: in.UploaderPersonaID,
		StorageKey:        in.StorageKey,
		ThumbKey:          in.ThumbKey,
		ThumbMIME:         in.ThumbMIME,
		CreatedAt:         time.Now().UTC(),
	}
	f.atts[id] = sa
	return sa.Attachment, nil
}
func (f *fakeFileDB) SetAttachmentThumbKey(_ context.Context, id, thumbKey, thumbMIME string) error {
	sa, ok := f.atts[id]
	if !ok {
		return store.ErrAttachmentNotFound
	}
	sa.ThumbKey = thumbKey
	sa.ThumbMIME = thumbMIME
	sa.Attachment.ThumbURL = "/api/files/" + id + "/thumb"
	f.atts[id] = sa
	return nil
}
func (f *fakeFileDB) DeleteAttachmentRow(_ context.Context, id string) error {
	delete(f.atts, id)
	return nil
}
func (f *fakeFileDB) GetAttachment(_ context.Context, id string) (store.StoredAttachment, error) {
	sa, ok := f.atts[id]
	if !ok {
		return store.StoredAttachment{}, store.ErrAttachmentNotFound
	}
	return sa, nil
}
func (f *fakeFileDB) MarkAttachmentRemoved(_ context.Context, id string) (store.StoredAttachment, error) {
	sa, ok := f.atts[id]
	if !ok {
		return store.StoredAttachment{}, store.ErrAttachmentNotFound
	}
	now := time.Now().UTC()
	sa.RemovedAt = &now
	sa.Attachment.RemovedAt = &now
	f.atts[id] = sa
	return sa, nil
}
func (f *fakeFileDB) ClearAttachmentStorageKeys(_ context.Context, id string) error {
	sa, ok := f.atts[id]
	if !ok {
		return store.ErrAttachmentNotFound
	}
	sa.StorageKey = ""
	sa.ThumbKey = ""
	f.atts[id] = sa
	return nil
}
func (f *fakeFileDB) CanRemoveAttachment(_ context.Context, userID, personaID *string, att store.StoredAttachment) (bool, error) {
	if userID != nil && att.UploaderUserID != nil && *att.UploaderUserID == *userID {
		return true, nil
	}
	if personaID != nil && att.UploaderPersonaID != nil && *att.UploaderPersonaID == *personaID {
		return true, nil
	}
	if userID != nil && f.serverOwner[att.RoomID] == *userID {
		return true, nil
	}
	return false, nil
}
func (f *fakeFileDB) AttachmentUsageTotals(_ context.Context, uid, pid *string, _ time.Time) (int64, int, int64, error) {
	var ub, sb int64
	var uc int
	for _, a := range f.atts {
		size := a.Size
		if a.RemovedAt != nil {
			size = 0 // the space is free again, the hour still counts it
		}
		sb += size
		if (uid != nil && a.UploaderUserID != nil && *uid == *a.UploaderUserID) ||
			(pid != nil && a.UploaderPersonaID != nil && *pid == *a.UploaderPersonaID) {
			ub += size
			uc++
		}
	}
	return ub, uc, sb, nil
}

func makeSmallPNG(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 12, 12))
	img.Set(0, 0, color.RGBA{R: 200, G: 80, B: 60, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("png.Encode: %v", err)
	}
	return buf.Bytes()
}

func multipartUpload(t *testing.T, field, filename string, data []byte) (*bytes.Buffer, string) {
	t.Helper()
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	fw, err := mw.CreateFormFile(field, filename)
	if err != nil {
		t.Fatalf("CreateFormFile: %v", err)
	}
	_, _ = fw.Write(data)
	_ = mw.Close()
	return &body, mw.FormDataContentType()
}

func TestFileUploadDownloadRevocationRemovalAndHeaders(t *testing.T) {
	db := newFakeFileDB()
	fs, err := filestore.NewDisk(t.TempDir(), 0)
	if err != nil {
		t.Fatalf("NewDisk: %v", err)
	}
	userFromReq := func(r *http.Request) (store.User, bool) {
		if id := r.Header.Get("X-Test-User"); id != "" {
			u, ok := db.users[id]
			return u, ok
		}
		return store.User{}, false
	}
	fh := NewFileHandlers(db, fs, userFromReq, FileLimits{
		MaxFileBytes:       1024 * 1024,
		UserQuotaBytes:     10 * 1024 * 1024,
		UserHourlyLimit:    20,
		ServerQuotaBytes:   50 * 1024 * 1024,
		StrictOriginChecks: true,
	})
	mux := http.NewServeMux()
	fh.Register(mux)

	// 1. Cross-origin POST must be rejected.
	body, ct := multipartUpload(t, "files", "pic.png", makeSmallPNG(t))
	req := httptest.NewRequest(http.MethodPost, "https://chat.example.test/api/rooms/r1/files", body)
	req.Host = "chat.example.test"
	req.Header.Set("Origin", "https://evil.example")
	req.Header.Set("Content-Type", ct)
	req.Header.Set("X-Test-User", "u1")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("cross-origin upload: got %d want 403", rec.Code)
	}

	// 2. Valid human upload of PNG succeeds.
	body, ct = multipartUpload(t, "files", "pic.png", makeSmallPNG(t))
	req = httptest.NewRequest(http.MethodPost, "https://chat.example.test/api/rooms/r1/files", body)
	req.Host = "chat.example.test"
	req.Header.Set("Origin", "https://chat.example.test")
	req.Header.Set("Content-Type", ct)
	req.Header.Set("X-Test-User", "u1")
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("upload png: got %d body=%s", rec.Code, rec.Body.String())
	}
	var upResp struct {
		Attachments []store.Attachment `json:"attachments"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &upResp); err != nil || len(upResp.Attachments) != 1 {
		t.Fatalf("decode upload resp: %v %s", err, rec.Body.String())
	}
	attID := upResp.Attachments[0].ID

	// 3. Persona with active key (header only — query ?key= must be refused) and room grant can fetch; safe headers set.
	mid := "msg-1"
	sa := db.atts[attID]
	sa.MessageID = &mid
	db.atts[attID] = sa

	req = httptest.NewRequest(http.MethodGet, "https://chat.example.test/api/files/"+attID+"?key=key_active", nil)
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("query-string ?key= must be refused on file routes: got %d want 401", rec.Code)
	}

	req = httptest.NewRequest(http.MethodGet, "https://chat.example.test/api/files/"+attID, nil)
	req.Header.Set("Authorization", "Bearer key_active")
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("persona fetch: got %d", rec.Code)
	}
	if rec.Header().Get("Content-Length") == "" {
		t.Fatalf("missing Content-Length header on download")
	}
	if rec.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("missing nosniff header")
	}
	if !strings.Contains(rec.Header().Get("Cache-Control"), "no-store") {
		t.Fatalf("missing private no-store Cache-Control: %q", rec.Header().Get("Cache-Control"))
	}
	if !strings.Contains(rec.Header().Get("Content-Security-Policy"), "sandbox") {
		t.Fatalf("missing sandbox CSP: %q", rec.Header().Get("Content-Security-Policy"))
	}

	// 4. Revoking the persona's channel grant immediately blocks fetch.
	delete(db.personaRoom, "p1:r1")
	req = httptest.NewRequest(http.MethodGet, "https://chat.example.test/api/files/"+attID, nil)
	req.Header.Set("Authorization", "Bearer key_active")
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("fetch after channel revoke: got %d want 403", rec.Code)
	}

	// 5. Revoking the persona key immediately returns 401.
	db.personaRoom["p1:r1"] = true
	delete(db.personas, "key_active")
	req = httptest.NewRequest(http.MethodGet, "https://chat.example.test/api/files/"+attID, nil)
	req.Header.Set("Authorization", "Bearer key_active")
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("fetch after key revoke: got %d want 401", rec.Code)
	}

	// 6. SVG upload is served as attachment (never inline).
	body, ct = multipartUpload(t, "files", "xss.svg", []byte("<svg><script>alert(1)</script></svg>"))
	req = httptest.NewRequest(http.MethodPost, "https://chat.example.test/api/rooms/r1/files", body)
	req.Host = "chat.example.test"
	req.Header.Set("Origin", "https://chat.example.test")
	req.Header.Set("Content-Type", ct)
	req.Header.Set("X-Test-User", "u1")
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("upload svg: got %d %s", rec.Code, rec.Body.String())
	}
	var svgResp struct {
		Attachments []store.Attachment `json:"attachments"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &svgResp)
	req = httptest.NewRequest(http.MethodGet, "https://chat.example.test/api/files/"+svgResp.Attachments[0].ID, nil)
	req.Header.Set("X-Test-User", "u1")
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if !strings.HasPrefix(rec.Header().Get("Content-Disposition"), "attachment;") {
		t.Fatalf("SVG must be served as attachment, got %q", rec.Header().Get("Content-Disposition"))
	}

	// 7. Sender removes the PNG -> object deleted from store, subsequent fetch is 410 Gone.
	req = httptest.NewRequest(http.MethodDelete, "https://chat.example.test/api/files/"+attID, nil)
	req.Host = "chat.example.test"
	req.Header.Set("Origin", "https://chat.example.test")
	req.Header.Set("X-Test-User", "u1")
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("remove file: got %d %s", rec.Code, rec.Body.String())
	}
	req = httptest.NewRequest(http.MethodGet, "https://chat.example.test/api/files/"+attID, nil)
	req.Header.Set("X-Test-User", "u1")
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusGone {
		t.Fatalf("fetch after remove: got %d want 410", rec.Code)
	}
	_, _ = io.Copy(io.Discard, rec.Body)
}

func TestFileRemovalKeepsKeyWhenStoreFailsAndInvalidIDIs404(t *testing.T) {
	db := newFakeFileDB()
	disk, err := filestore.NewDisk(t.TempDir(), 0)
	if err != nil {
		t.Fatalf("NewDisk: %v", err)
	}
	fds := &failingDeleteStore{Store: disk}
	userFromReq := func(r *http.Request) (store.User, bool) {
		if id := r.Header.Get("X-Test-User"); id != "" {
			u, ok := db.users[id]
			return u, ok
		}
		return store.User{}, false
	}
	fh := NewFileHandlers(db, fds, userFromReq, FileLimits{MaxFileBytes: 1024 * 1024})
	mux := http.NewServeMux()
	fh.Register(mux)

	// Nonsense id -> 404 (not 500).
	req := httptest.NewRequest(http.MethodGet, "https://chat.example.test/api/files/nonsense", nil)
	req.Header.Set("X-Test-User", "u1")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("invalid id: got %d want 404", rec.Code)
	}

	// Upload then fail Delete -> 503 and storage key is preserved for retry!
	body, ct := multipartUpload(t, "files", "keep.txt", []byte("hello"))
	req = httptest.NewRequest(http.MethodPost, "https://chat.example.test/api/rooms/r1/files", body)
	req.Header.Set("Content-Type", ct)
	req.Header.Set("X-Test-User", "u1")
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	var upResp struct {
		Attachments []store.Attachment `json:"attachments"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &upResp)
	id := upResp.Attachments[0].ID

	fds.fail = true
	req = httptest.NewRequest(http.MethodDelete, "https://chat.example.test/api/files/"+id, nil)
	req.Header.Set("X-Test-User", "u1")
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("delete while store down: got %d want 503", rec.Code)
	}
	if db.atts[id].StorageKey == "" {
		t.Fatal("storage key must remain in DB when store delete fails")
	}

	// Retry once store recovers -> 200 and key cleared.
	fds.fail = false
	req = httptest.NewRequest(http.MethodDelete, "https://chat.example.test/api/files/"+id, nil)
	req.Header.Set("X-Test-User", "u1")
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("retry delete: got %d want 200", rec.Code)
	}
	if db.atts[id].StorageKey != "" {
		t.Fatal("storage key should be cleared after successful delete")
	}
}

func TestPendingUploadHiddenFromOtherMembers(t *testing.T) {
	db := newFakeFileDB()
	db.userRooms["u2:r1"] = true
	disk, _ := filestore.NewDisk(t.TempDir(), 0)
	userFromReq := func(r *http.Request) (store.User, bool) {
		u, ok := db.users[r.Header.Get("X-Test-User")]
		return u, ok
	}
	fh := NewFileHandlers(db, disk, userFromReq, FileLimits{MaxFileBytes: 1024 * 1024})
	mux := http.NewServeMux()
	fh.Register(mux)

	body, ct := multipartUpload(t, "files", "draft.txt", []byte("secret draft"))
	req := httptest.NewRequest(http.MethodPost, "https://chat.example.test/api/rooms/r1/files", body)
	req.Header.Set("Content-Type", ct)
	req.Header.Set("X-Test-User", "u1")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	var upResp struct {
		Attachments []store.Attachment `json:"attachments"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &upResp)
	id := upResp.Attachments[0].ID

	// Another room member cannot fetch an unsent pending upload.
	req = httptest.NewRequest(http.MethodGet, "https://chat.example.test/api/files/"+id, nil)
	req.Header.Set("X-Test-User", "u2")
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("other member reading pending upload: got %d want 403", rec.Code)
	}
	// Uploader can read it.
	req = httptest.NewRequest(http.MethodGet, "https://chat.example.test/api/files/"+id, nil)
	req.Header.Set("X-Test-User", "u1")
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("uploader reading own pending upload: got %d want 200", rec.Code)
	}
}

// An upload waits for a slot before it reads a file into memory, and says so
// in a plain sentence when none comes free.
func TestUploadWaitsForSlot(t *testing.T) {
	db := newFakeFileDB()
	fs, err := filestore.NewDisk(t.TempDir(), 0)
	if err != nil {
		t.Fatalf("NewDisk: %v", err)
	}
	fh := NewFileHandlers(db, fs, func(*http.Request) (store.User, bool) { return db.users["u1"], true }, FileLimits{})
	fh.slotWait = 50 * time.Millisecond
	mux := http.NewServeMux()
	fh.Register(mux)
	send := func() *httptest.ResponseRecorder {
		body, ct := multipartUpload(t, "files", "a.txt", []byte("hello"))
		req := httptest.NewRequest(http.MethodPost, "/api/rooms/r1/files", body)
		req.Header.Set("Content-Type", ct)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}
	for range uploadSlots {
		fh.slots <- struct{}{}
	}
	if rec := send(); rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "try again") {
		t.Fatalf("all slots taken: got %d %s", rec.Code, rec.Body)
	}
	<-fh.slots
	for range uploadSlots + 2 { // each gives its slot back
		if rec := send(); rec.Code != http.StatusCreated {
			t.Fatalf("a slot is free: got %d %s", rec.Code, rec.Body)
		}
	}
}

func TestPausedPersonaCannotRemoveFile(t *testing.T) {
	db := newFakeFileDB()
	fs, err := filestore.NewDisk(t.TempDir(), 0)
	if err != nil {
		t.Fatalf("NewDisk: %v", err)
	}
	fh := NewFileHandlers(db, fs, func(*http.Request) (store.User, bool) { return store.User{}, false }, FileLimits{})
	mux := http.NewServeMux()
	fh.Register(mux)

	// Upload while active.
	body, ct := multipartUpload(t, "files", "note.txt", []byte("hello"))
	upReq := httptest.NewRequest(http.MethodPost, "/api/rooms/r1/files", body)
	upReq.Header.Set("Content-Type", ct)
	upReq.Header.Set("Authorization", "Bearer key_active")
	upRec := httptest.NewRecorder()
	mux.ServeHTTP(upRec, upReq)
	if upRec.Code != http.StatusCreated {
		t.Fatalf("upload while active: got %d %s", upRec.Code, upRec.Body.String())
	}
	var upResp struct {
		Attachments []store.Attachment `json:"attachments"`
	}
	_ = json.Unmarshal(upRec.Body.Bytes(), &upResp)
	if len(upResp.Attachments) != 1 {
		t.Fatalf("expected 1 attachment, got %d", len(upResp.Attachments))
	}
	attID := upResp.Attachments[0].ID

	// Pause the persona -> DELETE must be refused with 403 and leave file intact.
	p := db.personas["key_active"]
	p.Paused = true
	db.personas["key_active"] = p

	delReq := httptest.NewRequest(http.MethodDelete, "/api/files/"+attID, nil)
	delReq.Header.Set("Authorization", "Bearer key_active")
	delRec := httptest.NewRecorder()
	mux.ServeHTTP(delRec, delReq)
	if delRec.Code != http.StatusForbidden {
		t.Fatalf("DELETE while paused: got %d (%s), want 403", delRec.Code, delRec.Body.String())
	}
	if db.atts[attID].RemovedAt != nil {
		t.Fatalf("attachment was marked removed while persona was paused")
	}

	// Unpause -> DELETE succeeds.
	p.Paused = false
	db.personas["key_active"] = p
	delRec2 := httptest.NewRecorder()
	mux.ServeHTTP(delRec2, delReq)
	if delRec2.Code != http.StatusOK {
		t.Fatalf("DELETE after unpause: got %d (%s), want 200", delRec2.Code, delRec2.Body.String())
	}
}
