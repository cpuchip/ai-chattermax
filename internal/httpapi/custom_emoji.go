package httpapi

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/cpuchip/ai-chattermax/internal/filestore"
	"github.com/cpuchip/ai-chattermax/internal/media"
	"github.com/cpuchip/ai-chattermax/internal/store"
)

// CustomEmojiDB is the narrow store surface needed by CustomEmojiHandlers.
type CustomEmojiDB interface {
	ValidatePersonaKey(ctx context.Context, rawKey string) (store.Persona, bool, error)
	ServerRoleForUser(ctx context.Context, serverID, userID string) (string, bool, error)
	GetCustomEmojiPolicy(ctx context.Context, serverID string) (string, error)
	SetCustomEmojiPolicy(ctx context.Context, serverID, policy string) error
	ListCustomEmoji(ctx context.Context, serverID string) ([]store.CustomEmoji, error)
	GetCustomEmoji(ctx context.Context, serverID, emojiID string) (store.CustomEmoji, error)
	InsertCustomEmoji(ctx context.Context, in store.CustomEmojiInsertInput, limits store.CustomEmojiLimits) (store.CustomEmoji, error)
	MarkCustomEmojiRemoved(ctx context.Context, serverID, emojiID string) (store.CustomEmoji, error)
	ClearCustomEmojiStorageKeys(ctx context.Context, emojiID string) error
	ListServerMembers(ctx context.Context, serverID string) ([]store.Member, error)
}

// CustomEmojiBroadcaster notifies live server members when custom emoji change.
type CustomEmojiBroadcaster interface {
	BroadcastCustomEmojiChanged(serverID string, userIDs []string)
}

// CustomEmojiLimits configures custom emoji upload caps.
type CustomEmojiLimits struct {
	MaxPerServer       int
	UserHourlyLimit    int
	ServerQuotaBytes   int64
	StrictOriginChecks bool
}

// CustomEmojiHandlers serves server-scoped custom emoji routes.
type CustomEmojiHandlers struct {
	db          CustomEmojiDB
	fs          filestore.Store
	userFromReq func(*http.Request) (store.User, bool)
	limits      CustomEmojiLimits
	slots       chan struct{}
	slotWait    time.Duration
	broadcaster CustomEmojiBroadcaster
}

// NewCustomEmojiHandlers constructs custom emoji HTTP handlers sharing the
// caller's upload slot semaphore when provided.
func NewCustomEmojiHandlers(db CustomEmojiDB, fs filestore.Store, userFromReq func(*http.Request) (store.User, bool), limits CustomEmojiLimits, slots chan struct{}) *CustomEmojiHandlers {
	if limits.MaxPerServer <= 0 {
		limits.MaxPerServer = store.DefaultCustomEmojiMaxPerServer
	}
	if limits.UserHourlyLimit <= 0 {
		limits.UserHourlyLimit = 20
	}
	if limits.ServerQuotaBytes <= 0 {
		limits.ServerQuotaBytes = 5 * 1024 * 1024 * 1024
	}
	if slots == nil {
		slots = make(chan struct{}, uploadSlots)
	}
	return &CustomEmojiHandlers{
		db:          db,
		fs:          fs,
		userFromReq: userFromReq,
		limits:      limits,
		slots:       slots,
		slotWait:    time.Minute,
	}
}

// SetBroadcaster attaches the gateway hub for live emoji.changed events.
func (h *CustomEmojiHandlers) SetBroadcaster(b CustomEmojiBroadcaster) { h.broadcaster = b }

func (h *CustomEmojiHandlers) takeSlot(ctx context.Context) (func(), bool) {
	t := time.NewTimer(h.slotWait)
	defer t.Stop()
	select {
	case h.slots <- struct{}{}:
		return func() { <-h.slots }, true
	case <-t.C:
	case <-ctx.Done():
	}
	return nil, false
}

func (h *CustomEmojiHandlers) deleteBlobQuiet(parent context.Context, key string) error {
	if key == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(parent), 10*time.Second)
	defer cancel()
	return h.fs.Delete(ctx, key)
}

func (h *CustomEmojiHandlers) notifyChanged(parent context.Context, serverID string) {
	if h.broadcaster == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(parent), 5*time.Second)
	defer cancel()
	members, err := h.db.ListServerMembers(ctx, serverID)
	if err != nil {
		log.Printf("custom emoji notify members %s: %v", serverID, err)
		return
	}
	ids := make([]string, 0, len(members))
	for _, m := range members {
		ids = append(ids, m.UserID)
	}
	h.broadcaster.BroadcastCustomEmojiChanged(serverID, ids)
}

func userMediaError(err error) string {
	msg := err.Error()
	for _, prefix := range []string{
		media.ErrImageTooLarge.Error() + ": ",
		media.ErrUnsupportedMedia.Error() + ": ",
		media.ErrCustomEmojiTooBig.Error() + ": ",
	} {
		msg = strings.TrimPrefix(msg, prefix)
	}
	return msg
}

// Register attaches custom emoji routes to the root mux.
func (h *CustomEmojiHandlers) Register(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/servers/{id}/emoji", h.list)
	mux.HandleFunc("PUT /api/servers/{id}/emoji/policy", h.setPolicy)
	mux.HandleFunc("POST /api/servers/{id}/emoji", h.create)
	mux.HandleFunc("DELETE /api/servers/{id}/emoji/{emojiId}", h.remove)
	mux.HandleFunc("GET /api/servers/{id}/emoji/{emojiId}/file", h.serveFile)
}

func (h *CustomEmojiHandlers) authHumanOrPersona(w http.ResponseWriter, r *http.Request) (fileCaller, bool) {
	if r.Header.Get("Authorization") != "" {
		raw := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		p, ok, err := h.db.ValidatePersonaKey(r.Context(), strings.TrimSpace(raw))
		if err != nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "service temporarily unavailable"})
			return fileCaller{}, false
		}
		if !ok {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid persona key"})
			return fileCaller{}, false
		}
		return fileCaller{persona: &p}, true
	}
	if u, ok := h.userFromReq(r); ok {
		return fileCaller{user: &u}, true
	}
	writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
	return fileCaller{}, false
}

func (h *CustomEmojiHandlers) authHumanOnly(w http.ResponseWriter, r *http.Request) (store.User, bool) {
	if r.Header.Get("Authorization") != "" {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "Agents cannot add or remove custom emoji."})
		return store.User{}, false
	}
	u, ok := h.userFromReq(r)
	if !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return store.User{}, false
	}
	return u, true
}

func (h *CustomEmojiHandlers) canAccessServer(ctx context.Context, c fileCaller, serverID string) (role string, ok bool, err error) {
	if c.persona != nil {
		return "agent", c.persona.ServerID == serverID, nil
	}
	return h.db.ServerRoleForUser(ctx, serverID, c.user.ID)
}

func (h *CustomEmojiHandlers) list(w http.ResponseWriter, r *http.Request) {
	c, ok := h.authHumanOrPersona(w, r)
	if !ok {
		return
	}
	serverID := r.PathValue("id")
	role, member, err := h.canAccessServer(r.Context(), c, serverID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to check server membership"})
		return
	}
	if !member {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
		return
	}
	policy, err := h.db.GetCustomEmojiPolicy(r.Context(), serverID)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
		return
	}
	items, err := h.db.ListCustomEmoji(r.Context(), serverID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to list custom emoji"})
		return
	}
	canAdd := c.user != nil && (role == "owner" || role == "admin" || policy == store.CustomEmojiPolicyMembers)
	canManage := c.user != nil && (role == "owner" || role == "admin")
	writeJSON(w, http.StatusOK, map[string]any{
		"policy":    policy,
		"canAdd":    canAdd,
		"canManage": canManage,
		"emojis":    items,
	})
}

func (h *CustomEmojiHandlers) setPolicy(w http.ResponseWriter, r *http.Request) {
	u, ok := h.authHumanOnly(w, r)
	if !ok {
		return
	}
	serverID := r.PathValue("id")
	role, member, err := h.db.ServerRoleForUser(r.Context(), serverID, u.ID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to check membership"})
		return
	}
	if !member {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
		return
	}
	if role != "owner" && role != "admin" {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "Only the server owner or admins can change this setting."})
		return
	}
	var body struct {
		Policy string `json:"policy"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
		return
	}
	if body.Policy != store.CustomEmojiPolicyMembers && body.Policy != store.CustomEmojiPolicyOwnerAdmin {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "policy must be 'members' or 'owner_admin'"})
		return
	}
	if err := h.db.SetCustomEmojiPolicy(r.Context(), serverID, body.Policy); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to update policy"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"policy": body.Policy})
}

func (h *CustomEmojiHandlers) create(w http.ResponseWriter, r *http.Request) {
	u, ok := h.authHumanOnly(w, r)
	if !ok {
		return
	}
	idemKey, ok := readIdempotencyKey(w, r)
	if !ok {
		return
	}
	if h.limits.StrictOriginChecks && !sameOrigin(r) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "cross-origin upload denied"})
		return
	}
	serverID := r.PathValue("id")
	role, member, err := h.db.ServerRoleForUser(r.Context(), serverID, u.ID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to check membership"})
		return
	}
	if !member {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
		return
	}
	policy, err := h.db.GetCustomEmojiPolicy(r.Context(), serverID)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
		return
	}
	if role != "owner" && role != "admin" && policy != store.CustomEmojiPolicyMembers {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "Only the server owner or admins can add custom emoji here."})
		return
	}

	// Read bounded multipart stream (at most 1 file <= 256 KB + 64 KB fields).
	r.Body = http.MaxBytesReader(w, r.Body, media.MaxCustomEmojiBytes+64*1024+16*1024)
	mr, err := r.MultipartReader()
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Expected a file upload form."})
		return
	}
	var name string
	var raw []byte
	var textBytes int64
	for {
		part, perr := mr.NextPart()
		if perr == io.EOF {
			break
		}
		if perr != nil {
			var maxErr *http.MaxBytesError
			if errors.As(perr, &maxErr) {
				writeJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"error": "This file is too big for a custom emoji (max 256 KB)."})
				return
			}
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Could not read upload form."})
			return
		}
		field := part.FormName()
		switch field {
		case "name":
			b, rerr := io.ReadAll(io.LimitReader(part, 128))
			_ = part.Close()
			if rerr != nil {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Could not read emoji name."})
				return
			}
			textBytes += int64(len(b))
			if textBytes > 64*1024 {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Form text is too large."})
				return
			}
			name = strings.ToLower(strings.TrimSpace(string(b)))
		case "file":
			if len(raw) > 0 {
				_ = part.Close()
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Upload one image at a time."})
				return
			}
			b, rerr := io.ReadAll(io.LimitReader(part, media.MaxCustomEmojiBytes+1))
			_ = part.Close()
			if rerr != nil {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Could not read image data."})
				return
			}
			raw = b
		default:
			_ = part.Close()
		}
	}

	if err := media.ValidateCustomEmojiName(name); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if len(raw) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Choose a JPEG, PNG, or GIF image."})
		return
	}

	rawSum := sha256.Sum256(raw)
	reqHash := store.CanonicalRequestHash("emoji.create", serverID, name, hex.EncodeToString(rawSum[:]))

	var ir idempotencyStore
	if idemKey != "" {
		if runner, ok := h.db.(idempotencyStore); ok {
			ir = runner
			found, fHash, fStatus, fIDs, lerr := ir.LookupIdempotencyKey(r.Context(), "user", u.ID, "emoji.create", idemKey)
			if lerr != nil {
				log.Printf("custom emoji idempotency lookup: %v", lerr)
				writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Could not save emoji."})
				return
			}
			if found {
				if fHash != reqHash {
					writeIdempotencyErr(w, store.ErrIdempotencyConflict)
					return
				}
				h.writeReplayedCustomEmoji(w, r, serverID, fStatus, fIDs)
				return
			}
		}
	}

	var mainKey, stillKey string
	cleanupBlobs := func() {
		if mainKey != "" {
			if err := h.deleteBlobQuiet(r.Context(), mainKey); err != nil && !errors.Is(err, filestore.ErrNotFound) {
				log.Printf("custom emoji rollback delete main %s: %v", mainKey, err)
			}
		}
		if stillKey != "" {
			if err := h.deleteBlobQuiet(r.Context(), stillKey); err != nil && !errors.Is(err, filestore.ErrNotFound) {
				log.Printf("custom emoji rollback delete still %s: %v", stillKey, err)
			}
		}
		mainKey, stillKey = "", ""
	}

	// Share the 3-slot cleaning semaphore with normal file uploads and finish
	// all media processing and blob writes BEFORE opening any DB transaction.
	releaseSlot, ok := h.takeSlot(r.Context())
	if !ok {
		if r.Context().Err() != nil {
			return
		}
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": busyText})
		return
	}
	defer releaseSlot()

	cleaned, err := media.ProcessCustomEmoji(r.Context(), raw)
	if err != nil {
		code := http.StatusBadRequest
		if errors.Is(err, media.ErrCustomEmojiTooBig) || errors.Is(err, media.ErrImageTooLarge) {
			code = http.StatusRequestEntityTooLarge
		}
		writeJSON(w, code, map[string]string{"error": userMediaError(err)})
		return
	}

	var rnd [16]byte
	_, _ = rand.Read(rnd[:])
	stem := "custom-emoji-" + serverID + "-" + hex.EncodeToString(rnd[:])
	mainKey = stem + cleaned.Ext

	if err := h.fs.Put(r.Context(), mainKey, bytes.NewReader(cleaned.Data), int64(len(cleaned.Data)), cleaned.MIME); err != nil {
		log.Printf("custom emoji put main: %v", err)
		mainKey = ""
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "Could not save emoji right now."})
		return
	}
	if len(cleaned.StillData) > 0 {
		stillKey = stem + "-still.png"
		if err := h.fs.Put(r.Context(), stillKey, bytes.NewReader(cleaned.StillData), int64(len(cleaned.StillData)), cleaned.StillMIME); err != nil {
			log.Printf("custom emoji put still: %v", err)
			stillKey = ""
			cleanupBlobs()
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "Could not save emoji right now."})
			return
		}
	}
	if r.Context().Err() != nil {
		cleanupBlobs()
		return
	}

	insertIn := store.CustomEmojiInsertInput{
		ServerID:   serverID,
		Name:       name,
		MIME:       cleaned.MIME,
		SizeBytes:  len(cleaned.Data) + len(cleaned.StillData),
		Width:      cleaned.Width,
		Height:     cleaned.Height,
		Animated:   cleaned.Animated,
		StorageKey: mainKey,
		StillKey:   stillKey,
		CreatedBy:  u.ID,
	}
	insertLimits := store.CustomEmojiLimits{
		MaxPerServer:     h.limits.MaxPerServer,
		UserHourlyLimit:  h.limits.UserHourlyLimit,
		ServerQuotaBytes: h.limits.ServerQuotaBytes,
	}

	writeInsertErr := func(err error) {
		switch {
		case errors.Is(err, store.ErrCustomEmojiNameTaken):
			writeJSON(w, http.StatusConflict, map[string]string{"error": "That emoji name is already used on this server."})
		case errors.Is(err, store.ErrCustomEmojiLimitReached):
			writeJSON(w, http.StatusConflict, map[string]string{"error": "This server already has the maximum number of custom emoji."})
		case errors.Is(err, store.ErrHourlyLimitReached):
			writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "You have reached the hourly upload limit (20 per hour). Please wait a bit."})
		case errors.Is(err, store.ErrServerQuotaReached):
			writeJSON(w, http.StatusInsufficientStorage, map[string]string{"error": "Storage limit reached. Remove old files or emoji first."})
		default:
			log.Printf("custom emoji insert: %v", err)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Could not save emoji."})
		}
	}

	// The blobs are stored: finish the row even if the line drops now, so a
	// saved row never points at blobs that were cleaned up.
	saveCtx, cancelSave := context.WithTimeout(context.WithoutCancel(r.Context()), 10*time.Second)
	defer cancelSave()
	if idemKey != "" && ir != nil {
		var created store.CustomEmoji
		res, err := ir.RunIdempotent(saveCtx, store.IdempotencySpec{
			ActorKind:   "user",
			ActorID:     u.ID,
			OpKind:      "emoji.create",
			Key:         idemKey,
			RequestHash: reqHash,
		}, func(txCtx context.Context) (int, []string, error) {
			c, err := h.db.InsertCustomEmoji(txCtx, insertIn, insertLimits)
			if err != nil {
				return 0, nil, err
			}
			created = c
			return http.StatusCreated, []string{c.ID}, nil
		})
		if err != nil {
			cleanupBlobs()
			if writeIdempotencyErr(w, err) {
				return
			}
			if r.Context().Err() != nil {
				return
			}
			writeInsertErr(err)
			return
		}
		if res.Replayed {
			cleanupBlobs()
			h.writeReplayedCustomEmoji(w, r, serverID, res.StatusCode, res.ResourceIDs)
			return
		}
		h.notifyChanged(r.Context(), serverID)
		writeJSON(w, res.StatusCode, created)
		return
	}

	created, err := h.db.InsertCustomEmoji(saveCtx, insertIn, insertLimits)
	if err != nil {
		cleanupBlobs()
		if r.Context().Err() != nil {
			return
		}
		writeInsertErr(err)
		return
	}
	h.notifyChanged(r.Context(), serverID)
	writeJSON(w, http.StatusCreated, created)
}

func (h *CustomEmojiHandlers) writeReplayedCustomEmoji(w http.ResponseWriter, r *http.Request, serverID string, status int, ids []string) {
	if len(ids) == 0 {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
		return
	}
	fresh, err := h.db.GetCustomEmoji(r.Context(), serverID, ids[0])
	if err != nil || fresh.RemovedAt != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
		return
	}
	writeJSON(w, status, fresh)
}

func (h *CustomEmojiHandlers) remove(w http.ResponseWriter, r *http.Request) {
	u, ok := h.authHumanOnly(w, r)
	if !ok {
		return
	}
	serverID := r.PathValue("id")
	emojiID := r.PathValue("emojiId")
	role, member, err := h.db.ServerRoleForUser(r.Context(), serverID, u.ID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to check membership"})
		return
	}
	if !member {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
		return
	}
	existing, err := h.db.GetCustomEmoji(r.Context(), serverID, emojiID)
	if err != nil || existing.RemovedAt != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
		return
	}
	isManager := role == "owner" || role == "admin"
	isCreator := existing.CreatedBy != nil && *existing.CreatedBy == u.ID
	if !isManager && !isCreator {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "You can only remove custom emoji you added."})
		return
	}

	// Mark removed FIRST so it disappears immediately even if blob deletion needs retry.
	marked, err := h.db.MarkCustomEmojiRemoved(r.Context(), serverID, emojiID)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
		return
	}
	allDeleted := true
	if marked.StorageKey != "" {
		if derr := h.deleteBlobQuiet(r.Context(), marked.StorageKey); derr != nil && !errors.Is(derr, filestore.ErrNotFound) {
			log.Printf("custom emoji delete main %s: %v", marked.StorageKey, derr)
			allDeleted = false
		}
	}
	if marked.StillKey != "" {
		if derr := h.deleteBlobQuiet(r.Context(), marked.StillKey); derr != nil && !errors.Is(derr, filestore.ErrNotFound) {
			log.Printf("custom emoji delete still %s: %v", marked.StillKey, derr)
			allDeleted = false
		}
	}
	if allDeleted {
		_ = h.db.ClearCustomEmojiStorageKeys(r.Context(), marked.ID)
	}
	h.notifyChanged(r.Context(), serverID)
	writeJSON(w, http.StatusOK, map[string]string{"id": marked.ID, "name": marked.Name})
}

func (h *CustomEmojiHandlers) serveFile(w http.ResponseWriter, r *http.Request) {
	c, ok := h.authHumanOrPersona(w, r)
	if !ok {
		return
	}
	serverID := r.PathValue("id")
	emojiID := r.PathValue("emojiId")
	_, member, err := h.canAccessServer(r.Context(), c, serverID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to check membership"})
		return
	}
	if !member {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
		return
	}
	item, err := h.db.GetCustomEmoji(r.Context(), serverID, emojiID)
	if err != nil || item.RemovedAt != nil || item.StorageKey == "" {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
		return
	}
	key := item.StorageKey
	mime := item.MIME
	if r.URL.Query().Get("still") == "1" && item.StillKey != "" {
		key = item.StillKey
		mime = "image/png"
	}
	rc, err := h.fs.Get(r.Context(), key)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
		return
	}
	defer func() { _ = rc.Close() }()
	w.Header().Set("Content-Type", mime)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "private, max-age=3600")
	_, _ = io.Copy(w, rc)
}

func sameOrigin(r *http.Request) bool {
	origin := r.Header.Get("Origin")
	if origin == "" {
		return true
	}
	return strings.HasSuffix(origin, "://"+r.Host)
}
