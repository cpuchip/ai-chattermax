// Command server is the ai-chattermax platform: a multi-tenant chat server for
// humans and AI personas. See .spec/proposals/platform-design.md.
package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	static "github.com/cpuchip/ai-chattermax"
	"github.com/cpuchip/ai-chattermax/internal/auth"
	"github.com/cpuchip/ai-chattermax/internal/bridge"
	"github.com/cpuchip/ai-chattermax/internal/call"
	"github.com/cpuchip/ai-chattermax/internal/config"
	"github.com/cpuchip/ai-chattermax/internal/db"
	"github.com/cpuchip/ai-chattermax/internal/dnd"
	"github.com/cpuchip/ai-chattermax/internal/filestore"
	"github.com/cpuchip/ai-chattermax/internal/gateway"
	"github.com/cpuchip/ai-chattermax/internal/httpapi"
	"github.com/cpuchip/ai-chattermax/internal/seed"
	"github.com/cpuchip/ai-chattermax/internal/ship"
	"github.com/cpuchip/ai-chattermax/internal/store"
	"github.com/cpuchip/ai-chattermax/internal/voice"
)

// buildTag is surfaced at GET /api/version so a deploy's freshness is verifiable
// (Dokploy has silently served stale binaries). Bump it with backend changes.
const buildTag = "release-small-2027-01-02"

func handleCLIArgs(args []string, stdout, stderr io.Writer) (handled bool, exitCode int) {
	if len(args) == 0 {
		return false, 0
	}
	fmt.Fprintf(stderr, "chattermax: unknown command %q\n", strings.Join(args, " "))
	return true, 2
}

func main() {
	if handled, code := handleCLIArgs(os.Args[1:], os.Stdout, os.Stderr); handled {
		os.Exit(code)
	}

	log.SetFlags(log.LstdFlags | log.Lmsgprefix)
	log.SetPrefix("chattermax: ")
	cfg := config.Load()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	pool, err := db.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		log.Fatalf("database: %v", err)
	}
	defer pool.Close()
	if err := db.Migrate(ctx, pool, static.Migrations); err != nil {
		log.Fatalf("migrate: %v", err)
	}
	log.Printf("schema ready")

	st := store.New(pool)

	demo, err := seed.EnsureDemo(ctx, st, cfg.DevMode())
	if err != nil {
		log.Fatalf("seed: %v", err)
	}
	log.Printf("demo server ready (id=%s)", demo.ServerID)
	if cfg.DevMode() {
		for hostRef, key := range demo.PersonaKeys {
			log.Printf("dev persona key  %-14s = %s", hostRef, key)
		}
	}

	authService := auth.NewService(st, auth.NewAuthenticator(cfg.AuthMode, cfg.IbecoBaseURL), cfg.CookieDomain, cfg.CookieSecure)
	if cfg.AuthMode == "google" {
		if cfg.GoogleClientID == "" || cfg.GoogleClientSecret == "" || cfg.GoogleRedirectURL == "" {
			log.Fatalf("AUTH_MODE=google requires GOOGLE_CLIENT_ID, GOOGLE_CLIENT_SECRET, and GOOGLE_REDIRECT_URL")
		}
		authService.EnableGoogle(auth.GoogleConfig{
			ClientID:           cfg.GoogleClientID,
			ClientSecret:       cfg.GoogleClientSecret,
			RedirectURL:        cfg.GoogleRedirectURL,
			LinkBecomingEmails: auth.ParseEmailList(cfg.GoogleLinkBecomingEmails),
		})
	}
	// A brand-new user (member of no servers) gets their own server so they land
	// somewhere they own. Collaboration is via invite links, not auto-join.
	authService.OnLogin = func(ctx context.Context, user store.User) {
		servers, err := st.ListServersForUser(ctx, user.ID)
		if err != nil {
			return
		}
		for _, sv := range servers {
			if sv.OwnerUserID == user.ID {
				return // already owns a server
			}
		}
		sv, err := st.CreateServer(ctx, personalSlug(user.DisplayName), user.DisplayName+"'s Server", user.ID)
		if err != nil {
			log.Printf("onboard %s: create server: %v", user.ID, err)
			return
		}
		if _, err := st.CreateRoom(ctx, sv.ID, "general", "general", "public", "Welcome aboard.", user.ID); err != nil {
			log.Printf("onboard %s: create room: %v", user.ID, err)
		}
	}

	dndClient := dnd.NewWithServers(cfg.DNDURL, cfg.DNDAPIKey, cfg.DNDServerIDs)
	if dndClient.Enabled() {
		log.Printf("dnd-tools integration enabled: %s (servers=%d)", cfg.DNDURL, len(dndClient.AllowedServerIDs()))
	}
	api := httpapi.New(st, cfg.AuthMode, dndClient)
	trustedProxies, perr := httpapi.ParseTrustedProxyCIDRs(cfg.TrustedProxyCIDRs)
	if perr != nil {
		log.Fatalf("TRUSTED_PROXY_CIDRS: %v", perr)
	}
	if len(trustedProxies) == 0 {
		log.Printf("TRUSTED_PROXY_CIDRS is empty: attach requests will not compare caller networks or read X-Forwarded-For")
	}
	api.SetTrustedProxyCIDRs(trustedProxies)
	bridgeSvc, berr := bridge.NewService(bridge.Config{
		ServerID:  cfg.BridgeServerID,
		Repo:      cfg.BridgeRepo,
		PublicKey: cfg.BridgePublicKey,
		UserMap:   cfg.BridgeUserMap,
	})
	if berr != nil {
		log.Printf("bridge disabled (invalid config): %v", berr)
	}
	api.SetBridgeService(bridgeSvc)
	if bridgeSvc.Enabled() {
		log.Printf("bridge enabled for server=%s repo=%s", cfg.BridgeServerID, cfg.BridgeRepo)
	}
	hub := gateway.NewHub()
	hub.SetRoomAccessChecker(func(ctx context.Context, roomID string, who gateway.Participant) (bool, error) {
		if who.Kind == "human" {
			return st.UserCanAccessRoom(ctx, roomID, who.ID)
		}
		if who.Kind == "persona" {
			return st.PersonaCanAccessRoom(ctx, who.ID, roomID)
		}
		return false, nil
	})
	hub.SetRoomAccessFilter(st.FilterRoomAccessibleUserIDs)
	hub.SetRoomPeopleOnlyChecker(func(ctx context.Context, roomID string) (bool, error) {
		rm, err := st.GetRoom(ctx, roomID)
		if err != nil {
			return false, err
		}
		return rm.PeopleOnly, nil
	})
	if err := st.ReconcileRoomStops(ctx); err != nil {
		log.Printf("reconcile room stops: %v", err)
	}
	api.SetAccessSyncer(hub)
	api.SetAttachPresence(hub)
	api.SetSceneHub(hub)
	gw := gateway.NewHandler(hub, st, authService.UserFromRequest, dndClient)
	gw.SetStrictOrigin(cfg.AuthMode == "google")
	api.SetCardBroadcaster(hub)
	api.SetTaskBroadcaster(hub)
	api.SetPictureNoteBroadcaster(hub)
	api.SetMessageActionBroadcaster(hub)
	api.SetCardUserResolver(authService.UserFromRequest)

	// Background card + task wake loop: runs every 5 s, surviving restarts and
	// closed browser tabs.
	go func() {
		ticker := time.NewTicker(5 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				now := time.Now()
				results, werr := st.RunCardWakePass(ctx, now)
				if werr != nil {
					log.Printf("card wake pass: %v", werr)
				}
				api.BroadcastCardWakes(ctx, results)
				taskResults, terr := st.RunTaskWakePass(ctx, now)
				if terr != nil {
					log.Printf("task wake pass: %v", terr)
				}
				api.BroadcastTaskWakes(ctx, taskResults)
			}
		}
	}()

	// Revert expired working rooms to 'people' automatically and announce each transition.
	go func() {
		ticker := time.NewTicker(15 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				gateway.ExpireWorkingRoomsOnce(ctx, st, hub, time.Now().UTC())
			}
		}
	}()

	// Clear expired idempotency keys (24-hour TTL) once an hour.
	go func() {
		ticker := time.NewTicker(time.Hour)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if _, err := st.PruneExpiredIdempotencyKeys(ctx); err != nil {
					log.Printf("idempotency prune: %v", err)
				}
			}
		}
	}()

	if err := cfg.ValidateFileStore(); err != nil {
		log.Fatalf("file store config: %v", err)
	}

	var fstore filestore.Store
	var fileHandlers *httpapi.FileHandlers
	var emojiHandlers *httpapi.CustomEmojiHandlers
	if cfg.FileStoreEnabled() {
		switch cfg.FileStoreMode {
		case "s3":
			s3st, ferr := filestore.NewS3(filestore.S3Config{
				Endpoint:  cfg.S3Endpoint,
				Region:    cfg.S3Region,
				Bucket:    cfg.S3Bucket,
				AccessKey: cfg.S3AccessKey,
				SecretKey: cfg.S3SecretKey,
			})
			if ferr != nil {
				log.Fatalf("file store (s3): %v", ferr)
			}
			fstore = s3st
			log.Printf("file store enabled (s3 bucket=%s)", cfg.S3Bucket)
		case "disk":
			dst, ferr := filestore.NewDisk(cfg.FileStoreDir, uint64(cfg.FileStoreMinFreeMB)*1024*1024)
			if ferr != nil {
				log.Fatalf("file store (disk): %v", ferr)
			}
			if n, serr := dst.SweepTempFiles(time.Hour); serr != nil {
				log.Printf("file store (disk): sweep temp files: %v", serr)
			} else if n > 0 {
				log.Printf("file store (disk): removed %d stale temp file(s)", n)
			}
			fstore = dst
			log.Printf("file store enabled (disk dir=%s)", cfg.FileStoreDir)
		}
		api.SetFilesEnabled(true)
		api.SetFileStore(fstore)
		httpapi.RemoveLeftoverUploads()
		fileHandlers = httpapi.NewFileHandlers(st, fstore, authService.UserFromRequest, httpapi.FileLimits{
			MaxFileBytes:       cfg.FileMaxBytes,
			UserQuotaBytes:     cfg.FileUserQuotaBytes,
			UserHourlyLimit:    cfg.FileUserHourlyLimit,
			ServerQuotaBytes:   cfg.FileServerQuotaBytes,
			StrictOriginChecks: cfg.AuthMode == "google",
		})
		fileHandlers.SetBroadcaster(hub)
		emojiHandlers = httpapi.NewCustomEmojiHandlers(st, fstore, authService.UserFromRequest, httpapi.CustomEmojiLimits{
			UserHourlyLimit:    cfg.FileUserHourlyLimit,
			ServerQuotaBytes:   cfg.FileServerQuotaBytes,
			StrictOriginChecks: cfg.AuthMode == "google",
		}, fileHandlers.Slots())
		emojiHandlers.SetBroadcaster(hub)

		// Sweep unattached pending uploads older than 1 hour every 10 minutes.
		go func() {
			ticker := time.NewTicker(10 * time.Minute)
			defer ticker.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
					expired, serr := st.SweepExpiredPendingAttachments(ctx, time.Now().Add(-time.Hour))
					if serr != nil {
						log.Printf("sweep pending attachments: %v", serr)
						continue
					}
					for _, att := range expired {
						ok := true
						if att.StorageKey != "" {
							if derr := fstore.Delete(ctx, att.StorageKey); derr != nil && derr != filestore.ErrNotFound {
								log.Printf("sweep delete object %s: %v", att.StorageKey, derr)
								ok = false
							}
						}
						if att.ThumbKey != "" {
							if derr := fstore.Delete(ctx, att.ThumbKey); derr != nil && derr != filestore.ErrNotFound {
								log.Printf("sweep delete thumb %s: %v", att.ThumbKey, derr)
								ok = false
							}
						}
						if !ok {
							continue // keep row/keys so the next sweep retries
						}
						if att.RemovedAt != nil {
							if cerr := st.ClearAttachmentStorageKeys(ctx, att.ID); cerr != nil {
								log.Printf("sweep clear keys %s: %v", att.ID, cerr)
							}
						} else if derr := st.DeleteAttachmentRow(ctx, att.ID); derr != nil {
							log.Printf("sweep delete row %s: %v", att.ID, derr)
						}
					}
					removedEmojis, eerr := st.SweepRemovedCustomEmoji(ctx, 100)
					if eerr != nil {
						log.Printf("sweep removed custom emoji: %v", eerr)
						continue
					}
					for _, em := range removedEmojis {
						ok := true
						if em.StorageKey != "" {
							if derr := fstore.Delete(ctx, em.StorageKey); derr != nil && derr != filestore.ErrNotFound {
								log.Printf("sweep delete emoji main %s: %v", em.StorageKey, derr)
								ok = false
							}
						}
						if em.StillKey != "" {
							if derr := fstore.Delete(ctx, em.StillKey); derr != nil && derr != filestore.ErrNotFound {
								log.Printf("sweep delete emoji still %s: %v", em.StillKey, derr)
								ok = false
							}
						}
						if ok {
							if cerr := st.ClearCustomEmojiStorageKeys(ctx, em.ID); cerr != nil {
								log.Printf("sweep clear emoji keys %s: %v", em.ID, cerr)
							}
						}
					}
				}
			}
		}()
	}

	// Protected API routes (the user is required + placed in context).
	protected := http.NewServeMux()
	api.Register(protected)
	protected.HandleFunc("GET /api/me", authService.MeHandler)
	if voiceHandler, verr := voice.Load(cfg.VoiceDir); verr != nil {
		log.Printf("voice assets disabled (%v)", verr)
	} else if voiceHandler != nil {
		api.SetVoiceConfig(true, voiceHandler.Hash(), voiceHandler.DownloadMB())
		voiceHandler.Register(protected)
		log.Printf("voice assets ready (hash=%s, ~%d MB)", voiceHandler.Hash(), voiceHandler.DownloadMB())
	}
	var shipMgr *gateway.ShipManager
	if shipAsset, serr := ship.Load(ship.LoadOptions{
		ServerID: cfg.ShipServerID,
		FilePath: cfg.ShipFile,
		SHA256:   cfg.ShipSHA256,
		Seats:    cfg.ShipSeats,
		Places:   cfg.ShipPlaces,
		Partners: cfg.ShipPartners,
	}); serr != nil {
		log.Printf("shared ship disabled (%v)", serr)
	} else if shipAsset != nil {
		shipMgr = gateway.NewShipManager(ctx, shipAsset, st, hub)
		hub.SetShipManager(shipMgr)
		api.SetShip(shipAsset, shipMgr.AboardCount, authService.UserFromRequest)
		log.Printf("shared ship ready (server=%s)", shipAsset.ServerID)
	}
	var callQuiet *call.QuietCoordinator
	if cfg.CallURL != "" && cfg.CallKey != "" && cfg.CallSecret != "" {
		var qerr error
		callQuiet, qerr = call.NewQuietCoordinator(call.QuietConfig{
			Keys:           cfg.CallQuietKeys,
			TrustedProxies: trustedProxies,
		})
		if qerr != nil {
			log.Printf("call quiet coordinator disabled (%v)", qerr)
		}
	}
	var callMaxDur, callWarnBefore time.Duration
	if s := strings.TrimSpace(os.Getenv("CALL_MAX_DURATION_SEC")); s != "" {
		if n, err := strconv.ParseInt(s, 10, 64); err == nil && n > 0 {
			callMaxDur = time.Duration(n) * time.Second
		}
	}
	if s := strings.TrimSpace(os.Getenv("CALL_WARN_BEFORE_SEC")); s != "" {
		if n, err := strconv.ParseInt(s, 10, 64); err == nil && n > 0 {
			callWarnBefore = time.Duration(n) * time.Second
		}
	}
	callMgr := call.NewManager(call.ManagerConfig{
		URL:         cfg.CallURL,
		Key:         cfg.CallKey,
		Secret:      cfg.CallSecret,
		MaxDuration: callMaxDur,
		WarnBefore:  callWarnBefore,
	}, st, hub, callQuiet)
	var callProxy *call.Proxy
	if callMgr != nil {
		callProxy = call.NewProxy(callMgr, authService.UserFromRequest)
		authService.OnLogout = func(lctx context.Context, userID string) {
			callMgr.KickUserEverywhere(lctx, userID, "signed_out", "Ended because you signed out on a device.")
		}
		callMgr.Start(ctx)
		log.Printf("calls enabled")
	}
	api.SetCallService(callMgr, callQuiet, callProxy)
	protectedHandler := authService.Required(protected)

	staticFS, err := static.FS()
	if err != nil {
		log.Fatalf("static fs: %v", err)
	}
	serverVersion := computeServerVersion(buildTag, staticFS)
	gw.SetVersion(serverVersion)

	root := http.NewServeMux()
	root.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	})
	root.HandleFunc("GET /api/config", api.ConfigHandler)
	root.HandleFunc("GET /api/version", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write([]byte(`{"build":"` + buildTag + `","version":"` + serverVersion + `"}`))
	})
	root.HandleFunc("GET /api/persona/rooms", api.PersonaRoomsHandler)                  // persona-key auth
	root.HandleFunc("GET /api/persona/dms", api.PersonaDMsHandler)                      // persona-key auth
	root.HandleFunc("GET /api/persona/messages/{num}", api.PersonaMessageByNumHandler) // persona-key auth
	root.HandleFunc("PATCH /api/persona/messages/{messageId}", api.PersonaEditMessageHandler)
	root.HandleFunc("DELETE /api/persona/messages/{messageId}", api.PersonaDeleteMessageHandler)
	root.HandleFunc("GET /api/persona/rooms/{id}/pins", api.PersonaListRoomPinsHandler)
	root.HandleFunc("PATCH /api/persona/profile", api.PersonaProfileHandler)            // persona-key auth
	root.HandleFunc("POST /api/persona/cards", api.PersonaCreateCardHandler)            // persona-key auth
	root.HandleFunc("PATCH /api/persona/cards/{id}", api.PersonaUpdateCardHandler)      // persona-key auth
	root.HandleFunc("GET /api/persona/cards", api.PersonaListCardsHandler)              // persona-key auth
	root.HandleFunc("GET /api/persona/open", api.PersonaOpenHandler)                    // persona-key auth (read-only)
	root.HandleFunc("GET /api/persona/cards/{id}", api.PersonaGetCardHandler)                                         // persona-key auth
	root.HandleFunc("GET /api/persona/tasks", api.PersonaListTasksHandler)                                            // persona-key auth
	root.HandleFunc("GET /api/persona/tasks/{id}", api.PersonaGetTaskHandler)                                         // persona-key auth
	root.HandleFunc("POST /api/persona/tasks", api.PersonaCreateTaskHandler)                                          // persona-key auth
	root.HandleFunc("PATCH /api/persona/tasks/{id}/face", api.PersonaUpdateTaskFaceHandler)                           // persona-key auth
	root.HandleFunc("PUT /api/persona/tasks/{id}/goal", api.PersonaSetTaskGoalHandler)                                // persona-key auth
	root.HandleFunc("POST /api/persona/tasks/{id}/goal/redact", api.PersonaRedactTaskGoalHandler)                     // persona-key auth
	root.HandleFunc("POST /api/persona/tasks/{id}/promise", api.PersonaPromiseTaskHandler)                            // persona-key auth
	root.HandleFunc("DELETE /api/persona/tasks/{id}/promise", api.PersonaReleaseTaskPromiseHandler)                   // persona-key auth
	root.HandleFunc("POST /api/persona/tasks/{id}/stuck", api.PersonaSetTaskStuckHandler)                             // persona-key auth
	root.HandleFunc("POST /api/persona/tasks/{id}/handin", api.PersonaSubmitTaskHandinHandler)                        // persona-key auth
	root.HandleFunc("POST /api/persona/tasks/{id}/check", api.PersonaCheckTaskHandler)                                // persona-key auth
	root.HandleFunc("POST /api/persona/tasks/{id}/links", api.PersonaAddTaskLinkHandler)                              // persona-key auth
	root.HandleFunc("DELETE /api/persona/tasks/{id}/links/{linkId}", api.PersonaRemoveTaskLinkHandler)                // persona-key auth
	root.HandleFunc("GET /api/persona/rooms/{id}/attachments/{attachmentId}/notes", api.PersonaListPictureNotesHandler) // persona-key auth
	root.HandleFunc("GET /api/persona/rooms/{id}/threads/{messageId}", api.PersonaRoomThreadHandler)           // persona-key auth
	root.HandleFunc("GET /api/persona/search", api.PersonaSearchHandler)                                       // persona-key auth
	root.HandleFunc("POST /api/cards/{id}/answer", api.AnswerCardHandler)               // cookie-only auth
	root.HandleFunc("DELETE /api/cards/{id}/answer", api.UndoCardAnswerHandler)         // cookie-only auth
	root.HandleFunc("POST /api/tasks/{id}/check", api.CheckTaskHandler)                 // cookie-only auth
	root.HandleFunc("POST /api/bridge/ingest", api.BridgeIngestHandler)                 // Ed25519 signature auth
	api.RegisterSharedLines(root)                                                       // shared-lines key (PUT) + human-only page/keys (403 for personas)
	api.RegisterAttachPublic(root)                                                      // one-button connect start/poll/cancel/claim
	api.RegisterSceneRoutes(root)                                                       // per-channel room scenes and chairs
	api.RegisterShipPublic(root)                                                        // shared ship HTML (people members only; agents 403; others 404)
	api.RegisterCallPublic(root)                                                        // /call/quiet (Ed25519) + /call/rtc* authenticated door (404 otherwise)
	if fileHandlers != nil {
		fileHandlers.Register(root) // dual cookie + persona-key auth
	}
	if emojiHandlers != nil {
		emojiHandlers.Register(root) // dual cookie + persona-key auth
	}
	root.HandleFunc("POST /api/auth/login", authService.LoginHandler)
	root.HandleFunc("POST /api/auth/logout", authService.LogoutHandler)
	root.HandleFunc("GET /auth/google/login", authService.GoogleLoginHandler)
	root.HandleFunc("POST /auth/google/login", authService.GoogleLoginHandler)
	root.HandleFunc("GET /auth/google/callback", authService.GoogleCallbackHandler)
	root.HandleFunc("GET /invite/{token}", authService.InviteLandingHandler)
	root.Handle("GET /gateway", gw)
	// Everything else under /api/ requires auth.
	root.Handle("/api/", protectedHandler)
	// SPA + static assets.
	root.Handle("/", spaHandler(staticFS))

	srv := &http.Server{Addr: ":" + cfg.Port, Handler: redirectOldHosts(os.Getenv("OLD_HOSTS"), os.Getenv("PUBLIC_ORIGIN"), api.SharedLineKeyGuard(root))}
	go func() {
		log.Printf("listening on :%s (auth=%s)", cfg.Port, cfg.AuthMode)
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("listen: %v", err)
		}
	}()

	<-ctx.Done()
	if callMgr != nil {
		callMgr.Stop()
	}
	if callQuiet != nil {
		callQuiet.Stop()
	}
	if shipMgr != nil {
		shipMgr.Stop()
	}
	hub.BroadcastRestarting("Back in a minute", 1500)
	time.Sleep(150 * time.Millisecond)
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = srv.Shutdown(shutdownCtx)
	log.Printf("stopped")
}

// computeServerVersion combines buildTag with a short hash of the embedded
// index.html so both backend and frontend deploys produce a fresh version token.
func computeServerVersion(tag string, staticFS fs.FS) string {
	raw, err := fs.ReadFile(staticFS, "index.html")
	if err != nil || len(raw) == 0 {
		return tag
	}
	sum := sha256.Sum256(raw)
	return tag + "-" + hex.EncodeToString(sum[:4])
}

// personalSlug builds a unique, URL-safe server slug from a display name.
func personalSlug(name string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(name)) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
		case r == ' ' || r == '-' || r == '_':
			b.WriteByte('-')
		}
	}
	base := strings.Trim(b.String(), "-")
	if base == "" {
		base = "crew"
	}
	return fmt.Sprintf("%s-%x", base, time.Now().UnixNano()%0xffffff)
}

const spaCSP = "frame-ancestors 'none'; script-src 'self'; worker-src 'self'; object-src 'none'; base-uri 'none'; frame-src 'self' https://churchofjesuschrist.org https://*.churchofjesuschrist.org"

// spaHandler serves embedded static files, falling back to index.html for SPA
// client-side routes.
func spaHandler(fsys fs.FS) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Security-Policy", spaCSP)
		w.Header().Set("Permissions-Policy", "microphone=(self), camera=(self), display-capture=(self)")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "same-origin")
		clean := strings.TrimPrefix(r.URL.Path, "/")
		if clean == "" {
			clean = "index.html"
		}
		if f, err := fsys.Open(clean); err == nil {
			defer f.Close()
			if stat, err := f.Stat(); err == nil && !stat.IsDir() {
				http.ServeContent(w, r, clean, stat.ModTime(), f.(io.ReadSeeker))
				return
			}
		}
		f, err := fsys.Open("index.html")
		if err != nil {
			http.NotFound(w, r)
			return
		}
		defer f.Close()
		stat, _ := f.Stat()
		http.ServeContent(w, r, "index.html", stat.ModTime(), f.(io.ReadSeeker))
	})
}
