// Package ship loads and validates the shared ship HTML file, builds its
// strict Content-Security-Policy (with our WebRTC/frame-removal prologue script
// + SHA-256 hashes + Trusted Types), and holds the single canonical lists of
// allowed table items and deck places.
package ship

import (
	"bytes"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"os"
	"regexp"
	"strconv"
	"strings"
)

const (
	// MaxFileBytes bounds the ship HTML file read at startup.
	MaxFileBytes = 16 * 1024 * 1024
	// MaxCoord is the maximum absolute eye coordinate accepted in ship.me.
	MaxCoord = 40.0
	// MaxYaw is the maximum absolute yaw angle (unwrapped radians).
	MaxYaw = 1000.0
	// MaxPitch is the maximum absolute pitch angle (radians).
	MaxPitch = 2.0
	// MaxSeat is the highest valid chair index in step 1 (0..2).
	MaxSeat = 2
)

// PrologueScript is injected as our first inline script ahead of the ship's
// own script. It removes WebRTC constructors and unsafe HTML/shadow-DOM entry
// points, strips any dynamically added child frames, forwards Escape to close
// back to chat, and holds audio silent until the first user touch/key inside
// the frame.
const PrologueScript = `(()=>{for(const k of ['RTCPeerConnection','webkitRTCPeerConnection','RTCDataChannel','RTCIceTransport','RTCSessionDescription'])try{Object.defineProperty(window,k,{value:undefined,writable:false,configurable:false})}catch(e){}for(const[o,k]of[[Element.prototype,'attachShadow'],[Element.prototype,'setHTMLUnsafe'],[ShadowRoot.prototype,'setHTMLUnsafe'],[Document,'parseHTMLUnsafe']])try{delete o[k];if(k in o)Object.defineProperty(o,k,{value:undefined})}catch(e){}const kill=()=>{for(const f of document.querySelectorAll('iframe,frame,object,embed'))f.remove()};new MutationObserver(kill).observe(document,{childList:true,subtree:true});let u=false;const acs=[];const unlock=()=>{if(u)return;u=true;for(const a of acs)try{a.resume&&a.resume()}catch(e){}};for(const ev of ['pointerdown','touchstart','keydown'])window.addEventListener(ev,unlock,{capture:true,once:true,passive:true});window.addEventListener('keydown',e=>{if(e.key==='Escape'&&window.parent!==window){setTimeout(()=>{if(!e.defaultPrevented){try{window.parent.postMessage({ship:1,word:'escape'},'*')}catch(x){}}},0)}},true);for(const n of ['AudioContext','webkitAudioContext']){const C=window[n];if(typeof C==='function'){const W=function(...a){const i=new C(...a);if(!u){acs.push(i);try{i.suspend&&i.suspend()}catch(e){}}return i};W.prototype=C.prototype;try{window[n]=W}catch(e){}}}if(window.HTMLMediaElement){const op=HTMLMediaElement.prototype.play;HTMLMediaElement.prototype.play=function(...a){if(!u){this.muted=true;return Promise.resolve()}return op.apply(this,a)}}})()`

// AllowedTableWhat is the single canonical list of valid table item names.
var AllowedTableWhat = map[string]bool{
	"star":       true,
	"heart":      true,
	"lighthouse": true,
}

// IsAllowedTableWhat reports whether what is a valid table item name (or empty
// to clear the table).
func IsAllowedTableWhat(what string) bool {
	if what == "" {
		return true
	}
	return AllowedTableWhat[what]
}

// DefaultPlaces is the neutral default list of deck places when SHIP_PLACES is
// unset. Additional deployment-specific places come from SHIP_PLACES.
var DefaultPlaces = []string{
	"seat",
	"table",
	"window",
	"roadblocks",
	"workbench",
	"ideas",
	"pictures",
	"sound",
	"norush",
	"shelf",
	"nest",
	"outside",
	"under way",
}

// DefaultAllowedAt returns a fresh lookup map of DefaultPlaces.
func DefaultAllowedAt() map[string]bool {
	m := make(map[string]bool, len(DefaultPlaces))
	for _, p := range DefaultPlaces {
		m[p] = true
	}
	return m
}

// ParsePlaces parses a comma-separated SHIP_PLACES setting into an ordered
// slice and lookup map. Falls back to DefaultPlaces when empty.
func ParsePlaces(raw string) ([]string, map[string]bool) {
	var list []string
	seen := make(map[string]bool)
	for _, entry := range strings.Split(raw, ",") {
		p := strings.TrimSpace(entry)
		if p == "" || len(p) > 32 || p == "beside" || seen[p] {
			continue
		}
		seen[p] = true
		list = append(list, p)
	}
	if len(list) == 0 {
		list = append([]string(nil), DefaultPlaces...)
		seen = DefaultAllowedAt()
	}
	return list, seen
}

// ValidatePose checks a client-sent pose against DefaultPlaces.
func ValidatePose(at string, e []float64, y, p float64) error {
	return ValidatePoseWithPlaces(DefaultAllowedAt(), at, e, y, p)
}

// ValidatePoseWithPlaces checks a client-sent pose (at, e, y, p) against the
// configured allowed deck places. Every number must be finite; e (when non-nil)
// must be 3 coordinates in [-40, 40]; y in [-1000, 1000]; p in [-2, 2].
func ValidatePoseWithPlaces(allowedAt map[string]bool, at string, e []float64, y, p float64) error {
	if !allowedAt[at] {
		return errors.New("invalid place")
	}
	if e != nil {
		if len(e) != 3 {
			return errors.New("eye coordinates must have 3 numbers")
		}
		for _, v := range e {
			if math.IsNaN(v) || math.IsInf(v, 0) || v < -MaxCoord || v > MaxCoord {
				return errors.New("eye coordinate out of range")
			}
		}
	}
	if math.IsNaN(y) || math.IsInf(y, 0) || y < -MaxYaw || y > MaxYaw {
		return errors.New("yaw out of range")
	}
	if math.IsNaN(p) || math.IsInf(p, 0) || p < -MaxPitch || p > MaxPitch {
		return errors.New("pitch out of range")
	}
	return nil
}

// PartnerConfig describes one server-attached AI partner for a person.
type PartnerConfig struct {
	ID   string
	Name string
	Look string
}

// Asset holds the validated, prologue-injected ship HTML and its precomputed
// security headers, ETag, seats, and allowed deck places.
type Asset struct {
	ServerID   string
	RawSHA256  string
	ServedHTML []byte
	ETag       string
	CSP        string
	Seats      map[string]int
	Places     []string
	AllowedAt  map[string]bool
	Partners   map[string][]PartnerConfig
}

// LoadOptions configures ship.Load.
type LoadOptions struct {
	ServerID string
	FilePath string
	SHA256   string
	Seats    string
	Places   string
	Partners string
}

var (
	forbiddenTokens = [][]byte{
		[]byte("shadowrootmode"),
		[]byte("<iframe"),
		[]byte("<frame"),
		[]byte("<object"),
		[]byte("<embed"),
	}
	scriptTagRE = regexp.MustCompile(`(?is)<script(\b[^>]*)>(.*?)</script\s*>`)
	scriptSrcRE = regexp.MustCompile(`(?i)\bsrc\s*=`)
	headOpenRE  = regexp.MustCompile(`(?i)<head\b[^>]*>`)
	htmlOpenRE  = regexp.MustCompile(`(?i)<html\b[^>]*>`)
)

// Load reads, verifies, checks, and prepares the ship HTML file.
// If ServerID, FilePath, or SHA256 is empty, returns (nil, nil) (disabled).
// If the file is missing, its checksum does not match, or it contains
// forbidden tags or external script sources, returns (nil, err).
func Load(opts LoadOptions) (*Asset, error) {
	serverID := strings.TrimSpace(opts.ServerID)
	filePath := strings.TrimSpace(opts.FilePath)
	wantHex := strings.ToLower(strings.TrimSpace(opts.SHA256))
	if serverID == "" || filePath == "" || wantHex == "" {
		return nil, nil
	}
	wantSum, err := hex.DecodeString(wantHex)
	if err != nil || len(wantSum) != sha256.Size {
		return nil, errors.New("ship sha256 must be 64 hex characters")
	}

	info, err := os.Stat(filePath)
	if err != nil {
		return nil, fmt.Errorf("stat ship file: %w", err)
	}
	if info.IsDir() {
		return nil, errors.New("ship file path is a directory")
	}
	if info.Size() > MaxFileBytes {
		return nil, fmt.Errorf("ship file exceeds %d bytes", MaxFileBytes)
	}
	raw, err := os.ReadFile(filePath)
	if err != nil {
		return nil, fmt.Errorf("read ship file: %w", err)
	}
	gotSum := sha256.Sum256(raw)
	if subtle.ConstantTimeCompare(gotSum[:], wantSum) != 1 {
		return nil, errors.New("ship file checksum mismatch")
	}

	// Refuse files containing shadowrootmode or embedded/nested frame tags.
	lower := bytes.ToLower(raw)
	for _, tok := range forbiddenTokens {
		if bytes.Contains(lower, tok) {
			return nil, fmt.Errorf("ship file contains forbidden token %q", string(tok))
		}
	}

	// Extract every inline script block and refuse any external script src=.
	matches := scriptTagRE.FindAllSubmatch(raw, -1)
	scriptHashes := make([]string, 0, len(matches)+1)
	seenHash := make(map[string]bool, len(matches)+1)
	addHash := func(body []byte) {
		h := sha256.Sum256(body)
		tok := "'sha256-" + base64.StdEncoding.EncodeToString(h[:]) + "'"
		if !seenHash[tok] {
			seenHash[tok] = true
			scriptHashes = append(scriptHashes, tok)
		}
	}
	addHash([]byte(PrologueScript))
	for _, m := range matches {
		attrs := m[1]
		body := m[2]
		if scriptSrcRE.Match(attrs) {
			return nil, errors.New("ship file must not reference external script src")
		}
		addHash(body)
	}

	// Inject our prologue script ahead of the file's own scripts.
	prologueTag := []byte("<script>" + PrologueScript + "</script>")
	served := injectPrologue(raw, prologueTag)

	servedSum := sha256.Sum256(served)
	etag := `"` + hex.EncodeToString(servedSum[:12]) + `"`

	csp := strings.Join([]string{
		"sandbox allow-scripts",
		"default-src 'none'",
		"script-src " + strings.Join(scriptHashes, " "),
		"style-src 'unsafe-inline'",
		"img-src data: blob:",
		"media-src data: blob:",
		"font-src data:",
		"connect-src 'none'",
		"form-action 'none'",
		"base-uri 'none'",
		"frame-ancestors 'self'",
		"require-trusted-types-for 'script'",
		"trusted-types 'none'",
	}, "; ")

	places, allowedAt := ParsePlaces(opts.Places)
	return &Asset{
		ServerID:   serverID,
		RawSHA256:  wantHex,
		ServedHTML: served,
		ETag:       etag,
		CSP:        csp,
		Seats:      ParseSeats(opts.Seats),
		Places:     places,
		AllowedAt:  allowedAt,
		Partners:   ParsePartners(opts.Partners),
	}, nil
}

func injectPrologue(raw, prologueTag []byte) []byte {
	if loc := headOpenRE.FindIndex(raw); loc != nil {
		out := make([]byte, 0, len(raw)+len(prologueTag))
		out = append(out, raw[:loc[1]]...)
		out = append(out, prologueTag...)
		out = append(out, raw[loc[1]:]...)
		return out
	}
	if loc := htmlOpenRE.FindIndex(raw); loc != nil {
		headWrap := append(append([]byte("<head>"), prologueTag...), []byte("</head>")...)
		out := make([]byte, 0, len(raw)+len(headWrap))
		out = append(out, raw[:loc[1]]...)
		out = append(out, headWrap...)
		out = append(out, raw[loc[1]:]...)
		return out
	}
	out := make([]byte, 0, len(raw)+len(prologueTag))
	out = append(out, prologueTag...)
	out = append(out, raw...)
	return out
}

// ParseSeats parses "userId=0,userId2=1" into a userId -> seat map (0..2).
func ParseSeats(raw string) map[string]int {
	out := make(map[string]int)
	for _, entry := range strings.Split(raw, ",") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		k, v, ok := strings.Cut(entry, "=")
		if !ok {
			continue
		}
		uid := strings.TrimSpace(k)
		n, err := strconv.Atoi(strings.TrimSpace(v))
		if uid == "" || err != nil || n < 0 || n > MaxSeat {
			continue
		}
		out[uid] = n
	}
	return out
}

// ParsePartners parses "userId=partnerId:PartnerName:look,..." into a
// userId -> partners slice. Empty in step 1.
func ParsePartners(raw string) map[string][]PartnerConfig {
	out := make(map[string][]PartnerConfig)
	for _, entry := range strings.Split(raw, ",") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		uid, spec, ok := strings.Cut(entry, "=")
		if !ok {
			continue
		}
		uid = strings.TrimSpace(uid)
		parts := strings.Split(spec, ":")
		if uid == "" || len(parts) < 2 {
			continue
		}
		pid := strings.TrimSpace(parts[0])
		name := strings.TrimSpace(parts[1])
		look := ""
		if len(parts) >= 3 {
			look = strings.TrimSpace(parts[2])
		}
		if pid == "" || name == "" {
			continue
		}
		out[uid] = append(out[uid], PartnerConfig{ID: pid, Name: name, Look: look})
	}
	return out
}
