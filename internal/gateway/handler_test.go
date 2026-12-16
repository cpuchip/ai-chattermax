package gateway

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestCheckOriginStrictInGoogleMode(t *testing.T) {
	strict := originChecker(true)
	permissive := originChecker(false)

	// Persona / non-browser client (no Origin header): allowed in both modes.
	reqNoOrigin := httptest.NewRequest(http.MethodGet, "https://chat.example.test/gateway?key=cmk_1", nil)
	reqNoOrigin.Host = "chat.example.test"
	if !strict(reqNoOrigin) {
		t.Fatal("strict CheckOrigin must allow requests with no Origin header (persona clients)")
	}

	// Same host Origin: allowed.
	reqSame := httptest.NewRequest(http.MethodGet, "https://chat.example.test/gateway", nil)
	reqSame.Host = "chat.example.test"
	reqSame.Header.Set("Origin", "https://chat.example.test")
	if !strict(reqSame) {
		t.Fatal("strict CheckOrigin must allow same-host Origin")
	}

	// Cross-origin: refused in strict (google) mode, allowed in permissive (dev/ibeco) mode.
	reqEvil := httptest.NewRequest(http.MethodGet, "https://chat.example.test/gateway", nil)
	reqEvil.Host = "chat.example.test"
	reqEvil.Header.Set("Origin", "https://evil.example")
	if strict(reqEvil) {
		t.Fatal("strict CheckOrigin must refuse cross-origin WebSocket upgrades")
	}
	if !permissive(reqEvil) {
		t.Fatal("permissive CheckOrigin must keep existing dev/ibeco behavior")
	}

	// Non-http(s) scheme with matching host: refused in strict mode.
	reqScheme := httptest.NewRequest(http.MethodGet, "https://chat.example.test/gateway", nil)
	reqScheme.Host = "chat.example.test"
	reqScheme.Header.Set("Origin", "javascript://chat.example.test")
	if strict(reqScheme) {
		t.Fatal("strict CheckOrigin must refuse non-http(s) Origin scheme")
	}
}
