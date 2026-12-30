package httpapi

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"strconv"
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
	MaxUnfinishedBytes int64 // all uploads under way together, on the server's own disk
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
		l.ServerQuotaBytes = 5 * 1024 * 1024 * 1024 // 5 GB
	}
	if l.MaxUnfinishedBytes <= 0 {
		l.MaxUnfinishedBytes = 1024 * 1024 * 1024 // 1 GB
	}
	return l
}

// FileDB is the narrow store surface needed by FileHandlers (enables unit tests
// without a live Postgres instance).
type FileDB interface {
	ValidatePersonaKey(ctx context.Context, rawKey string) (store.Persona, bool, error)
	UserCanAccessRoom(ctx context.Context, roomID, userID string) (bool, error)
	PersonaCanAccessRoom(ctx context.Context, personaID, roomID string) (bool, error)
	CheckPersonaCanWriteRoom(ctx context.Context, roomID, personaID string) error
	ReservePendingAttachment(ctx context.Context, in store.PendingAttachmentInput, limits store.AttachmentReserveLimits) (store.Attachment, error)
	SetAttachmentThumbKey(ctx context.Context, id, thumbKey, thumbMIME string) error
	DeleteAttachmentRow(ctx context.Context, id string) error
	GetAttachment(ctx context.Context, id string) (store.StoredAttachment, error)
	MarkAttachmentRemoved(ctx context.Context, id string) (store.StoredAttachment, error)
	ClearAttachmentStorageKeys(ctx context.Context, id string) error
	CanRemoveAttachment(ctx context.Context, userID, personaID *string, att store.StoredAttachment) (bool, error)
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
	slots       chan struct{} // uploads being cleaned and stored; the others wait on disk
	slotWait    time.Duration
	running     *runningUploads
	drainFor    time.Duration
	silentFor   time.Duration // an upload ends when nothing arrives for this long,
	uploadFor   time.Duration // and when it hasn't all arrived after this long
}

// A file is read into memory only by an upload that holds a slot, so many large
// photos at the same moment can't add up beyond the container's memory limit.
const uploadSlots = 3

// NewFileHandlers builds the attachment HTTP handlers.
func NewFileHandlers(db FileDB, fs filestore.Store, userFromReq func(*http.Request) (store.User, bool), limits FileLimits) *FileHandlers {
	limits = limits.withDefaults()
	return &FileHandlers{
		db:          db,
		fs:          fs,
		userFromReq: userFromReq,
		limits:      limits,
		slots:       make(chan struct{}, uploadSlots),
		slotWait:    time.Minute,
		running:     &runningUploads{byCaller: map[string]int{}, maxBytes: limits.MaxUnfinishedBytes},
		drainFor:    20 * time.Second,
		silentFor:   time.Minute,
		uploadFor:   9 * time.Minute,
	}
}

const busyText = "Many files are arriving right now. Please try again in a minute."

// takeSlot waits for a free slot; false means none came free in time.
func (fh *FileHandlers) takeSlot(ctx context.Context) (func(), bool) {
	t := time.NewTimer(fh.slotWait)
	defer t.Stop()
	select {
	case fh.slots <- struct{}{}:
		return func() { <-fh.slots }, true
	case <-t.C:
	case <-ctx.Done():
	}
	return nil, false
}

// Slots exposes the shared upload-cleaning semaphore so custom emoji uploads
// honor the same 3-slot memory cap.
func (fh *FileHandlers) Slots() chan struct{} { return fh.slots }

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

func (c fileCaller) ids() (uid, pid *string) {
	if c.user != nil {
		uid = &c.user.ID
	} else if c.persona != nil {
		pid = &c.persona.ID
	}
	return uid, pid
}

func (c fileCaller) key() string {
	uid, pid := c.ids()
	if uid != nil {
		return "user:" + *uid
	}
	return "persona:" + *pid
}

func (c fileCaller) isUploader(att store.StoredAttachment) bool {
	if c.user != nil && att.UploaderUserID != nil && *att.UploaderUserID == c.user.ID {
		return true
	}
	if c.persona != nil && att.UploaderPersonaID != nil && *att.UploaderPersonaID == c.persona.ID {
		return true
	}
	return false
}

// resolveCaller accepts either a human session cookie or a persona key sent in
// the Authorization: Bearer header. Query-string keys (?key=) are intentionally
// refused on file routes so secrets do not land in HTTP access logs.
func (fh *FileHandlers) resolveCaller(r *http.Request) (fileCaller, bool, error) {
	if fh.userFromReq != nil {
		if u, ok := fh.userFromReq(r); ok {
			return fileCaller{user: &u}, true, nil
		}
	}
	if auth := r.Header.Get("Authorization"); strings.HasPrefix(auth, "Bearer ") {
		key := strings.TrimSpace(strings.TrimPrefix(auth, "Bearer "))
		if key != "" {
			p, ok, err := fh.db.ValidatePersonaKey(r.Context(), key)
			if err != nil {
				return fileCaller{}, false, err
			}
			if ok {
				return fileCaller{persona: &p}, true, nil
			}
		}
	}
	return fileCaller{}, false, nil
}

func (fh *FileHandlers) canAccessRoom(ctx context.Context, c fileCaller, roomID string) (bool, error) {
	if c.user != nil {
		return fh.db.UserCanAccessRoom(ctx, roomID, c.user.ID)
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
	if _, ok, err := fh.resolveCaller(r); err != nil {
		writeErr(w, http.StatusServiceUnavailable, "service temporarily unavailable")
		return
	} else if !ok {
		writeErr(w, http.StatusUnauthorized, "not signed in")
		return
	}
	if fh.fs == nil {
		writeJSON(w, http.StatusOK, map[string]bool{"available": false})
		return
	}
	if err := fh.fs.Health(r.Context()); err != nil {
		log.Printf("files health check failed: %v", err)
		writeJSON(w, http.StatusOK, map[string]bool{"available": false})
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"available": true})
}

func (fh *FileHandlers) upload(w http.ResponseWriter, r *http.Request) {
	if !fh.checkOrigin(r) {
		writeErr(w, http.StatusForbidden, "cross-origin upload refused")
		return
	}
	caller, ok, err := fh.resolveCaller(r)
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, "service temporarily unavailable")
		return
	}
	if !ok {
		writeErr(w, http.StatusUnauthorized, "not signed in")
		return
	}
	if caller.persona != nil && caller.persona.Paused {
		writeErr(w, http.StatusForbidden, "this agent is paused")
		return
	}
	roomID := r.PathValue("id")
	allowed, err := fh.canAccessRoom(r.Context(), caller, roomID)
	if err != nil || !allowed {
		writeErr(w, http.StatusForbidden, "no access to this channel")
		return
	}
	if caller.persona != nil {
		if err := fh.db.CheckPersonaCanWriteRoom(r.Context(), roomID, caller.persona.ID); store.IsAgentWriteRefusal(err) {
			writeErr(w, http.StatusForbidden, err.Error())
			return
		} else if err != nil {
			writeErr(w, http.StatusServiceUnavailable, "service temporarily unavailable")
			return
		}
	}
	if fh.fs == nil {
		writeErr(w, http.StatusServiceUnavailable, "Files aren't available right now. Messages still work.")
		return
	}
	if err := fh.fs.Health(r.Context()); err != nil {
		log.Printf("files upload health check failed: %v", err)
		writeErr(w, http.StatusServiceUnavailable, "Files aren't available right now. Messages still work.")
		return
	}

	idemKey, ok := readIdempotencyKey(w, r)
	if !ok {
		return
	}
	uid, pid := caller.ids()
	actorKind, actorID := "user", ""
	if uid != nil {
		actorID = *uid
	} else if pid != nil {
		actorKind, actorID = "persona", *pid
	}

	var (
		ir              idempotencyStore
		idemFound       bool
		idemFoundHash   string
		idemFoundStatus int
		idemFoundIDs    []string
	)
	if idemKey != "" {
		if runner, ok := fh.db.(idempotencyStore); ok {
			ir = runner
			found, fHash, fStatus, fIDs, lerr := ir.LookupIdempotencyKey(r.Context(), actorKind, actorID, "file.upload", idemKey)
			if lerr != nil {
				log.Printf("files upload idempotency lookup: %v", lerr)
				writeErr(w, http.StatusInternalServerError, "could not check upload key")
				return
			}
			idemFound = found
			idemFoundHash = fHash
			idemFoundStatus = fStatus
			idemFoundIDs = fIDs
		}
	}

	// Fast pre-check before reading up to 100 MB of multipart body.
	// Skip only when an unexpired Idempotency-Key row already exists, so
	// replays of an already-committed upload still return their original 201
	// even if the user later hit their hourly cap, while brand-new keys still
	// fail fast before reading the upload body.
	var (
		preUserBytes   int64
		preUserCount   int
		preServerBytes int64
	)
	if !idemFound {
		preUserBytes, preUserCount, preServerBytes, err = fh.db.AttachmentUsageTotals(r.Context(), uid, pid, time.Now().Add(-time.Hour))
		if err != nil {
			log.Printf("files upload pre-check usage: %v", err)
			writeErr(w, http.StatusInternalServerError, "could not check storage limits")
			return
		}
		if preUserCount >= fh.limits.UserHourlyLimit {
			writeErr(w, http.StatusTooManyRequests, fmt.Sprintf("Upload rate limit reached (%d files per hour).", fh.limits.UserHourlyLimit))
			return
		}
		if preUserBytes >= fh.limits.UserQuotaBytes {
			writeErr(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("Personal storage limit reached (%s).", formatBytes(fh.limits.UserQuotaBytes)))
			return
		}
		if preServerBytes >= fh.limits.ServerQuotaBytes {
			writeErr(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("Server storage is full (%s total limit). Remove old files to free space.", formatBytes(fh.limits.ServerQuotaBytes)))
			return
		}
	}

	maxTotal := fh.limits.MaxFileBytes*int64(fh.limits.MaxFilesPerUpload) + 1024*1024
	r.Body = http.MaxBytesReader(w, r.Body, maxTotal)
	end, ok := fh.running.begin(caller.key())
	if !ok {
		drain(w, r.Body, fh.drainFor)
		writeErr(w, http.StatusTooManyRequests, fmt.Sprintf("You already have %d uploads running. Please try again when one of them is done.", maxRunningUploads))
		return
	}
	defer end()
	temp := &uploadTemp{all: fh.running}
	defer temp.remove()
	r.Body = &timedBody{ReadCloser: r.Body, rc: http.NewResponseController(w), silent: fh.silentFor, end: time.Now().Add(fh.uploadFor)}
	files, err := readUploadForm(r, temp, fh.limits.MaxFileBytes, fh.limits.MaxFilesPerUpload)
	if err != nil {
		var tooBig *http.MaxBytesError
		switch {
		case errors.As(err, &tooBig):
			writeErr(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("Upload too large. Limit is %s per file.", formatBytes(fh.limits.MaxFileBytes)))
		case errors.Is(err, errFormFileSize):
			writeErr(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("File too large. Limit is %s per file.", formatBytes(fh.limits.MaxFileBytes)))
		case errors.Is(err, errFormFiles):
			writeErr(w, http.StatusBadRequest, fmt.Sprintf("Too many files at once (limit is %d).", fh.limits.MaxFilesPerUpload))
		case errors.Is(err, errFormSpace):
			writeErr(w, http.StatusServiceUnavailable, busyText)
		case errors.Is(err, errSilent):
			writeErr(w, http.StatusBadRequest, "The upload stopped arriving. Please try again.")
		case errors.Is(err, errTooLong):
			writeErr(w, http.StatusBadRequest, "The upload took too long. Please send fewer files at once.")
		case errors.Is(err, errFormDisk):
			log.Printf("files upload: %v", err)
			writeErr(w, http.StatusServiceUnavailable, "Files aren't available right now. Messages still work.")
		default:
			writeErr(w, http.StatusBadRequest, "could not read the upload")
		}
		return
	}
	if len(files) == 0 {
		writeErr(w, http.StatusBadRequest, "no files provided")
		return
	}

	var reqHash string
	if idemKey != "" && ir != nil {
		hashMeta := make([]map[string]any, 0, len(files))
		for _, f := range files {
			size, sumHex, herr := sha256File(f.path)
			if herr != nil {
				writeErr(w, http.StatusBadRequest, "could not read uploaded file")
				return
			}
			hashMeta = append(hashMeta, map[string]any{
				"name":   f.name,
				"size":   size,
				"sha256": sumHex,
			})
		}
		reqHash = store.CanonicalRequestHash("file.upload", roomID, hashMeta)
		if idemFound {
			if idemFoundHash != reqHash {
				writeIdempotencyErr(w, store.ErrIdempotencyConflict)
				return
			}
			fh.writeReplayedAttachments(w, r, roomID, idemFoundStatus, idemFoundIDs)
			return
		}
	}

	if preUserCount+len(files) > fh.limits.UserHourlyLimit {
		writeErr(w, http.StatusTooManyRequests, fmt.Sprintf("Upload rate limit reached (%d files per hour).", fh.limits.UserHourlyLimit))
		return
	}

	release, ok := fh.takeSlot(r.Context())
	if !ok {
		writeErr(w, http.StatusServiceUnavailable, busyText)
		return
	}
	defer release()

	type createdObj struct {
		id       string
		key      string
		thumbKey string
	}
	var created []createdObj
	// rollback runs on a detached short context so a disconnected client never
	// prevents deleting newly stored blobs. A DB row is removed only when its
	// backing blob(s) are confirmed gone; otherwise the row remains so the
	// sweeper can retry deletion.
	rollback := func() {
		cleanCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		for _, c := range created {
			mainGone := true
			if err := fh.fs.Delete(cleanCtx, c.key); err != nil && !errors.Is(err, filestore.ErrNotFound) {
				log.Printf("files upload rollback delete %s: %v", c.key, err)
				mainGone = false
			}
			thumbGone := true
			if c.thumbKey != "" {
				if err := fh.fs.Delete(cleanCtx, c.thumbKey); err != nil && !errors.Is(err, filestore.ErrNotFound) {
					log.Printf("files upload rollback delete thumb %s: %v", c.thumbKey, err)
					thumbGone = false
				}
			}
			if mainGone && thumbGone {
				if err := fh.db.DeleteAttachmentRow(cleanCtx, c.id); err != nil {
					log.Printf("files upload rollback delete row %s: %v", c.id, err)
				}
			}
		}
		created = nil
	}

	reserveLimits := store.AttachmentReserveLimits{
		UserHourlyLimit:  fh.limits.UserHourlyLimit,
		UserQuotaBytes:   fh.limits.UserQuotaBytes,
		ServerQuotaBytes: fh.limits.ServerQuotaBytes,
	}

	attachments := make([]store.Attachment, 0, len(files))
	warnings := make([]string, 0)

	for _, f := range files {
		raw, err := os.ReadFile(f.path)
		if err != nil {
			rollback()
			writeErr(w, http.StatusBadRequest, "could not read uploaded file")
			return
		}

		res, err := media.Process(r.Context(), f.name, raw)
		if err != nil {
			rollback()
			if errors.Is(err, context.DeadlineExceeded) {
				writeErr(w, http.StatusServiceUnavailable, busyText)
				return
			}
			status := http.StatusBadRequest
			if errors.Is(err, media.ErrImageTooLarge) {
				status = http.StatusRequestEntityTooLarge
			}
			writeErr(w, status, err.Error())
			return
		}

		key := "f_" + randomHex(16)
		// Reserve count and quota atomically in a short DB tx BEFORE storing
		// object bytes (releases DB connection and quota lock before file I/O).
		att, err := fh.db.ReservePendingAttachment(r.Context(), store.PendingAttachmentInput{
			RoomID:            roomID,
			UploaderUserID:    uid,
			UploaderPersonaID: pid,
			Kind:              res.Kind,
			Name:              res.Name,
			MIME:              res.MIME,
			SizeBytes:         int64(len(res.Data)),
			StorageKey:        key,
			SHA256:            res.SHA256,
			Width:             res.Width,
			Height:            res.Height,
		}, reserveLimits)
		if err != nil {
			rollback()
			switch {
			case errors.Is(err, store.ErrHourlyLimitReached):
				writeErr(w, http.StatusTooManyRequests, fmt.Sprintf("Upload rate limit reached (%d files per hour).", fh.limits.UserHourlyLimit))
			case errors.Is(err, store.ErrUserQuotaReached):
				writeErr(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("Personal storage limit reached (%s).", formatBytes(fh.limits.UserQuotaBytes)))
			case errors.Is(err, store.ErrServerQuotaReached):
				writeErr(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("Server storage is full (%s total limit). Remove old files to free space.", formatBytes(fh.limits.ServerQuotaBytes)))
			default:
				log.Printf("files reserve attachment: %v", err)
				writeErr(w, http.StatusInternalServerError, "could not record attachment")
			}
			return
		}

		if err := fh.fs.Put(r.Context(), key, bytes.NewReader(res.Data), int64(len(res.Data)), res.MIME); err != nil {
			log.Printf("files store put %s: %v", key, err)
			cleanCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			if derr := fh.fs.Delete(cleanCtx, key); derr == nil || errors.Is(derr, filestore.ErrNotFound) {
				_ = fh.db.DeleteAttachmentRow(cleanCtx, att.ID)
			}
			cancel()
			rollback()
			if errors.Is(err, filestore.ErrDiskFull) {
				writeErr(w, http.StatusInsufficientStorage, "Server storage is nearly full. Messages still work.")
				return
			}
			writeErr(w, http.StatusServiceUnavailable, "Files aren't available right now. Messages still work.")
			return
		}

		thumbKey := ""
		if len(res.ThumbData) > 0 {
			candidate := key + "_thumb"
			if err := fh.fs.Put(r.Context(), candidate, bytes.NewReader(res.ThumbData), int64(len(res.ThumbData)), res.ThumbMIME); err != nil {
				log.Printf("files store put thumb %s: %v", candidate, err)
			} else if err := fh.db.SetAttachmentThumbKey(r.Context(), att.ID, candidate, res.ThumbMIME); err != nil {
				log.Printf("files set thumb key %s: %v", att.ID, err)
				cleanCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				_ = fh.fs.Delete(cleanCtx, candidate)
				cancel()
			} else {
				thumbKey = candidate
				att.ThumbURL = "/api/files/" + att.ID + "/thumb"
			}
		}

		created = append(created, createdObj{id: att.ID, key: key, thumbKey: thumbKey})
		if r.Context().Err() != nil {
			rollback()
			writeErr(w, http.StatusRequestTimeout, "The upload was canceled.")
			return
		}
		attachments = append(attachments, att)
		if res.HiddenDataWarning {
			warnings = append(warnings, hiddenDataWarningFor(res.Name))
		}
	}

	if idemKey != "" && ir != nil {
		attIDs := make([]string, 0, len(attachments))
		for _, a := range attachments {
			attIDs = append(attIDs, a.ID)
		}
		// The files are stored: finish recording them even if the line drops
		// now, so a repeat with the same key gets them instead of nothing.
		claimCtx, cancelClaim := context.WithTimeout(context.WithoutCancel(r.Context()), 10*time.Second)
		defer cancelClaim()
		claimRes, cerr := ir.ClaimOrReplayIdempotencyKey(claimCtx, store.IdempotencySpec{
			ActorKind:   actorKind,
			ActorID:     actorID,
			OpKind:      "file.upload",
			Key:         idemKey,
			RequestHash: reqHash,
		}, http.StatusCreated, attIDs)
		if cerr != nil {
			rollback()
			if writeIdempotencyErr(w, cerr) {
				return
			}
			if r.Context().Err() != nil {
				writeErr(w, http.StatusRequestTimeout, "The upload was canceled.")
				return
			}
			log.Printf("files claim idempotency key: %v", cerr)
			writeErr(w, http.StatusInternalServerError, "could not record attachment")
			return
		}
		if claimRes.Replayed {
			rollback()
			fh.writeReplayedAttachments(w, r, roomID, claimRes.StatusCode, claimRes.ResourceIDs)
			return
		}
	}

	writeJSON(w, http.StatusCreated, map[string]any{
		"attachments": attachments,
		"warnings":    warnings,
	})
}

func sha256File(path string) (int64, string, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, "", err
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return 0, "", err
	}
	return n, hex.EncodeToString(h.Sum(nil)), nil
}

func hiddenDataWarningFor(name string) string {
	return fmt.Sprintf("%s: We can't remove hidden data from this file.", name)
}

func (fh *FileHandlers) writeReplayedAttachments(w http.ResponseWriter, r *http.Request, roomID string, status int, ids []string) {
	fresh := make([]store.Attachment, 0, len(ids))
	warnings := make([]string, 0)
	for _, id := range ids {
		sa, err := fh.db.GetAttachment(r.Context(), id)
		if errors.Is(err, store.ErrAttachmentNotFound) {
			continue
		}
		if err != nil {
			log.Printf("files replay lookup %s: %v", id, err)
			writeErr(w, http.StatusInternalServerError, "could not load attachment")
			return
		}
		if sa.RoomID != roomID || sa.RemovedAt != nil {
			continue
		}
		fresh = append(fresh, sa.Attachment)
		if media.HasHiddenDataWarning(sa.MIME) {
			warnings = append(warnings, hiddenDataWarningFor(sa.Name))
		}
	}
	if len(fresh) == 0 {
		writeErr(w, http.StatusNotFound, "file not found")
		return
	}
	writeJSON(w, status, map[string]any{
		"attachments": fresh,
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
	caller, ok, err := fh.resolveCaller(r)
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, "service temporarily unavailable")
		return
	}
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
		log.Printf("files get attachment %s: %v", id, err)
		writeErr(w, http.StatusInternalServerError, "could not look up file")
		return
	}
	allowed, err := fh.canAccessRoom(r.Context(), caller, att.RoomID)
	if err != nil || !allowed {
		writeErr(w, http.StatusForbidden, "no access to this channel")
		return
	}
	// Pending (unsent) uploads are visible only to their uploader.
	if att.MessageID == nil && !caller.isUploader(att) {
		writeErr(w, http.StatusForbidden, "file has not been shared yet")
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
	sendLen := false
	if thumb && att.ThumbKey != "" {
		key = att.ThumbKey
		if att.ThumbMIME != "" {
			ct = att.ThumbMIME
		}
	} else if att.Size > 0 {
		sendLen = true
	}
	rc, err := fh.fs.Get(r.Context(), key)
	if err != nil {
		if errors.Is(err, filestore.ErrNotFound) {
			writeErr(w, http.StatusNotFound, "file not found")
			return
		}
		log.Printf("files store get %s: %v", key, err)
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
	if sendLen {
		w.Header().Set("Content-Length", strconv.FormatInt(att.Size, 10))
	}
	w.WriteHeader(http.StatusOK)
	if _, err := io.Copy(w, rc); err != nil {
		log.Printf("files stream %s interrupted: %v", id, err)
		// Abort the HTTP connection so the client never mistakes a short read for complete.
		panic(http.ErrAbortHandler)
	}
}

func (fh *FileHandlers) remove(w http.ResponseWriter, r *http.Request) {
	if !fh.checkOrigin(r) {
		writeErr(w, http.StatusForbidden, "cross-origin request refused")
		return
	}
	caller, ok, err := fh.resolveCaller(r)
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, "service temporarily unavailable")
		return
	}
	if !ok {
		writeErr(w, http.StatusUnauthorized, "not signed in")
		return
	}
	if caller.persona != nil && caller.persona.Paused {
		writeErr(w, http.StatusForbidden, "this agent is paused")
		return
	}
	id := r.PathValue("id")
	att, err := fh.db.GetAttachment(r.Context(), id)
	if err != nil {
		if errors.Is(err, store.ErrAttachmentNotFound) || errors.Is(err, filestore.ErrNotFound) {
			writeErr(w, http.StatusNotFound, "file not found")
			return
		}
		log.Printf("files remove lookup %s: %v", id, err)
		writeErr(w, http.StatusInternalServerError, "could not look up file")
		return
	}
	allowed, err := fh.canAccessRoom(r.Context(), caller, att.RoomID)
	if err != nil || !allowed {
		writeErr(w, http.StatusForbidden, "no access to this channel")
		return
	}
	uid, pid := caller.ids()
	can, err := fh.db.CanRemoveAttachment(r.Context(), uid, pid, att)
	if err != nil || !can {
		writeErr(w, http.StatusForbidden, "only the sender or server owner can remove a file")
		return
	}

	prev, err := fh.db.MarkAttachmentRemoved(r.Context(), id)
	if err != nil {
		log.Printf("files mark removed %s: %v", id, err)
		writeErr(w, http.StatusInternalServerError, "could not remove file")
		return
	}

	// Keep storage keys in DB until the backing store confirms deletion so a
	// transient outage can be retried by the caller or the hourly sweep.
	deleteOK := true
	if fh.fs != nil {
		if prev.StorageKey != "" {
			if err := fh.fs.Delete(r.Context(), prev.StorageKey); err != nil && !errors.Is(err, filestore.ErrNotFound) {
				log.Printf("files delete object %s: %v", prev.StorageKey, err)
				deleteOK = false
			}
		}
		if prev.ThumbKey != "" {
			if err := fh.fs.Delete(r.Context(), prev.ThumbKey); err != nil && !errors.Is(err, filestore.ErrNotFound) {
				log.Printf("files delete thumb %s: %v", prev.ThumbKey, err)
				deleteOK = false
			}
		}
	}
	if !deleteOK {
		writeErr(w, http.StatusServiceUnavailable, "Could not finish removing file from storage right now; please try again.")
		return
	}
	if err := fh.db.ClearAttachmentStorageKeys(r.Context(), prev.ID); err != nil {
		log.Printf("files clear storage keys %s: %v", prev.ID, err)
		writeErr(w, http.StatusInternalServerError, "could not finalize file removal")
		return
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
