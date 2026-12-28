package httpapi

import (
	"bufio"
	"bytes"
	"io"
	"mime/multipart"
	"net"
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

// stored waits until n unfinished bytes are counted.
func (s *uploadServer) stored(n int64) {
	s.t.Helper()
	var got int64
	for range 500 {
		s.fh.running.mu.Lock()
		got = s.fh.running.bytes
		s.fh.running.mu.Unlock()
		if got == n {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	s.t.Fatalf("%d unfinished bytes, want %d", got, n)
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
	s.stored(700 << 10) // sent isn't stored yet: both could still push each other out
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

// Nothing else ends an upload that has gone silent: the server has no timeouts,
// and the proxy in front may have none.
func TestUploadsEnd(t *testing.T) {
	s := newUploadServer(t, FileLimits{MaxUnfinishedBytes: 1 << 20})
	s.fh.silentFor, s.fh.uploadFor = 300*time.Millisecond, time.Minute
	s.start("u1", 700<<10).want(t, "one that has gone silent", http.StatusBadRequest, "stopped arriving")
	s.arrived(0)
	after := s.start("u1", 700<<10)
	after.finish()
	after.want(t, "its room is free again", http.StatusCreated, "a.txt")

	drip := func(gap time.Duration, n int) answer {
		pr, pw := io.Pipe()
		mw := multipart.NewWriter(pw)
		go func() {
			w, err := mw.CreateFormFile("files", "a.txt")
			for i := 0; i < n && err == nil; i++ {
				_, err = w.Write([]byte("a"))
				time.Sleep(gap)
			}
			_ = mw.Close()
			_ = pw.Close()
		}()
		req, _ := http.NewRequest(http.MethodPost, s.url+"/api/rooms/r1/files", pr)
		req.Header.Set("Content-Type", mw.FormDataContentType())
		req.Header.Set("X-Test-User", "u1")
		res, err := http.DefaultClient.Do(req)
		_ = pr.Close()
		if err != nil {
			return answer{0, err.Error()}
		}
		defer res.Body.Close()
		text, _ := io.ReadAll(res.Body)
		return answer{res.StatusCode, string(text)}
	}
	if a := drip(50*time.Millisecond, 20); a.code != http.StatusCreated {
		t.Fatalf("slow but alive: got %d %q", a.code, a.text)
	}
	s.fh.uploadFor = 500 * time.Millisecond
	if a := drip(50*time.Millisecond, 60); a.code != http.StatusBadRequest || !strings.Contains(a.text, "took too long") {
		t.Fatalf("one that never ends: got %d %q", a.code, a.text)
	}
	s.arrived(0)

	// One that is refused and then goes silent ends too.
	s.fh.uploadFor = time.Minute
	s.start("u1", 2<<20).want(t, "refused, then silent", http.StatusServiceUnavailable, "try again")

	// The limit is for arriving, not for the work after the last byte.
	for range uploadSlots {
		s.fh.slots <- struct{}{}
	}
	time.AfterFunc(900*time.Millisecond, func() {
		for range uploadSlots {
			<-s.fh.slots
		}
	})
	// Sent with its length, as a browser does: only then has the server seen the
	// end of the body, and watches the connection while the files wait.
	var form bytes.Buffer
	mw := multipart.NewWriter(&form)
	w, _ := mw.CreateFormFile("files", "a.txt")
	_, _ = w.Write([]byte("hello"))
	_ = mw.Close()
	req, _ := http.NewRequest(http.MethodPost, s.url+"/api/rooms/r1/files", &form)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("X-Test-User", "u1")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if text, _ := io.ReadAll(res.Body); res.StatusCode != http.StatusCreated {
		t.Fatalf("all there, waiting to be stored: got %d %q", res.StatusCode, text)
	}
}

// A fourth upload is refused before it's read. Whatever it still owes, it gets
// its answer when the drain is over, also when it has gone silent.
func TestRefusedThenSilent(t *testing.T) {
	s := newUploadServer(t, FileLimits{})
	s.fh.drainFor = 300 * time.Millisecond
	for range 3 {
		s.start("u1", 1000)
	}
	s.arrived(3)
	for what, length := range map[string]string{
		"little left": "Content-Length: 100000",
		"much left":   "Content-Length: 5000000",
		"chunked":     "Transfer-Encoding: chunked",
	} {
		c, err := net.Dial("tcp", strings.TrimPrefix(s.url, "http://"))
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.WriteString(c, "POST /api/rooms/r1/files HTTP/1.1\r\nHost: x\r\nX-Test-User: u1\r\nContent-Type: multipart/form-data; boundary=x\r\n"+length+"\r\n\r\n5\r\n--x\r\n")
		_ = c.SetReadDeadline(time.Now().Add(3 * time.Second))
		res, err := http.ReadResponse(bufio.NewReader(c), nil)
		_ = c.Close()
		if err != nil {
			t.Errorf("%s: no answer: %v", what, err)
		} else if res.StatusCode != http.StatusTooManyRequests {
			t.Errorf("%s: got %d", what, res.StatusCode)
		}
	}
}

type lateBody struct{ reads int }

func (b *lateBody) Read([]byte) (int, error) { b.reads++; return 0, os.ErrDeadlineExceeded }
func (b *lateBody) Close() error             { return nil }

func TestTimedBodyStaysEnded(t *testing.T) {
	late := &lateBody{}
	b := &timedBody{ReadCloser: late, rc: http.NewResponseController(httptest.NewRecorder()), silent: time.Minute, end: time.Now().Add(time.Hour)}
	for range 2 {
		if _, err := b.Read(make([]byte, 1)); err != errSilent {
			t.Fatalf("got %v", err)
		}
	}
	if late.reads != 1 {
		t.Fatalf("waited %d times for a sender who is gone", late.reads)
	}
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
