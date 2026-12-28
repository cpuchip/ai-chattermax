package store

import (
	"slices"
	"testing"
)

func TestMentionedPersonaIDs(t *testing.T) {
	personas := []Persona{
		{ID: "p1", Slug: "dm-assistant", DisplayName: "DM Assistant"},
		{ID: "p2", Slug: "npc-ally", DisplayName: "NPC Ally"},
		{ID: "p3", Slug: "scout-bot", DisplayName: "Scout"},
	}
	cast := []SubPersona{
		{ID: "sp1", PersonaID: "p2", DisplayName: "Grimble"},
	}

	cases := []struct {
		name     string
		body     string
		senderID string
		want     []string
	}{
		{"none mentioned", "Hello everyone in the room", "u1", nil},
		{"slug mention", "Hey @dm-assistant can you check?", "u1", []string{"p1"}},
		{"no-space display mention", "Hey @DMAssistant please look", "u1", []string{"p1"}},
		{"spaced display mention", "Hey @DM Assistant, check this link", "u1", []string{"p1"}},
		{"unique first word", "@Scout what do you see?", "u1", []string{"p3"}},
		{"cast name routes to voicing persona", "@Grimble open the door!", "u1", []string{"p2"}},
		{"multiple mentioned", "@dm-assistant and @NPCAlly join in", "u1", []string{"p1", "p2"}},
		{"sender never self-addresses", "@dm-assistant checking in", "p1", nil},
		{"partial word does not match", "email someone@scouted.example", "u1", nil},
		{"trailing period", "Thanks @Scout.", "u1", []string{"p3"}},
		{"trailing ellipsis", "Waiting on @Scout...", "u1", []string{"p3"}},
		{"trailing hyphen and underscore", "Check @dm-assistant- and @Scout_", "u1", []string{"p1", "p3"}},
		{"trailing period after spaced name", "Thanks @DM Assistant.", "u1", []string{"p1"}},
		{"trailing period on cast name", "Good job @Grimble.", "u1", []string{"p2"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := MentionedPersonaIDs(tc.body, tc.senderID, personas, cast)
			if !slices.Equal(got, tc.want) {
				t.Fatalf("MentionedPersonaIDs(%q) = %v, want %v", tc.body, got, tc.want)
			}
		})
	}
}

func TestMentionTrailingPunctuationPrefersUntrimmed(t *testing.T) {
	personas := []Persona{
		{ID: "p1", Slug: "quill", DisplayName: "Quill"},
		{ID: "p2", Slug: "quill_", DisplayName: "Quill Under"},
	}
	if got := MentionedPersonaIDs("Thanks @quill_", "u1", personas, nil); !slices.Equal(got, []string{"p2"}) {
		t.Fatalf("exact untrimmed slug must win, got %v", got)
	}
	if got := MentionedPersonaIDs("Thanks @quill_.", "u1", personas, nil); !slices.Equal(got, []string{"p2"}) {
		t.Fatalf("stripping only trailing period must match quill_, got %v", got)
	}
	if got := MentionedPersonaIDs("Thanks @Quill.", "u1", personas, nil); !slices.Equal(got, []string{"p1"}) {
		t.Fatalf("Thanks @Quill. must wake Quill, got %v", got)
	}

	members := []Member{
		{UserID: "u1", DisplayName: "Michael"},
		{UserID: "u2", DisplayName: "Alex"},
	}
	if got := MentionedUserIDs("Thanks @Michael.", "u2", members); !slices.Equal(got, []string{"u1"}) {
		t.Fatalf("MentionedUserIDs trailing period = %v, want [u1]", got)
	}
}

func TestResolvePersonaMentionsAmbiguous(t *testing.T) {
	personas := []Persona{
		{ID: "p1", Slug: "helper-1", DisplayName: "Helper"},
		{ID: "p2", Slug: "helper-2", DisplayName: "Helper"},
	}
	ids, amb := ResolvePersonaMentions("Hey @Helper please look", "u1", personas, nil)
	if len(ids) != 0 {
		t.Fatalf("ambiguous @Helper must wake nobody, got %v", ids)
	}
	if !slices.Equal(amb, []string{"Helper"}) {
		t.Fatalf("ambiguous = %v, want [Helper]", amb)
	}
	idsDot, ambDot := ResolvePersonaMentions("Thanks @Helper.", "u1", personas, nil)
	if len(idsDot) != 0 || !slices.Equal(ambDot, []string{"Helper"}) {
		t.Fatalf("ambiguous @Helper. must stay ambiguous, got ids=%v amb=%v", idsDot, ambDot)
	}
	ids2, amb2 := ResolvePersonaMentions("Hey @helper-1 please look", "u1", personas, nil)
	if !slices.Equal(ids2, []string{"p1"}) || len(amb2) != 0 {
		t.Fatalf("slug @helper-1 must match uniquely, got ids=%v amb=%v", ids2, amb2)
	}
}
