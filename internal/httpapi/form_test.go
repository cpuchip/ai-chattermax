package httpapi

import (
	"bytes"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/cpuchip/ai-chattermax/internal/filestore"
	"github.com/cpuchip/ai-chattermax/internal/store"
)

// formServer is a real connection, so an answer to a refused upload has to
// reach a sender that is still sending.
func formServer(t *testing.T) func(fill func(*multipart.Writer)) (int, string) {
	t.Helper()
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	t.Setenv("TMP", tmp)
	db := newFakeFileDB()
	fs, err := filestore.NewDisk(t.TempDir(), 0)
	if err != nil {
		t.Fatal(err)
	}
	fh := NewFileHandlers(db, fs, func(*http.Request) (store.User, bool) { return db.users["u1"], true }, FileLimits{MaxFileBytes: 1 << 20, MaxFilesPerUpload: 3})
	mux := http.NewServeMux()
	fh.Register(mux)
	srv := httptest.NewServer(mux)
	t.Cleanup(func() {
		srv.Close() // waits for the handlers
		if left, _ := os.ReadDir(tmp); len(left) > 0 {
			t.Errorf("%d upload directories left behind", len(left))
		}
	})
	return func(fill func(*multipart.Writer)) (int, string) {
		var body bytes.Buffer
		mw := multipart.NewWriter(&body)
		fill(mw)
		_ = mw.Close()
		res, err := http.Post(srv.URL+"/api/rooms/r1/files", mw.FormDataContentType(), &body)
		if err != nil {
			t.Errorf("no answer: %v", err)
			return 0, ""
		}
		defer res.Body.Close()
		text, _ := io.ReadAll(res.Body)
		return res.StatusCode, string(text)
	}
}

func addFile(mw *multipart.Writer, field, name string, size int) {
	w, _ := mw.CreateFormFile(field, name)
	_, _ = w.Write(bytes.Repeat([]byte("a"), size))
}

func TestUploadForm(t *testing.T) {
	send := formServer(t)
	for _, c := range []struct {
		name string
		fill func(*multipart.Writer)
		code int
		says string
	}{
		{"three files, a small text field between them", func(mw *multipart.Writer) {
			addFile(mw, "files", "one.txt", 5)
			_ = mw.WriteField("note", "hello")
			addFile(mw, "files", "two.txt", 1<<20)
			addFile(mw, "file", "three.txt", 7)
		}, 201, `"three.txt"`},
		{"no file", func(mw *multipart.Writer) { _ = mw.WriteField("note", "hello") }, 400, "no files"},
		{"one byte too many", func(mw *multipart.Writer) { addFile(mw, "files", "big.txt", 1<<20+1) }, 413, "File too large"},
		{"one file too many", func(mw *multipart.Writer) {
			for range 4 {
				addFile(mw, "files", "a.txt", 900_000)
			}
		}, 400, "Too many files"},
		{"all of it too large", func(mw *multipart.Writer) { addFile(mw, "files", "big.txt", 5<<20) }, 413, "too large"},
		{"long text", func(mw *multipart.Writer) {
			addFile(mw, "files", "a.txt", 5)
			_ = mw.WriteField("note", strings.Repeat("a", 3<<20))
		}, 400, "could not read"},
		{"long file name", func(mw *multipart.Writer) { addFile(mw, "files", strings.Repeat("a", 3<<20), 5) }, 400, "could not read"},
		{"a file under another field name", func(mw *multipart.Writer) {
			addFile(mw, "files", "a.txt", 5)
			addFile(mw, "other", "b.txt", 1<<20)
		}, 400, "could not read"},
		{"thousands of empty fields", func(mw *multipart.Writer) {
			addFile(mw, "files", "a.txt", 5)
			for range 5000 {
				_ = mw.WriteField("n", "")
			}
		}, 400, "could not read"},
	} {
		if code, text := send(c.fill); code != c.code || !strings.Contains(text, c.says) {
			t.Errorf("%s: got %d %.200s, want %d %q", c.name, code, text, c.code, c.says)
		}
	}
}
