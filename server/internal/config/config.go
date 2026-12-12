// Package config reads Umago's configuration from environment variables.
package config

import (
	"fmt"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/philippdormann/umago/server/internal/secret"
)

// Config is the full server configuration.
type Config struct {
	Port         int
	DatabasePath string
	// DatabaseURL, when set, selects Postgres (e.g.
	// postgres://user:pass@host:5432/umago?sslmode=disable) and
	// DatabasePath is ignored.
	DatabaseURL string
	LogLevel    string
	// TrustProxy reads the client IP from X-Forwarded-For / X-Real-IP,
	// which Traefik and most reverse proxies set. Turn it off when the
	// server is reachable directly, or clients could spoof their IP.
	TrustProxy bool

	// Days of raw events to keep. Rollups have their own, longer retention;
	// raw rows only feed today's and yesterday's rebuild, so two days is the
	// floor.
	RetentionDays int
	// RetentionDaysSet is true when UMAGO_RETENTION_DAYS was given; the
	// value then overrides whatever was saved from the settings page.
	RetentionDaysSet bool

	// PropsMaxBytes caps the JSON property payload kept from collect hits;
	// zero means the events package default. PropsAllowedKeys, when set,
	// keeps only those dotted property paths.
	PropsMaxBytes    int
	PropsAllowedKeys []string

	// Admin login for the dashboard and admin API. Both must be set to enable it.
	AdminUser     string
	AdminPassword string
	// SecureCookies pins the Secure attribute of the admin session cookie.
	// When unset the cookie follows the request (TLS or X-Forwarded-Proto).
	SecureCookies    bool
	SecureCookiesSet bool

	// MCPToken, when set, is a bearer token that grants read-only access to
	// the MCP endpoint (/mcp). The admin login works there too.
	MCPToken string

	// NotificationsAllowPrivateTargets permits webhook rules to point at
	// loopback, private or link-local addresses. Off by default so a rule
	// cannot reach services on the server's own network.
	NotificationsAllowPrivateTargets bool

	// GoogleClientID and GoogleClientSecret are an OAuth client from Google
	// Cloud. Both must be set to offer "Connect Google Search Console".
	GoogleClientID     string
	GoogleClientSecret string

	// EncryptionKey seals third-party OAuth tokens before they are stored,
	// so a database dump or backup does not expose them. Empty keeps the
	// old plaintext behaviour. Generate one with: openssl rand -base64 32
	EncryptionKey string

	// ScriptNames are the paths (relative to the site root, e.g.
	// "umago.js,a.min.js") the tracking snippet is served from. The
	// first entry is the canonical one shown in the dashboard snippet.
	// All entries serve the same bytes so adblocker-evasive aliases can
	// be rotated without touching the collect endpoint.
	ScriptNames []string

	// GeoIPPath, when set, points at an .mmdb file on disk and wins over
	// the database stored from the dashboard. Either way lookups stay off
	// unless the mode (below) enables them.
	GeoIPPath string
	// GeoIPMode pins the location detail: off (default), country or city.
	// When set it overrides the dashboard value.
	GeoIPMode    string
	GeoIPModeSet bool
	// GeoIPSource pins the database vendor: dbip or maxmind.
	GeoIPSource    string
	GeoIPSourceSet bool
	// MaxMindKey is the GeoLite2 license key; it wins over the stored key.
	MaxMindKey string

	// SMTP settings deliver scheduled site reports. Host and From must both
	// be set; without them no mail is sent even if a site has a schedule.
	SMTPHost     string
	SMTPPort     int
	SMTPUser     string
	SMTPPassword string
	SMTPFrom     string
	// SMTPTLS is none, starttls (the default) or tls (implicit TLS).
	SMTPTLS string
	// ReportTimezone is the IANA location that decides when weekly (Monday)
	// and monthly (1st) reports are due and bounds their periods.
	ReportTimezone string

	// AllowOpen explicitly permits running without any admin login. Without
	// it, Load refuses to start when no admin credentials are configured:
	// an accidentally open dashboard must be a decision, not a default.
	AllowOpen bool

	// MetricsToken, when set, gates GET /metrics for Prometheus scrapes
	// (Authorization: Bearer <token>). Empty disables the endpoint.
	MetricsToken string

	// InstanceID names this process in the leader lease table. Empty means
	// a random id per boot. Stable ids help operators spot flapping.
	InstanceID string
	// LeaderElection runs the single-leader lease for background work
	// (rollups, pruning, syncs, mail). Load defaults it on for Postgres
	// (the multi-instance backend) and off for single-file SQLite unless
	// UMAGO_LEADER_ELECTION says otherwise.
	LeaderElection bool

	// BaseURL is the public origin (https://umago.example.com), used to
	// build the OIDC redirect URI and WebAuthn origins when proxies do not
	// pass trustworthy headers. Empty derives both from the request.
	BaseURL string

	// WebAuthn (passkeys). RPID defaults to the request host; Origins to
	// the request origin (or BaseURL). Explicit values pin them for HA
	// setups behind a load balancer.
	WebAuthnRPID    string
	WebAuthnRPName  string
	WebAuthnOrigins []string

	// OIDC single sign-on. All of Issuer/ClientID/ClientSecret must be set
	// together; RedirectURL defaults to <BaseURL>/api/v1/auth/oidc/callback
	// and then to the request origin. GroupAdmins/GroupMembers list the
	// IdP groups (in GroupClaim, default "groups") that map to the global
	// admin/member roles; everyone else gets DefaultRole. SyncTeams joins
	// the user to a same-named team per group.
	OIDCIssuer       string
	OIDCClientID     string
	OIDCClientSecret string
	OIDCRedirectURL  string
	OIDCScope        string
	OIDCAutoCreate   bool
	OIDCDefaultRole  string
	OIDCGroupClaim   string
	OIDCAdminGroups  []string
	OIDCMemberGroups []string
	OIDCSyncTeams    bool
}

// Load reads configuration from the environment, applying defaults.
func Load() (Config, error) {
	c := Config{
		Port:          8080,
		DatabasePath:  env("UMAGO_DATABASE_PATH", "/data/umago.db"),
		DatabaseURL:   strings.TrimSpace(env("UMAGO_DATABASE_URL", "")),
		LogLevel:      env("UMAGO_LOG_LEVEL", "info"),
		TrustProxy:    true,
		RetentionDays: 7,
		AdminUser:     env("UMAGO_ADMIN_USER", ""),
		AdminPassword: env("UMAGO_ADMIN_PASSWORD", ""),
		MCPToken:      strings.TrimSpace(env("UMAGO_MCP_TOKEN", "")),

		GoogleClientID:     strings.TrimSpace(env("UMAGO_GOOGLE_CLIENT_ID", "")),
		GoogleClientSecret: strings.TrimSpace(env("UMAGO_GOOGLE_CLIENT_SECRET", "")),
		EncryptionKey:      strings.TrimSpace(env("UMAGO_ENCRYPTION_KEY", "")),
		ScriptNames:        []string{"umago.js"},
		SMTPHost:           strings.TrimSpace(env("UMAGO_SMTP_HOST", "")),
		SMTPPort:           587,
		SMTPUser:           strings.TrimSpace(env("UMAGO_SMTP_USER", "")),
		SMTPPassword:       env("UMAGO_SMTP_PASSWORD", ""),
		SMTPFrom:           strings.TrimSpace(env("UMAGO_SMTP_FROM", "")),
		SMTPTLS:            "starttls",
		ReportTimezone:     "UTC",
	}
	switch strings.ToLower(c.LogLevel) {
	case "warning":
		c.LogLevel = "warn"
	case "debug", "info", "warn", "error":
		c.LogLevel = strings.ToLower(c.LogLevel)
	default:
		return c, fmt.Errorf("UMAGO_LOG_LEVEL must be debug, info, warn or error, got %q", c.LogLevel)
	}
	if v := os.Getenv("UMAGO_PORT"); v != "" {
		p, err := strconv.Atoi(v)
		if err != nil || p <= 0 || p > 65535 {
			return c, fmt.Errorf("UMAGO_PORT must be a port number, got %q", v)
		}
		c.Port = p
	}
	if v := os.Getenv("UMAGO_RETENTION_DAYS"); v != "" {
		d, err := strconv.Atoi(v)
		if err != nil || d < 2 {
			return c, fmt.Errorf("UMAGO_RETENTION_DAYS must be an integer of at least 2, got %q", v)
		}
		c.RetentionDays = d
		c.RetentionDaysSet = true
	}
	if v := strings.TrimSpace(os.Getenv("UMAGO_PROPS_MAX_BYTES")); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 64<<10 {
			return c, fmt.Errorf("UMAGO_PROPS_MAX_BYTES must be an integer between 1 and 65536, got %q", v)
		}
		c.PropsMaxBytes = n
	}
	if v := strings.TrimSpace(os.Getenv("UMAGO_PROPS_ALLOWED_KEYS")); v != "" {
		keys, err := ParsePropKeys(v)
		if err != nil {
			return c, err
		}
		c.PropsAllowedKeys = keys
	}
	trustProxy, err := envBool("UMAGO_TRUST_PROXY", true)
	if err != nil {
		return c, err
	}
	c.TrustProxy = trustProxy
	privateTargets, err := envBool("UMAGO_NOTIFICATIONS_ALLOW_PRIVATE_TARGETS", false)
	if err != nil {
		return c, err
	}
	c.NotificationsAllowPrivateTargets = privateTargets
	if (c.AdminUser == "") != (c.AdminPassword == "") {
		return c, fmt.Errorf("UMAGO_ADMIN_USER and UMAGO_ADMIN_PASSWORD must be set together")
	}
	if c.AdminPassword != "" && len(c.AdminPassword) < 8 {
		return c, fmt.Errorf("UMAGO_ADMIN_PASSWORD must be at least 8 characters")
	}
	if isWeakPassword(c.AdminPassword) {
		return c, fmt.Errorf("UMAGO_ADMIN_PASSWORD is a well-known default; choose a unique password")
	}
	allowOpen, err := envBool("UMAGO_ALLOW_OPEN", false)
	if err != nil {
		return c, err
	}
	c.AllowOpen = allowOpen
	if c.AdminUser == "" && !c.AllowOpen {
		return c, fmt.Errorf("no admin login configured: set UMAGO_ADMIN_USER and UMAGO_ADMIN_PASSWORD, or set UMAGO_ALLOW_OPEN=true to explicitly run without authentication (only behind your own proxy/VPN)")
	}
	if c.AdminUser == "" && c.AllowOpen {
		// Explicit open mode: fine, main logs a loud warning.
	}
	c.MetricsToken = strings.TrimSpace(os.Getenv("UMAGO_METRICS_TOKEN"))
	if c.MetricsToken != "" && len(c.MetricsToken) < 16 {
		return c, fmt.Errorf("UMAGO_METRICS_TOKEN must be at least 16 characters")
	}
	c.InstanceID = strings.TrimSpace(os.Getenv("UMAGO_INSTANCE_ID"))
	leaderDef := c.DatabaseURL != ""
	leader, err := envBool("UMAGO_LEADER_ELECTION", leaderDef)
	if err != nil {
		return c, err
	}
	c.LeaderElection = leader
	c.BaseURL = strings.TrimRight(strings.TrimSpace(os.Getenv("UMAGO_BASE_URL")), "/")
	if c.BaseURL != "" {
		u, perr := url.Parse(c.BaseURL)
		if perr != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return c, fmt.Errorf("UMAGO_BASE_URL must be an http(s) origin, got %q", c.BaseURL)
		}
	}
	if c.EncryptionKey != "" {
		if _, err := secret.FromString(c.EncryptionKey); err != nil {
			return c, fmt.Errorf("UMAGO_ENCRYPTION_KEY: %w", err)
		}
	}
	c.WebAuthnRPID = strings.TrimSpace(os.Getenv("UMAGO_WEBAUTHN_RP_ID"))
	c.WebAuthnRPName = env("UMAGO_WEBAUTHN_RP_NAME", "Umago")
	if v := strings.TrimSpace(os.Getenv("UMAGO_WEBAUTHN_ORIGINS")); v != "" {
		for _, o := range strings.Split(v, ",") {
			if o = strings.TrimSpace(o); o != "" {
				u, perr := url.Parse(o)
				if perr != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil {
					return c, fmt.Errorf("UMAGO_WEBAUTHN_ORIGINS entries must be http(s) origins, got %q", o)
				}
				c.WebAuthnOrigins = append(c.WebAuthnOrigins, o)
			}
		}
	}
	c.OIDCIssuer = strings.TrimRight(strings.TrimSpace(os.Getenv("UMAGO_OIDC_ISSUER_URL")), "/")
	c.OIDCClientID = strings.TrimSpace(os.Getenv("UMAGO_OIDC_CLIENT_ID"))
	c.OIDCClientSecret = strings.TrimSpace(os.Getenv("UMAGO_OIDC_CLIENT_SECRET"))
	c.OIDCRedirectURL = strings.TrimSpace(os.Getenv("UMAGO_OIDC_REDIRECT_URL"))
	c.OIDCScope = strings.TrimSpace(os.Getenv("UMAGO_OIDC_SCOPES"))
	c.OIDCGroupClaim = env("UMAGO_OIDC_GROUP_CLAIM", "groups")
	c.OIDCDefaultRole = strings.ToLower(strings.TrimSpace(env("UMAGO_OIDC_DEFAULT_ROLE", "viewer")))
	if c.OIDCDefaultRole != "admin" && c.OIDCDefaultRole != "member" && c.OIDCDefaultRole != "viewer" {
		return c, fmt.Errorf("UMAGO_OIDC_DEFAULT_ROLE must be admin, member or viewer, got %q", c.OIDCDefaultRole)
	}
	autoCreate, err := envBool("UMAGO_OIDC_AUTO_CREATE_USER", true)
	if err != nil {
		return c, err
	}
	c.OIDCAutoCreate = autoCreate
	syncTeams, err := envBool("UMAGO_OIDC_SYNC_TEAMS", false)
	if err != nil {
		return c, err
	}
	c.OIDCSyncTeams = syncTeams
	c.OIDCAdminGroups = splitCSV(os.Getenv("UMAGO_OIDC_ADMIN_GROUPS"))
	c.OIDCMemberGroups = splitCSV(os.Getenv("UMAGO_OIDC_MEMBER_GROUPS"))
	oidcSet := (c.OIDCIssuer != "") || (c.OIDCClientID != "") || (c.OIDCClientSecret != "")
	if oidcSet && (c.OIDCIssuer == "" || c.OIDCClientID == "" || c.OIDCClientSecret == "") {
		return c, fmt.Errorf("UMAGO_OIDC_ISSUER_URL, UMAGO_OIDC_CLIENT_ID and UMAGO_OIDC_CLIENT_SECRET must be set together")
	}
	if c.OIDCIssuer != "" {
		u, perr := url.Parse(c.OIDCIssuer)
		if perr != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.Fragment != "" {
			return c, fmt.Errorf("UMAGO_OIDC_ISSUER_URL must be an http(s) issuer URL, got %q", c.OIDCIssuer)
		}
	}
	if c.OIDCRedirectURL != "" {
		u, perr := url.Parse(c.OIDCRedirectURL)
		if perr != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.Fragment != "" {
			return c, fmt.Errorf("UMAGO_OIDC_REDIRECT_URL must be an http(s) URL without a fragment, got %q", c.OIDCRedirectURL)
		}
	}
	if (c.SMTPHost == "") != (c.SMTPFrom == "") {
		return c, fmt.Errorf("UMAGO_SMTP_HOST and UMAGO_SMTP_FROM must be set together (mail is only sent when both are configured)")
	}
	if c.MCPToken != "" && len(c.MCPToken) < 16 {
		return c, fmt.Errorf("UMAGO_MCP_TOKEN must be at least 16 characters")
	}
	if v := strings.TrimSpace(os.Getenv("UMAGO_SECURE_COOKIES")); v != "" {
		b, err := strconv.ParseBool(v)
		if err != nil {
			return c, fmt.Errorf("UMAGO_SECURE_COOKIES must be a boolean, got %q", v)
		}
		c.SecureCookies, c.SecureCookiesSet = b, true
	}
	if (c.GoogleClientID == "") != (c.GoogleClientSecret == "") {
		return c, fmt.Errorf("UMAGO_GOOGLE_CLIENT_ID and UMAGO_GOOGLE_CLIENT_SECRET must be set together")
	}
	if v := strings.TrimSpace(os.Getenv("UMAGO_SCRIPT_NAMES")); v != "" {
		names, err := ParseScriptNames(v)
		if err != nil {
			return c, err
		}
		c.ScriptNames = names
	}
	c.GeoIPPath = strings.TrimSpace(os.Getenv("UMAGO_GEOIP_PATH"))
	if v := strings.ToLower(strings.TrimSpace(os.Getenv("UMAGO_GEOIP_MODE"))); v != "" {
		if v != "off" && v != "country" && v != "city" {
			return c, fmt.Errorf("UMAGO_GEOIP_MODE must be off, country or city, got %q", v)
		}
		c.GeoIPMode, c.GeoIPModeSet = v, true
	}
	if v := strings.ToLower(strings.TrimSpace(os.Getenv("UMAGO_GEOIP_SOURCE"))); v != "" {
		if v != "dbip" && v != "maxmind" {
			return c, fmt.Errorf("UMAGO_GEOIP_SOURCE must be dbip or maxmind, got %q", v)
		}
		c.GeoIPSource, c.GeoIPSourceSet = v, true
	}
	c.MaxMindKey = strings.TrimSpace(os.Getenv("UMAGO_MAXMIND_LICENSE_KEY"))
	if v := strings.TrimSpace(os.Getenv("UMAGO_SMTP_PORT")); v != "" {
		p, err := strconv.Atoi(v)
		if err != nil || p <= 0 || p > 65535 {
			return c, fmt.Errorf("UMAGO_SMTP_PORT must be a port number, got %q", v)
		}
		c.SMTPPort = p
	}
	if v := strings.ToLower(strings.TrimSpace(os.Getenv("UMAGO_SMTP_TLS"))); v != "" {
		if v != "none" && v != "starttls" && v != "tls" {
			return c, fmt.Errorf("UMAGO_SMTP_TLS must be none, starttls or tls, got %q", v)
		}
		c.SMTPTLS = v
	}
	if v := strings.TrimSpace(os.Getenv("UMAGO_REPORT_TIMEZONE")); v != "" {
		if _, err := time.LoadLocation(v); err != nil {
			return c, fmt.Errorf("UMAGO_REPORT_TIMEZONE must be an IANA time zone, got %q: %w", v, err)
		}
		c.ReportTimezone = v
	}
	return c, nil
}

// weakPasswords are well-known defaults shipped in sample compose files
// and documentation. Refusing them at boot turns an accidental copy-paste
// deploy into a loud failure instead of a public admin account.
var weakPasswords = map[string]bool{
	"change-me-please": true, "change-me": true, "changeme": true,
	"password": true, "password123": true, "password1": true,
	"umago": true, "umago123": true, "admin": true, "admin123": true,
	"secret": true, "letmein": true, "default": true,
	// The placeholders shipped in .env.example and the compose samples:
	// refusing them turns an unchanged `cp .env.example .env` into a loud
	// boot failure instead of a publicly known admin password.
	"replace-with-a-unique-password": true,
}

func isWeakPassword(pw string) bool {
	lower := strings.ToLower(strings.TrimSpace(pw))
	if weakPasswords[lower] {
		return true
	}
	return strings.Contains(lower, "change-me") || strings.Contains(lower, "changeme") ||
		strings.HasPrefix(lower, "replace-with-") || strings.Contains(lower, "replace-with-a")
}

func splitCSV(v string) []string {
	var out []string
	for _, p := range strings.Split(v, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// env returns key's value, or def when unset or empty. The compose files
// pass every optional variable through with an empty default (`${VAR:-}`),
// so set-but-empty must behave like unset, matching envBool below.
func env(key, def string) string {
	if v, ok := os.LookupEnv(key); ok && v != "" {
		return v
	}
	return def
}

// envBool parses a boolean environment variable; unset or empty keeps def.
func envBool(key string, def bool) (bool, error) {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return def, nil
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		return def, fmt.Errorf("%s must be true or false, got %q", key, v)
	}
	return b, nil
}

// ParseScriptNames parses a comma-separated UMAGO_SCRIPT_NAMES value into
// clean root-relative script paths. Entries may be given with or without a
// leading slash ("a.min.js, /b.js"); sub-paths are rejected so every alias
// stays a top-level file that cannot shadow /api, /l, /p or /share routes.
func ParseScriptNames(v string) ([]string, error) {
	var names []string
	seen := map[string]bool{}
	for _, part := range strings.Split(v, ",") {
		n := strings.TrimSpace(part)
		n = strings.TrimPrefix(n, "/")
		n = strings.TrimSpace(n)
		if n == "" {
			continue
		}
		if strings.Contains(n, "/") || strings.Contains(n, "\\") || n == "." || n == ".." {
			return nil, fmt.Errorf("UMAGO_SCRIPT_NAMES must be comma-separated top-level .js files, got %q", part)
		}
		if !strings.HasSuffix(strings.ToLower(n), ".js") {
			return nil, fmt.Errorf("UMAGO_SCRIPT_NAMES must be comma-separated .js files, got %q", part)
		}
		for _, r := range n {
			if (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && r != '.' && r != '-' && r != '_' {
				return nil, fmt.Errorf("UMAGO_SCRIPT_NAMES must only contain [A-Za-z0-9._-], got %q", part)
			}
		}
		if !seen[n] {
			seen[n] = true
			names = append(names, n)
		}
	}
	if len(names) == 0 {
		return nil, fmt.Errorf("UMAGO_SCRIPT_NAMES must list at least one .js file")
	}
	return names, nil
}

// ParsePropKeys parses a comma-separated UMAGO_PROPS_ALLOWED_KEYS value into
// dotted property paths. An entry keeps that key and everything nested below
// it, so "meta" allows meta.* while "meta.src" allows only that leaf.
func ParsePropKeys(v string) ([]string, error) {
	var keys []string
	seen := map[string]bool{}
	for _, part := range strings.Split(v, ",") {
		k := strings.TrimSpace(part)
		if k == "" {
			continue
		}
		if len(k) > 100 {
			return nil, fmt.Errorf("UMAGO_PROPS_ALLOWED_KEYS entries must be at most 100 characters, got %q", k)
		}
		for _, r := range k {
			if r < 0x20 || r == 0x7f {
				return nil, fmt.Errorf("UMAGO_PROPS_ALLOWED_KEYS must not contain control characters, got %q", part)
			}
		}
		if !seen[k] {
			seen[k] = true
			keys = append(keys, k)
		}
	}
	if len(keys) == 0 {
		return nil, fmt.Errorf("UMAGO_PROPS_ALLOWED_KEYS must list at least one key")
	}
	return keys, nil
}
