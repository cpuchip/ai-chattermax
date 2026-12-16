package main

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestRedirectOldHosts(t *testing.T) {
	ok := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	on := redirectOldHosts("old.example.test", "https://new.example.test/", ok)
	for _, c := range []struct{ method, host, target, want string }{
		{"GET", "old.example.test", "/?join=abc", "https://new.example.test/?join=abc"},
		{"GET", "OLD.example.test:443", "/rooms/1", "https://new.example.test/rooms/1"},
		{"GET", "old.example.test", "//evil.test/x", "https://new.example.test//evil.test/x"},
		{"GET", "old.example.test", "/gateway", ""},
		{"GET", "old.example.test", "/api/persona/rooms", ""},
		{"GET", "old.example.test", "/healthz", ""},
		{"POST", "old.example.test", "/auth/google/login", ""},
		{"GET", "new.example.test", "/", ""},
		{"GET", "127.0.0.1:8080", "/", ""},
	} {
		r := httptest.NewRequest(c.method, "http://placeholder.test/", nil)
		r.Host = c.host
		if u, err := r.URL.Parse("http://placeholder.test" + c.target); err == nil {
			r.URL = u
		}
		w := httptest.NewRecorder()
		on.ServeHTTP(w, r)
		if got := w.Header().Get("Location"); got != c.want {
			t.Errorf("%s %s%s: Location %q, want %q", c.method, c.host, c.target, got, c.want)
		}
	}
	for _, off := range []http.Handler{redirectOldHosts("", "https://new.example.test", ok), redirectOldHosts("old.example.test", "", ok)} {
		r := httptest.NewRequest("GET", "http://old.example.test/", nil)
		w := httptest.NewRecorder()
		if off.ServeHTTP(w, r); w.Code != http.StatusOK {
			t.Errorf("unset: code %d, want 200", w.Code)
		}
	}
}
