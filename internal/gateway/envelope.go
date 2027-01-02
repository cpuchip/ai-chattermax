// Package gateway is the single multiplexed WebSocket per client: one connection
// carries every channel (room) the client is subscribed to. It generalizes the
// earlier per-room socket (AX3-2) into a typed envelope with a channel field.
package gateway

import (
	"encoding/json"

	"github.com/cpuchip/ai-chattermax/internal/call"
	"github.com/cpuchip/ai-chattermax/internal/giphy"
	"github.com/cpuchip/ai-chattermax/internal/store"
)

// Client→server frame types: "subscribe", "message", "history", "typing",
// "reaction", "mood", "status", "turn.ack", "room.resting", "scene.sit",
// "scene.stand", "scene.away", "scene.focus", "ship.join", "ship.me",
// "ship.table", "ship.leave". Server→client frame types: "ready", "message",
// "message.edited", "message.deleted", "history", "presence", "typing",
// "reaction", "mood", "status", "cast", "program", "initiative",
// "notification", "policy", "notice", "unsubscribed", "room.updated",
// "room.added", "dm.added", "dm.deleted", "room.members", "room.unread", "room.read", "server.roles",
// "persona.paused", "card.changed", "task.changed", "pins.changed",
// "picture.note", "picture.note.updated", "picture.note.deleted",
// "attachment.removed", "emoji.changed", "user.avatar", "scene.state",
// "scene.updated", "scene.table.updated", "ship.state", "ship.kicked", "ship.aboard",
// "call.state", "call.kicked", "error".
//
// There is NO "subscribed" ack frame and there never was — an earlier draft of
// this comment listed one and it survived here long enough to reach a
// cross-stack protocol review (claks treaty v0.1, 2026-08-25) as a genuine
// ambiguity. Subscribe is acknowledged by its effects: a "history" frame and a
// roster-bearing "presence" frame. This comment is now the wire contract's
// inventory; if a frame type is added, add it here in the same change.
type clientFrame struct {
	Type     string   `json:"type"`
	Channel  string   `json:"channel,omitempty"`
	Channels []string `json:"channels,omitempty"`
	Body     string   `json:"body,omitempty"`
	Limit          int      `json:"limit,omitempty"`
	AfterID        string   `json:"afterId,omitempty"`        // history catch-up cursor (messages strictly newer than this id)
	AfterNum       int64    `json:"afterNum,omitempty"`       // history catch-up cursor (messages with num > afterNum)
	AfterChangeSeq *int64   `json:"afterChangeSeq,omitempty"` // edit/delete delta sync cursor (messages with change_seq > afterChangeSeq)
	// Reaction fields (type == "reaction").
	MessageID string `json:"messageId,omitempty"`
	Emoji     string `json:"emoji,omitempty"`
	Op        string `json:"op,omitempty"` // add | remove
	// Mood field (type == "mood").
	Mood string `json:"mood,omitempty"`
	// Typing stop flag (type == "typing").
	Stop bool `json:"stop,omitempty"`
	// Persona status fields (type == "status", personas only).
	State string `json:"state,omitempty"`
	Note  string `json:"note,omitempty"`
	// Echo (type == "message"): opt in to receiving your own message's
	// broadcast frame — the authoritative server-assigned id/ts — instead of
	// relying on optimistic rendering. Added for agent clients that need to
	// correlate their own sends (claks treaty Q3, ruled by Michael 2026-08-25;
	// chillacks converged on the same opt-in independently). Default stays
	// false: the browser UI renders optimistically and never sets it.
	Echo bool `json:"echo,omitempty"`
	// Cast attribution (type == "message", personas only): speak as a named
	// cast member — auto-created on first use (DH-2).
	SubPersona string `json:"subPersona,omitempty"`
	// AttachmentIDs (type == "message", room channels): pending uploaded file
	// IDs to bind atomically to the new message.
	AttachmentIDs []string `json:"attachmentIds,omitempty"`
	// Gifs (type == "message", room channels): external GIF id references
	// (no media URLs are ever stored; readers resolve ids directly).
	Gifs []giphy.GIF `json:"gifs,omitempty"`
	// ReplyTo (type == "message"): optional target message UUID or "#num"/"num"
	// in the same channel that this message replies to.
	ReplyTo string `json:"replyTo,omitempty"`
	// ThreadRootID (type == "message", room channels): optional thread root UUID
	// or "#num"/"num" in the same room. The server always resolves and flattens
	// to the canonical top-level root (one level only).
	ThreadRootID string `json:"threadRootId,omitempty"`
	// Threaded (type == "subscribe" | "history"): opt in to top-level-only room
	// history (thread replies stay in their side threads; old clients omit this
	// and keep seeing thread answers as normal replies).
	Threaded bool `json:"threaded,omitempty"`
	// Spoken (type == "message", signed-in humans only): hint that the message
	// was transcribed from voice input. Refused from persona connections.
	Spoken bool `json:"spoken,omitempty"`
	// AboutCardID (type == "message", room channels): optional decision card UUID
	// in the same room that this message discusses.
	AboutCardID string `json:"aboutCardId,omitempty"`
	// Scene chair / away / focus fields (type == "scene.sit" | "scene.stand" |
	// "scene.away" | "scene.focus"; scene.focus uses Channel, empty means none).
	Chair string `json:"chair,omitempty"`
	Away  bool   `json:"away,omitempty"`
	// Shared ship fields (type == "ship.join" | "ship.me" | "ship.table" | "ship.leave").
	ServerID string  `json:"serverId,omitempty"`
	Win      string  `json:"win,omitempty"`
	What     *string `json:"what,omitempty"`
}

// Participant is a presence/roster entry (deduped by ID across connections).
type Participant struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	Kind          string `json:"kind"` // human | persona
	Avatar        string `json:"avatar,omitempty"`
	Mood          string `json:"mood,omitempty"`          // emoji status (humans, REM-3)
	RespondPolicy string `json:"respondPolicy,omitempty"` // personas: mentioned | all | judgment
	Paused        bool   `json:"paused,omitempty"`        // personas: stopped by owner/admin
	Status        string `json:"status,omitempty"`        // personas: working | free | "" (unknown)
	StatusNote    string `json:"statusNote,omitempty"`    // room-scoped plain note (humans only)
	StatusSince   string `json:"statusSince,omitempty"`   // RFC3339 start time of current working stretch
}

// Outbound frame shapes.
type readyFrame struct {
	Type    string      `json:"type"` // "ready"
	Session Participant `json:"session"`
	Version string      `json:"version,omitempty"`
	BootID  string      `json:"bootId,omitempty"`
}

type messageFrame struct {
	Type        string        `json:"type"` // "message"
	Channel     string        `json:"channel"`
	ChannelKind string        `json:"channelKind,omitempty"` // room | dm
	Message     store.Message `json:"message"`
	Addressed   []string      `json:"addressed,omitempty"` // persona IDs addressed by this message
}

type policyFrame struct {
	Type          string `json:"type"` // "policy"
	RespondPolicy string `json:"respondPolicy"`
}

type unsubscribedFrame struct {
	Type    string `json:"type"` // "unsubscribed"
	Channel string `json:"channel"`
}

type historyFrame struct {
	Type        string          `json:"type"` // "history"
	Channel     string          `json:"channel"`
	ChannelKind string          `json:"channelKind,omitempty"` // room | dm
	AfterID     string          `json:"afterId,omitempty"`
	AfterNum    int64           `json:"afterNum,omitempty"`
	ChangeSeq   int64           `json:"changeSeq,omitempty"`
	Messages    []store.Message `json:"messages"`
	Updated     []store.Message `json:"updated,omitempty"`
}

type messageEditedFrame struct {
	Type          string        `json:"type"` // "message.edited"
	Channel       string        `json:"channel"`
	ChannelKind   string        `json:"channelKind,omitempty"` // room | dm
	Message       store.Message `json:"message"`
	ChangeSeq     int64         `json:"changeSeq,omitempty"`
	WorkingUpdate bool          `json:"workingUpdate,omitempty"`
}

type messageDeletedFrame struct {
	Type                 string               `json:"type"` // "message.deleted"
	Channel              string               `json:"channel"`
	ChannelKind          string               `json:"channelKind,omitempty"` // room | dm
	MessageID            string               `json:"messageId"`
	MessageNum           int64                `json:"messageNum,omitempty"`
	SenderName           string               `json:"sender,omitempty"`
	SenderKind           string               `json:"senderKind,omitempty"`
	DeletedAt            string               `json:"deletedAt"`
	ChangeSeq            int64                `json:"changeSeq,omitempty"`
	ThreadRootID         string          `json:"threadRootId,omitempty"`
	Thread               json.RawMessage `json:"thread,omitempty"`
	RemovedAttachmentIDs []string             `json:"removedAttachmentIds,omitempty"`
	RemovedNoteIDs       []string             `json:"removedNoteIds,omitempty"`
	WorkingUpdate        bool                 `json:"workingUpdate,omitempty"`
}

type pinsChangedFrame struct {
	Type    string          `json:"type"` // "pins.changed"
	Channel string          `json:"channel"`
	Pins    []store.RoomPin `json:"pins"`
}

type pictureNoteUpdatedFrame struct {
	Type         string            `json:"type"` // "picture.note.updated"
	Channel      string            `json:"channel"`
	AttachmentID string            `json:"attachmentId"`
	Note         store.PictureNote `json:"note"`
}

type pictureNoteDeletedFrame struct {
	Type         string `json:"type"` // "picture.note.deleted"
	Channel      string `json:"channel"`
	AttachmentID string `json:"attachmentId"`
	NoteID       string `json:"noteId"`
}

type noticeFrame struct {
	Type    string   `json:"type"` // "notice"
	Code    string   `json:"code"` // restarting | agent_offline
	Message string   `json:"message"`
	Channel string   `json:"channel,omitempty"`
	RetryMs int      `json:"retryMs,omitempty"`
	Names   []string `json:"names,omitempty"`
}

type presenceFrame struct {
	Type    string        `json:"type"`            // "presence"
	Channel string        `json:"channel"`
	State   string        `json:"state,omitempty"` // join | leave (for a single who)
	Who     *Participant  `json:"who,omitempty"`
	Roster  []Participant `json:"roster,omitempty"` // full snapshot (on subscribe)
}

type typingFrame struct {
	Type    string `json:"type"` // "typing"
	Channel string `json:"channel"`
	Who     string `json:"who"`
	WhoID   string `json:"whoId,omitempty"`
	WhoKind string `json:"whoKind,omitempty"`
	Stop    bool   `json:"stop,omitempty"`
}

type statusFrame struct {
	Type    string `json:"type"` // "status"
	Channel string `json:"channel"`
	WhoID   string `json:"whoId"`
	State   string `json:"state"`
	Note    string `json:"note,omitempty"`
	Since   string `json:"since,omitempty"`
}

type notificationFrame struct {
	Type         string             `json:"type"` // "notification"
	Notification store.Notification `json:"notification"`
}

type moodFrame struct {
	Type    string      `json:"type"` // "mood"
	Channel string      `json:"channel"`
	Who     Participant `json:"who"`
}

type castFrame struct {
	Type    string             `json:"type"` // "cast"
	Channel string             `json:"channel"`
	Cast    []store.SubPersona `json:"cast"`
}

// programFrame announces a holodeck session boundary (DH-4): persona hosts
// write their campaign notes and rotate sessions on "archive"; "resume"
// reopens play on fresh sessions seeded from the campaign log.
type programFrame struct {
	Type    string `json:"type"` // "program"
	Channel string `json:"channel"`
	Op      string `json:"op"` // archive | resume
	By      string `json:"by"`
}

type reactionFrame struct {
	Type      string      `json:"type"` // "reaction"
	Channel   string      `json:"channel"`
	MessageID string      `json:"messageId"`
	Emoji     string      `json:"emoji"`
	EmojiName string      `json:"emojiName,omitempty"`
	Op        string      `json:"op"` // add | remove
	Who       Participant `json:"who"`
}

type attachmentRemovedFrame struct {
	Type         string `json:"type"` // "attachment.removed"
	Channel      string `json:"channel"`
	MessageID    string `json:"messageId"`
	AttachmentID string `json:"attachmentId"`
	RemovedAt    string `json:"removedAt"`
}

type customEmojiChangedFrame struct {
	Type     string `json:"type"` // "emoji.changed"
	ServerID string `json:"serverId"`
}

type userAvatarFrame struct {
	Type      string `json:"type"` // "user.avatar"
	UserID    string `json:"userId"`
	AvatarURL string `json:"avatarUrl"`
}

type roomUpdatedFrame struct {
	Type                string           `json:"type"` // "room.updated"
	Channel             string           `json:"channel"`
	RoomKind            string           `json:"roomKind"`
	WorkingUntil        string           `json:"workingUntil,omitempty"`
	WorkingPaused       bool             `json:"workingPaused"`
	WorkingPausedOrphan bool             `json:"workingPausedOrphan"`
	PeopleOnly          bool             `json:"peopleOnly"`
	WorkRev             int64            `json:"workRev"`
	Stops               []store.RoomStop `json:"stops"`
}

type roomAddedFrame struct {
	Type string     `json:"type"` // "room.added"
	Room store.Room `json:"room"`
}

type dmAddedFrame struct {
	Type      string          `json:"type"` // "dm.added"
	DM        store.DMSummary `json:"dm"`
	HasUnread bool            `json:"hasUnread"`
}

type dmDeletedFrame struct {
	Type string `json:"type"` // "dm.deleted"
	DMID string `json:"dmId"`
}

type roomMembersChangedFrame struct {
	Type    string `json:"type"` // "room.members"
	Channel string `json:"channel"`
}

type roomUnreadFrame struct {
	Type       string `json:"type"` // "room.unread"
	ServerID   string `json:"serverId"`
	Channel    string `json:"channel"`
	Op         string `json:"op"` // add | remove
	MessageNum int64  `json:"messageNum"`
}

type roomReadFrame struct {
	Type         string `json:"type"` // "room.read"
	ServerID     string `json:"serverId"`
	Channel      string `json:"channel"`
	LastReadNum  int64  `json:"lastReadNum"`
	LastReadID   string `json:"lastReadId,omitempty"`
	UnreadCount  int    `json:"unreadCount"`
	CountedToNum int64  `json:"countedToNum"`
}

type serverRolesChangedFrame struct {
	Type     string `json:"type"` // "server.roles"
	ServerID string `json:"serverId"`
}

type sharedLinesChangedFrame struct {
	Type     string `json:"type"` // "shared.lines"
	ServerID string `json:"serverId"`
}

type personaPausedFrame struct {
	Type           string `json:"type"` // "persona.paused"
	PersonaID      string `json:"personaId"`
	Paused         bool   `json:"paused"`
	PausedByUserID string `json:"pausedByUserId,omitempty"`
	PausedByName   string `json:"pausedByName,omitempty"`
	PausedByAdmin  bool   `json:"pausedByAdmin,omitempty"`
}

type personaGrantFrame struct {
	Type      string                 `json:"type"` // "persona.grant"
	PersonaID string                 `json:"personaId"`
	RoomID    string                 `json:"roomId"`
	Grant     store.PersonaRoomGrant `json:"grant"`
}

type pictureNoteFrame struct {
	Type         string            `json:"type"` // "picture.note"
	Channel      string            `json:"channel"`
	AttachmentID string            `json:"attachmentId"`
	Note         store.PictureNote `json:"note"`
}

type cardChangedFrame struct {
	Type    string         `json:"type"` // "card.changed"
	Channel string         `json:"channel"`
	Card    store.CardView `json:"card"`
}

type taskChangedFrame struct {
	Type    string         `json:"type"` // "task.changed"
	Channel string         `json:"channel"`
	Task    store.TaskView `json:"task"`
}

type callStateFrame struct {
	Type    string         `json:"type"` // "call.state"
	Channel string         `json:"channel"`
	Call    call.CallState `json:"call"`
}

type callKickedFrame struct {
	Type     string `json:"type"` // "call.kicked"
	Channel  string `json:"channel"`
	Reason   string `json:"reason"`
	Message  string `json:"message"`
	TicketID string `json:"ticketId,omitempty"`
}

type errorFrame struct {
	Type    string `json:"type"` // "error"
	Code    string `json:"code,omitempty"`
	Channel string `json:"channel,omitempty"`
	Message string `json:"message"`
}
