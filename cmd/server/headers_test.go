package main

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/fstest"
)

func TestSPAHandlerProtectiveHeaders(t *testing.T) {
	fsys := fstest.MapFS{
		"index.html":   {Data: []byte("<!doctype html><html><body>app</body></html>")},
		"assets/a.css": {Data: []byte("body{color:black}")},
	}
	h := spaHandler(fsys)

	for _, path := range []string{"/", "/preview", "/rooms/abc", "/assets/a.css"} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "https://chat.example.test"+path, nil)
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: got status %d want 200", path, rec.Code)
		}
		if got := rec.Header().Get("Content-Security-Policy"); got != "frame-ancestors 'none'" {
			t.Fatalf("%s: Content-Security-Policy = %q, want %q", path, got, "frame-ancestors 'none'")
		}
		if got := rec.Header().Get("X-Content-Type-Options"); got != "nosniff" {
			t.Fatalf("%s: X-Content-Type-Options = %q, want %q", path, got, "nosniff")
		}
		if got := rec.Header().Get("Referrer-Policy"); got != "same-origin" {
			t.Fatalf("%s: Referrer-Policy = %q, want %q", path, got, "same-origin")
		}
	}
}
