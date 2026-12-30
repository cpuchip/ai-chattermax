package httpapi

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/cpuchip/ai-chattermax/internal/auth"
	"github.com/cpuchip/ai-chattermax/internal/filestore"
	"github.com/cpuchip/ai-chattermax/internal/media"
)

const avatarURLPrefix = "/api/avatars/"

var avatarKeyRe = regexp.MustCompile(`^av_[0-9a-f]{32}\.(?:jpg|png)$`)

func extractManagedAvatarKey(avatarURL string) string {
	if !strings.HasPrefix(avatarURL, avatarURLPrefix) {
		return ""
	}
	key := strings.TrimPrefix(avatarURL, avatarURLPrefix)
	if !avatarKeyRe.MatchString(key) {
		return ""
	}
	return key
}

func (a *API) uploadMyAvatar(w http.ResponseWriter, r *http.Request) {
	u, ok := a.requireHumanMutation(w, r, "change your profile picture")
	if !ok {
		return
	}
	if a.fileStore == nil {
		writeErr(w, http.StatusServiceUnavailable, "Picture uploads aren't available on this server right now.")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, media.MaxAvatarInputBytes+128*1024)
	if err := r.ParseMultipartForm(media.MaxAvatarInputBytes); err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			writeErr(w, http.StatusRequestEntityTooLarge, "Picture must be 5 MB or smaller.")
			return
		}
		writeErr(w, http.StatusBadRequest, "Could not read picture upload.")
		return
	}
	defer func() {
		if r.MultipartForm != nil {
			_ = r.MultipartForm.RemoveAll()
		}
	}()

	f, _, err := r.FormFile("file")
	if err != nil {
		writeErr(w, http.StatusBadRequest, "Choose a picture file first.")
		return
	}
	defer f.Close()

	raw, err := io.ReadAll(io.LimitReader(f, media.MaxAvatarInputBytes+1))
	if err != nil {
		writeErr(w, http.StatusBadRequest, "Could not read picture file.")
		return
	}
	if len(raw) > media.MaxAvatarInputBytes {
		writeErr(w, http.StatusRequestEntityTooLarge, "Picture must be 5 MB or smaller.")
		return
	}

	res, err := media.ProcessAvatar(r.Context(), raw)
	if err != nil {
		switch {
		case errors.Is(err, media.ErrAvatarTooBig), errors.Is(err, media.ErrImageTooLarge):
			writeErr(w, http.StatusRequestEntityTooLarge, err.Error())
		case errors.Is(err, media.ErrEmptyFile), errors.Is(err, media.ErrUnsupportedMedia):
			writeErr(w, http.StatusBadRequest, err.Error())
		case errors.Is(err, context.DeadlineExceeded):
			writeErr(w, http.StatusServiceUnavailable, "Picture processing is busy right now. Please try again in a moment.")
		default:
			writeErr(w, http.StatusInternalServerError, "Could not process picture.")
		}
		return
	}

	key := "av_" + randomHex(16) + res.Ext
	if err := a.fileStore.Put(r.Context(), key, bytes.NewReader(res.Data), int64(len(res.Data)), res.MIME); err != nil {
		if errors.Is(err, filestore.ErrDiskFull) {
			writeErr(w, http.StatusInsufficientStorage, "Server storage is full.")
			return
		}
		log.Printf("avatar put %s: %v", key, err)
		writeErr(w, http.StatusServiceUnavailable, "Could not save picture right now.")
		return
	}

	newURL := avatarURLPrefix + key
	prevURL, updated, err := a.store.SetUserAvatar(r.Context(), u.ID, newURL)
	if err != nil {
		_ = a.fileStore.Delete(context.WithoutCancel(r.Context()), key)
		writeErr(w, http.StatusInternalServerError, "Could not update profile picture.")
		return
	}
	if oldKey := extractManagedAvatarKey(prevURL); oldKey != "" && oldKey != key {
		ctxDel, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 10*time.Second)
		if derr := a.fileStore.Delete(ctxDel, oldKey); derr != nil && !errors.Is(derr, filestore.ErrNotFound) {
			log.Printf("avatar delete old %s: %v", oldKey, derr)
		}
		cancel()
	}

	if a.syncer != nil {
		if peers, perr := a.store.ListUserPeerIDs(r.Context(), u.ID); perr == nil {
			a.syncer.BroadcastUserAvatar(u.ID, updated.AvatarURL, peers)
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, updated)
}

func (a *API) deleteMyAvatar(w http.ResponseWriter, r *http.Request) {
	u, ok := a.requireHumanMutation(w, r, "remove your profile picture")
	if !ok {
		return
	}
	prevURL, updated, err := a.store.SetUserAvatar(r.Context(), u.ID, "")
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "Could not remove profile picture.")
		return
	}
	if oldKey := extractManagedAvatarKey(prevURL); oldKey != "" && a.fileStore != nil {
		ctxDel, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 10*time.Second)
		if derr := a.fileStore.Delete(ctxDel, oldKey); derr != nil && !errors.Is(derr, filestore.ErrNotFound) {
			log.Printf("avatar delete %s: %v", oldKey, derr)
		}
		cancel()
	}
	if a.syncer != nil {
		if peers, perr := a.store.ListUserPeerIDs(r.Context(), u.ID); perr == nil {
			a.syncer.BroadcastUserAvatar(u.ID, "", peers)
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, updated)
}

func (a *API) serveAvatar(w http.ResponseWriter, r *http.Request) {
	u, ok := auth.UserFrom(r.Context())
	if !ok {
		writeErr(w, http.StatusUnauthorized, "sign in required")
		return
	}
	if a.fileStore == nil {
		writeErr(w, http.StatusNotFound, "not found")
		return
	}
	key := r.PathValue("key")
	if !avatarKeyRe.MatchString(key) {
		writeErr(w, http.StatusNotFound, "not found")
		return
	}
	allowed, err := a.store.UserCanViewAvatarURL(r.Context(), u.ID, avatarURLPrefix+key)
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, "could not load picture")
		return
	}
	if !allowed {
		writeErr(w, http.StatusNotFound, "not found")
		return
	}
	rc, err := a.fileStore.Get(r.Context(), key)
	if err != nil {
		if errors.Is(err, filestore.ErrNotFound) {
			writeErr(w, http.StatusNotFound, "not found")
			return
		}
		writeErr(w, http.StatusServiceUnavailable, "could not load picture")
		return
	}
	defer rc.Close()

	ct := "image/jpeg"
	if strings.HasSuffix(key, ".png") {
		ct = "image/png"
	}
	w.Header().Set("Content-Type", ct)
	w.Header().Set("Cache-Control", "private, max-age=3600")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox")
	w.WriteHeader(http.StatusOK)
	_, _ = io.Copy(w, rc)
}
