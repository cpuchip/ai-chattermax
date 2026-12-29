// Package store is the data-access layer over the platform's Postgres schema.
// One Store wraps the pool; methods are grouped by entity across sibling files.
package store

import (
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Store is the repository facade over the connection pool.
type Store struct {
	pool *pgxpool.Pool
}

// New wraps a pool.
func New(pool *pgxpool.Pool) *Store { return &Store{pool: pool} }

// --- Models -----------------------------------------------------------------

// User is an authenticated human.
type User struct {
	ID              string     `json:"id"`
	ExternalSubject string     `json:"-"`
	DisplayName     string     `json:"displayName"`
	Email           string     `json:"-"`
	AvatarURL       string     `json:"avatarUrl,omitempty"`
	Mood            string     `json:"mood,omitempty"`
	CreatedAt       time.Time  `json:"createdAt"`
	LastSeenAt      time.Time  `json:"lastSeenAt"`
}

// Server is a workspace.
type Server struct {
	ID          string    `json:"id"`
	Slug        string    `json:"slug"`
	Name        string    `json:"name"`
	OwnerUserID string    `json:"ownerUserId"`
	JoinToken   string    `json:"joinToken,omitempty"` // only exposed to admins
	CreatedAt   time.Time `json:"createdAt"`
}

// Invite is an open single-use invite's metadata. Neither the raw token nor its
// hash is ever serialized in list responses.
type Invite struct {
	ID        string    `json:"id"`
	ServerID  string    `json:"serverId"`
	CreatedBy string    `json:"createdBy"`
	ExpiresAt time.Time `json:"expiresAt"`
	CreatedAt time.Time `json:"createdAt"`
}

// RoomStop records one person's active stop on a room.
type RoomStop struct {
	UserID    string    `json:"userId"`
	Name      string    `json:"name"`
	StoppedAt time.Time `json:"stoppedAt"`
}

// Room is a channel.
type Room struct {
	ID                  string     `json:"id"`
	ServerID            string     `json:"serverId"`
	Slug                string     `json:"slug"`
	Name                string     `json:"name"`
	Visibility          string     `json:"visibility"`
	Topic               string     `json:"topic,omitempty"`
	RoomKind            string     `json:"roomKind"`
	WorkingUntil        *time.Time `json:"workingUntil,omitempty"`
	WorkingPaused       bool       `json:"workingPaused,omitempty"`
	WorkingPausedOrphan bool       `json:"workingPausedOrphan,omitempty"`
	PeopleOnly          bool       `json:"peopleOnly,omitempty"`
	WorkRev             int64      `json:"workRev,omitempty"`
	Stops               []RoomStop `json:"stops,omitempty"`
	// Optional per-grant fields populated on PersonaRooms / PersonaRoomsForUser.
	WriteMode                string     `json:"writeMode,omitempty"`      // effective: write | react | read
	GrantWriteMode           string     `json:"grantWriteMode,omitempty"` // stored grant value
	CanWrite                 *bool      `json:"canWrite,omitempty"`
	CanReact                 *bool      `json:"canReact,omitempty"`
	ReactionNote             string     `json:"reactionNote,omitempty"`
	WriteModeByUserID        string     `json:"writeModeByUserId,omitempty"`
	WriteModeByName          string     `json:"writeModeByName,omitempty"`
	WriteModeByAdmin         bool       `json:"writeModeByAdmin,omitempty"`
	WriteModeAt              *time.Time `json:"writeModeAt,omitempty"`
	AdminWriteModeLock       string     `json:"adminWriteModeLock,omitempty"`
	AdminWriteModeByName     string     `json:"adminWriteModeByName,omitempty"`
	RespondPolicy            string     `json:"respondPolicy,omitempty"` // legacy-safe wire value
	RoomRespondPolicy        *string    `json:"roomRespondPolicy,omitempty"`
	EffectiveRespondPolicy   string     `json:"effectiveRespondPolicy,omitempty"`
	RespondPolicyByUserID    string     `json:"respondPolicyByUserId,omitempty"`
	RespondPolicyByName      string     `json:"respondPolicyByName,omitempty"`
	RespondPolicyByAdmin     bool       `json:"respondPolicyByAdmin,omitempty"`
	RespondPolicyAt          *time.Time `json:"respondPolicyAt,omitempty"`
	AdminRespondPolicyLock   *string    `json:"adminRespondPolicyLock,omitempty"`
	AdminRespondPolicyByName string     `json:"adminRespondPolicyByName,omitempty"`
	HasScene                 bool       `json:"hasScene,omitempty"`
	// Per-user private read watermark fields populated only on the
	// authenticated user's own room list (never on persona or admin lists).
	HasReadMark              bool       `json:"hasReadMark,omitempty"`
	LastReadNum              int64      `json:"lastReadNum,omitempty"`
	LastReadID               string     `json:"lastReadId,omitempty"`
	UnreadCount              int        `json:"unreadCount,omitempty"`
	CreatedAt           time.Time  `json:"createdAt"`
}

// Persona is an AI participant's social identity (the mind lives in the host).
type Persona struct {
	ID          string    `json:"id"`
	ServerID    string    `json:"serverId"`
	OwnerUserID string    `json:"ownerUserId"`
	Slug        string    `json:"slug"`
	DisplayName string    `json:"displayName"`
	AvatarURL   string    `json:"avatarUrl,omitempty"`
	HostKind    string    `json:"hostKind"`
	HostRef     string    `json:"hostRef,omitempty"`
	Status      string    `json:"status"`
	DMEnabled      bool                        `json:"dmEnabled"`
	Paused         bool                        `json:"paused,omitempty"`
	PausedByUserID string                      `json:"pausedByUserId,omitempty"`
	PausedByName   string                      `json:"pausedByName,omitempty"`
	PausedByAdmin  bool                        `json:"pausedByAdmin,omitempty"`
	PausedAt       *time.Time                  `json:"pausedAt,omitempty"`
	// RespondPolicy: all | mentioned | judgment | passive — how the persona's
	// host decides to take a turn on a room message.
	RespondPolicy string                      `json:"respondPolicy"`
	RoomIDs       []string                    `json:"roomIds,omitempty"`
	RoomGrants    map[string]PersonaRoomGrant `json:"roomGrants,omitempty"`
	OwnerName     string                      `json:"ownerName,omitempty"`
	OwnerInRoom   *bool                       `json:"ownerInRoom,omitempty"`
	CreatedAt     time.Time                   `json:"createdAt"`
}

// PersonaKey is a minted key's metadata (never the hash or raw value). Surfaced
// in Settings so an owner can see and revoke a persona's keys.
type PersonaKey struct {
	ID         string     `json:"id"`
	Label      string     `json:"label,omitempty"`
	CreatedAt  time.Time  `json:"createdAt"`
	LastUsedAt *time.Time `json:"lastUsedAt,omitempty"`
	RevokedAt  *time.Time `json:"revokedAt,omitempty"`
}

// Member is a server membership joined with its user (for the registry).
type Member struct {
	UserID      string `json:"userId"`
	DisplayName string `json:"displayName"`
	AvatarURL   string `json:"avatarUrl,omitempty"`
	Role        string `json:"role"`
}

// Attachment is a public wire representation of a file, image, or GIF attached
// to a message.
type Attachment struct {
	ID         string     `json:"id"`
	Kind       string     `json:"kind"` // image | file | gif
	Name       string     `json:"name,omitempty"`
	MIME       string     `json:"mime,omitempty"`
	Size       int64      `json:"size,omitempty"`
	URL        string     `json:"url,omitempty"`
	ThumbURL   string     `json:"thumbUrl,omitempty"`
	Width      int        `json:"width,omitempty"`
	Height     int        `json:"height,omitempty"`
	RemovedAt  *time.Time `json:"removedAt,omitempty"`
	Provider   string     `json:"provider,omitempty"`
	ExternalID string     `json:"externalId,omitempty"`
	Title      string     `json:"title,omitempty"`
}

// StoredAttachment includes server-only fields (storage keys, uploader IDs).
type StoredAttachment struct {
	Attachment
	RoomID            string
	MessageID         *string
	UploaderUserID    *string
	UploaderPersonaID *string
	StorageKey        string
	ThumbKey          string
	ThumbMIME         string
	SHA256            string
	CreatedAt         time.Time
}

// PendingAttachmentInput holds validated upload metadata before a message binds it.
type PendingAttachmentInput struct {
	RoomID            string
	UploaderUserID    *string
	UploaderPersonaID *string
	Kind              string
	Name              string
	MIME              string
	SizeBytes         int64
	StorageKey        string
	ThumbKey          string
	ThumbMIME         string
	SHA256            string
	Width             int
	Height            int
}

// ReplyQuote is the short reference attached to a message replying to another.
type ReplyQuote struct {
	ID         string `json:"id"`
	Num        int64  `json:"num"`
	SenderID   string `json:"senderId,omitempty"`
	SenderName string `json:"sender"`
	SenderKind string `json:"senderKind"` // human | persona
	Quote      string `json:"quote"`
	Deleted    bool   `json:"deleted,omitempty"`
}

// AboutCardRef identifies a decision card that a chat message discusses.
// OwnerPersonaID and OwnerName stay server-internal for automatic addressing.
type AboutCardRef struct {
	ID             string `json:"id"`
	Title          string `json:"title"`
	OwnerPersonaID string `json:"-"`
	OwnerName      string `json:"-"`
}

// Message is a stored message with its sender resolved for rendering.
type Message struct {
	ID                    string          `json:"id"`
	Num                   int64           `json:"num,omitempty"`
	RoomID                string          `json:"roomId,omitempty"`
	DMID                  string          `json:"dmId,omitempty"`
	SenderID              string          `json:"senderId"`
	SenderName            string          `json:"sender"`
	SenderKind            string          `json:"senderKind"` // human | persona | system
	SenderAvatar          string          `json:"senderAvatar,omitempty"`
	Body                  string          `json:"body"`
	HumanBody             string          `json:"humanBody,omitempty"`
	CreatedAt             time.Time       `json:"ts"`
	EditedAt              *time.Time      `json:"editedAt,omitempty"`
	DeletedAt             *time.Time      `json:"deletedAt,omitempty"`
	ChangeSeq             int64           `json:"changeSeq,omitempty"`
	SystemNotice          bool            `json:"systemNotice,omitempty"`
	SuppressedAddressing  bool            `json:"-"`
	SuppressedPersonaIDs  []string        `json:"-"`
	ReplyTo               *ReplyQuote     `json:"replyTo,omitempty"`
	ThreadRootID          string          `json:"threadRootId,omitempty"`
	Thread                *ThreadSummary  `json:"thread,omitempty"`
	Reactions             []Reaction      `json:"reactions,omitempty"`
	Attachments           []Attachment    `json:"attachments,omitempty"`
	PictureSpot           *PictureSpotRef `json:"pictureSpot,omitempty"`
	Addressed             []string        `json:"addressed,omitempty"`
	CallsMe               bool            `json:"callsMe,omitempty"`
	Spoken                bool            `json:"spoken,omitempty"`
	AboutCard             *AboutCardRef   `json:"aboutCard,omitempty"`
	SystemTargetPersonaID string          `json:"-"`
}
