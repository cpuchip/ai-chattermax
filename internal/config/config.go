// Package config loads ai-chattermax's runtime configuration from the
// environment.
package config

import (
	"fmt"
	"os"
	"strconv"
	"strings"
)

// Config is the resolved runtime configuration.
type Config struct {
	Port                     string
	DatabaseURL              string
	AuthMode                 string // "dev" | "ibeco" | "google"
	CookieDomain             string // e.g. ".ibeco.me" in prod; "" for host-only
	CookieSecure             bool
	IbecoBaseURL             string // where the ibeco handshake calls GET /api/me
	GoogleClientID           string
	GoogleClientSecret       string
	GoogleRedirectURL        string
	GoogleLinkBecomingEmails string // comma-separated allowlist for one-time becoming:<id> linking (empty by default)
	DNDURL                   string // dnd-tools service base URL ("" disables D&D commands)
	DNDAPIKey                string // bearer key for the dnd-tools service
	DNDServerIDs             string // comma-separated server IDs where D&D is enabled (empty = off everywhere)
	FileStoreMode            string // "disk" | "s3"
	FileStoreDir             string // local directory when FileStoreMode == "disk"
	FileStoreMinFreeMB       int64
	FileMaxBytes             int64
	FileUserQuotaBytes       int64
	FileUserHourlyLimit      int
	FileServerQuotaBytes     int64
	S3Endpoint               string
	S3Region                 string
	S3Bucket                 string
	S3AccessKey              string
	S3SecretKey              string
	BridgeServerID           string // optional server ID where the Bridge page is enabled (empty = nowhere)
	BridgeRepo               string // owner/repo bound to BridgeServerID
	BridgePublicKey          string // base64 Ed25519 public key verifying signed list pushes
	BridgeUserMap            string // explicit userID=name mappings for Bridge "me" (no emails)
	TrustedProxyCIDRs        string // comma-separated proxy CIDRs allowed to supply X-Forwarded-For (empty = never trust)
	VoiceDir                 string // optional local directory holding pinned voice runtime + model files
	ShipServerID             string // optional server ID that hosts the shared ship (empty = disabled)
	ShipFile                 string // path to the shared ship HTML file (never in the public repo)
	ShipSHA256               string // expected hex SHA-256 of the raw ship HTML file
	ShipSeats                string // optional fixed seat assignments: userId=0,userId2=1 (0..2 in step 1)
	ShipPlaces               string // optional comma-separated allowed deck places
	ShipPartners             string // optional partner attachments: userId=id:Name:look (empty in step 1)
	CallURL                  string // internal URL of the call server (empty = calls disabled)
	CallKey                  string // key name for call server tokens
	CallSecret               string // shared secret for call server tokens (never leaves server)
	CallQuietKeys            string // optional comma-separated userId=<base64-ed25519-pub> for home listening devices
}

// DevMode reports whether the dev authenticator (name-login, no external auth) is in use.
func (c Config) DevMode() bool { return c.AuthMode == "dev" }

// FileStoreEnabled reports whether channel file uploads are configured.
func (c Config) FileStoreEnabled() bool {
	return c.FileStoreMode != "" && c.FileStoreMode != "off"
}

// ValidateFileStore refuses halfway file-store configurations so deployments
// cannot silently lose files into ephemeral container storage.
func (c Config) ValidateFileStore() error {
	switch c.FileStoreMode {
	case "", "off":
		return nil
	case "disk":
		if c.FileStoreDir == "" {
			return fmt.Errorf("FILE_STORE_MODE=disk requires FILE_STORE_DIR to be set to a persistent directory")
		}
		return nil
	case "s3":
		var missing []string
		if c.S3Endpoint == "" {
			missing = append(missing, "S3_ENDPOINT")
		}
		if c.S3Bucket == "" {
			missing = append(missing, "S3_BUCKET")
		}
		if c.S3AccessKey == "" {
			missing = append(missing, "S3_ACCESS_KEY_ID")
		}
		if c.S3SecretKey == "" {
			missing = append(missing, "S3_SECRET_ACCESS_KEY")
		}
		if len(missing) > 0 {
			return fmt.Errorf("FILE_STORE_MODE=s3 requires %s", strings.Join(missing, ", "))
		}
		return nil
	default:
		return fmt.Errorf("unknown FILE_STORE_MODE %q (use off, disk, or s3)", c.FileStoreMode)
	}
}

// Load resolves configuration from the environment, applying local-friendly
// defaults so `go run` / local docker compose work with zero config.
func Load() Config {
	c := Config{
		Port:                     envOr("PORT", "8080"),
		DatabaseURL:              os.Getenv("DATABASE_URL"),
		AuthMode:                 strings.ToLower(envOr("AUTH_MODE", "dev")),
		CookieDomain:             os.Getenv("COOKIE_DOMAIN"),
		IbecoBaseURL:             strings.TrimRight(envOr("IBECO_BASE_URL", "https://ibeco.me"), "/"),
		GoogleClientID:           strings.TrimSpace(os.Getenv("GOOGLE_CLIENT_ID")),
		GoogleClientSecret:       strings.TrimSpace(os.Getenv("GOOGLE_CLIENT_SECRET")),
		GoogleRedirectURL:        strings.TrimSpace(os.Getenv("GOOGLE_REDIRECT_URL")),
		GoogleLinkBecomingEmails: strings.TrimSpace(os.Getenv("GOOGLE_LINK_BECOMING_EMAILS")),
		DNDURL:                   strings.TrimRight(os.Getenv("DND_URL"), "/"),
		DNDAPIKey:                os.Getenv("DND_API_KEY"),
		DNDServerIDs:             strings.TrimSpace(os.Getenv("DND_SERVER_IDS")),
		FileStoreMode:            strings.ToLower(strings.TrimSpace(os.Getenv("FILE_STORE_MODE"))),
		FileStoreDir:             strings.TrimSpace(os.Getenv("FILE_STORE_DIR")),
		FileStoreMinFreeMB:       envInt64("FILE_STORE_MIN_FREE_MB", 20480),
		FileMaxBytes:             envInt64("FILE_MAX_BYTES", 10*1024*1024),
		FileUserQuotaBytes:       envInt64("FILE_USER_QUOTA_BYTES", 100*1024*1024),
		FileUserHourlyLimit:      int(envInt64("FILE_USER_HOURLY_LIMIT", 20)),
		FileServerQuotaBytes:     envInt64("FILE_SERVER_QUOTA_BYTES", 5*1024*1024*1024),
		S3Endpoint:               strings.TrimRight(strings.TrimSpace(os.Getenv("S3_ENDPOINT")), "/"),
		S3Region:                 envOr("S3_REGION", "us-east-1"),
		S3Bucket:                 strings.TrimSpace(os.Getenv("S3_BUCKET")),
		S3AccessKey:              strings.TrimSpace(envFirst("S3_ACCESS_KEY_ID", "S3_ACCESS_KEY")),
		S3SecretKey:              strings.TrimSpace(envFirst("S3_SECRET_ACCESS_KEY", "S3_SECRET_KEY")),
		BridgeServerID:           strings.TrimSpace(os.Getenv("BRIDGE_SERVER_ID")),
		BridgeRepo:               strings.TrimSpace(os.Getenv("BRIDGE_REPO")),
		BridgePublicKey:          strings.TrimSpace(os.Getenv("BRIDGE_PUBLIC_KEY")),
		BridgeUserMap:            strings.TrimSpace(os.Getenv("BRIDGE_USER_MAP")),
		TrustedProxyCIDRs:        strings.TrimSpace(os.Getenv("TRUSTED_PROXY_CIDRS")),
		VoiceDir:                 strings.TrimSpace(os.Getenv("VOICE_DIR")),
		ShipServerID:             strings.TrimSpace(os.Getenv("SHIP_SERVER_ID")),
		ShipFile:                 strings.TrimSpace(os.Getenv("SHIP_FILE")),
		ShipSHA256:               strings.TrimSpace(os.Getenv("SHIP_SHA256")),
		ShipSeats:                strings.TrimSpace(os.Getenv("SHIP_SEATS")),
		ShipPlaces:               strings.TrimSpace(os.Getenv("SHIP_PLACES")),
		ShipPartners:             strings.TrimSpace(os.Getenv("SHIP_PARTNERS")),
		CallURL:                  strings.TrimRight(strings.TrimSpace(os.Getenv("CALL_URL")), "/"),
		CallKey:                  strings.TrimSpace(os.Getenv("CALL_KEY")),
		CallSecret:               strings.TrimSpace(os.Getenv("CALL_SECRET")),
		CallQuietKeys:            strings.TrimSpace(os.Getenv("CALL_QUIET_KEYS")),
	}
	if c.DatabaseURL == "" {
		c.DatabaseURL = buildDSN()
	}
	// Secure cookies in prod whenever a cookie domain, HTTPS redirect URL, or COOKIE_SECURE=true is set.
	c.CookieSecure = c.CookieDomain != "" ||
		strings.HasPrefix(strings.ToLower(c.GoogleRedirectURL), "https://") ||
		strings.EqualFold(os.Getenv("COOKIE_SECURE"), "true")
	return c
}

// buildDSN assembles a libpq DSN from PG* parts (local-friendly defaults).
func buildDSN() string {
	host := envOr("PGHOST", "localhost")
	port := envOr("PGPORT", "5432")
	user := envOr("PGUSER", "chattermax")
	pass := envOr("PGPASSWORD", "chattermax")
	dbname := envOr("PGDATABASE", "chattermax")
	ssl := envOr("PGSSLMODE", "disable")
	return fmt.Sprintf("postgres://%s:%s@%s:%s/%s?sslmode=%s", user, pass, host, port, dbname, ssl)
}

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func envFirst(keys ...string) string {
	for _, k := range keys {
		if v := os.Getenv(k); strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func envInt64(key string, def int64) int64 {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		if n, err := strconv.ParseInt(v, 10, 64); err == nil && n > 0 {
			return n
		}
	}
	return def
}
