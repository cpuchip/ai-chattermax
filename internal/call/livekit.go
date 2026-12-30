package call

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// LiveKitClient talks to LiveKit's RoomService Twirp JSON endpoints directly.
type LiveKitClient struct {
	BaseURL    string
	APIKey     string
	APISecret  string
	HTTPClient *http.Client
	Now        func() time.Time
}

// NewLiveKitClient constructs a plain-JSON RoomService client.
func NewLiveKitClient(baseURL, apiKey, apiSecret string) *LiveKitClient {
	return &LiveKitClient{
		BaseURL:   strings.TrimRight(strings.TrimSpace(baseURL), "/"),
		APIKey:    strings.TrimSpace(apiKey),
		APISecret: strings.TrimSpace(apiSecret),
		HTTPClient: &http.Client{
			Timeout: 6 * time.Second,
		},
		Now: time.Now,
	}
}

func (c *LiveKitClient) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

// FlexInt64 unmarshals ProtoJSON int64 fields, which LiveKit encodes as
// quoted strings (e.g. "1798673000") while tests/mocks may send JSON numbers.
type FlexInt64 int64

func (f *FlexInt64) UnmarshalJSON(b []byte) error {
	s := strings.TrimSpace(string(b))
	if s == "" || s == "null" {
		*f = 0
		return nil
	}
	if len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"' {
		s = s[1 : len(s)-1]
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return err
	}
	*f = FlexInt64(n)
	return nil
}

// LKRoom is the subset of LiveKit's Room JSON we inspect.
type LKRoom struct {
	Name            string    `json:"name"`
	NumParticipants uint32    `json:"num_participants"`
	CreationTime    FlexInt64 `json:"creation_time"`
}

// LKParticipant is the subset of LiveKit's ParticipantInfo JSON we inspect.
type LKParticipant struct {
	Identity   string                 `json:"identity"`
	Name       string                 `json:"name"`
	State      json.RawMessage        `json:"state,omitempty"`
	JoinedAt   FlexInt64              `json:"joined_at,omitempty"`
	Permission *ParticipantPermission `json:"permission,omitempty"`
	Tracks     []LKTrackInfo          `json:"tracks,omitempty"`
}

// LKTrackInfo is the subset of TrackInfo returned by ListParticipants.
type LKTrackInfo struct {
	SID    string          `json:"sid,omitempty"`
	Source json.RawMessage `json:"source,omitempty"`
	Muted  bool            `json:"muted,omitempty"`
}

// ParticipantPermission matches LiveKit's UpdateParticipant permission object.
type ParticipantPermission struct {
	CanSubscribe         bool     `json:"can_subscribe"`
	CanPublish           bool     `json:"can_publish"`
	CanPublishData       bool     `json:"can_publish_data"`
	CanUpdateMetadata    bool     `json:"can_update_metadata"`
	CanPublishSources    []string `json:"can_publish_sources,omitempty"`
}

// IsScreenShareSource checks whether a LiveKit TrackSource JSON value represents SCREEN_SHARE.
// LiveKit JSON may encode protobuf enums as string ("SCREEN_SHARE") or integer (3).
func IsScreenShareSource(raw json.RawMessage) bool {
	s := strings.TrimSpace(string(raw))
	return s == `"SCREEN_SHARE"` || s == `"screen_share"` || s == "3"
}

// RoomError represents a non-200 response from LiveKit RoomService.
type RoomError struct {
	Method     string
	StatusCode int
	Code       string
	Msg        string
}

func (e *RoomError) Error() string {
	if e.Code != "" || e.Msg != "" {
		return fmt.Sprintf("livekit %s: HTTP %d (%s: %s)", e.Method, e.StatusCode, e.Code, e.Msg)
	}
	return fmt.Sprintf("livekit %s: HTTP %d", e.Method, e.StatusCode)
}

// IsNotFound reports whether LiveKit returned a not_found error (e.g. room or participant already gone).
func IsNotFound(err error) bool {
	if err == nil {
		return false
	}
	re, ok := err.(*RoomError)
	if !ok {
		return false
	}
	return re.StatusCode == http.StatusNotFound || strings.EqualFold(re.Code, "not_found")
}

func (c *LiveKitClient) rpc(ctx context.Context, method, roomForToken string, reqBody, respOut any) error {
	tok, err := AdminToken(c.APIKey, c.APISecret, roomForToken, c.now())
	if err != nil {
		return err
	}
	rawReq, err := json.Marshal(reqBody)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.BaseURL+"/twirp/livekit.RoomService/"+method, bytes.NewReader(rawReq))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+tok)

	client := c.HTTPClient
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("livekit %s: %w", method, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return fmt.Errorf("livekit %s: read body: %w", method, err)
	}
	if resp.StatusCode != http.StatusOK {
		var twirpErr struct {
			Code string `json:"code"`
			Msg  string `json:"msg"`
		}
		_ = json.Unmarshal(body, &twirpErr)
		return &RoomError{
			Method:     method,
			StatusCode: resp.StatusCode,
			Code:       twirpErr.Code,
			Msg:        twirpErr.Msg,
		}
	}
	if respOut != nil && len(bytes.TrimSpace(body)) > 0 {
		if err := json.Unmarshal(body, respOut); err != nil {
			return fmt.Errorf("livekit %s: decode: %w", method, err)
		}
	}
	return nil
}

// CreateRoom creates (or ensures) a LiveKit room with explicit caps.
func (c *LiveKitClient) CreateRoom(ctx context.Context, name string, maxParticipants uint32) (LKRoom, error) {
	if maxParticipants == 0 {
		maxParticipants = 4
	}
	var out LKRoom
	err := c.rpc(ctx, "CreateRoom", name, map[string]any{
		"name":              name,
		"empty_timeout":     60,
		"departure_timeout": 5,
		"max_participants":  maxParticipants,
	}, &out)
	return out, err
}

// DeleteRoom ends a LiveKit room and disconnects all participants.
func (c *LiveKitClient) DeleteRoom(ctx context.Context, room string) error {
	return c.rpc(ctx, "DeleteRoom", room, map[string]any{
		"room": room,
	}, nil)
}

// ListRooms lists active LiveKit rooms (used to rediscover running calls after chat restart).
func (c *LiveKitClient) ListRooms(ctx context.Context) ([]LKRoom, error) {
	var out struct {
		Rooms []LKRoom `json:"rooms"`
	}
	if err := c.rpc(ctx, "ListRooms", "", map[string]any{}, &out); err != nil {
		return nil, err
	}
	return out.Rooms, nil
}

// ListParticipants returns the current participants of a LiveKit room.
func (c *LiveKitClient) ListParticipants(ctx context.Context, room string) ([]LKParticipant, error) {
	var out struct {
		Participants []LKParticipant `json:"participants"`
	}
	if err := c.rpc(ctx, "ListParticipants", room, map[string]any{
		"room": room,
	}, &out); err != nil {
		return nil, err
	}
	return out.Participants, nil
}

// RemoveParticipant kicks an identity out of a LiveKit room immediately.
func (c *LiveKitClient) RemoveParticipant(ctx context.Context, room, identity string) error {
	return c.rpc(ctx, "RemoveParticipant", room, map[string]any{
		"room":     room,
		"identity": identity,
	}, nil)
}

// UpdateParticipant updates a participant's publish permissions (used for single-presenter screen share).
func (c *LiveKitClient) UpdateParticipant(ctx context.Context, room, identity string, perm ParticipantPermission) error {
	return c.rpc(ctx, "UpdateParticipant", room, map[string]any{
		"room":       room,
		"identity":   identity,
		"permission": perm,
	}, nil)
}
