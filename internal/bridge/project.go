package bridge

import (
	"encoding/json"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	MaxTitleRunes   = 160
	MaxStoppedRunes = 160
	MaxTextRunes    = 2000
	MaxNameRunes    = 40

	LevelRoadblock   = "roadblock"
	LevelNeedsAnswer = "needs_answer"
	LevelNone        = "none"
)

// RawIssue is the minimal issue object accepted from the signed sender.
// Assignee and comment data are intentionally omitted/ignored.
type RawIssue struct {
	Number      int             `json:"number"`
	Title       string          `json:"title"`
	Labels      []string        `json:"labels"`
	UpdatedAt   string          `json:"updated_at"`
	Body        string          `json:"body"`
	State       string          `json:"state"`
	PullRequest json.RawMessage `json:"pull_request"`
}

// Item is one sanitized Bridge card returned to authorized server members.
type Item struct {
	ID           int     `json:"id"`
	Title        string  `json:"title"`
	Level        string  `json:"level"`
	Stopped      *string `json:"stopped"`
	Text         *string `json:"text"`
	Shortened    bool    `json:"shortened,omitempty"`
	Owner        *string `json:"owner"`
	OwnerSlug    string  `json:"owner_slug,omitempty"`
	OwnerRoomID  string  `json:"owner_room_id,omitempty"`
	WaitingOn    *string `json:"waiting_on"`
	WaitingKnown *bool   `json:"waiting_known,omitempty"`
	Link         string  `json:"link"`
	UpdatedAt    string  `json:"updated_at"`
}

func levelRank(level string) int {
	switch level {
	case LevelRoadblock:
		return 0
	case LevelNeedsAnswer:
		return 1
	default:
		return 2
	}
}

func strPtr(s string) *string {
	if s == "" {
		return nil
	}
	v := s
	return &v
}

// ProjectIssues deterministically transforms raw issue snapshots into sorted,
// plain-text Bridge cards. Pull requests and closed issues are dropped; links
// are always constructed from the configured repo and issue number.
func ProjectIssues(repo string, raw []RawIssue) []Item {
	items := make([]Item, 0, len(raw))
	seen := make(map[int]bool, len(raw))
	for _, r := range raw {
		if r.Number <= 0 || seen[r.Number] {
			continue
		}
		seen[r.Number] = true
		if len(r.PullRequest) > 0 && string(r.PullRequest) != "null" {
			continue
		}
		if r.State != "" && !strings.EqualFold(r.State, "open") {
			continue
		}

		level := LevelNone
		var hasRoadblock, hasNeedsAnswer bool
		var owners, waiting []string
		for _, lbl := range r.Labels {
			cleanLbl := CleanPlainText(lbl, 80, true)
			lower := strings.ToLower(cleanLbl)
			switch {
			case lower == "roadblock":
				hasRoadblock = true
			case lower == "needs-answer":
				hasNeedsAnswer = true
			case strings.HasPrefix(lower, "owner:"):
				name := CleanPlainText(cleanLbl[len("owner:"):], MaxNameRunes, true)
				if name != "" {
					owners = append(owners, name)
				}
			case strings.HasPrefix(lower, "waiting-on:"):
				name := CleanPlainText(cleanLbl[len("waiting-on:"):], MaxNameRunes, true)
				if name != "" {
					waiting = append(waiting, name)
				}
			}
		}
		if hasRoadblock {
			level = LevelRoadblock
		} else if hasNeedsAnswer {
			level = LevelNeedsAnswer
		}

		title := CleanPlainText(r.Title, MaxTitleRunes, true)
		if title == "" {
			continue
		}

		// The sender caps issue bodies at MaxTextRunes (2,000), so a body of
		// exactly MaxTextRunes counts as shortened as well as anything longer.
		rawBodyOverLimit := utf8.RuneCountInString(r.Body) >= MaxTextRunes
		cleanedBody := CleanPlainText(truncateRunes(r.Body, MaxTextRunes+1), MaxTextRunes+1, false)
		var stopped, text string
		var shortened bool
		if level == LevelRoadblock && cleanedBody != "" {
			parts := strings.SplitN(cleanedBody, "\n", 2)
			stopped = truncateRunes(strings.TrimSpace(parts[0]), MaxStoppedRunes)
			if len(parts) == 2 {
				rest := strings.TrimSpace(parts[1])
				if rawBodyOverLimit || utf8.RuneCountInString(rest) > MaxTextRunes {
					shortened = true
				}
				text = truncateRunes(rest, MaxTextRunes)
			} else if rawBodyOverLimit {
				shortened = true
			}
		} else if cleanedBody != "" {
			rest := strings.TrimSpace(cleanedBody)
			if rawBodyOverLimit || utf8.RuneCountInString(rest) > MaxTextRunes {
				shortened = true
			}
			text = truncateRunes(rest, MaxTextRunes)
		}

		updatedAt := ""
		if t, err := time.Parse(time.RFC3339, strings.TrimSpace(r.UpdatedAt)); err == nil {
			updatedAt = t.UTC().Format(time.RFC3339)
		}

		items = append(items, Item{
			ID:        r.Number,
			Title:     title,
			Level:     level,
			Stopped:   strPtr(stopped),
			Text:      strPtr(text),
			Shortened: shortened,
			Owner:     strPtr(strings.Join(owners, ", ")),
			WaitingOn: strPtr(strings.Join(waiting, ", ")),
			Link:      "https://github.com/" + repo + "/issues/" + strconv.Itoa(r.Number),
			UpdatedAt: updatedAt,
		})
	}

	sort.SliceStable(items, func(i, j int) bool {
		ri, rj := levelRank(items[i].Level), levelRank(items[j].Level)
		if ri != rj {
			return ri < rj
		}
		if items[i].UpdatedAt != items[j].UpdatedAt {
			return items[i].UpdatedAt > items[j].UpdatedAt
		}
		return items[i].ID < items[j].ID
	})
	return items
}
