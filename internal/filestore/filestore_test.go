package filestore

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestDiskStorePutGetDeleteHealth(t *testing.T) {
	dir := t.TempDir()
	st, err := NewDisk(dir, 0)
	if err != nil {
		t.Fatalf("NewDisk: %v", err)
	}
	ctx := context.Background()

	if err := st.Health(ctx); err != nil {
		t.Fatalf("Health: %v", err)
	}

	payload := []byte("hello cut paper world")
	if err := st.Put(ctx, "f_abc123", bytes.NewReader(payload), int64(len(payload)), "text/plain"); err != nil {
		t.Fatalf("Put: %v", err)
	}

	rc, err := st.Get(ctx, "f_abc123")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	got, err := io.ReadAll(rc)
	rc.Close()
	if err != nil {
		t.Fatalf("ReadAll: %v", err)
	}
	if !bytes.Equal(got, payload) {
		t.Fatalf("got %q want %q", got, payload)
	}

	// Path traversal keys must be rejected.
	for _, bad := range []string{"../escape", "a/../../b", "", "/abs", `a\b`} {
		if err := st.Put(ctx, bad, bytes.NewReader(payload), int64(len(payload)), "text/plain"); err == nil {
			t.Errorf("Put(%q): expected error, got nil", bad)
		}
		if _, err := st.Get(ctx, bad); err == nil {
			t.Errorf("Get(%q): expected error, got nil", bad)
		}
	}

	if err := st.Delete(ctx, "f_abc123"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, err := st.Get(ctx, "f_abc123"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Get after Delete: got %v want ErrNotFound", err)
	}
	// Deleting a missing key is idempotent.
	if err := st.Delete(ctx, "f_abc123"); err != nil {
		t.Fatalf("second Delete: %v", err)
	}
}

func TestDiskStoreMinFreeFloor(t *testing.T) {
	dir := t.TempDir()
	st, err := NewDisk(dir, 100*1024*1024)
	if err != nil {
		t.Fatalf("NewDisk: %v", err)
	}
	st.freeBytesFn = func(string) (uint64, error) { return 10 * 1024 * 1024, nil }
	err = st.Put(context.Background(), "f_low", bytes.NewReader([]byte("x")), 1, "text/plain")
	if !errors.Is(err, ErrDiskFull) {
		t.Fatalf("Put with low free space: got %v want ErrDiskFull", err)
	}
}

func TestDiskStoreSweepTempFiles(t *testing.T) {
	dir := t.TempDir()
	st, err := NewDisk(dir, 0)
	if err != nil {
		t.Fatalf("NewDisk: %v", err)
	}
	oldTmp := filepath.Join(dir, ".tmp-old123")
	newTmp := filepath.Join(dir, ".tmp-new456")
	realObj := filepath.Join(dir, "f_keepme")
	for _, p := range []string{oldTmp, newTmp, realObj} {
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatalf("WriteFile %s: %v", p, err)
		}
	}
	twoHoursAgo := time.Now().Add(-2 * time.Hour)
	if err := os.Chtimes(oldTmp, twoHoursAgo, twoHoursAgo); err != nil {
		t.Fatalf("Chtimes: %v", err)
	}
	n, err := st.SweepTempFiles(time.Hour)
	if err != nil || n != 1 {
		t.Fatalf("SweepTempFiles: got n=%d err=%v, want 1 nil", n, err)
	}
	if _, err := os.Stat(oldTmp); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected old .tmp-* removed, got %v", err)
	}
	if _, err := os.Stat(newTmp); err != nil {
		t.Fatalf("recent .tmp-* must be kept: %v", err)
	}
	if _, err := os.Stat(realObj); err != nil {
		t.Fatalf("real object must be kept: %v", err)
	}
}

func TestS3StoreMockServer(t *testing.T) {
	var mu sync.Mutex
	objs := map[string][]byte{}
	down := false

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if down {
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
			return
		}
		auth := r.Header.Get("Authorization")
		if !strings.HasPrefix(auth, "AWS4-HMAC-SHA256 Credential=testkey/") {
			http.Error(w, "missing sigv4: "+auth, http.StatusForbidden)
			return
		}
		if r.Header.Get("X-Amz-Date") == "" || r.Header.Get("X-Amz-Content-Sha256") == "" {
			http.Error(w, "missing amz headers", http.StatusBadRequest)
			return
		}
		key := strings.TrimPrefix(r.URL.Path, "/mybucket")
		if key == "" || key == "/" {
			if r.Method == http.MethodHead {
				w.WriteHeader(http.StatusOK)
				return
			}
			http.Error(w, "bad method", http.StatusMethodNotAllowed)
			return
		}
		switch r.Method {
		case http.MethodPut:
			b, _ := io.ReadAll(r.Body)
			objs[key] = b
			w.WriteHeader(http.StatusOK)
		case http.MethodGet:
			b, ok := objs[key]
			if !ok {
				http.NotFound(w, r)
				return
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(b)
		case http.MethodDelete:
			delete(objs, key)
			w.WriteHeader(http.StatusNoContent)
		default:
			http.Error(w, "method", http.StatusMethodNotAllowed)
		}
	}))
	defer srv.Close()

	st, err := NewS3(S3Config{
		Endpoint:  srv.URL,
		Region:    "us-east-1",
		Bucket:    "mybucket",
		AccessKey: "testkey",
		SecretKey: "testsecret",
	})
	if err != nil {
		t.Fatalf("NewS3: %v", err)
	}
	ctx := context.Background()

	if err := st.Health(ctx); err != nil {
		t.Fatalf("Health: %v", err)
	}
	data := []byte("s3 object payload")
	if err := st.Put(ctx, "f_s3test", bytes.NewReader(data), int64(len(data)), "application/octet-stream"); err != nil {
		t.Fatalf("Put: %v", err)
	}
	rc, err := st.Get(ctx, "f_s3test")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	got, _ := io.ReadAll(rc)
	rc.Close()
	if !bytes.Equal(got, data) {
		t.Fatalf("got %q want %q", got, data)
	}
	if err := st.Delete(ctx, "f_s3test"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, err := st.Get(ctx, "f_s3test"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Get after Delete: got %v want ErrNotFound", err)
	}

	mu.Lock()
	down = true
	mu.Unlock()
	if err := st.Health(ctx); err == nil {
		t.Fatalf("expected Health error when S3 is down")
	}
}
