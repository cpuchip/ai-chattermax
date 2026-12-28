package httpapi

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/gif"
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
	onInsert   func()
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
	if m.onInsert != nil {
		fn := m.onInsert
		m.onInsert = nil
		fn()
	}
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
func (m *memEmojiDB) ListServerMembers(_ context.Context, sv string) ([]store.Member, error) {
	out := []store.Member{}
	prefix := sv + ":"
	for k, role := range m.roles {
		if strings.HasPrefix(k, prefix) {
			out = append(out, store.Member{UserID: strings.TrimPrefix(k, prefix), Role: role})
		}
	}
	return out, nil
}

type spyEmojiBroadcaster struct {
	events []string
	users  map[string]int
}

func (s *spyEmojiBroadcaster) BroadcastCustomEmojiChanged(serverID string, userIDs []string) {
	s.events = append(s.events, serverID)
	if s.users == nil {
		s.users = map[string]int{}
	}
	for _, uid := range userIDs {
		s.users[uid]++
	}
}

type memFS struct {
	data map[string][]byte
}

func (f *memFS) Put(_ context.Context, k string, r io.Reader, _ int64, _ string) error {
	if err := filestore.ValidateKey(k); err != nil {
		return err
	}
	b, _ := io.ReadAll(r)
	f.data[k] = b
	return nil
}
func (f *memFS) Get(_ context.Context, k string) (io.ReadCloser, error) {
	if err := filestore.ValidateKey(k); err != nil {
		return nil, err
	}
	b, ok := f.data[k]
	if !ok {
		return nil, filestore.ErrNotFound
	}
	return io.NopCloser(bytes.NewReader(b)), nil
}
func (f *memFS) Delete(ctx context.Context, k string) error {
	if err := filestore.ValidateKey(k); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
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
	spy := &spyEmojiBroadcaster{}
	h.SetBroadcaster(spy)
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

	// Digit-only names must be refused (point 4)
	rw = httptest.NewRecorder()
	mux.ServeHTTP(rw, uploadEmojiReq("s1", "30", tinyPNG(32, 32)))
	if rw.Code != http.StatusBadRequest {
		t.Fatalf("digit-only name = %d, want 400", rw.Code)
	}

	// Error prefixes must be stripped in user-facing responses (point 10)
	rw = httptest.NewRecorder()
	mux.ServeHTTP(rw, uploadEmojiReq("s1", "too-big", tinyPNG(300, 100)))
	if rw.Code != http.StatusRequestEntityTooLarge || strings.Contains(rw.Body.String(), "image dimensions exceed limit:") {
		t.Fatalf("oversized error prefix leaked: code=%d body=%s", rw.Code, rw.Body.String())
	}
	rw = httptest.NewRecorder()
	mux.ServeHTTP(rw, uploadEmojiReq("s1", "bad-svg", []byte(`<svg xmlns="http://www.w3.org/2000/svg"></svg>`)))
	if rw.Code != http.StatusBadRequest || strings.Contains(rw.Body.String(), "unsupported file type:") {
		t.Fatalf("unsupported error prefix leaked: code=%d body=%s", rw.Code, rw.Body.String())
	}

	// Animated GIF counts BOTH main bytes and still PNG bytes toward quota (point 8)
	pal := color.Palette{color.RGBA{255, 0, 0, 255}, color.RGBA{0, 0, 255, 255}}
	g := &gif.GIF{}
	for i := 0; i < 2; i++ {
		im := image.NewPaletted(image.Rect(0, 0, 16, 16), pal)
		im.SetColorIndex(0, 0, uint8(i))
		g.Image = append(g.Image, im)
		g.Delay = append(g.Delay, 10)
	}
	var gbuf bytes.Buffer
	_ = gif.EncodeAll(&gbuf, g)
	rw = httptest.NewRecorder()
	mux.ServeHTTP(rw, uploadEmojiReq("s1", "wave-gif", gbuf.Bytes()))
	if rw.Code != http.StatusCreated {
		t.Fatalf("gif upload = %d (%s), want 201", rw.Code, rw.Body.String())
	}
	for _, item := range db.items {
		if item.Name == "wave-gif" {
			mainLen := len(fs.data[item.StorageKey])
			stillLen := len(fs.data[item.StillKey])
			if stillLen == 0 || item.SizeBytes != mainLen+stillLen {
				t.Fatalf("gif SizeBytes=%d, want main(%d)+still(%d)=%d", item.SizeBytes, mainLen, stillLen, mainLen+stillLen)
			}
		}
	}

	// Cleanup runs with non-canceled context if sender disconnects during DB insert (point 6)
	ctx, cancel := context.WithCancel(context.Background())
	db.onInsert = cancel
	db.failNext = context.Canceled
	req = uploadEmojiReq("s1", "cancel-me", tinyPNG(32, 32)).WithContext(ctx)
	rw = httptest.NewRecorder()
	mux.ServeHTTP(rw, req)
	// Confirm no orphaned cancel-me blob remains
	if len(fs.data) != 2 { // only wave-gif main + still
		t.Fatalf("expected 2 blobs remaining after canceled insert, got %d", len(fs.data))
	}

	// Busy slot waits until freed instead of immediately returning 503 (point 9)
	slots := make(chan struct{}, 1)
	slots <- struct{}{}
	hWait := NewCustomEmojiHandlers(db, fs, func(_ *http.Request) (store.User, bool) {
		return store.User{ID: "owner", DisplayName: "owner"}, true
	}, CustomEmojiLimits{}, slots)
	muxWait := http.NewServeMux()
	hWait.Register(muxWait)
	go func() {
		time.Sleep(50 * time.Millisecond)
		<-slots
	}()
	rw = httptest.NewRecorder()
	muxWait.ServeHTTP(rw, uploadEmojiReq("s1", "waited-ok", tinyPNG(32, 32)))
	if rw.Code != http.StatusCreated {
		t.Fatalf("expected upload to wait for slot and succeed (201), got %d (%s)", rw.Code, rw.Body.String())
	}
	// Broadcast fired for add and remove to server members (not outsiders)
	if len(spy.events) < 3 || spy.users["outsider"] != 0 || spy.users["owner"] == 0 || spy.users["member"] == 0 {
		t.Fatalf("unexpected broadcast events=%v users=%v", spy.events, spy.users)
	}
}
