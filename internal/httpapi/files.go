package httpapi

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/cpuchip/ai-chattermax/internal/filestore"
	"github.com/cpuchip/ai-chattermax/internal/media"
	"github.com/cpuchip/ai-chattermax/internal/store"
)

// FileLimits configures per-file, per-user, and whole-server upload caps.
type FileLimits struct {
	MaxFileBytes       int64
	MaxFilesPerUpload  int
	UserQuotaBytes     int64
	UserHourlyLimit    int
	ServerQuotaBytes   int64
	StrictOriginChecks bool
}

func (l FileLimits) withDefaults() FileLimits {
	if l.MaxFileBytes <= 0 {
		l.MaxFileBytes = 10 * 1024 * 1024 // 10 MB
	}
	if l.MaxFilesPerUpload <= 0 {
		l.MaxFilesPerUpload = 10
	}
	if l.UserQuotaBytes <= 0 {
		l.UserQuotaBytes = 100 * 1024 * 1024 // 100 MB
	}
	if l.UserHourlyLimit <= 0 {
		l.UserHourlyLimit = 20
	}
	if l.ServerQuotaBytes <= 0 {
		l.ServerQuotaBytes = 2 * 1024 * 1024 * 1024 // 2 GB
	}
	return l
}

// FileDB is the narrow store surface needed by FileHandlers (enables unit tests
// without a live Postgres instance).
type FileDB interface {
	ValidatePersonaKey(ctx context.Context, rawKey string) (store.Persona, bool, error)
	CanUserAccessRoom(ctx context.Context, userID, roomID string) (bool, error)
	PersonaCanAccessRoom(ctx context.Context, personaID, roomID string) (bool, error)
	CreatePendingAttachment(ctx context.Context, in store.PendingAttachmentInput) (store.Attachment, error)
	GetAttachment(ctx context.Context, id string) (store.StoredAttachment, error)
	MarkAttachmentRemoved(ctx context.Context, id string) (store.StoredAttachment, error)
	CanUserRemoveAttachment(ctx context.Context, userID string, att store.StoredAttachment) (bool, error)
	AttachmentUsageTotals(ctx context.Context, uploaderUserID, uploaderPersonaID *string, since time.Time) (int64, int, int64, error)
}

// AttachmentBroadcaster notifies connected room clients when a file is removed.
type AttachmentBroadcaster interface {
	BroadcastAttachmentRemoved(roomID, messageID, attachmentID string, removedAt time.Time)
}

// FileHandlers serves upload, download, thumbnail, removal, and health routes
// for channel attachments. Both human session cookies and persona keys are
// supported; every download checks live channel membership.
type FileHandlers struct {
	db          FileDB
	fs          filestore.Store
	userFromReq func(*http.Request) (store.User, bool)
	limits      FileLimits
	broadcaster AttachmentBroadcaster
}

// NewFileHandlers builds the attachment HTTP handlers.
func NewFileHandlers(db FileDB, fs filestore.Store, userFromReq func(*http.Request) (store.User, bool), limits FileLimits) *FileHandlers {
	return &FileHandlers{
		db:          db,
		fs:          fs,
		userFromReq: userFromReq,
		limits:      limits.withDefaults(),
	}
}

// SetBroadcaster attaches the gateway hub for live attachment.removed events.
func (fh *FileHandlers) SetBroadcaster(b AttachmentBroadcaster) { fh.broadcaster = b }

// Register attaches the attachment routes directly to the root mux (each route
// performs dual cookie/persona-key authentication).
func (fh *FileHandlers) Register(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/files/health", fh.health)
	mux.HandleFunc("POST /api/rooms/{id}/files", fh.upload)
	mux.HandleFunc("GET /api/files/{id}", fh.download)
	mux.HandleFunc("GET /api/files/{id}/thumb", fh.downloadThumb)
	mux.HandleFunc("DELETE /api/files/{id}", fh.remove)
}

type fileCaller struct {
	user    *store.User
	persona *store.Persona
}

func (fh *FileHandlers) resolveCaller(r *http.Request) (fileCaller, bool) {
	if fh.userFromReq != nil {
		if u, ok := fh.userFromReq(r); ok {
			return fileCaller{user: &u}, true
		}
	}
	key := strings.TrimSpace(r.URL.Query().Get("key"))
	if key == "" {
		if auth := r.Header.Get("Authorization"); strings.HasPrefix(auth, "Bearer ") {
			key = strings.TrimSpace(strings.TrimPrefix(auth, "Bearer "))
		}
	}
	if key != "" {
		p, ok, err := fh.db.ValidatePersonaKey(r.Context(), key)
		if err == nil && ok {
			return fileCaller{persona: &p}, true
		}
	}
	return fileCaller{}, false
}

func (fh *FileHandlers) canAccessRoom(ctx context.Context, c fileCaller, roomID string) (bool, error) {
	if c.user != nil {
		return fh.db.CanUserAccessRoom(ctx, c.user.ID, roomID)
	}
	if c.persona != nil {
		return fh.db.PersonaCanAccessRoom(ctx, c.persona.ID, roomID)
	}
	return false, nil
}

func (fh *FileHandlers) checkOrigin(r *http.Request) bool {
	if !fh.limits.StrictOriginChecks {
		return true
	}
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin == "" {
		return true // non-browser / persona client
	}
	u, err := url.Parse(origin)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return false
	}
	return strings.EqualFold(u.Host, r.Host)
}

func (fh *FileHandlers) health(w http.ResponseWriter, r *http.Request) {
	if _, ok := fh.resolveCaller(r); !ok {
		writeErr(w, http.StatusUnauthorized, "not signed in")
		return
	}
	ok := fh.fs != nil && fh.fs.Health(r.Context()) == nil
	writeJSON(w, http.StatusOK, map[string]bool{"available": ok})
}

func (fh *FileHandlers) upload(w http.ResponseWriter, r *http.Request) {
	if !fh.checkOrigin(r) {
		writeErr(w, http.StatusForbidden, "cross-origin upload refused")
		return
	}
	caller, ok := fh.resolveCaller(r)
	if !ok {
		writeErr(w, http.StatusUnauthorized, "not signed in")
		return
	}
	roomID := r.PathValue("id")
	allowed, err := fh.canAccessRoom(r.Context(), caller, roomID)
	if err != nil || !allowed {
		writeErr(w, http.StatusForbidden, "no access to this channel")
		return
	}
	if fh.fs == nil || fh.fs.Health(r.Context()) != nil {
		writeErr(w, http.StatusServiceUnavailable, "Files aren't available right now. Messages still work.")
		return
	}

	maxTotal := fh.limits.MaxFileBytes*int64(fh.limits.MaxFilesPerUpload) + 1024*1024
	r.Body = http.MaxBytesReader(w, r.Body, maxTotal)
	if err := r.ParseMultipartForm(4 * 1024 * 1024); err != nil {
		writeErr(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("Upload too large. Limit is %s per file.", formatBytes(fh.limits.MaxFileBytes)))
		return
	}
	if r.MultipartForm != nil {
		defer r.MultipartForm.RemoveAll()
	}

	headers := r.MultipartForm.File["files"]
	if len(headers) == 0 {
		headers = r.MultipartForm.File["file"]
	}
	if len(headers) == 0 {
		writeErr(w, http.StatusBadRequest, "no files provided")
		return
	}
	if len(headers) > fh.limits.MaxFilesPerUpload {
		writeErr(w, http.StatusBadRequest, fmt.Sprintf("Too many files at once (limit is %d).", fh.limits.MaxFilesPerUpload))
		return
	}

	var uid, pid *string
	if caller.user != nil {
		uid = &caller.user.ID
	} else if caller.persona != nil {
		pid = &caller.persona.ID
	}

	userBytes, userCount, serverBytes, err := fh.db.AttachmentUsageTotals(r.Context(), uid, pid, time.Now().Add(-time.Hour))
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "could not check storage limits")
		return
	}
	if userCount+len(headers) > fh.limits.UserHourlyLimit {
		writeErr(w, http.StatusTooManyRequests, fmt.Sprintf("Upload rate limit reached (%d files per hour).", fh.limits.UserHourlyLimit))
		return
	}

	attachments := make([]store.Attachment, 0, len(headers))
	warnings := make([]string, 0)

	for _, hdr := range headers {
		if hdr.Size > fh.limits.MaxFileBytes {
			writeErr(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("File too large (%s). Limit is %s per file.", formatBytes(hdr.Size), formatBytes(fh.limits.MaxFileBytes)))
			return
		}
		f, err := hdr.Open()
		if err != nil {
			writeErr(w, http.StatusBadRequest, "could not read uploaded file")
			return
		}
		raw, err := io.ReadAll(io.LimitReader(f, fh.limits.MaxFileBytes+1))
		f.Close()
		if err != nil {
			writeErr(w, http.StatusBadRequest, "could not read uploaded file")
			return
		}
		if int64(len(raw)) > fh.limits.MaxFileBytes {
			writeErr(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("File too large. Limit is %s per file.", formatBytes(fh.limits.MaxFileBytes)))
			return
		}

		res, err := media.Process(r.Context(), hdr.Filename, raw)
		if err != nil {
			status := http.StatusBadRequest
			if errors.Is(err, media.ErrImageTooLarge) {
				status = http.StatusRequestEntityTooLarge
			}
			writeErr(w, status, err.Error())
			return
		}

		addBytes := int64(len(res.Data) + len(res.ThumbData))
		if userBytes+addBytes > fh.limits.UserQuotaBytes {
			writeErr(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("Personal storage limit reached (%s).", formatBytes(fh.limits.UserQuotaBytes)))
			return
		}
		if serverBytes+addBytes > fh.limits.ServerQuotaBytes {
			writeErr(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("Server storage limit reached (%s).", formatBytes(fh.limits.ServerQuotaBytes)))
			return
		}

		key := "f_" + randomHex(16)
		if err := fh.fs.Put(r.Context(), key, bytes.NewReader(res.Data), int64(len(res.Data)), res.MIME); err != nil {
			if errors.Is(err, filestore.ErrDiskFull) {
				writeErr(w, http.StatusInsufficientStorage, "Server storage is nearly full. Messages still work.")
				return
			}
			writeErr(w, http.StatusServiceUnavailable, "Files aren't available right now. Messages still work.")
			return
		}

		thumbKey := ""
		if len(res.ThumbData) > 0 {
			thumbKey = key + "_thumb"
			if err := fh.fs.Put(r.Context(), thumbKey, bytes.NewReader(res.ThumbData), int64(len(res.ThumbData)), res.ThumbMIME); err != nil {
				thumbKey = "" // non-fatal; full cleaned image still serves
			}
		}

		att, err := fh.db.CreatePendingAttachment(r.Context(), store.PendingAttachmentInput{
			RoomID:            roomID,
			UploaderUserID:    uid,
			UploaderPersonaID: pid,
			Kind:              res.Kind,
			Name:              res.Name,
			MIME:              res.MIME,
			SizeBytes:         int64(len(res.Data)),
			StorageKey:        key,
			ThumbKey:          thumbKey,
			ThumbMIME:         res.ThumbMIME,
			SHA256:            res.SHA256,
			Width:             res.Width,
			Height:            res.Height,
		})
		if err != nil {
			_ = fh.fs.Delete(r.Context(), key)
			if thumbKey != "" {
				_ = fh.fs.Delete(r.Context(), thumbKey)
			}
			writeErr(w, http.StatusInternalServerError, "could not record attachment")
			return
		}
		userBytes += addBytes
		serverBytes += addBytes
		attachments = append(attachments, att)
		if res.HiddenDataWarning {
			warnings = append(warnings, fmt.Sprintf("%s: We can't remove hidden data from this file.", res.Name))
		}
	}

	writeJSON(w, http.StatusCreated, map[string]any{
		"attachments": attachments,
		"warnings":    warnings,
	})
}

func (fh *FileHandlers) download(w http.ResponseWriter, r *http.Request) {
	fh.serveFile(w, r, false)
}

func (fh *FileHandlers) downloadThumb(w http.ResponseWriter, r *http.Request) {
	fh.serveFile(w, r, true)
}

func (fh *FileHandlers) serveFile(w http.ResponseWriter, r *http.Request, thumb bool) {
	caller, ok := fh.resolveCaller(r)
	if !ok {
		writeErr(w, http.StatusUnauthorized, "not signed in")
		return
	}
	id := r.PathValue("id")
	att, err := fh.db.GetAttachment(r.Context(), id)
	if err != nil {
		if errors.Is(err, store.ErrAttachmentNotFound) || errors.Is(err, filestore.ErrNotFound) {
			writeErr(w, http.StatusNotFound, "file not found")
			return
		}
		writeErr(w, http.StatusInternalServerError, "could not look up file")
		return
	}
	allowed, err := fh.canAccessRoom(r.Context(), caller, att.RoomID)
	if err != nil || !allowed {
		writeErr(w, http.StatusForbidden, "no access to this channel")
		return
	}
	if att.RemovedAt != nil {
		writeErr(w, http.StatusGone, "file removed")
		return
	}
	if fh.fs == nil {
		writeErr(w, http.StatusServiceUnavailable, "Files aren't available right now. Messages still work.")
		return
	}

	key := att.StorageKey
	ct := att.MIME
	if thumb && att.ThumbKey != "" {
		key = att.ThumbKey
		if att.ThumbMIME != "" {
			ct = att.ThumbMIME
		}
	}
	rc, err := fh.fs.Get(r.Context(), key)
	if err != nil {
		if errors.Is(err, filestore.ErrNotFound) {
			writeErr(w, http.StatusNotFound, "file not found")
			return
		}
		writeErr(w, http.StatusServiceUnavailable, "Files aren't available right now. Messages still work.")
		return
	}
	defer rc.Close()

	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox")

	inlineSafe := att.Kind == "image" && (ct == "image/jpeg" || ct == "image/png" || ct == "image/gif")
	if inlineSafe {
		w.Header().Set("Content-Type", ct)
		w.Header().Set("Content-Disposition", fmt.Sprintf(`inline; filename="%s"`, media.SanitizeName(att.Name)))
	} else {
		if ct == "" {
			ct = "application/octet-stream"
		}
		w.Header().Set("Content-Type", ct)
		w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, media.SanitizeName(att.Name)))
	}
	w.WriteHeader(http.StatusOK)
	_, _ = io.Copy(w, rc)
}

func (fh *FileHandlers) remove(w http.ResponseWriter, r *http.Request) {
	if !fh.checkOrigin(r) {
		writeErr(w, http.StatusForbidden, "cross-origin request refused")
		return
	}
	caller, ok := fh.resolveCaller(r)
	if !ok || caller.user == nil {
		writeErr(w, http.StatusUnauthorized, "human sign-in required")
		return
	}
	id := r.PathValue("id")
	att, err := fh.db.GetAttachment(r.Context(), id)
	if err != nil {
		if errors.Is(err, store.ErrAttachmentNotFound) || errors.Is(err, filestore.ErrNotFound) {
			writeErr(w, http.StatusNotFound, "file not found")
			return
		}
		writeErr(w, http.StatusInternalServerError, "could not look up file")
		return
	}
	can, err := fh.db.CanUserRemoveAttachment(r.Context(), caller.user.ID, att)
	if err != nil || !can {
		writeErr(w, http.StatusForbidden, "only the sender or server owner can remove a file")
		return
	}

	prev, err := fh.db.MarkAttachmentRemoved(r.Context(), id)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "could not remove file")
		return
	}
	if fh.fs != nil {
		if prev.StorageKey != "" {
			_ = fh.fs.Delete(r.Context(), prev.StorageKey)
		}
		if prev.ThumbKey != "" {
			_ = fh.fs.Delete(r.Context(), prev.ThumbKey)
		}
	}
	removedAt := time.Now().UTC()
	if prev.RemovedAt != nil {
		removedAt = *prev.RemovedAt
	}
	if fh.broadcaster != nil && prev.MessageID != nil {
		fh.broadcaster.BroadcastAttachmentRemoved(prev.RoomID, *prev.MessageID, prev.ID, removedAt)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"attachmentId": prev.ID,
		"removedAt":    removedAt,
	})
}

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func formatBytes(n int64) string {
	const (
		kb = 1024
		mb = 1024 * kb
		gb = 1024 * mb
	)
	switch {
	case n >= gb:
		return fmt.Sprintf("%.1f GB", float64(n)/float64(gb))
	case n >= mb:
		return fmt.Sprintf("%.1f MB", float64(n)/float64(mb))
	case n >= kb:
		return fmt.Sprintf("%.1f KB", float64(n)/float64(kb))
	default:
		return fmt.Sprintf("%d B", n)
	}
}
