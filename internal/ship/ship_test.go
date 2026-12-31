package ship

import (
	"crypto/sha256"
	"encoding/hex"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeTempHTML(t *testing.T, body string) (string, string) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "ship.html")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(body))
	return p, hex.EncodeToString(sum[:])
}

func TestLoadValidationAndCSP(t *testing.T) {
	sample := `<!doctype html><html><head><meta charset="utf-8"></head><body><script>console.log("ok")</script></body></html>`
	p, sum := writeTempHTML(t, sample)

	// Missing config (all empty OR SHIP_FILE unset even with ServerID/SHA256 set) disables silently.
	a, err := Load(LoadOptions{})
	if err != nil || a != nil {
		t.Fatalf("empty config want (nil, nil), got (%v, %v)", a, err)
	}
	a, err = Load(LoadOptions{ServerID: "sv1", FilePath: "", SHA256: sum})
	if err != nil || a != nil {
		t.Fatalf("unset SHIP_FILE want (nil, nil), got (%v, %v)", a, err)
	}

	// Wrong checksum refused.
	badSum := strings.Repeat("0", 64)
	if _, err := Load(LoadOptions{ServerID: "sv1", FilePath: p, SHA256: badSum}); err == nil {
		t.Fatalf("wrong checksum must fail")
	}

	// Valid load produces prologue + 2 hashes + Trusted Types + ETag.
	asset, err := Load(LoadOptions{ServerID: "sv1", FilePath: p, SHA256: sum, Seats: "u1=0,u2=2,u3=99"})
	if err != nil || asset == nil {
		t.Fatalf("valid Load failed: %v", err)
	}
	if !strings.Contains(string(asset.ServedHTML), PrologueScript) {
		t.Fatalf("served HTML missing prologue script")
	}
	if !strings.Contains(asset.CSP, "sandbox allow-scripts") ||
		!strings.Contains(asset.CSP, "connect-src 'none'") ||
		!strings.Contains(asset.CSP, "require-trusted-types-for 'script'") ||
		!strings.Contains(asset.CSP, "trusted-types 'none'") ||
		!strings.Contains(asset.CSP, "frame-ancestors 'self'") {
		t.Fatalf("CSP missing required directives: %s", asset.CSP)
	}
	if strings.Count(asset.CSP, "'sha256-") != 2 {
		t.Fatalf("expected 2 script sha256 hashes (prologue + ship), got CSP: %s", asset.CSP)
	}
	if asset.ETag == "" || !strings.HasPrefix(asset.ETag, `"`) {
		t.Fatalf("expected quoted ETag, got %q", asset.ETag)
	}
	if asset.Seats["u1"] != 0 || asset.Seats["u2"] != 2 {
		t.Fatalf("unexpected seats: %+v", asset.Seats)
	}
	if _, ok := asset.Seats["u3"]; ok {
		t.Fatalf("out-of-range seat 99 must be ignored")
	}

	// Forbidden tokens refused at startup.
	for _, bad := range []string{
		`<html><head></head><body><template shadowrootmode="closed"></template></body></html>`,
		`<html><head></head><body><iframe srcdoc="x"></iframe></body></html>`,
		`<html><head></head><body><frame src="x"></body></html>`,
		`<html><head></head><body><object data="x"></object></body></html>`,
		`<html><head></head><body><embed src="x"></body></html>`,
		`<html><head></head><body><script src="https://example.com/x.js"></script></body></html>`,
	} {
		bp, bsum := writeTempHTML(t, bad)
		if _, err := Load(LoadOptions{ServerID: "sv1", FilePath: bp, SHA256: bsum}); err == nil {
			t.Fatalf("forbidden file must be refused: %s", bad)
		}
	}
}

func TestValidatePoseAndTable(t *testing.T) {
	if err := ValidatePose("nest", []float64{1.99, -1.02, 0.35}, 0.4, -0.1); err != nil {
		t.Fatalf("valid pose rejected: %v", err)
	}
	if err := ValidatePose("seat", nil, 999.5, -2.0); err != nil {
		t.Fatalf("valid unwrapped yaw/pitch pose rejected: %v", err)
	}
	// Invalid numbers: NaN, Inf, 1e9, >40, >1000 yaw, >2 pitch, bad place, bad length.
	badCases := []struct {
		at string
		e  []float64
		y  float64
		p  float64
	}{
		{"seat", []float64{math.NaN(), 0, 0}, 0, 0},
		{"seat", []float64{math.Inf(1), 0, 0}, 0, 0},
		{"seat", []float64{1e9, 0, 0}, 0, 0},
		{"seat", []float64{-40.1, 0, 0}, 0, 0},
		{"seat", []float64{1, 2}, 0, 0},
		{"seat", []float64{0, 0, 0}, 1000.1, 0},
		{"seat", []float64{0, 0, 0}, 0, 2.01},
		{"seat", []float64{0, 0, 0}, 0, math.NaN()},
		{"beside", nil, 0, 0}, // server-only for partners
		{"mars", nil, 0, 0},
	}
	for _, tc := range badCases {
		if err := ValidatePose(tc.at, tc.e, tc.y, tc.p); err == nil {
			t.Fatalf("expected invalid pose to fail: %+v", tc)
		}
	}
	for _, ok := range []string{"", "star"} {
		if !IsAllowedTableWhat(ok) {
			t.Fatalf("expected %q to be allowed table item", ok)
		}
	}
	for _, bad := range []string{"lighthouse", "heart", "thing", "rocket", "script"} {
		if IsAllowedTableWhat(bad) {
			t.Fatalf("expected %q to be rejected as table item in step 1", bad)
		}
	}
	// Custom SHIP_PLACES setting overrides default deck places cleanly.
	places, allowed := ParsePlaces("seat, custom-spot, window")
	if len(places) != 3 || !allowed["custom-spot"] || allowed["beside"] {
		t.Fatalf("unexpected ParsePlaces result: %v %v", places, allowed)
	}
}

func TestPrologueEscapeDefersToPreventDefault(t *testing.T) {
	if !strings.Contains(PrologueScript, "setTimeout(") ||
		!strings.Contains(PrologueScript, "!e.defaultPrevented") ||
		!strings.Contains(PrologueScript, "word:'escape'") {
		t.Fatalf("PrologueScript must defer Escape check via setTimeout and honor defaultPrevented: %s", PrologueScript)
	}
}
