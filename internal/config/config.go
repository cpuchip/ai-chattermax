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
}

// DevMode reports whether the dev authenticator (name-login, no external auth) is in use.
func (c Config) DevMode() bool { return c.AuthMode == "dev" }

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
		FileStoreMode:            strings.ToLower(envOr("FILE_STORE_MODE", "disk")),
		FileStoreDir:             envOr("FILE_STORE_DIR", "./data/files"),
		FileStoreMinFreeMB:       envInt64("FILE_STORE_MIN_FREE_MB", 512),
		FileMaxBytes:             envInt64("FILE_MAX_BYTES", 10*1024*1024),
		FileUserQuotaBytes:       envInt64("FILE_USER_QUOTA_BYTES", 100*1024*1024),
		FileUserHourlyLimit:      int(envInt64("FILE_USER_HOURLY_LIMIT", 20)),
		FileServerQuotaBytes:     envInt64("FILE_SERVER_QUOTA_BYTES", 2*1024*1024*1024),
		S3Endpoint:               strings.TrimRight(strings.TrimSpace(os.Getenv("S3_ENDPOINT")), "/"),
		S3Region:                 envOr("S3_REGION", "us-east-1"),
		S3Bucket:                 strings.TrimSpace(os.Getenv("S3_BUCKET")),
		S3AccessKey:              strings.TrimSpace(os.Getenv("S3_ACCESS_KEY")),
		S3SecretKey:              strings.TrimSpace(os.Getenv("S3_SECRET_KEY")),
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

func envInt64(key string, def int64) int64 {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		if n, err := strconv.ParseInt(v, 10, 64); err == nil && n > 0 {
			return n
		}
	}
	return def
}
