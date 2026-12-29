package gateway

import (
	"regexp"
	"strings"
	"time"
)

const (
	personaStatusTTL   = 120 * time.Second
	typingRateInterval = 3 * time.Second
	statusRateInterval = 5 * time.Second
	maxStatusNoteRunes = 60
)

type personaStatusRec struct {
	state       string
	note        string
	noteChannel string
	since       time.Time
	expiresAt   time.Time
}

var htmlTagRe = regexp.MustCompile(`<[^>]*>`)

// ValidPersonaStatus reports whether s is an allowed self-reported persona status.
// "waits for you" is computed by the server from decision cards and "not here"
// comes from live connection state; neither may be spoofed by a client frame.
func ValidPersonaStatus(s string) bool {
	return s == "" || s == "working" || s == "free"
}

// CleanStatusNote strips HTML tags, control characters, and invisible/bidi
// Unicode runes, collapses whitespace, and caps at 60 Unicode characters.
func CleanStatusNote(raw string) string {
	s := htmlTagRe.ReplaceAllString(raw, " ")
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			b.WriteByte(' ')
			continue
		}
		if (r >= 0x200b && r <= 0x200f) || (r >= 0x202a && r <= 0x202e) || (r >= 0x2066 && r <= 0x2069) || r == 0xfeff {
			continue
		}
		b.WriteRune(r)
	}
	cleaned := strings.Join(strings.Fields(b.String()), " ")
	runes := []rune(cleaned)
	if len(runes) > maxStatusNoteRunes {
		return string(runes[:maxStatusNoteRunes])
	}
	return cleaned
}

func (h *Hub) now() time.Time {
	if h.nowFn != nil {
		return h.nowFn()
	}
	return time.Now()
}

func (h *Hub) hasPersonaConnectionLocked(personaID string) bool {
	for c := range h.clients {
		if c.who.Kind == "persona" && c.who.ID == personaID {
			return true
		}
	}
	return false
}

func (h *Hub) personaStatusLocked(personaID, channel string, now time.Time) (string, string, string) {
	rec, ok := h.statuses[personaID]
	if !ok {
		return "", "", ""
	}
	if !rec.expiresAt.IsZero() && now.After(rec.expiresAt) {
		delete(h.statuses, personaID)
		return "", "", ""
	}
	note := ""
	if channel != "" && rec.noteChannel == channel {
		note = rec.note
	}
	since := ""
	if !rec.since.IsZero() {
		since = rec.since.UTC().Format(time.RFC3339)
	}
	return rec.state, note, since
}

func (h *Hub) personaStatus(personaID, channel string) (string, string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	st, note, _ := h.personaStatusLocked(personaID, channel, h.now())
	return st, note
}

// IsPersonaWorking reports whether personaID currently holds an unexpired
// "working" status on the hub.
func (h *Hub) IsPersonaWorking(personaID string) bool {
	if personaID == "" {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	st, _, _ := h.personaStatusLocked(personaID, "", h.now())
	return st == "working"
}

// setPersonaStatus stores one active status and at most one room-scoped note
// per persona. A new note replaces any previous note in another room; refreshing
// "working" preserves the original start timestamp (since).
func (h *Hub) setPersonaStatus(personaID, state, channel, note string) {
	if personaID == "" || !ValidPersonaStatus(state) {
		return
	}
	cleanNote := ""
	noteCh := ""
	if channel != "" && note != "" {
		cleanNote = CleanStatusNote(note)
		if cleanNote != "" {
			noteCh = channel
		}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if state == "" {
		delete(h.statuses, personaID)
		return
	}
	now := h.now()
	var exp time.Time
	var since time.Time
	if state == "working" {
		exp = now.Add(personaStatusTTL)
		if prev, ok := h.statuses[personaID]; ok && prev.state == "working" && !prev.since.IsZero() && (prev.expiresAt.IsZero() || !now.After(prev.expiresAt)) {
			since = prev.since
		} else {
			since = now
		}
	}
	h.statuses[personaID] = personaStatusRec{
		state:       state,
		note:        cleanNote,
		noteChannel: noteCh,
		since:       since,
		expiresAt:   exp,
	}
}

// rosterFor returns the distinct participants subscribed to channel, attaching
// active persona status. Room-scoped status notes are included ONLY for human
// viewers in the channel where the note was set (never for persona clients).
func (h *Hub) rosterFor(channel, viewerKind string) []Participant {
	h.mu.Lock()
	defer h.mu.Unlock()
	now := h.now()
	seen := make(map[string]bool)
	var out []Participant
	for c := range h.subs[channel] {
		if !seen[c.who.ID] {
			seen[c.who.ID] = true
			p := c.who
			if p.Kind == "persona" && !p.Paused {
				st, note, since := h.personaStatusLocked(p.ID, channel, now)
				p.Status = st
				p.StatusSince = since
				if viewerKind == "human" {
					p.StatusNote = note
				}
			}
			out = append(out, p)
		}
	}
	return out
}

// broadcastPersonaStatus pushes a status frame to every channel where personaID
// is currently subscribed. Room-scoped notes go ONLY to human subscribers of
// noteChannel (other channels receive an empty note, clearing any older note).
func (h *Hub) broadcastPersonaStatus(personaID, state, noteChannel, note string) {
	h.mu.RLock()
	chans := make(map[string][]*Client)
	since := ""
	if rec, ok := h.statuses[personaID]; ok && !rec.since.IsZero() {
		since = rec.since.UTC().Format(time.RFC3339)
	}
	for ch, set := range h.subs {
		hasPersona := false
		for c := range set {
			if c.who.Kind == "persona" && c.who.ID == personaID {
				hasPersona = true
				break
			}
		}
		if !hasPersona {
			continue
		}
		list := make([]*Client, 0, len(set))
		for c := range set {
			list = append(list, c)
		}
		chans[ch] = list
	}
	h.mu.RUnlock()

	for ch, list := range chans {
		withNote := marshal(statusFrame{Type: "status", Channel: ch, WhoID: personaID, State: state, Note: note, Since: since})
		noNote := marshal(statusFrame{Type: "status", Channel: ch, WhoID: personaID, State: state, Since: since})
		for _, c := range list {
			if c.who.Kind == "human" && ch == noteChannel && note != "" {
				c.enqueue(withNote)
			} else {
				c.enqueue(noNote)
			}
		}
	}
}

// allowTyping enforces a per-(client, channel) 3-second server-side rate limit
// on typing start frames while always permitting stop frames immediately.
func (c *Client) allowTyping(channel string, stop bool, now time.Time) bool {
	if stop {
		return true
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.lastTyping == nil {
		c.lastTyping = make(map[string]time.Time)
	}
	if prev, ok := c.lastTyping[channel]; ok && now.Sub(prev) < typingRateInterval {
		return false
	}
	c.lastTyping[channel] = now
	return true
}

// allowStatus enforces a 5-second server-side rate limit on persona status
// frames while always permitting clear (state == "") frames immediately.
func (c *Client) allowStatus(state string, now time.Time) bool {
	if state == "" {
		return true
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.lastStatus.IsZero() && now.Sub(c.lastStatus) < statusRateInterval {
		return false
	}
	c.lastStatus = now
	return true
}
