package httpapi

import (
	"errors"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// maxRunningUploads is how many uploads one person or agent may have under way,
// from the first byte of the body to the answer. A slow line can keep each open
// for minutes.
const maxRunningUploads = 3

var (
	errFormSpace = errors.New("no room for another unfinished upload")
	errSilent    = errors.New("the upload stopped arriving")
	errTooLong   = errors.New("the upload took too long")
)

// runningUploads counts what is under way: uploads per caller, and the bytes of
// all of them that lie on disk before they are stored.
type runningUploads struct {
	mu       sync.Mutex
	byCaller map[string]int
	bytes    int64
	maxBytes int64
}

// begin takes a place for the caller; false means all of theirs are taken.
func (u *runningUploads) begin(caller string) (end func(), ok bool) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.byCaller[caller] >= maxRunningUploads {
		return nil, false
	}
	u.byCaller[caller]++
	return func() {
		u.mu.Lock()
		defer u.mu.Unlock()
		if u.byCaller[caller]--; u.byCaller[caller] == 0 {
			delete(u.byCaller, caller)
		}
	}, true
}

func (u *runningUploads) grow(n int64) bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.bytes+n > u.maxBytes {
		return false
	}
	u.bytes += n
	return true
}

func (u *runningUploads) shrink(n int64) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.bytes -= n
}

// uploadTemp is the directory of one upload, and its share of the space.
type uploadTemp struct {
	all  *runningUploads
	dir  string
	used int64
}

func (t *uploadTemp) create(path string) (*tempFile, error) {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	return &tempFile{f: f, temp: t}, err
}

const uploadDirPrefix = "chattermax-upload-"

// RemoveLeftoverUploads clears what a crash left unfinished. A container that
// restarts keeps its temp directory. Call it once, before the server listens.
func RemoveLeftoverUploads() {
	dirs, _ := filepath.Glob(filepath.Join(os.TempDir(), uploadDirPrefix+"*"))
	for _, d := range dirs {
		if err := os.RemoveAll(d); err != nil {
			log.Printf("files: leftover upload %s: %v", d, err)
		}
	}
	if len(dirs) > 0 {
		log.Printf("files: cleared %d unfinished uploads from before the start", len(dirs))
	}
}

// remove deletes the files, then gives their space back.
func (t *uploadTemp) remove() {
	if t.dir != "" {
		_ = os.RemoveAll(t.dir)
	}
	t.all.shrink(t.used)
	t.dir, t.used = "", 0
}

type tempFile struct {
	f    *os.File
	temp *uploadTemp
}

func (f *tempFile) Write(p []byte) (int, error) {
	if !f.temp.all.grow(int64(len(p))) {
		return 0, errFormSpace
	}
	f.temp.used += int64(len(p))
	return f.f.Write(p)
}

func (f *tempFile) Close() error { return f.f.Close() }

// timedBody ends an upload that stops arriving, or that never comes to its end.
// Once it has ended it stays ended. The limit doesn't reach the work that comes
// after the last byte: net/http lifts it when it sees the end of the body.
type timedBody struct {
	io.ReadCloser
	rc     *http.ResponseController
	silent time.Duration
	end    time.Time
	err    error
}

func (b *timedBody) Read(p []byte) (int, error) {
	if b.err != nil {
		return 0, b.err
	}
	until, late := time.Now().Add(b.silent), errSilent
	if until.After(b.end) {
		until, late = b.end, errTooLong
	}
	_ = b.rc.SetReadDeadline(until)
	n, err := b.ReadCloser.Read(p)
	if errors.Is(err, os.ErrDeadlineExceeded) {
		err = late
	}
	b.err = err
	return n, err
}

// drain reads a body that is refused before it was looked at, for a while: a
// browser may drop an answer that comes while it is still sending. The deadline
// stays: net/http reads on by itself before it answers, and sets a new one for
// the next request.
func drain(w http.ResponseWriter, body io.Reader, max time.Duration) {
	rc := http.NewResponseController(w)
	if rc.SetReadDeadline(time.Now().Add(max)) != nil {
		return
	}
	_, _ = io.Copy(io.Discard, body)
}
