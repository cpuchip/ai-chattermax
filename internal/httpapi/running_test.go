package httpapi

import (
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cpuchip/ai-chattermax/internal/filestore"
	"github.com/cpuchip/ai-chattermax/internal/store"
)

type answer struct {
	code int
	text string
}

// slowUpload is an upload that has sent `size` bytes of a file and then waits.
type slowUpload struct {
	finish func()        // send the rest
	hangUp func()        // break off
	got    chan answer   // code 0: no answer
	sent   chan struct{} // closed once the first bytes are out
}

type uploadServer struct {
	fh   *FileHandlers
	url  string
	tmp  string
	t    *testing.T
	open []*slowUpload
}

func newUploadServer(t *testing.T, limits FileLimits) *uploadServer {
	t.Helper()
	s := &uploadServer{t: t, tmp: t.TempDir()}
	t.Setenv("TMPDIR", s.tmp)
	t.Setenv("TMP", s.tmp)
	db := newFakeFileDB()
	db.userRooms["u2:r1"] = true
	fs, err := filestore.NewDisk(t.TempDir(), 0)
	if err != nil {
		t.Fatal(err)
	}
	s.fh = NewFileHandlers(db, fs, func(r *http.Request) (store.User, bool) {
		u, ok := db.users[r.Header.Get("X-Test-User")]
		return u, ok
	}, limits)
	mux := http.NewServeMux()
	s.fh.Register(mux)
	srv := httptest.NewServer(mux)
	s.url = srv.URL
	t.Cleanup(func() {
		for _, u := range s.open {
			u.hangUp()
		}
		srv.Close() // waits for the handlers
		if left, _ := os.ReadDir(s.tmp); len(left) > 0 {
			t.Errorf("%d upload directories left behind", len(left))
		}
	})
	return s
}

func (s *uploadServer) start(who string, size int) *slowUpload {
	pr, pw := io.Pipe()
	mw := multipart.NewWriter(pw)
	u := &slowUpload{got: make(chan answer, 1), sent: make(chan struct{})}
	rest := make(chan bool, 2)
	u.finish = func() { rest <- true }
	u.hangUp = func() { rest <- false }
	go func() {
		w, err := mw.CreateFormFile("files", "a.txt")
		if err == nil {
			_, _ = w.Write([]byte(strings.Repeat("a", size)))
		}
		close(u.sent)
		if <-rest {
			_ = mw.Close()
			_ = pw.Close()
			return
		}
		_ = pw.CloseWithError(io.ErrClosedPipe)
	}()
	req, _ := http.NewRequest(http.MethodPost, s.url+"/api/rooms/r1/files", pr)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	if key, ok := strings.CutPrefix(who, "agent:"); ok {
		req.Header.Set("Authorization", "Bearer "+key)
	} else {
		req.Header.Set("X-Test-User", who)
	}
	go func() {
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			u.got <- answer{0, err.Error()}
			return
		}
		defer res.Body.Close()
		text, _ := io.ReadAll(res.Body)
		u.got <- answer{res.StatusCode, string(text)}
	}()
	s.open = append(s.open, u)
	return u
}

// arrived waits until n uploads lie unfinished on the server's disk.
func (s *uploadServer) arrived(n int) {
	s.t.Helper()
	for range 200 {
		if left, _ := os.ReadDir(s.tmp); len(left) == n {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	left, _ := os.ReadDir(s.tmp)
	s.t.Fatalf("%d unfinished uploads on disk, want %d", len(left), n)
}

func (u *slowUpload) want(t *testing.T, what string, code int, text string) {
	t.Helper()
	select {
	case a := <-u.got:
		if a.code != code || !strings.Contains(a.text, text) {
			t.Fatalf("%s: got %d %q, want %d %q", what, a.code, a.text, code, text)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("%s: no answer", what)
	}
}

func TestRunningUploadsPerCaller(t *testing.T) {
	const sentence = "already have 3 uploads running"
	s := newUploadServer(t, FileLimits{})
	s.fh.drainFor = 300 * time.Millisecond
	var alice []*slowUpload
	for range 3 {
		alice = append(alice, s.start("u1", 1000))
	}
	s.arrived(3)

	fourth := s.start("u1", 1000)
	fourth.finish()
	fourth.want(t, "a fourth upload", http.StatusTooManyRequests, sentence)
	s.start("u1", 1000).want(t, "a fourth that never ends", http.StatusTooManyRequests, sentence)

	for _, who := range []string{"u2", "agent:key_active"} { // one after the other: the fake database has no lock
		u := s.start(who, 10)
		u.finish()
		u.want(t, "somebody else, "+who, http.StatusCreated, "a.txt")
	}

	alice[0].finish()
	alice[0].want(t, "the first one, finished", http.StatusCreated, "a.txt")
	alice[1].hangUp()
	s.arrived(1)
	for range 2 { // one place from the finished upload, one from the broken one
		u := s.start("u1", 1000)
		s.arrived(2)
		u.finish()
		u.want(t, "a new one in a free place", http.StatusCreated, "a.txt")
	}
}

func TestUnfinishedUploadsShareSpace(t *testing.T) {
	s := newUploadServer(t, FileLimits{MaxUnfinishedBytes: 1 << 20})
	first := s.start("u1", 700<<10)
	<-first.sent
	s.arrived(1)
	second := s.start("u2", 700<<10)
	second.finish()
	second.want(t, "no room beside the first", http.StatusServiceUnavailable, "try again")
	s.arrived(1)
	small := s.start("u2", 100<<10)
	small.finish()
	small.want(t, "a small one still fits", http.StatusCreated, "a.txt")

	// One that is refused and goes on sending doesn't keep the room it had.
	refused := s.start("u2", 700<<10)
	<-refused.sent
	for try := 0; ; try++ {
		u := s.start("u1", 100<<10)
		u.finish()
		if a := <-u.got; a.code == http.StatusCreated {
			break
		} else if try == 100 {
			t.Fatalf("beside a refused upload: got %d %q", a.code, a.text)
		}
		time.Sleep(20 * time.Millisecond)
	}
	select {
	case a := <-refused.got:
		t.Fatalf("answered while still sending: %d %q", a.code, a.text)
	default:
	}
	refused.finish()
	refused.want(t, "refused", http.StatusServiceUnavailable, "try again")

	first.hangUp()
	s.arrived(0)
	again := s.start("u2", 700<<10)
	again.finish()
	again.want(t, "the first is gone", http.StatusCreated, "a.txt")
}

func TestRemoveLeftoverUploads(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	t.Setenv("TMP", tmp)
	temp := &uploadTemp{all: &runningUploads{byCaller: map[string]int{}, maxBytes: 100}}
	req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader("--x\r\nContent-Disposition: form-data; name=\"files\"; filename=\"a\"\r\n\r\nhello\r\n--x--\r\n"))
	req.Header.Set("Content-Type", "multipart/form-data; boundary=x")
	if _, err := readUploadForm(req, temp, 100, 1); err != nil { // and then the server dies
		t.Fatal(err)
	}
	other := filepath.Join(tmp, "upload-of-somebody-else")
	if err := os.Mkdir(other, 0o700); err != nil {
		t.Fatal(err)
	}
	RemoveLeftoverUploads()
	left, _ := os.ReadDir(tmp)
	if len(left) != 1 || left[0].Name() != filepath.Base(other) {
		t.Fatalf("left in the temp directory: %v", left)
	}
}
