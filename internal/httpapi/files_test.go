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

type fakeFileDB struct {
	users       map[string]store.User
	personas    map[string]store.Persona // key -> persona
	userRooms   map[string]bool          // userID:roomID
	personaRoom map[string]bool          // personaID:roomID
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
		serverOwner: map[string]string{"r1": "u2"},
		atts:        map[string]store.StoredAttachment{},
	}
}

func (f *fakeFileDB) ValidatePersonaKey(_ context.Context, rawKey string) (store.Persona, bool, error) {
	p, ok := f.personas[rawKey]
	return p, ok, nil
}
func (f *fakeFileDB) CanUserAccessRoom(_ context.Context, userID, roomID string) (bool, error) {
	return f.userRooms[userID+":"+roomID], nil
}
func (f *fakeFileDB) PersonaCanAccessRoom(_ context.Context, personaID, roomID string) (bool, error) {
	return f.personaRoom[personaID+":"+roomID], nil
}
func (f *fakeFileDB) CreatePendingAttachment(_ context.Context, in store.PendingAttachmentInput) (store.Attachment, error) {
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
	if in.ThumbKey != "" {
		sa.Attachment.ThumbURL = "/api/files/" + id + "/thumb"
	}
	f.atts[id] = sa
	return sa.Attachment, nil
}
func (f *fakeFileDB) GetAttachment(_ context.Context, id string) (store.StoredAttachment, error) {
	sa, ok := f.atts[id]
	if !ok {
		return store.StoredAttachment{}, filestore.ErrNotFound
	}
	return sa, nil
}
func (f *fakeFileDB) MarkAttachmentRemoved(_ context.Context, id string) (store.StoredAttachment, error) {
	sa, ok := f.atts[id]
	if !ok {
		return store.StoredAttachment{}, filestore.ErrNotFound
	}
	now := time.Now().UTC()
	sa.RemovedAt = &now
	sa.Attachment.RemovedAt = &now
	f.atts[id] = sa
	return sa, nil
}
func (f *fakeFileDB) CanUserRemoveAttachment(_ context.Context, userID string, att store.StoredAttachment) (bool, error) {
	if att.UploaderUserID != nil && *att.UploaderUserID == userID {
		return true, nil
	}
	return f.serverOwner[att.RoomID] == userID, nil
}
func (f *fakeFileDB) AttachmentUsageTotals(_ context.Context, uid, pid *string, _ time.Time) (int64, int, int64, error) {
	var ub, sb int64
	var uc int
	for _, a := range f.atts {
		if a.RemovedAt != nil {
			continue
		}
		sb += a.Size
		if (uid != nil && a.UploaderUserID != nil && *uid == *a.UploaderUserID) ||
			(pid != nil && a.UploaderPersonaID != nil && *pid == *a.UploaderPersonaID) {
			ub += a.Size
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

	// 3. Persona with active key and room grant can fetch; safe headers set.
	req = httptest.NewRequest(http.MethodGet, "https://chat.example.test/api/files/"+attID, nil)
	req.Header.Set("Authorization", "Bearer key_active")
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("persona fetch: got %d", rec.Code)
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
