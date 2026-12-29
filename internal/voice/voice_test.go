package voice

import (
	"compress/gzip"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func makeTestVoiceDir(t *testing.T, withGzip bool) string {
	t.Helper()
	dir := t.TempDir()
	for _, spec := range requiredAssets {
		full := filepath.Join(dir, filepath.FromSlash(spec.relPath))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		payload := []byte(strings.Repeat("stub-content-for-"+spec.relPath+"\n", 8))
		if err := os.WriteFile(full, payload, 0o644); err != nil {
			t.Fatal(err)
		}
		if withGzip && strings.HasSuffix(spec.relPath, ".js") {
			f, err := os.Create(full + ".gz")
			if err != nil {
				t.Fatal(err)
			}
			gw := gzip.NewWriter(f)
			_, _ = gw.Write(payload)
			_ = gw.Close()
			_ = f.Close()
		}
	}
	return dir
}

func TestLoadDisabledWhenEmptyOrIncomplete(t *testing.T) {
	h, err := Load("")
	if err != nil || h != nil {
		t.Fatalf("empty dir: got (%v, %v), want (nil, nil)", h, err)
	}
	dir := t.TempDir()
	h, err = Load(dir)
	if err != nil || h != nil {
		t.Fatalf("incomplete dir: got (%v, %v), want (nil, nil)", h, err)
	}
}

func TestVoiceHandlerHeadersAllowlistAndGzip(t *testing.T) {
	dir := makeTestVoiceDir(t, true)
	h, err := Load(dir)
	if err != nil || h == nil {
		t.Fatalf("Load failed: (%v, %v)", h, err)
	}
	if len(h.Hash()) != 12 {
		t.Fatalf("expected 12-char hash, got %q", h.Hash())
	}

	mux := http.NewServeMux()
	h.Register(mux)

	// Worker carries strict isolated CSP with wasm-unsafe-eval and connect-src 'self'.
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/voice/"+h.Hash()+"/worker.js", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("worker.js status = %d", rec.Code)
	}
	if got := rec.Header().Get("Content-Security-Policy"); got != WorkerCSP {
		t.Fatalf("worker CSP = %q, want %q", got, WorkerCSP)
	}
	if !strings.Contains(rec.Body.String(), "env.allowRemoteModels = false") || !strings.Contains(rec.Body.String(), "env.backends.onnx.wasm.wasmPaths") {
		t.Fatalf("worker.js missing remote/wasmPaths guards")
	}
	if !strings.Contains(rec.Body.String(), "env.useBrowserCache = true") {
		t.Fatalf("worker.js must enable browser cache so model files are not re-fetched")
	}
	if !strings.Contains(rec.Body.String(), "transformers-cache") {
		t.Fatalf("worker.js must prune older hashes from transformers-cache")
	}

	// Worklet carries script-src 'self' without wasm-unsafe-eval.
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/voice/"+h.Hash()+"/capture-worklet.js", nil))
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Security-Policy") != WorkletCSP {
		t.Fatalf("capture-worklet.js status=%d csp=%q", rec.Code, rec.Header().Get("Content-Security-Policy"))
	}

	// Pre-compressed file served as gzip when accepted.
	req := httptest.NewRequest(http.MethodGet, "/api/voice/"+h.Hash()+"/transformers.min.js", nil)
	req.Header.Set("Accept-Encoding", "gzip, deflate")
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("gzipped js status=%d encoding=%q", rec.Code, rec.Header().Get("Content-Encoding"))
	}
	if !strings.Contains(rec.Header().Get("Cache-Control"), "immutable") {
		t.Fatalf("expected immutable Cache-Control, got %q", rec.Header().Get("Cache-Control"))
	}

	// Wrong hash and unknown file are rejected with 404 and never carry immutable caching.
	for _, bad := range []string{
		"/api/voice/000000000000/worker.js",
		"/api/voice/" + h.Hash() + "/not-in-allowlist.txt",
	} {
		rec = httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, bad, nil))
		if rec.Code != http.StatusNotFound {
			t.Fatalf("%s: got %d want 404", bad, rec.Code)
		}
		if cc := rec.Header().Get("Cache-Control"); strings.Contains(cc, "immutable") || strings.Contains(cc, "31536000") {
			t.Fatalf("%s: 404 must not carry immutable cache-control, got %q", bad, cc)
		}
	}

	// Direct path traversal against ServeAsset is rejected with 404.
	rec = httptest.NewRecorder()
	travReq := httptest.NewRequest(http.MethodGet, "/api/voice/"+h.Hash()+"/x", nil)
	travReq.SetPathValue("hash", h.Hash())
	travReq.SetPathValue("path", "../etc/passwd")
	h.ServeAsset(rec, travReq)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("traversal: got %d want 404", rec.Code)
	}
}

func TestVoiceIgnoresGzipWhenNotSmallerThanOriginal(t *testing.T) {
	dir := makeTestVoiceDir(t, true)
	// Write a tiny JSON file whose .gz sidecar is strictly larger than the raw file
	// (e.g. 128 B raw vs 137 B gzipped), which breaks progress-buffer sizing if served gzipped.
	jsonPath := filepath.Join(dir, "m", "preprocessor_config.json")
	raw := []byte(`{"feature_size":80,"sampling_rate":16000}`)
	if err := os.WriteFile(jsonPath, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	// Create a .gz file larger than raw.
	biggerGz := make([]byte, len(raw)+20)
	if err := os.WriteFile(jsonPath+".gz", biggerGz, 0o644); err != nil {
		t.Fatal(err)
	}

	h, err := Load(dir)
	if err != nil || h == nil {
		t.Fatalf("Load failed: (%v, %v)", h, err)
	}
	mux := http.NewServeMux()
	h.Register(mux)

	req := httptest.NewRequest(http.MethodGet, "/api/voice/"+h.Hash()+"/m/preprocessor_config.json", nil)
	req.Header.Set("Accept-Encoding", "gzip, deflate")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d want 200", rec.Code)
	}
	if enc := rec.Header().Get("Content-Encoding"); enc != "" {
		t.Fatalf("larger .gz must NOT be served as gzip, got Content-Encoding=%q", enc)
	}
	if rec.Body.String() != string(raw) {
		t.Fatalf("body = %q want raw %q", rec.Body.String(), string(raw))
	}
}
