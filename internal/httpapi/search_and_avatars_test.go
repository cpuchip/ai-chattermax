package httpapi

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/cpuchip/ai-chattermax/internal/auth"
	"github.com/cpuchip/ai-chattermax/internal/dnd"
	"github.com/cpuchip/ai-chattermax/internal/filestore"
	"github.com/cpuchip/ai-chattermax/internal/gateway"
	"github.com/cpuchip/ai-chattermax/internal/media"
	"github.com/cpuchip/ai-chattermax/internal/store"
	"github.com/jackc/pgx/v5/pgxpool"
)

func setupSearchAndAvatarEnv(t *testing.T, authMode string) (*store.Store, *pgxpool.Pool, *httptest.Server, filestore.Store, func()) {
	t.Helper()
	dsn := os.Getenv("CHATTERMAX_TEST_DSN")
	if dsn == "" {
		dsn = os.Getenv("TEST_DATABASE_URL")
	}
	if dsn == "" {
		t.Skip("CHATTERMAX_TEST_DSN / TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatalf("pgxpool.New: %v", err)
	}
	files, err := filepath.Glob(filepath.Join("..", "..", "migrations", "*.sql"))
	if err != nil || len(files) == 0 {
		pool.Close()
		t.Fatalf("glob migrations: %v", err)
	}
	sort.Strings(files)
	conn, err := pool.Acquire(ctx)
	if err != nil {
		pool.Close()
		t.Fatalf("acquire: %v", err)
	}
	if _, err := conn.Exec(ctx, `SELECT pg_advisory_lock(7384629)`); err != nil {
		conn.Release()
		pool.Close()
		t.Fatalf("advisory lock: %v", err)
	}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			_, _ = conn.Exec(ctx, `SELECT pg_advisory_unlock(7384629)`)
			conn.Release()
			pool.Close()
			t.Fatalf("read %s: %v", f, err)
		}
		if _, err := conn.Exec(ctx, string(b)); err != nil {
			_, _ = conn.Exec(ctx, `SELECT pg_advisory_unlock(7384629)`)
			conn.Release()
			pool.Close()
			t.Fatalf("apply %s: %v", f, err)
		}
	}
	_, _ = conn.Exec(ctx, `SELECT pg_advisory_unlock(7384629)`)
	conn.Release()

	st := store.New(pool)
	authSvc := auth.NewService(st, auth.NewAuthenticator(authMode, ""), "", false)
	hub := gateway.NewHub()
	fstore, err := filestore.NewDisk(t.TempDir(), 0)
	if err != nil {
		pool.Close()
		t.Fatalf("filestore: %v", err)
	}

	api := New(st, authMode, dnd.New("", ""))
	api.SetAccessSyncer(hub)
	api.SetFileStore(fstore)

	protected := http.NewServeMux()
	protected.HandleFunc("GET /api/me", authSvc.MeHandler)
	api.Register(protected)

	root := http.NewServeMux()
	root.HandleFunc("GET /api/persona/search", api.PersonaSearchHandler)
	root.Handle("/api/", authSvc.Required(protected))

	srv := httptest.NewServer(root)
	return st, pool, srv, fstore, func() {
		srv.Close()
		pool.Close()
	}
}

func makeTestPNG(t *testing.T, w, h int, c color.RGBA) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("png.Encode: %v", err)
	}
	return buf.Bytes()
}

// makeTestJPEGWithExif embeds an APP1 Exif marker carrying a sentinel string
// ("SecretGPSMarker") right after SOI so tests can prove ProcessAvatar strips it.
func makeTestJPEGWithExif(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.RGBA{R: 40, G: 120, B: 200, A: 255})
		}
	}
	var raw bytes.Buffer
	if err := jpeg.Encode(&raw, img, &jpeg.Options{Quality: 90}); err != nil {
		t.Fatalf("jpeg.Encode: %v", err)
	}
	b := raw.Bytes()
	payload := append([]byte("Exif\x00\x00"), []byte("SecretGPSMarker-40.7128N")...)
	var out bytes.Buffer
	out.Write(b[:2]) // SOI 0xFF 0xD8
	out.Write([]byte{0xFF, 0xE1})
	var segLen [2]byte
	binary.BigEndian.PutUint16(segLen[:], uint16(len(payload)+2))
	out.Write(segLen[:])
	out.Write(payload)
	out.Write(b[2:])
	return out.Bytes()
}

func doSearchReq(t *testing.T, srv *httptest.Server, method, path, cookieTok, bearer, origin string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(method, srv.URL+path, nil)
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	if cookieTok != "" {
		req.AddCookie(&http.Cookie{Name: "chattermax_session", Value: cookieTok})
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("Do %s %s: %v", method, path, err)
	}
	return resp
}

func doAvatarUpload(t *testing.T, srv *httptest.Server, cookieTok, bearer, origin, filename string, data []byte) *http.Response {
	t.Helper()
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	part, err := mw.CreateFormFile("file", filename)
	if err != nil {
		t.Fatalf("CreateFormFile: %v", err)
	}
	if _, err := part.Write(data); err != nil {
		t.Fatalf("part.Write: %v", err)
	}
	_ = mw.Close()

	req, err := http.NewRequest("POST", srv.URL+"/api/me/avatar", &body)
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	if cookieTok != "" {
		req.AddCookie(&http.Cookie{Name: "chattermax_session", Value: cookieTok})
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST /api/me/avatar: %v", err)
	}
	return resp
}

func TestCrossRoomSearchAndPersonaSearch(t *testing.T) {
	st, pool, srv, _, cleanup := setupSearchAndAvatarEnv(t, "dev")
	defer cleanup()

	ctx := context.Background()
	uniq := func(p string) string { return fmt.Sprintf("%s-%d", p, time.Now().UnixNano()) }

	alice, _ := st.UpsertUserBySubject(ctx, uniq("dev:salice"), "Alice", "", "")
	bob, _ := st.UpsertUserBySubject(ctx, uniq("dev:sbob"), "Bob", "", "")
	outsider, _ := st.UpsertUserBySubject(ctx, uniq("dev:sout"), "Cora", "", "")

	sv, err := st.CreateServer(ctx, uniq("srv-srch"), "Search Ship", alice.ID)
	if err != nil {
		t.Fatalf("CreateServer: %v", err)
	}
	_ = st.AddServerMember(ctx, sv.ID, bob.ID, "member")

	pubRoom, err := st.CreateRoom(ctx, sv.ID, uniq("pub"), "general", "public", "", alice.ID)
	if err != nil {
		t.Fatalf("CreateRoom pub: %v", err)
	}
	pubRoom2, err := st.CreateRoom(ctx, sv.ID, uniq("pub2"), "harbor", "public", "", alice.ID)
	if err != nil {
		t.Fatalf("CreateRoom pub2: %v", err)
	}
	vault, err := st.CreateRoom(ctx, sv.ID, uniq("vault"), "vault", "private", "", alice.ID)
	if err != nil {
		t.Fatalf("CreateRoom vault: %v", err)
	}
	_ = st.AddRoomMember(ctx, vault.ID, alice.ID, "moderator")

	quill, err := st.CreatePersona(ctx, sv.ID, alice.ID, uniq("quill"), "Quill", "", "quill-host")
	if err != nil {
		t.Fatalf("CreatePersona: %v", err)
	}
	quillKey, err := st.MintPersonaKey(ctx, quill.ID, "test")
	if err != nil {
		t.Fatalf("MintPersonaKey: %v", err)
	}
	// Grant Quill ONLY to pubRoom (NOT pubRoom2 and NOT vault).
	if err := st.GrantPersonaRoom(ctx, quill.ID, pubRoom.ID, alice.ID); err != nil {
		t.Fatalf("GrantPersonaRoom: %v", err)
	}

	// Post messages across rooms + a thread reply + deleted messages.
	mPub, err := st.InsertRoomUserMessage(ctx, pubRoom.ID, alice.ID, "alpha starlightbeacon in general")
	if err != nil {
		t.Fatalf("InsertRoomUserMessage pub: %v", err)
	}
	rootID := mPub.ID
	mThread, err := st.InsertRoomUserMessageInThread(ctx, pubRoom.ID, bob.ID, "beta starlightbeacon inside thread", nil, &rootID)
	if err != nil {
		t.Fatalf("InsertRoomUserMessageInThread: %v", err)
	}
	mPub2, err := st.InsertRoomUserMessage(ctx, pubRoom2.ID, bob.ID, "gamma starlightbeacon in harbor")
	if err != nil {
		t.Fatalf("InsertRoomUserMessage pub2: %v", err)
	}
	mVault, err := st.InsertRoomUserMessage(ctx, vault.ID, alice.ID, "delta starlightbeacon secret vault")
	if err != nil {
		t.Fatalf("InsertRoomUserMessage vault: %v", err)
	}
	mDeleted, err := st.InsertRoomUserMessage(ctx, pubRoom.ID, alice.ID, "epsilon starlightbeacon deleted top")
	if err != nil {
		t.Fatalf("InsertRoomUserMessage deleted: %v", err)
	}
	if _, err := st.DeleteRoomMessageByUser(ctx, pubRoom.ID, mDeleted.ID, alice.ID); err != nil {
		t.Fatalf("DeleteRoomMessageByUser top: %v", err)
	}
	mThreadDel, err := st.InsertRoomUserMessageInThread(ctx, pubRoom.ID, bob.ID, "zeta starlightbeacon deleted thread", nil, &rootID)
	if err != nil {
		t.Fatalf("InsertRoomUserMessageInThread deleted: %v", err)
	}
	if _, err := st.DeleteRoomMessageByUser(ctx, pubRoom.ID, mThreadDel.ID, bob.ID); err != nil {
		t.Fatalf("DeleteRoomMessageByUser thread: %v", err)
	}

	aliceTok, _ := st.CreateSession(ctx, alice.ID)
	bobTok, _ := st.CreateSession(ctx, bob.ID)
	outTok, _ := st.CreateSession(ctx, outsider.ID)

	decodeHits := func(resp *http.Response) []store.SearchHit {
		t.Helper()
		defer resp.Body.Close()
		var out struct {
			Hits []store.SearchHit `json:"hits"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
			t.Fatalf("decode hits: %v", err)
		}
		return out.Hits
	}

	// 1. Unauthenticated -> 401; outsider -> 403; bad date -> 400; empty q -> 200 [].
	if r := doSearchReq(t, srv, "GET", "/api/servers/"+sv.ID+"/search?q=starlightbeacon", "", "", ""); r.StatusCode != 401 {
		t.Fatalf("unauth search = %d, want 401", r.StatusCode)
	} else {
		r.Body.Close()
	}
	if r := doSearchReq(t, srv, "GET", "/api/servers/"+sv.ID+"/search?q=starlightbeacon", outTok, "", ""); r.StatusCode != 403 {
		t.Fatalf("outsider search = %d, want 403", r.StatusCode)
	} else {
		r.Body.Close()
	}
	if r := doSearchReq(t, srv, "GET", "/api/servers/"+sv.ID+"/search?q=starlightbeacon&after=not-a-date", aliceTok, "", ""); r.StatusCode != 400 {
		t.Fatalf("bad after = %d, want 400", r.StatusCode)
	} else {
		r.Body.Close()
	}
	if r := doSearchReq(t, srv, "GET", "/api/servers/"+sv.ID+"/search?q=", aliceTok, "", ""); r.StatusCode != 200 {
		t.Fatalf("empty q = %d, want 200", r.StatusCode)
	} else if hits := decodeHits(r); len(hits) != 0 {
		t.Fatalf("empty q hits = %d, want 0", len(hits))
	}

	// 2. Alice sees public + harbor + thread reply + vault (4 live hits), NEVER deleted messages.
	rAlice := doSearchReq(t, srv, "GET", "/api/servers/"+sv.ID+"/search?q=starlightbeacon", aliceTok, "", "")
	if rAlice.StatusCode != 200 {
		t.Fatalf("alice search = %d, want 200", rAlice.StatusCode)
	}
	aliceHits := decodeHits(rAlice)
	if len(aliceHits) != 4 {
		t.Fatalf("alice hits = %d, want 4 (pub, thread, pub2, vault)", len(aliceHits))
	}
	seenIDs := map[string]store.SearchHit{}
	for _, h := range aliceHits {
		seenIDs[h.ID] = h
	}
	if seenIDs[mThread.ID].ThreadRootID != mPub.ID {
		t.Fatalf("thread hit missing threadRootId: got %q, want %q", seenIDs[mThread.ID].ThreadRootID, mPub.ID)
	}
	if seenIDs[mVault.ID].RoomName != "vault" || seenIDs[mVault.ID].RoomVisibility != "private" {
		t.Fatalf("vault hit metadata wrong: %+v", seenIDs[mVault.ID])
	}
	if _, ok := seenIDs[mDeleted.ID]; ok {
		t.Fatalf("deleted top-level message appeared in search")
	}
	if _, ok := seenIDs[mThreadDel.ID]; ok {
		t.Fatalf("deleted thread reply appeared in search")
	}

	// 3. Bob (NOT in vault) sees ONLY the 3 public hits, NEVER vault, even when requesting roomId=vault!
	rBob := doSearchReq(t, srv, "GET", "/api/servers/"+sv.ID+"/search?q=starlightbeacon", bobTok, "", "")
	bobHits := decodeHits(rBob)
	if len(bobHits) != 3 {
		t.Fatalf("bob hits = %d, want 3", len(bobHits))
	}
	for _, h := range bobHits {
		if h.RoomID == vault.ID {
			t.Fatalf("bob received hit from locked vault")
		}
	}
	rBobVault := doSearchReq(t, srv, "GET", "/api/servers/"+sv.ID+"/search?q=starlightbeacon&roomId="+vault.ID, bobTok, "", "")
	if hits := decodeHits(rBobVault); len(hits) != 0 {
		t.Fatalf("bob scoped to locked vault got %d hits, want 0", len(hits))
	}

	// Add Bob to vault -> Bob sees vault hit; remove Bob -> immediately gone again.
	if err := st.AddRoomMember(ctx, vault.ID, bob.ID, "member"); err != nil {
		t.Fatalf("AddRoomMember: %v", err)
	}
	rBobIn := doSearchReq(t, srv, "GET", "/api/servers/"+sv.ID+"/search?q=starlightbeacon&roomId="+vault.ID, bobTok, "", "")
	if hits := decodeHits(rBobIn); len(hits) != 1 || hits[0].ID != mVault.ID {
		t.Fatalf("bob inside vault expected 1 hit, got %d", len(hits))
	}
	if _, err := pool.Exec(ctx, `DELETE FROM room_members WHERE room_id = $1 AND user_id = $2`, vault.ID, bob.ID); err != nil {
		t.Fatalf("remove bob from room_members: %v", err)
	}
	rBobOut := doSearchReq(t, srv, "GET", "/api/servers/"+sv.ID+"/search?q=starlightbeacon&roomId="+vault.ID, bobTok, "", "")
	if hits := decodeHits(rBobOut); len(hits) != 0 {
		t.Fatalf("bob after removal expected 0 vault hits, got %d", len(hits))
	}

	// 4. Filters: sender, ILIKE wildcard escape, roomId, after/before.
	rSender := doSearchReq(t, srv, "GET", "/api/servers/"+sv.ID+"/search?q=starlightbeacon&sender=Bob", aliceTok, "", "")
	senderHits := decodeHits(rSender)
	if len(senderHits) != 2 {
		t.Fatalf("sender=Bob expected 2 hits (thread + harbor), got %d", len(senderHits))
	}
	// Literal "%" in sender must NOT match everyone (escaped in ILIKE).
	rWildcard := doSearchReq(t, srv, "GET", "/api/servers/"+sv.ID+"/search?q=starlightbeacon&sender=%25", aliceTok, "", "")
	if hits := decodeHits(rWildcard); len(hits) != 0 {
		t.Fatalf("sender=%% wildcard expected 0 hits, got %d", len(hits))
	}
	rRoom := doSearchReq(t, srv, "GET", "/api/servers/"+sv.ID+"/search?q=starlightbeacon&roomId="+pubRoom2.ID, aliceTok, "", "")
	if hits := decodeHits(rRoom); len(hits) != 1 || hits[0].ID != mPub2.ID {
		t.Fatalf("roomId=pubRoom2 expected 1 hit (%s), got %+v", mPub2.ID, hits)
	}
	tomorrow := time.Now().UTC().Add(48 * time.Hour).Format("2006-01-02")
	rFuture := doSearchReq(t, srv, "GET", "/api/servers/"+sv.ID+"/search?q=starlightbeacon&after="+tomorrow, aliceTok, "", "")
	if hits := decodeHits(rFuture); len(hits) != 0 {
		t.Fatalf("after=tomorrow expected 0 hits, got %d", len(hits))
	}
	yesterday := time.Now().UTC().Add(-48 * time.Hour).Format("2006-01-02")
	rPast := doSearchReq(t, srv, "GET", "/api/servers/"+sv.ID+"/search?q=starlightbeacon&before="+yesterday, aliceTok, "", "")
	if hits := decodeHits(rPast); len(hits) != 0 {
		t.Fatalf("before=yesterday expected 0 hits, got %d", len(hits))
	}

	// 5. Persona search: strict Bearer key, sees ONLY granted rooms (pubRoom: mPub + mThread), never pubRoom2 or vault or deleted.
	if r := doSearchReq(t, srv, "GET", "/api/persona/search?q=starlightbeacon", "", "", ""); r.StatusCode != 401 {
		t.Fatalf("persona search without key = %d, want 401", r.StatusCode)
	} else {
		r.Body.Close()
	}
	if r := doSearchReq(t, srv, "GET", "/api/persona/search?q=starlightbeacon", "", "bad-key", ""); r.StatusCode != 401 {
		t.Fatalf("persona search bad key = %d, want 401", r.StatusCode)
	} else {
		r.Body.Close()
	}
	rQuill := doSearchReq(t, srv, "GET", "/api/persona/search?q=starlightbeacon", "", quillKey, "")
	if rQuill.StatusCode != 200 {
		t.Fatalf("persona search = %d, want 200", rQuill.StatusCode)
	}
	qHits := decodeHits(rQuill)
	if len(qHits) != 2 {
		t.Fatalf("persona search expected 2 hits (pub + thread), got %d", len(qHits))
	}
	for _, h := range qHits {
		if h.RoomID != pubRoom.ID {
			t.Fatalf("persona search leaked ungranted room %s", h.RoomID)
		}
	}
	// Revoking grant stops persona search immediately.
	if err := st.RevokePersonaRoom(ctx, quill.ID, pubRoom.ID); err != nil {
		t.Fatalf("RevokePersonaRoom: %v", err)
	}
	rQuillAfter := doSearchReq(t, srv, "GET", "/api/persona/search?q=starlightbeacon", "", quillKey, "")
	if hits := decodeHits(rQuillAfter); len(hits) != 0 {
		t.Fatalf("persona search after revoke expected 0 hits, got %d", len(hits))
	}
}

func TestUserAvatarUploadServeReplaceDeleteAndOAuthPreservation(t *testing.T) {
	st, _, srv, fstore, cleanup := setupSearchAndAvatarEnv(t, "google")
	defer cleanup()

	ctx := context.Background()
	uniq := func(p string) string { return fmt.Sprintf("%s-%d", p, time.Now().UnixNano()) }

	aliceSub := uniq("google:alice-av")
	alice, err := st.UpsertUserBySubject(ctx, aliceSub, "Alice", "alice@example.test", "https://lh3.googleusercontent.com/initial")
	if err != nil {
		t.Fatalf("Upsert alice: %v", err)
	}
	bob, _ := st.UpsertUserBySubject(ctx, uniq("google:bob-av"), "Bob", "", "")
	sv, _ := st.CreateServer(ctx, uniq("srv-av"), "Avatar Ship", alice.ID)
	_ = st.AddServerMember(ctx, sv.ID, bob.ID, "member")
	quill, _ := st.CreatePersona(ctx, sv.ID, alice.ID, uniq("quill-av"), "Quill", "", "quill-host")
	quillKey, _ := st.MintPersonaKey(ctx, quill.ID, "test")

	aliceTok, _ := st.CreateSession(ctx, alice.ID)
	bobTok, _ := st.CreateSession(ctx, bob.ID)
	sameOrigin := srv.URL

	// 1. Auth & origin & validation guards.
	pngBytes := makeTestPNG(t, 400, 260, color.RGBA{R: 30, G: 180, B: 160, A: 255})
	if r := doAvatarUpload(t, srv, "", "", sameOrigin, "a.png", pngBytes); r.StatusCode != 401 {
		t.Fatalf("unauth avatar upload = %d, want 401", r.StatusCode)
	} else {
		r.Body.Close()
	}
	if r := doAvatarUpload(t, srv, "", quillKey, sameOrigin, "a.png", pngBytes); r.StatusCode != 401 {
		t.Fatalf("agent-only avatar upload = %d, want 401", r.StatusCode)
	} else {
		r.Body.Close()
	}
	if r := doAvatarUpload(t, srv, aliceTok, quillKey, sameOrigin, "a.png", pngBytes); r.StatusCode != 403 {
		t.Fatalf("cookie+agent avatar upload = %d, want 403", r.StatusCode)
	} else {
		r.Body.Close()
	}
	if r := doAvatarUpload(t, srv, aliceTok, "", "https://evil.example", "a.png", pngBytes); r.StatusCode != 403 {
		t.Fatalf("cross-origin avatar upload = %d, want 403", r.StatusCode)
	} else {
		r.Body.Close()
	}
	if r := doAvatarUpload(t, srv, aliceTok, "", sameOrigin, "evil.svg", []byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`)); r.StatusCode != 400 {
		t.Fatalf("svg avatar upload = %d, want 400", r.StatusCode)
	} else {
		r.Body.Close()
	}
	if r := doAvatarUpload(t, srv, aliceTok, "", sameOrigin, "text.txt", []byte("not an image")); r.StatusCode != 400 {
		t.Fatalf("plain text avatar upload = %d, want 400", r.StatusCode)
	} else {
		r.Body.Close()
	}
	oversized := bytes.Repeat([]byte("A"), media.MaxAvatarInputBytes+64)
	if r := doAvatarUpload(t, srv, aliceTok, "", sameOrigin, "huge.jpg", oversized); r.StatusCode != 413 {
		t.Fatalf("oversized avatar upload = %d, want 413", r.StatusCode)
	} else {
		r.Body.Close()
	}

	// 2. Upload JPEG with embedded EXIF/GPS -> stripped, scaled to 256x256 JPEG, served safely.
	exifJPG := makeTestJPEGWithExif(t, 420, 300)
	if !bytes.Contains(exifJPG, []byte("SecretGPSMarker")) {
		t.Fatalf("test fixture did not contain EXIF sentinel")
	}
	rUp1 := doAvatarUpload(t, srv, aliceTok, "", sameOrigin, "photo.jpg", exifJPG)
	if rUp1.StatusCode != 200 {
		b, _ := io.ReadAll(rUp1.Body)
		rUp1.Body.Close()
		t.Fatalf("valid avatar upload = %d: %s", rUp1.StatusCode, string(b))
	}
	var updated1 store.User
	_ = json.NewDecoder(rUp1.Body).Decode(&updated1)
	rUp1.Body.Close()
	if !strings.HasPrefix(updated1.AvatarURL, "/api/avatars/av_") || !strings.HasSuffix(updated1.AvatarURL, ".jpg") {
		t.Fatalf("unexpected avatarUrl: %q", updated1.AvatarURL)
	}

	// Serve avatar: unauthenticated -> 401; bad/traversal keys -> 404; signed-in Bob -> 200 with safe headers & 256x256 JPEG without EXIF.
	if r := doSearchReq(t, srv, "GET", updated1.AvatarURL, "", "", ""); r.StatusCode != 401 {
		t.Fatalf("unauth GET avatar = %d, want 401", r.StatusCode)
	} else {
		r.Body.Close()
	}
	for _, bad := range []string{"/api/avatars/bad.jpg", "/api/avatars/av_short.jpg", "/api/avatars/av_0123456789abcdef0123456789abcdef.svg"} {
		if r := doSearchReq(t, srv, "GET", bad, bobTok, "", ""); r.StatusCode != 404 {
			t.Fatalf("GET %s = %d, want 404", bad, r.StatusCode)
		} else {
			r.Body.Close()
		}
	}
	rGet1 := doSearchReq(t, srv, "GET", updated1.AvatarURL, bobTok, "", "")
	if rGet1.StatusCode != 200 {
		t.Fatalf("signed-in GET avatar = %d, want 200", rGet1.StatusCode)
	}
	if ct := rGet1.Header.Get("Content-Type"); ct != "image/jpeg" {
		t.Fatalf("Content-Type = %q, want image/jpeg", ct)
	}
	if nosniff := rGet1.Header.Get("X-Content-Type-Options"); nosniff != "nosniff" {
		t.Fatalf("X-Content-Type-Options = %q, want nosniff", nosniff)
	}
	if csp := rGet1.Header.Get("Content-Security-Policy"); !strings.Contains(csp, "sandbox") {
		t.Fatalf("CSP = %q, want sandbox", csp)
	}
	imgBytes, _ := io.ReadAll(rGet1.Body)
	rGet1.Body.Close()
	if bytes.Contains(imgBytes, []byte("SecretGPSMarker")) || bytes.Contains(imgBytes, []byte("Exif")) {
		t.Fatalf("served avatar retained EXIF/GPS metadata")
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(imgBytes))
	if err != nil {
		t.Fatalf("decode served avatar: %v", err)
	}
	if cfg.Width != media.AvatarDim || cfg.Height != media.AvatarDim {
		t.Fatalf("avatar dimensions = %dx%d, want %dx%d", cfg.Width, cfg.Height, media.AvatarDim, media.AvatarDim)
	}

	// 3. Re-login via OAuth (UpsertUserBySubject) preserves custom /api/avatars/... picture.
	relogged, err := st.UpsertUserBySubject(ctx, aliceSub, "Alice", "alice@example.test", "https://lh3.googleusercontent.com/overwritten")
	if err != nil {
		t.Fatalf("Upsert relogin: %v", err)
	}
	if relogged.AvatarURL != updated1.AvatarURL {
		t.Fatalf("OAuth relogin clobbered custom avatar: got %q, want %q", relogged.AvatarURL, updated1.AvatarURL)
	}

	// 4. Replacing avatar with a new PNG deletes the old blob immediately.
	rUp2 := doAvatarUpload(t, srv, aliceTok, "", sameOrigin, "next.png", pngBytes)
	if rUp2.StatusCode != 200 {
		t.Fatalf("second upload = %d, want 200", rUp2.StatusCode)
	}
	var updated2 store.User
	_ = json.NewDecoder(rUp2.Body).Decode(&updated2)
	rUp2.Body.Close()
	if updated2.AvatarURL == updated1.AvatarURL {
		t.Fatalf("expected new avatar key on replace")
	}
	if rOld := doSearchReq(t, srv, "GET", updated1.AvatarURL, bobTok, "", ""); rOld.StatusCode != 404 {
		t.Fatalf("old avatar after replace = %d, want 404", rOld.StatusCode)
	} else {
		rOld.Body.Close()
	}

	// 5. Delete avatar clears avatarUrl and deletes blob from filestore.
	if rDelX := doSearchReq(t, srv, "DELETE", "/api/me/avatar", aliceTok, "", "https://evil.example"); rDelX.StatusCode != 403 {
		t.Fatalf("cross-origin DELETE avatar = %d, want 403", rDelX.StatusCode)
	} else {
		rDelX.Body.Close()
	}
	rDel := doSearchReq(t, srv, "DELETE", "/api/me/avatar", aliceTok, "", sameOrigin)
	if rDel.StatusCode != 200 {
		t.Fatalf("DELETE /api/me/avatar = %d, want 200", rDel.StatusCode)
	}
	var cleared store.User
	_ = json.NewDecoder(rDel.Body).Decode(&cleared)
	rDel.Body.Close()
	if cleared.AvatarURL != "" {
		t.Fatalf("expected empty avatarUrl after delete, got %q", cleared.AvatarURL)
	}
	oldKey2 := extractManagedAvatarKey(updated2.AvatarURL)
	if _, err := fstore.Get(ctx, oldKey2); err == nil {
		t.Fatalf("expected avatar blob %s deleted from filestore", oldKey2)
	}
}

func TestForeignAndGoogleAvatarURLsAreNeverHandedOut(t *testing.T) {
	st, pool, srv, _, cleanup := setupSearchAndAvatarEnv(t, "dev")
	defer cleanup()

	ctx := context.Background()
	uniq := func(p string) string { return fmt.Sprintf("%s-%d", p, time.Now().UnixNano()) }

	alice, err := st.UpsertUserBySubject(ctx, uniq("google:ext-alice"), "Alice", "alice@example.test", "https://lh3.googleusercontent.com/alice-photo")
	if err != nil {
		t.Fatalf("upsert alice: %v", err)
	}
	if alice.AvatarURL != "" {
		t.Fatalf("expected Google avatar stripped on upsert, got %q", alice.AvatarURL)
	}
	// Simulate pre-existing foreign/Google URLs already stored in DB rows.
	if _, err := pool.Exec(ctx, `UPDATE users SET avatar_url = $2 WHERE id = $1`, alice.ID, "https://lh3.googleusercontent.com/stored-google"); err != nil {
		t.Fatalf("seed legacy google avatar: %v", err)
	}
	sv, _ := st.CreateServer(ctx, uniq("srv-extav"), "Avatar Boundary Ship", alice.ID)
	pubRoom, _ := st.CreateRoom(ctx, sv.ID, uniq("pub-ext"), "general", "public", "", alice.ID)

	// Persona created via API with foreign avatarUrl must strip it; also seed a legacy DB foreign URL.
	aliceTok, _ := st.CreateSession(ctx, alice.ID)
	reqCreate, _ := http.NewRequest("POST", srv.URL+"/api/servers/"+sv.ID+"/personas", strings.NewReader(`{"displayName":"Watcher","avatarUrl":"https://pictures.example.org/eye.png","hostRef":"bot"}`))
	reqCreate.Header.Set("Content-Type", "application/json")
	reqCreate.AddCookie(&http.Cookie{Name: "chattermax_session", Value: aliceTok})
	respCreate, err := http.DefaultClient.Do(reqCreate)
	if err != nil {
		t.Fatalf("create persona: %v", err)
	}
	var watcher store.Persona
	_ = json.NewDecoder(respCreate.Body).Decode(&watcher)
	respCreate.Body.Close()
	if respCreate.StatusCode != 201 {
		t.Fatalf("create persona status=%d, want 201", respCreate.StatusCode)
	}
	if watcher.AvatarURL != "" {
		t.Fatalf("persona creation returned foreign avatarUrl %q, want empty", watcher.AvatarURL)
	}
	if _, err := pool.Exec(ctx, `UPDATE personas SET avatar_url = $2 WHERE id = $1`, watcher.ID, "https://pictures.example.org/eye.png"); err != nil {
		t.Fatalf("seed legacy foreign persona avatar: %v", err)
	}

	if _, err := st.InsertRoomUserMessage(ctx, pubRoom.ID, alice.ID, "avatarprobe human message"); err != nil {
		t.Fatalf("insert human msg: %v", err)
	}
	if _, err := st.InsertRoomPersonaMessage(ctx, pubRoom.ID, watcher.ID, nil, "avatarprobe agent message"); err != nil {
		t.Fatalf("insert persona msg: %v", err)
	}

	// MAY NOT: Neither /api/me, /registry, /personas, /messages, nor /search may ever hand out
	// foreign or Google URLs (even when pre-existing in DB).
	for _, path := range []string{
		"/api/me",
		"/api/servers/" + sv.ID + "/registry",
		"/api/servers/" + sv.ID + "/personas",
		"/api/rooms/" + pubRoom.ID + "/messages",
		"/api/servers/" + sv.ID + "/search?q=avatarprobe",
	} {
		r := doSearchReq(t, srv, "GET", path, aliceTok, "", "")
		raw, _ := io.ReadAll(r.Body)
		r.Body.Close()
		if r.StatusCode != 200 {
			t.Fatalf("GET %s status=%d, want 200: %s", path, r.StatusCode, string(raw))
		}
		if strings.Contains(string(raw), "pictures.example.org") || strings.Contains(string(raw), "googleusercontent.com") {
			t.Fatalf("GET %s leaked external avatar URL: %s", path, string(raw))
		}
	}

	// TWIN MAY: Once Alice uploads her own PNG via POST /api/me/avatar, /api/me, /registry,
	// /messages, and /search all hand out her managed /api/avatars/av_....jpg URL.
	pngBytes := makeTestPNG(t, 256, 256, color.RGBA{R: 50, G: 140, B: 190, A: 255})
	rUp := doAvatarUpload(t, srv, aliceTok, "", srv.URL, "own.png", pngBytes)
	var upUser store.User
	_ = json.NewDecoder(rUp.Body).Decode(&upUser)
	rUp.Body.Close()
	if rUp.StatusCode != 200 || !strings.HasPrefix(upUser.AvatarURL, "/api/avatars/av_") {
		t.Fatalf("upload own avatar failed: status=%d user=%+v", rUp.StatusCode, upUser)
	}
	for _, path := range []string{
		"/api/me",
		"/api/servers/" + sv.ID + "/registry",
		"/api/rooms/" + pubRoom.ID + "/messages",
		"/api/servers/" + sv.ID + "/search?q=avatarprobe",
	} {
		r := doSearchReq(t, srv, "GET", path, aliceTok, "", "")
		raw, _ := io.ReadAll(r.Body)
		r.Body.Close()
		if !strings.Contains(string(raw), upUser.AvatarURL) {
			t.Fatalf("GET %s missing managed own avatar %q: %s", path, upUser.AvatarURL, string(raw))
		}
	}
}

func TestAvatarFetchRequiresSharedServerOrSelf(t *testing.T) {
	st, _, srv, _, cleanup := setupSearchAndAvatarEnv(t, "dev")
	defer cleanup()

	ctx := context.Background()
	uniq := func(p string) string { return fmt.Sprintf("%s-%d", p, time.Now().UnixNano()) }

	alice, _ := st.UpsertUserBySubject(ctx, uniq("dev:av-alice"), "Alice", "", "")
	bob, _ := st.UpsertUserBySubject(ctx, uniq("dev:av-bob"), "Bob", "", "")
	erin, _ := st.UpsertUserBySubject(ctx, uniq("dev:av-erin"), "Erin", "", "")
	solo, _ := st.UpsertUserBySubject(ctx, uniq("dev:av-solo"), "Solo", "", "")

	sv1, _ := st.CreateServer(ctx, uniq("srv-av1"), "Server One", alice.ID)
	_ = st.AddServerMember(ctx, sv1.ID, bob.ID, "member")
	_, _ = st.CreateServer(ctx, uniq("srv-av2"), "Server Two", erin.ID)

	aliceTok, _ := st.CreateSession(ctx, alice.ID)
	bobTok, _ := st.CreateSession(ctx, bob.ID)
	erinTok, _ := st.CreateSession(ctx, erin.ID)
	soloTok, _ := st.CreateSession(ctx, solo.ID)

	pngBytes := makeTestPNG(t, 256, 256, color.RGBA{R: 70, G: 130, B: 180, A: 255})
	rUpAlice := doAvatarUpload(t, srv, aliceTok, "", srv.URL, "alice.png", pngBytes)
	var upAlice store.User
	_ = json.NewDecoder(rUpAlice.Body).Decode(&upAlice)
	rUpAlice.Body.Close()
	if rUpAlice.StatusCode != 200 || !strings.HasPrefix(upAlice.AvatarURL, "/api/avatars/av_") {
		t.Fatalf("alice avatar upload failed: status=%d url=%q", rUpAlice.StatusCode, upAlice.AvatarURL)
	}

	rUpSolo := doAvatarUpload(t, srv, soloTok, "", srv.URL, "solo.png", pngBytes)
	var upSolo store.User
	_ = json.NewDecoder(rUpSolo.Body).Decode(&upSolo)
	rUpSolo.Body.Close()
	if rUpSolo.StatusCode != 200 || !strings.HasPrefix(upSolo.AvatarURL, "/api/avatars/av_") {
		t.Fatalf("solo avatar upload failed: status=%d url=%q", rUpSolo.StatusCode, upSolo.AvatarURL)
	}

	// Same-server member (Bob) and self (Alice, and Solo with zero servers) -> 200.
	for _, tc := range []struct {
		name string
		tok  string
		url  string
	}{
		{"self alice", aliceTok, upAlice.AvatarURL},
		{"same-server bob", bobTok, upAlice.AvatarURL},
		{"self solo with no server", soloTok, upSolo.AvatarURL},
	} {
		r := doSearchReq(t, srv, "GET", tc.url, tc.tok, "", "")
		r.Body.Close()
		if r.StatusCode != 200 {
			t.Fatalf("%s GET %s = %d, want 200", tc.name, tc.url, r.StatusCode)
		}
	}

	// Outsider on another server (Erin) with zero shared servers -> 404 (not 200).
	rOut := doSearchReq(t, srv, "GET", upAlice.AvatarURL, erinTok, "", "")
	rOut.Body.Close()
	if rOut.StatusCode != 404 {
		t.Fatalf("cross-server outsider GET %s = %d, want 404", upAlice.AvatarURL, rOut.StatusCode)
	}
	rOutSolo := doSearchReq(t, srv, "GET", upSolo.AvatarURL, erinTok, "", "")
	rOutSolo.Body.Close()
	if rOutSolo.StatusCode != 404 {
		t.Fatalf("outsider GET solo avatar %s = %d, want 404", upSolo.AvatarURL, rOutSolo.StatusCode)
	}
}
