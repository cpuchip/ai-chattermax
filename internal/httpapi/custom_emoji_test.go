package httpapi

import (
	"bytes"
	"context"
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

type memEmojiDB struct {
	policy     string
	roles      map[string]string // "server:user" -> role
	items      map[string]store.CustomEmoji
	removedIDs []string
	clearedIDs []string
	failNext   error
	nextSeq    int
}

func (m *memEmojiDB) ValidatePersonaKey(_ context.Context, key string) (store.Persona, bool, error) {
	if key == "agent-s1" {
		return store.Persona{ID: "p1", ServerID: "s1", DisplayName: "Bot"}, true, nil
	}
	return store.Persona{}, false, nil
}
func (m *memEmojiDB) ServerRoleForUser(_ context.Context, sv, u string) (string, bool, error) {
	r, ok := m.roles[sv+":"+u]
	return r, ok, nil
}
func (m *memEmojiDB) GetCustomEmojiPolicy(_ context.Context, _ string) (string, error) {
	return m.policy, nil
}
func (m *memEmojiDB) SetCustomEmojiPolicy(_ context.Context, _, p string) error {
	m.policy = p
	return nil
}
func (m *memEmojiDB) ListCustomEmoji(_ context.Context, sv string) ([]store.CustomEmoji, error) {
	out := []store.CustomEmoji{}
	for _, e := range m.items {
		if e.ServerID == sv && e.RemovedAt == nil {
			out = append(out, e)
		}
	}
	return out, nil
}
func (m *memEmojiDB) GetCustomEmoji(_ context.Context, sv, id string) (store.CustomEmoji, error) {
	e, ok := m.items[id]
	if !ok || e.ServerID != sv {
		return store.CustomEmoji{}, store.ErrCustomEmojiNotFound
	}
	return e, nil
}
func (m *memEmojiDB) InsertCustomEmoji(_ context.Context, in store.CustomEmojiInsertInput, _ store.CustomEmojiLimits) (store.CustomEmoji, error) {
	if m.failNext != nil {
		err := m.failNext
		m.failNext = nil
		return store.CustomEmoji{}, err
	}
	m.nextSeq++
	id := "e" + string(rune('0'+m.nextSeq))
	by := in.CreatedBy
	e := store.CustomEmoji{
		ID: id, ServerID: in.ServerID, Name: in.Name, MIME: in.MIME, SizeBytes: in.SizeBytes,
		Width: in.Width, Height: in.Height, Animated: in.Animated, StorageKey: in.StorageKey,
		StillKey: in.StillKey, CreatedBy: &by, CreatedAt: time.Now(),
	}
	m.items[id] = e
	return e, nil
}
func (m *memEmojiDB) MarkCustomEmojiRemoved(_ context.Context, sv, id string) (store.CustomEmoji, error) {
	e, ok := m.items[id]
	if !ok || e.ServerID != sv {
		return store.CustomEmoji{}, store.ErrCustomEmojiNotFound
	}
	now := time.Now()
	e.RemovedAt = &now
	m.items[id] = e
	m.removedIDs = append(m.removedIDs, id)
	return e, nil
}
func (m *memEmojiDB) ClearCustomEmojiStorageKeys(_ context.Context, id string) error {
	e := m.items[id]
	e.StorageKey = ""
	e.StillKey = ""
	m.items[id] = e
	m.clearedIDs = append(m.clearedIDs, id)
	return nil
}

type memFS struct {
	data map[string][]byte
}

func (f *memFS) Put(_ context.Context, k string, r io.Reader, _ int64, _ string) error {
	b, _ := io.ReadAll(r)
	f.data[k] = b
	return nil
}
func (f *memFS) Get(_ context.Context, k string) (io.ReadCloser, error) {
	b, ok := f.data[k]
	if !ok {
		return nil, filestore.ErrNotFound
	}
	return io.NopCloser(bytes.NewReader(b)), nil
}
func (f *memFS) Delete(_ context.Context, k string) error {
	delete(f.data, k)
	return nil
}
func (f *memFS) Health(_ context.Context) error { return nil }

func tinyPNG(w, h int) []byte {
	im := image.NewRGBA(image.Rect(0, 0, w, h))
	im.Set(0, 0, color.RGBA{255, 128, 0, 255})
	var buf bytes.Buffer
	_ = png.Encode(&buf, im)
	return buf.Bytes()
}

func uploadEmojiReq(serverID, name string, data []byte) *http.Request {
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	_ = mw.WriteField("name", name)
	fw, _ := mw.CreateFormFile("file", name+".png")
	_, _ = fw.Write(data)
	_ = mw.Close()
	req := httptest.NewRequest("POST", "/api/servers/"+serverID+"/emoji", &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	return req
}

func TestCustomEmojiPermissionsAndLifecycle(t *testing.T) {
	db := &memEmojiDB{
		policy: "members",
		roles: map[string]string{
			"s1:owner":  "owner",
			"s1:member": "member",
			"s1:other":  "member",
		},
		items: map[string]store.CustomEmoji{},
	}
	fs := &memFS{data: map[string][]byte{}}
	curUser := ""
	h := NewCustomEmojiHandlers(db, fs, func(_ *http.Request) (store.User, bool) {
		if curUser == "" {
			return store.User{}, false
		}
		return store.User{ID: curUser, DisplayName: curUser}, true
	}, CustomEmojiLimits{}, nil)
	mux := http.NewServeMux()
	h.Register(mux)

	// Non-member gets 404 on list and upload
	curUser = "outsider"
	rw := httptest.NewRecorder()
	mux.ServeHTTP(rw, httptest.NewRequest("GET", "/api/servers/s1/emoji", nil))
	if rw.Code != http.StatusNotFound {
		t.Fatalf("outsider list = %d, want 404", rw.Code)
	}

	// Agent cannot add or remove (403), but can list (200)
	rw = httptest.NewRecorder()
	req := uploadEmojiReq("s1", "yay-fox", tinyPNG(32, 32))
	req.Header.Set("Authorization", "Bearer agent-s1")
	mux.ServeHTTP(rw, req)
	if rw.Code != http.StatusForbidden {
		t.Fatalf("agent upload = %d, want 403", rw.Code)
	}

	// Human member can add under default "members" policy
	curUser = "member"
	rw = httptest.NewRecorder()
	mux.ServeHTTP(rw, uploadEmojiReq("s1", "yay-fox", tinyPNG(32, 32)))
	if rw.Code != http.StatusCreated {
		t.Fatalf("member upload = %d (%s), want 201", rw.Code, rw.Body.String())
	}
	if len(fs.data) != 1 {
		t.Fatalf("expected 1 stored blob, got %d", len(fs.data))
	}

	// Another plain member cannot remove someone else's emoji (403)
	curUser = "other"
	rw = httptest.NewRecorder()
	mux.ServeHTTP(rw, httptest.NewRequest("DELETE", "/api/servers/s1/emoji/e1", nil))
	if rw.Code != http.StatusForbidden {
		t.Fatalf("other member delete = %d, want 403", rw.Code)
	}

	// Owner switching policy to owner_admin blocks plain member uploads (403)
	curUser = "owner"
	rw = httptest.NewRecorder()
	polReq := httptest.NewRequest("PUT", "/api/servers/s1/emoji/policy", strings.NewReader(`{"policy":"owner_admin"}`))
	mux.ServeHTTP(rw, polReq)
	if rw.Code != http.StatusOK {
		t.Fatalf("owner set policy = %d, want 200", rw.Code)
	}
	curUser = "member"
	rw = httptest.NewRecorder()
	mux.ServeHTTP(rw, uploadEmojiReq("s1", "second-one", tinyPNG(32, 32)))
	if rw.Code != http.StatusForbidden {
		t.Fatalf("member upload under owner_admin = %d, want 403", rw.Code)
	}

	// Creator removes own emoji: marked removed first, blob deleted, keys cleared
	rw = httptest.NewRecorder()
	mux.ServeHTTP(rw, httptest.NewRequest("DELETE", "/api/servers/s1/emoji/e1", nil))
	if rw.Code != http.StatusOK {
		t.Fatalf("creator delete = %d, want 200", rw.Code)
	}
	if len(fs.data) != 0 || len(db.removedIDs) != 1 || len(db.clearedIDs) != 1 {
		t.Fatalf("unexpected cleanup state: blobs=%d removed=%v cleared=%v", len(fs.data), db.removedIDs, db.clearedIDs)
	}

	// Insert failure cleans up orphan blob written before DB lock
	curUser = "owner"
	db.failNext = store.ErrCustomEmojiLimitReached
	rw = httptest.NewRecorder()
	mux.ServeHTTP(rw, uploadEmojiReq("s1", "over-cap", tinyPNG(32, 32)))
	if rw.Code != http.StatusConflict {
		t.Fatalf("over cap = %d, want 409", rw.Code)
	}
	if len(fs.data) != 0 {
		t.Fatalf("orphan blob leaked after DB failure: %d", len(fs.data))
	}
}
