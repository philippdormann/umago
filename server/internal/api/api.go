// Package api exposes the Umago HTTP API: the public collect endpoint and
// snippet, and the admin API behind the login.
package api

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/philippdormann/umago/server/internal/database"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/philippdormann/umago/server/internal/annotations"
	"github.com/philippdormann/umago/server/internal/anomalies"
	"github.com/philippdormann/umago/server/internal/auth"
	"github.com/philippdormann/umago/server/internal/enrich"
	"github.com/philippdormann/umago/server/internal/events"
	"github.com/philippdormann/umago/server/internal/favicons"
	"github.com/philippdormann/umago/server/internal/funnels"
	"github.com/philippdormann/umago/server/internal/geoip"
	"github.com/philippdormann/umago/server/internal/goals"
	"github.com/philippdormann/umago/server/internal/imports"
	"github.com/philippdormann/umago/server/internal/journeys"
	"github.com/philippdormann/umago/server/internal/leader"
	"github.com/philippdormann/umago/server/internal/links"
	"github.com/philippdormann/umago/server/internal/mail"
	"github.com/philippdormann/umago/server/internal/mcp"
	"github.com/philippdormann/umago/server/internal/notifications"
	"github.com/philippdormann/umago/server/internal/oidc"
	"github.com/philippdormann/umago/server/internal/passkeys"
	"github.com/philippdormann/umago/server/internal/people"
	"github.com/philippdormann/umago/server/internal/polar"
	"github.com/philippdormann/umago/server/internal/rollup"
	"github.com/philippdormann/umago/server/internal/searchconsole"
	"github.com/philippdormann/umago/server/internal/segments"
	"github.com/philippdormann/umago/server/internal/settings"
	"github.com/philippdormann/umago/server/internal/sites"
	"github.com/philippdormann/umago/server/internal/stats"
	"github.com/philippdormann/umago/server/internal/tokens"
	"github.com/philippdormann/umago/server/internal/users"
)

// Version is the server version, overridden at build time via -ldflags.
var Version = "dev"

//go:embed umago.js
var snippet []byte

var snippetETag = func() string {
	sum := sha256.Sum256(snippet)
	return `"` + hex.EncodeToString(sum[:8]) + `"`
}()

// Server holds every dependency the handlers need.
type Server struct {
	DB       *database.DB
	Log      *slog.Logger
	Sites    *sites.Store
	Settings *settings.Store
	Writer   *events.Writer
	Stats    *stats.Store
	Favicons *favicons.Fetcher
	Admin    *auth.Admin
	Web      http.Handler
	Now      func() time.Time
	// TrustProxy reads the client IP from X-Forwarded-For (set by Traefik).
	TrustProxy bool
	// MCPToken grants read-only access to /mcp when set.
	MCPToken string
	Tokens   *tokens.Store
	Links    *links.Store
	Funnels  *funnels.Store
	Journeys *journeys.Store
	// Annotations holds chart notes pinned to an instant.
	Annotations *annotations.Store
	// Segments holds named, reusable filters (personal and site-wide).
	Segments *segments.Store
	// GeoIP resolves IP location when its mode is country or city; nil or
	// off means time-zone mapping only.
	GeoIP *geoip.Store
	Users *users.Store
	Keys  *users.KeyStore
	// Google links sites to Search Console for search terms.
	Google *searchconsole.Service
	// Polar links sites to a Polar organisation for revenue.
	Polar *polar.Service
	// Mail stores per-site report settings and renders scheduled reports.
	Mail *mail.Store
	// Imports maps external analytics exports into raw events.
	Imports *imports.Service
	// Notifications dispatches outbound alerts off the ingest path.
	Notifications *notifications.Dispatcher
	// Retention defaults and whether the environment pins them.
	RetentionDays    int
	RetentionFromEnv bool
	// PropsOptions bounds and filters custom event properties before they
	// are stored. The zero value applies the events package defaults.
	PropsOptions events.PropsOptions
	StartedAt    time.Time
	DatabasePath string
	// ScriptNames lists the top-level .js paths the snippet is served
	// from. Empty means the default (umago.js); duplicates are served
	// once.
	ScriptNames []string

	// HA / observability wiring (set by the entrypoint; nil/zero keeps
	// single-instance behaviour for tests).
	Leader       *leader.Lease
	InstanceID   string
	MetricsToken string
	// lastRollAt is also reported by /metrics as rollup age.
	metrics httpMetrics

	// Goals and anomaly detection.
	Goals     *goals.Store
	Anomalies *anomalies.Detector

	// People is the identified-user explorer (profiles + cohorts).
	People *people.Store

	// Passkeys + OIDC. Passkeys may be nil when RP config is only
	// resolvable per-request; WebAuthn* fields then build a store on the
	// fly. OIDC may be nil when the redirect URL is only resolvable
	// per-request; OIDC* fields then build a client on the fly.
	Passkeys         *passkeys.Store
	WebAuthnRPID     string
	WebAuthnRPName   string
	WebAuthnOrigins  []string
	BaseURL          string
	OIDC             *oidc.Client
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
	// RequireEncryption makes secret-storing handlers refuse writes when
	// no encryption box is wired (set by the entrypoint).
	RequireEncryption   bool
	EncryptionAvailable bool

	rollMu   sync.Mutex
	lastRoll time.Time
}

// isLeader reports whether this replica runs background work. A nil lease
// (single-instance tests) counts as leader.
func (s *Server) isLeader() bool { return s.Leader == nil || s.Leader.IsLeader() }

// searchStore is nil when no Google service is wired (tests).
func (s *Server) searchStore() *searchconsole.Store {
	if s.Google == nil {
		return nil
	}
	return s.Google.Store
}

// polarStore is nil when no Polar service is wired (tests).
func (s *Server) polarStore() *polar.Store {
	if s.Polar == nil {
		return nil
	}
	return s.Polar.Store
}

func (s *Server) retentionDaysCtx(ctx context.Context) int {
	if g, err := s.Settings.General(ctx, s.RetentionDays, s.RetentionFromEnv); err == nil && g.RetentionDays > 0 {
		return g.RetentionDays
	}
	return s.RetentionDays
}

// retentionDays is how far back raw events, and so filtered views, reach.
func (s *Server) retentionDays(r *http.Request) int {
	if g, err := s.Settings.General(r.Context(), s.RetentionDays, s.RetentionFromEnv); err == nil && g.RetentionDays > 0 {
		return g.RetentionDays
	}
	return s.RetentionDays
}

// freshen rebuilds today's rollups if the last rebuild is older than 30s, so
// a dashboard request never shows raw-event counts ahead of the totals.
func (s *Server) freshen(ctx context.Context) {
	s.rollMu.Lock()
	defer s.rollMu.Unlock()
	if time.Since(s.lastRoll) < 30*time.Second {
		return
	}
	if err := s.Writer.Flush(); err != nil {
		s.Log.Warn("rollup.flush_failed", "error", err.Error())
	}
	if !s.isLeader() {
		// Follower: its events are durable now; the leader rebuilds
		// rollups on its minute tick.
		return
	}
	if err := rollup.Run(ctx, s.DB, s.Log, s.Now()); err != nil {
		s.Log.Warn("rollup.on_demand_failed", "error", err.Error())
		return
	}
	s.lastRoll = time.Now()
	s.checkNotifications(ctx)
}

// checkNotifications evaluates rollup-triggered rules after a rebuild. Nil
// when no dispatcher is wired (tests that only exercise analytics).
func (s *Server) checkNotifications(ctx context.Context) {
	if s.Notifications == nil {
		return
	}
	if err := s.Notifications.CheckRollups(ctx, s.Now()); err != nil && ctx.Err() == nil {
		s.Log.Warn("notification.rollup_check_failed", "error", err.Error())
	}
}

// Handler builds the router.
func (s *Server) Handler() http.Handler {
	if s.Now == nil {
		s.Now = time.Now
	}
	mux := http.NewServeMux()
	shareUnlockLimit := newRateLimiter(10, time.Minute, s.Now)
	mux.HandleFunc("GET /health", s.health)
	mux.HandleFunc("GET /healthz", s.healthz)
	mux.HandleFunc("GET /readyz", s.readyz)
	mux.HandleFunc("GET /metrics", s.metricsHandler)
	mux.HandleFunc("GET /badge/{slug}", s.badgeDispatch)

	// Public.
	for _, name := range s.scriptNames() {
		mux.HandleFunc("GET /"+name, s.script)
	}
	mux.HandleFunc("GET /api/v1/theme", s.theme)
	mux.HandleFunc("POST /api/v1/collect", s.collect)
	mux.HandleFunc("OPTIONS /api/v1/collect", s.collectOptions)
	mux.HandleFunc("POST /api/v1/batch", s.batch)
	mux.HandleFunc("GET /l/{slug}", s.linkClick)
	mux.HandleFunc("GET /p/{slug}", s.pixelHit)

	// Admin session.
	mux.HandleFunc("GET /api/v1/auth/me", s.authMe)
	// Not adminAuth: viewers (read-only) may still set their own display
	// preference; updateMe checks identity itself.
	mux.HandleFunc("PATCH /api/v1/auth/me", s.updateMe)
	mux.HandleFunc("POST /api/v1/auth/login", s.authLogin)
	mux.HandleFunc("POST /api/v1/auth/logout", s.authLogout)
	mux.HandleFunc("POST /api/v1/auth/2fa/verify", s.verify2FA)
	mux.Handle("GET /api/v1/auth/2fa/status", s.adminAuth(s.totpStatus))
	mux.Handle("POST /api/v1/auth/2fa/setup", s.adminAuth(s.totpSetup))
	mux.Handle("POST /api/v1/auth/2fa/confirm", s.adminAuth(s.totpConfirm))
	mux.Handle("POST /api/v1/auth/2fa/disable", s.adminAuth(s.totpDisable))
	// Passkeys + OIDC + providers (login page discovers what's enabled).
	mux.HandleFunc("GET /api/v1/auth/providers", s.authProviders)
	mux.HandleFunc("POST /api/v1/auth/webauthn/login/begin", s.webauthnLoginBegin)
	mux.HandleFunc("POST /api/v1/auth/webauthn/login/finish", s.webauthnLoginFinish)
	mux.HandleFunc("GET /api/v1/auth/oidc/login", s.oidcLogin)
	mux.HandleFunc("GET /api/v1/auth/oidc/callback", s.oidcCallback)
	mux.Handle("POST /api/v1/auth/webauthn/register/begin", s.adminAuth(s.webauthnRegisterBegin))
	mux.Handle("POST /api/v1/auth/webauthn/register/finish", s.adminAuth(s.webauthnRegisterFinish))
	mux.Handle("GET /api/v1/auth/webauthn/credentials", s.adminAuth(s.webauthnCredentials))
	mux.Handle("DELETE /api/v1/auth/webauthn/credentials/{cid}", s.adminAuth(s.webauthnDeleteCredential))
	mux.Handle("GET /api/v1/auth/sessions", s.adminAuth(s.listSessions))
	mux.Handle("DELETE /api/v1/auth/sessions/{sid}", s.adminAuth(s.revokeSession))
	mux.Handle("POST /api/v1/auth/sessions/revoke-all", s.adminAuth(s.revokeAllSessions))
	mux.Handle("GET /api/v1/permissions", s.adminAuth(s.myPermissions))
	mux.HandleFunc("GET /api/v1/share/{slug}", s.publicShare)
	mux.HandleFunc("GET /api/v1/share/{slug}/widget", s.shareWidget)
	mux.HandleFunc("POST /api/v1/share/{slug}/unlock", func(w http.ResponseWriter, r *http.Request) {
		if !shareUnlockLimit.allow(s.clientIP(r)) {
			w.Header().Set("Retry-After", "60")
			writeError(w, http.StatusTooManyRequests, "rate_limited", "too many unlock attempts, retry in a minute")
			return
		}
		s.unlockShare(w, r)
	})

	// Admin.
	mux.Handle("GET /api/v1/sites", s.adminAuth(s.listSites))
	mux.Handle("POST /api/v1/sites", s.adminAuth(s.createSite))
	mux.Handle("POST /api/v1/sites/reorder", s.adminAuth(s.reorderSites))
	mux.Handle("GET /api/v1/sites/{id}", s.adminAuth(s.getSite))
	mux.Handle("PATCH /api/v1/sites/{id}", s.adminAuth(s.updateSite))
	mux.Handle("DELETE /api/v1/sites/{id}", s.adminAuth(s.deleteSite))
	mux.Handle("GET /api/v1/sites/{id}/stats", s.adminAuth(s.siteStats))
	mux.Handle("GET /api/v1/sites/{id}/activity", s.adminAuth(s.siteActivity))
	mux.Handle("GET /api/v1/sites/{id}/annotations", s.adminAuth(s.listAnnotations))
	mux.Handle("POST /api/v1/sites/{id}/annotations", s.adminAuth(s.createAnnotation))
	mux.Handle("PUT /api/v1/sites/{id}/annotations/{aid}", s.adminAuth(s.updateAnnotation))
	mux.Handle("DELETE /api/v1/sites/{id}/annotations/{aid}", s.adminAuth(s.deleteAnnotation))
	mux.Handle("GET /api/v1/sites/{id}/breakdown", s.adminAuth(s.siteBreakdown))
	mux.Handle("GET /api/v1/sites/{id}/live", s.adminAuth(s.siteLive))
	mux.Handle("POST /api/v1/sites/{id}/refresh-favicon", s.adminAuth(s.refreshFavicon))
	mux.Handle("GET /api/v1/sites/{id}/favicon", s.adminAuth(s.siteFavicon))
	mux.Handle("GET /api/v1/sites/{id}/google", s.adminAuth(s.googleStatus))
	mux.Handle("GET /api/v1/sites/{id}/google/connect", s.adminAuth(s.googleConnect))
	mux.Handle("PATCH /api/v1/sites/{id}/google", s.adminAuth(s.googleSetProperty))
	mux.Handle("DELETE /api/v1/sites/{id}/google", s.adminAuth(s.googleDisconnect))
	mux.Handle("POST /api/v1/sites/{id}/google/sync", s.adminAuth(s.googleSync))
	mux.Handle("GET /api/v1/sites/{id}/search-terms", s.adminAuth(s.searchTerms))
	mux.HandleFunc("GET "+googleCallbackPath, s.googleCallback)
	mux.Handle("GET /api/v1/sites/{id}/mail-report", s.adminAuth(s.getMailReport))
	mux.Handle("PATCH /api/v1/sites/{id}/mail-report", s.adminAuth(s.updateMailReport))
	mux.Handle("GET /api/v1/sites/{id}/polar", s.adminAuth(s.polarGet))
	mux.Handle("PUT /api/v1/sites/{id}/polar", s.adminAuth(s.polarConnect))
	mux.Handle("DELETE /api/v1/sites/{id}/polar", s.adminAuth(s.polarDisconnect))
	mux.Handle("POST /api/v1/sites/{id}/polar/sync", s.adminAuth(s.polarSync))
	mux.Handle("GET /api/v1/sites/{id}/revenue", s.adminAuth(s.siteRevenue))
	mux.Handle("GET /api/v1/sites/{id}/links", s.adminAuth(s.listLinks))
	mux.Handle("POST /api/v1/sites/{id}/links", s.adminAuth(s.createLink))
	mux.Handle("DELETE /api/v1/sites/{id}/links/{linkID}", s.adminAuth(s.deleteLink))
	mux.Handle("GET /api/v1/sites/{id}/event-data", s.adminAuth(s.eventData))
	mux.Handle("GET /api/v1/sites/{id}/vitals", s.adminAuth(s.vitals))
	mux.Handle("GET /api/v1/sites/{id}/sessions", s.adminAuth(s.sessions))
	mux.Handle("POST /api/v1/sites/{id}/reset", s.adminAuth(s.resetSite))
	mux.Handle("GET /api/v1/sites/{id}/export", s.adminAuth(s.exportSite))
	mux.Handle("GET /api/v1/sites/{id}/funnels", s.adminAuth(s.listFunnels))
	mux.Handle("POST /api/v1/sites/{id}/funnels", s.adminAuth(s.createFunnel))
	mux.Handle("PUT /api/v1/sites/{id}/funnels/{fid}", s.adminAuth(s.updateFunnel))
	mux.Handle("DELETE /api/v1/sites/{id}/funnels/{fid}", s.adminAuth(s.deleteFunnel))
	mux.Handle("GET /api/v1/sites/{id}/funnels/{fid}", s.adminAuth(s.evaluateFunnel))
	mux.Handle("GET /api/v1/sites/{id}/journeys", s.adminAuth(s.journeys))
	mux.Handle("GET /api/v1/sites/{id}/goals", s.adminAuth(s.listGoals))
	mux.Handle("POST /api/v1/sites/{id}/goals", s.adminAuth(s.createGoal))
	mux.Handle("PUT /api/v1/sites/{id}/goals/{gid}", s.adminAuth(s.updateGoal))
	mux.Handle("DELETE /api/v1/sites/{id}/goals/{gid}", s.adminAuth(s.deleteGoal))
	mux.Handle("GET /api/v1/sites/{id}/goals/{gid}/stats", s.adminAuth(s.goalStats))
	mux.Handle("GET /api/v1/sites/{id}/people", s.adminAuth(s.listPeople))
	mux.Handle("GET /api/v1/sites/{id}/person", s.adminAuth(s.personProfile))
	mux.Handle("GET /api/v1/sites/{id}/cohorts", s.adminAuth(s.siteCohorts))
	mux.Handle("GET /api/v1/sites/{id}/anomalies", s.adminAuth(s.siteAnomalies))
	mux.Handle("POST /api/v1/sites/{id}/anomalies/check", s.adminAuth(s.checkAnomaliesNow))
	mux.Handle("GET /api/v1/sites/{id}/grants", s.adminAuth(s.listGrants))
	mux.Handle("POST /api/v1/sites/{id}/grants", s.adminAuth(s.setGrant))
	mux.Handle("DELETE /api/v1/sites/{id}/grants/{uid}", s.adminAuth(s.deleteGrant))
	mux.Handle("GET /api/v1/audit", s.adminAuth(s.listAudit))
	mux.Handle("GET /api/v1/sites/{id}/notifications", s.adminAuth(s.notificationRules))
	mux.Handle("POST /api/v1/sites/{id}/notifications", s.adminAuth(s.createNotification))
	mux.Handle("GET /api/v1/sites/{id}/notifications/{rid}", s.adminAuth(s.getNotification))
	mux.Handle("PUT /api/v1/sites/{id}/notifications/{rid}", s.adminAuth(s.updateNotification))
	mux.Handle("DELETE /api/v1/sites/{id}/notifications/{rid}", s.adminAuth(s.deleteNotification))
	mux.Handle("POST /api/v1/sites/{id}/notifications/{rid}/test", s.adminAuth(s.testNotification))
	// Saved segments: personal (per user) and site-wide, listed by ?site=.
	mux.Handle("GET /api/v1/segments", s.adminAuth(s.listSegments))
	mux.Handle("POST /api/v1/segments", s.adminAuth(s.createSegment))
	mux.Handle("PUT /api/v1/segments/{sid}", s.adminAuth(s.updateSegment))
	mux.Handle("DELETE /api/v1/segments/{sid}", s.adminAuth(s.deleteSegment))
	mux.HandleFunc("POST /api/v1/polar/webhook/{id}", s.polarWebhook)
	mux.Handle("GET /api/v1/favicon", s.adminAuth(s.refFavicon))
	mux.Handle("GET /api/v1/status", s.adminAuth(s.status))
	mux.Handle("GET /api/v1/settings", s.adminAuth(s.getSettings))
	mux.Handle("PATCH /api/v1/settings", s.adminAuth(s.updateSettings))
	mux.Handle("GET /api/v1/tokens", s.adminAuth(s.listTokens))
	mux.Handle("POST /api/v1/tokens", s.adminAuth(s.createToken))
	// {tid}, not {id}: adminAuth reads {id} as a site id for team scoping.
	mux.Handle("DELETE /api/v1/tokens/{tid}", s.adminAuth(s.deleteToken))
	mux.Handle("GET /api/v1/keys", s.adminAuth(s.listKeys))
	mux.Handle("POST /api/v1/keys", s.adminAuth(s.createKey))
	mux.Handle("POST /api/v1/keys/{id}/rotate", s.adminAuth(s.rotateKey))
	mux.Handle("DELETE /api/v1/keys/{id}", s.adminAuth(s.deleteKey))
	mux.Handle("GET /api/v1/users", s.adminAuth(s.listUsers))
	mux.Handle("POST /api/v1/users", s.adminAuth(s.createUser))
	mux.Handle("PATCH /api/v1/users/{uid}", s.adminAuth(s.updateUser))
	mux.Handle("DELETE /api/v1/users/{uid}", s.adminAuth(s.deleteUser))
	mux.Handle("GET /api/v1/teams", s.adminAuth(s.listTeams))
	mux.Handle("POST /api/v1/teams", s.adminAuth(s.createTeam))
	mux.Handle("PATCH /api/v1/teams/{tid}", s.adminAuth(s.renameTeam))
	mux.Handle("DELETE /api/v1/teams/{tid}", s.adminAuth(s.deleteTeam))
	mux.Handle("GET /api/v1/teams/{tid}/members", s.adminAuth(s.listMembers))
	mux.Handle("POST /api/v1/teams/{tid}/members", s.adminAuth(s.addMember))
	mux.Handle("DELETE /api/v1/teams/{tid}/members/{uid}", s.adminAuth(s.removeMember))
	mux.Handle("GET /api/v1/sites/{id}/shares", s.adminAuth(s.listShares))
	mux.Handle("POST /api/v1/sites/{id}/shares", s.adminAuth(s.createShare))
	mux.Handle("PUT /api/v1/sites/{id}/shares/{sid}", s.adminAuth(s.updateShare))
	mux.Handle("DELETE /api/v1/sites/{id}/shares/{sid}", s.adminAuth(s.deleteShare))
	mux.Handle("POST /api/v1/rollup", s.adminAuth(s.rollupNow))
	mux.Handle("GET /api/v1/export", s.adminAuth(s.export))
	mux.Handle("POST /api/v1/imports/preview", s.adminAuth(s.importPreview))
	mux.Handle("POST /api/v1/imports", s.adminAuth(s.importCreate))
	mux.Handle("GET /api/v1/imports", s.adminAuth(s.importsList))
	mux.Handle("GET /api/v1/imports/{id}", s.adminAuth(s.importGet))
	mux.Handle("GET /api/v1/geoip", s.adminAuth(s.geoipGet))
	mux.Handle("PUT /api/v1/geoip", s.adminAuth(s.geoipUpdate))
	mux.Handle("POST /api/v1/geoip/refresh", s.adminAuth(s.geoipRefresh))
	mux.Handle("POST /api/v1/geoip/upload", s.adminAuth(s.geoipUpload))
	mux.Handle("DELETE /api/v1/geoip/data", s.adminAuth(s.geoipClearData))
	mux.HandleFunc("GET /api/v1/openapi.json", s.openapi)

	// MCP (read-only) for AI agents: Streamable HTTP at /mcp.
	mux.Handle("/mcp", s.mcpAuth(mcp.Handler(mcp.NewServer(mcp.Stores{RetentionDays: s.retentionDaysCtx, Sites: s.Sites, Stats: s.Stats, Search: s.searchStore(), Revenue: s.polarStore(), Funnels: s.Funnels, Journeys: s.Journeys, Annotations: s.Annotations, Goals: s.Goals, Anomalies: s.Anomalies, People: s.People, Now: s.Now}, Version), s.Log)))

	mux.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, http.StatusNotFound, "not_found", "no such endpoint")
	})
	if s.Web != nil {
		mux.Handle("/", s.Web)
	}
	return s.logging(mux)
}

// ---- middleware ----

func (s *Server) logging(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "same-origin")
		start := time.Now()
		rw := &statusWriter{ResponseWriter: w, status: 200}
		next.ServeHTTP(rw, r)
		route := r.Pattern
		if route == "" {
			route = r.URL.Path
		}
		s.metrics.observe(r.Method, route, rw.status, time.Since(start))
		if strings.HasPrefix(r.URL.Path, "/api/") && r.URL.Path != "/api/v1/collect" {
			s.Log.Debug("http.request", "method", r.Method, "path", r.URL.Path, "status", rw.status, "ms", time.Since(start).Milliseconds())
		}
		// Append-only audit trail for successful mutating admin calls.
		// Best-effort and off the response path; secrets never recorded.
		if r.Method != http.MethodGet && rw.status < 400 && strings.HasPrefix(r.URL.Path, "/api/v1/") &&
			r.URL.Path != "/api/v1/collect" && r.URL.Path != "/api/v1/batch" {
			id, _ := s.identify(r)
			siteID := r.PathValue("id")
			action := r.Method + " " + strings.TrimPrefix(route, r.Method+" ")
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			s.recordAuditRow(ctx, id.username, id.userID, action, r.URL.Path, siteID, redactIP(r.RemoteAddr))
			cancel()
		}
	})
}

type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(code int) {
	w.status = code
	w.ResponseWriter.WriteHeader(code)
}

func bearer(r *http.Request) string {
	h := r.Header.Get("Authorization")
	if len(h) > 7 && strings.EqualFold(h[:7], "bearer ") {
		return strings.TrimSpace(h[7:])
	}
	return ""
}

// MCP access limits per client IP and minute. Failed logins are limited
// separately from requests: guessing is capped, while a client holding a
// valid credential is never locked out by its neighbours behind the same IP.
const (
	mcpRequestsPerMinute     = 300
	mcpAuthFailuresPerMinute = 10
)

// mcpAuth accepts the configured UMAGO_MCP_TOKEN as a bearer token, or an
// admin session / HTTP Basic login (or nothing when admin auth is off). Every
// access is audited with the credential kind that was used.
func (s *Server) mcpAuth(next http.Handler) http.Handler {
	requests := newRateLimiter(mcpRequestsPerMinute, time.Minute, s.Now)
	failures := newRateLimiter(mcpAuthFailuresPerMinute, time.Minute, s.Now)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		remote := s.clientIP(r)
		if !requests.allow(remote) {
			s.Log.Warn("mcp.rate_limited", "remote", redactIP(remote), "scope", "requests")
			w.Header().Set("Retry-After", "60")
			writeError(w, http.StatusTooManyRequests, "rate_limited", "too many MCP requests, retry in a minute")
			return
		}
		if g, err := s.Settings.General(r.Context(), s.RetentionDays, s.RetentionFromEnv); err == nil && !g.MCPEnabled {
			writeError(w, http.StatusNotFound, "mcp_disabled", "the MCP endpoint is turned off in Settings")
			return
		}
		deny := func(reason, msg string) {
			if !failures.allow(remote) {
				s.Log.Warn("mcp.rate_limited", "remote", redactIP(remote), "scope", "auth_failures")
				w.Header().Set("Retry-After", "60")
				writeError(w, http.StatusTooManyRequests, "rate_limited", "too many failed MCP logins, retry in a minute")
				return
			}
			s.Log.Warn("mcp.auth_failed", "remote", redactIP(remote), "reason", reason)
			writeError(w, http.StatusUnauthorized, "unauthorized", msg)
		}
		credential := ""
		if tok := bearer(r); tok != "" {
			if s.MCPToken != "" && auth.Equal(auth.Hash(tok), auth.Hash(s.MCPToken)) {
				credential = "env_token"
			} else if s.Tokens != nil {
				if _, ok := s.Tokens.Authenticate(r.Context(), tok); ok {
					credential = "mcp_token"
				}
			}
			if credential == "" {
				deny("invalid_token", "invalid MCP token")
				return
			}
		} else if s.Admin.Authorized(r) {
			credential = "admin"
		} else {
			deny("missing_credentials", "an MCP token (UMAGO_MCP_TOKEN) or admin login is required: Authorization: Bearer ...")
			return
		}
		s.Log.Info("mcp.access", "remote", redactIP(remote), "credential", credential, "method", r.Method)
		next.ServeHTTP(w, r)
	})
}

// ---- public: snippet and collect ----

// scriptNames returns the deduplicated snippet paths to serve, defaulting
// to umago.js for backwards compatibility.
func (s *Server) scriptNames() []string {
	seen := map[string]bool{}
	var names []string
	for _, n := range s.ScriptNames {
		n = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(n), "/"))
		if n == "" || seen[n] || strings.Contains(n, "/") {
			continue
		}
		seen[n] = true
		names = append(names, n)
	}
	if len(names) == 0 {
		return []string{"umago.js"}
	}
	return names
}

func (s *Server) script(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
	w.Header().Set("Cache-Control", "public, max-age=86400")
	w.Header().Set("ETag", snippetETag)
	w.Header().Set("Access-Control-Allow-Origin", "*")
	if r.Header.Get("If-None-Match") == snippetETag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	_, _ = w.Write(snippet)
}

func cors(w http.ResponseWriter) {
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Access-Control-Allow-Methods", "POST, OPTIONS")
	w.Header().Set("Access-Control-Allow-Headers", "Content-Type")
	w.Header().Set("Access-Control-Max-Age", "86400")
}

func (s *Server) collectOptions(w http.ResponseWriter, r *http.Request) {
	cors(w)
	w.WriteHeader(http.StatusNoContent)
}

type collectBody struct {
	Site     string          `json:"s"`
	Name     string          `json:"n"`
	URL      string          `json:"u"`
	Referrer string          `json:"r"`
	Width    int             `json:"w"`
	TZ       string          `json:"tz"`
	Props    json.RawMessage `json:"x"`
	// ID is the site's own user id, set by umago.identify(). It is kept
	// verbatim apart from trimming and the length cap, so it must be
	// pseudonymous: never send PII.
	ID string `json:"id"`
	// Tag labels traffic, from the snippet's data-tag attribute.
	Tag string `json:"tag"`
	// Lang is navigator.language, Title is document.title.
	Lang  string `json:"lang"`
	Title string `json:"title"`
	// Web Vitals, sent by kind=vitals hits. Absent metrics are nil.
	LCP  *float64 `json:"lcp"`
	INP  *float64 `json:"inp"`
	CLS  *float64 `json:"cls"`
	FCP  *float64 `json:"fcp"`
	TTFB *float64 `json:"ttfb"`
}

// collect accepts one event. It always answers 202 so the snippet cannot
// be used to probe which site ids exist; invalid events are dropped.
func (s *Server) collect(w http.ResponseWriter, r *http.Request) {
	cors(w)
	w.Header().Set("Cache-Control", "no-store")
	var in collectBody
	b, err := io.ReadAll(io.LimitReader(r.Body, 64<<10))
	if err != nil || json.Unmarshal(b, &in) != nil {
		w.WriteHeader(http.StatusAccepted)
		return
	}
	s.ingest(r, in)
	w.WriteHeader(http.StatusAccepted)
}

// batch accepts up to 50 events in one request, sharing ingest with collect.
func (s *Server) batch(w http.ResponseWriter, r *http.Request) {
	cors(w)
	w.Header().Set("Cache-Control", "no-store")
	var in struct {
		Events []collectBody `json:"events"`
	}
	b, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil || json.Unmarshal(b, &in) != nil {
		w.WriteHeader(http.StatusAccepted)
		return
	}
	for i, e := range in.Events {
		if i >= 50 {
			break
		}
		s.ingest(r, e)
	}
	w.WriteHeader(http.StatusAccepted)
}

// ingest validates one hit and enqueues it, dropping quietly on any problem.
func (s *Server) ingest(r *http.Request, in collectBody) {
	ctx := r.Context()
	if strings.TrimSpace(r.Header.Get("DNT")) == "1" {
		s.Log.Debug("collect.dropped", "reason", "do not track")
		return
	}
	site, ok := s.Sites.Lookup(ctx, strings.TrimSpace(in.Site))
	if !ok {
		s.Log.Debug("collect.dropped", "reason", "unknown site", "site", in.Site)
		return
	}
	path, host := enrich.Path(in.URL)
	if !enrich.LocalHost(host) && !enrich.SameSite(host, site.Domain) {
		s.Log.Debug("collect.dropped", "reason", "host does not match site domain", "host", host, "domain", site.Domain)
		return
	}
	now := s.Now()
	salt, err := s.Settings.Salt(ctx, now)
	if err != nil {
		s.Log.Error("collect.salt_failed", "error", err.Error())
		return
	}
	ip := s.clientIP(r)
	// Headers bypass the body limits, and real user agents are well
	// under 512 bytes: cap before hashing/queueing so an absurd header
	// cannot cost megabytes of hashing, queue retention and UA parsing
	// per hit.
	ua := events.CapString(r.UserAgent(), 512)
	visitor := events.VisitorHash(salt, site.ID, ip, ua)
	visit, err := events.Visit(ctx, s.DB, site.ID, visitor, now)
	if err != nil {
		s.Log.Error("collect.visit_failed", "error", err.Error())
		return
	}
	// Cap derived fields too: they persist into 365-day rollups as keys,
	// and a long subdomain/referrer would otherwise survive verbatim.
	refHost := events.CapString(enrich.Referrer(in.Referrer, site.Domain), 200)
	host = events.CapString(host, 253)
	utmSrc, utmMed, utmCamp, utmCont, utmTerm := enrich.UTMTags(in.URL)
	ads := enrich.ParseAdTags(in.URL)
	country, region := enrich.Country(r.Header, in.TZ), events.CapString(enrich.Region(in.TZ), 100)
	// The user-agent parse and the GeoIP lookup run later, in the writer's
	// flush loop; the request path only carries their raw inputs.
	raw := &events.RawHit{UserAgent: ua, ScreenWidth: in.Width}
	if s.GeoIP != nil && enrich.HeaderCountry(r.Header) == "" {
		raw.IP = ip
	}
	title := events.CapString(in.Title, 500)
	lang := events.CapString(in.Lang, 35)
	tag := events.CapString(in.Tag, 50)
	ev := events.Event{
		SiteID: site.ID, At: now, Kind: events.KindPageview, Path: path, Hostname: host, Tag: tag,
		RefHost: refHost, Country: country, Region: region,
		UTMSrc: utmSrc, UTMMed: utmMed, UTMCamp: utmCamp, UTMCont: utmCont, UTMTerm: utmTerm,
		Gclid: ads.Gclid, Fbclid: ads.Fbclid, Msclkid: ads.Msclkid, Ttclid: ads.Ttclid, LiFatID: ads.LiFatID, Twclid: ads.Twclid,
		Channel:  enrich.ChannelWithAds(refHost, utmSrc, utmMed, ads),
		Language: lang, Title: title, Visitor: visitor, VisitID: visit,
		DistinctID: events.DistinctID(in.ID),
		Raw:        raw,
	}
	switch name := strings.TrimSpace(in.Name); {
	case name == "" || name == "pageview":
	case name == "identify":
		ev.Kind = events.KindIdentify
		ev.Props = events.ParseProps(in.Props, s.PropsOptions)
	case name == "vitals":
		ev.Kind = events.KindVitals
		ev.Vitals = &events.Vitals{LCP: clampVital(in.LCP, 3600000), INP: clampVital(in.INP, 3600000), CLS: clampVital(in.CLS, 100), FCP: clampVital(in.FCP, 3600000), TTFB: clampVital(in.TTFB, 3600000)}
	default:
		name = events.CapString(name, 50)
		ev.Kind, ev.Name = events.KindEvent, name
		ev.Props = events.ParseProps(in.Props, s.PropsOptions)
	}
	s.Writer.Enqueue(ev)
	if ev.Kind == events.KindEvent && s.Notifications != nil {
		// Matching and delivery happen on the dispatcher's workers. The only
		// ingest-side work is a non-blocking channel send.
		s.Notifications.NotifyEvent(notifications.Candidate{SiteID: site.ID, Name: ev.Name, Props: ev.Props, At: now})
	}
}

// EnrichBatch finishes queued hits inside the writer's flush loop: it parses
// the user agent, drops bots, and resolves GeoIP once per distinct IP in the
// batch. The ingest path only validates and enqueues.
func (s *Server) EnrichBatch(batch []events.Event) []events.Event {
	var loc map[string][2]string
	if s.GeoIP != nil {
		loc = make(map[string][2]string, len(batch))
		for i := range batch {
			raw := batch[i].Raw
			if raw == nil || raw.IP == "" {
				continue
			}
			if _, seen := loc[raw.IP]; seen {
				continue
			}
			country, city, _ := s.GeoIP.Lookup(context.Background(), raw.IP)
			loc[raw.IP] = [2]string{country, city}
		}
	}
	type uaKey struct {
		ua    string
		width int
	}
	parsed := make(map[uaKey]enrich.UA, len(batch))
	out := batch[:0]
	for i := range batch {
		e := batch[i]
		if raw := e.Raw; raw != nil {
			k := uaKey{raw.UserAgent, raw.ScreenWidth}
			ua, seen := parsed[k]
			if !seen {
				ua = enrich.ParseUA(raw.UserAgent, raw.ScreenWidth)
				parsed[k] = ua
			}
			if ua.Bot {
				continue
			}
			e.Browser, e.OS, e.Device = ua.Browser, ua.OS, ua.Device
			if g, ok := loc[raw.IP]; ok && g[0] != "" {
				// A GeoIP country beats the time zone, and a known city
				// beats the time-zone city part.
				e.Country = g[0]
				if g[1] != "" {
					e.Region = g[1]
				}
			}
		}
		out = append(out, e)
	}
	return out
}

// clampVital drops impossible measurements so a rogue client cannot skew
// the vitals percentiles.
func clampVital(v *float64, max float64) *float64 {
	if v == nil || *v < 0 || *v > max {
		return nil
	}
	return v
}

func (s *Server) clientIP(r *http.Request) string {
	if s.TrustProxy {
		if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
			if i := strings.IndexByte(xff, ','); i > 0 {
				xff = xff[:i]
			}
			return strings.TrimSpace(xff)
		}
		if rip := r.Header.Get("X-Real-IP"); rip != "" {
			return strings.TrimSpace(rip)
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// redactIP masks an address down to its network before it reaches a log:
// /24 for IPv4 and /48 for IPv6, so a single visitor can never be identified.
func redactIP(remote string) string {
	host, _, err := net.SplitHostPort(remote)
	if err != nil {
		host = remote
	}
	ip := net.ParseIP(strings.TrimSpace(host))
	if ip == nil {
		return "unknown"
	}
	if v4 := ip.To4(); v4 != nil {
		return net.IPv4(v4[0], v4[1], v4[2], 0).String() + "/24"
	}
	return ip.Mask(net.CIDRMask(48, 128)).String() + "/48"
}

// ---- auth ----

// weekdayPrefs resolves the effective first day of the week for a user:
// their own preference when set, otherwise the system-wide default.
func (s *Server) weekdayPrefs(ctx context.Context, userID string) (system int, own *int, effective int) {
	system = settings.DefaultFirstWeekday
	if s.Settings != nil {
		if g, err := s.Settings.General(ctx, s.RetentionDays, s.RetentionFromEnv); err == nil {
			system = g.FirstWeekday
		}
	}
	effective = system
	if userID != "" && s.Users != nil {
		if u, err := s.Users.Get(ctx, userID); err == nil && u.FirstWeekday != nil && settings.ValidFirstWeekday(*u.FirstWeekday) {
			v := *u.FirstWeekday
			own = &v
			effective = v
		}
	}
	return system, own, effective
}

func (s *Server) authState(w http.ResponseWriter, r *http.Request, sess auth.Session, authenticated bool) {
	system, own, effective := s.weekdayPrefs(r.Context(), sess.UserID)
	var ownVal any
	if own != nil {
		ownVal = *own
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"auth_required": s.Admin.Enabled(), "authenticated": authenticated,
		"username": sess.Username, "role": sess.Role, "user_id": sess.UserID,
		// Effective first day of the week (0 = Sunday), the system-wide
		// default, and the user's own override (null = follow the system).
		"first_weekday": effective, "first_weekday_system": system, "first_weekday_user": ownVal,
	})
}

func (s *Server) authMe(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.Admin.RequestIdentity(r)
	s.authState(w, r, sess, ok)
}

// updateMe saves the signed-in user's own preferences. Currently that is
// only first_weekday: send 0-6 to pin a day, or null to follow the
// system-wide default again. Responds with the updated auth state.
func (s *Server) updateMe(w http.ResponseWriter, r *http.Request) {
	id, ok := s.identify(r)
	if !ok {
		writeError(w, http.StatusUnauthorized, "login_required", "sign in to Umago")
		return
	}
	if id.mcpToken {
		writeError(w, http.StatusForbidden, "forbidden", "an MCP token cannot change preferences")
		return
	}
	if id.userID == "" {
		writeError(w, http.StatusForbidden, "forbidden", "sign in as a user to set a personal first day of the week; the system-wide default lives in System settings")
		return
	}
	var in struct {
		FirstWeekday json.RawMessage `json:"first_weekday"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	if in.FirstWeekday == nil {
		writeError(w, http.StatusUnprocessableEntity, "invalid", "first_weekday is required: send 0-6, or null to follow the system default")
		return
	}
	var own *int
	if string(in.FirstWeekday) != "null" {
		var v int
		if err := json.Unmarshal(in.FirstWeekday, &v); err != nil || !settings.ValidFirstWeekday(v) {
			writeError(w, http.StatusUnprocessableEntity, "invalid", "first_weekday must be 0 (Sunday) through 6 (Saturday), or null to follow the system default")
			return
		}
		own = &v
	}
	if err := s.Users.SetFirstWeekday(r.Context(), id.userID, own); err != nil {
		s.fail(w, err)
		return
	}
	s.authState(w, r, auth.Session{UserID: id.userID, Username: id.username, Role: id.role}, true)
}

func (s *Server) authLogin(w http.ResponseWriter, r *http.Request) {
	if !s.Admin.Enabled() {
		writeJSON(w, http.StatusOK, map[string]any{"auth_required": false, "authenticated": true})
		return
	}
	var in struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	tok, need2FA, ok := s.Admin.StartLogin(r.Context(), in.Username, in.Password, auth.MetaFromRequest(r, s.clientIP(r)))
	if !ok {
		s.Log.Warn("auth.login_failed", "remote", redactIP(r.RemoteAddr))
		writeError(w, http.StatusUnauthorized, "bad_credentials", "wrong username or password")
		return
	}
	if need2FA {
		writeJSON(w, http.StatusOK, map[string]any{"auth_required": true, "authenticated": false, "requires_2fa": true, "challenge": tok})
		return
	}
	s.Admin.SetCookie(w, r, tok)
	writeJSON(w, http.StatusOK, map[string]any{"auth_required": true, "authenticated": true})
}

// verify2FA redeems a login challenge with a TOTP or backup code.
func (s *Server) verify2FA(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Token string `json:"token"`
		Code  string `json:"code"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	tok, ok := s.Admin.FinishLogin(r.Context(), in.Token, in.Code, auth.MetaFromRequest(r, s.clientIP(r)))
	if !ok {
		writeError(w, http.StatusUnauthorized, "bad_code", "wrong code")
		return
	}
	s.Admin.SetCookie(w, r, tok)
	writeJSON(w, http.StatusOK, map[string]any{"auth_required": true, "authenticated": true})
}

func (s *Server) authLogout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(auth.SessionCookie); err == nil {
		s.Admin.Logout(r.Context(), c.Value)
	}
	s.Admin.ClearCookie(w, r)
	w.WriteHeader(http.StatusNoContent)
}

// ---- sites (admin) ----

type siteView struct {
	sites.Site
	Card stats.SiteCard `json:"card"`
	Live int            `json:"live"`
}

func (s *Server) listSites(w http.ResponseWriter, r *http.Request) {
	id, ok := s.identify(r)
	if !ok {
		writeError(w, http.StatusUnauthorized, "login_required", "sign in to Umago")
		return
	}
	list, err := s.Sites.List(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	// Team members only see their sites.
	if !id.global && !id.share {
		visible := list[:0]
		for _, st := range list {
			if read, _, err := s.Users.SiteAccess(r.Context(), id.userID, id.role, st.ID); err == nil && read {
				visible = append(visible, st)
			}
		}
		list = visible
	}
	s.freshen(r.Context())
	now := s.Now()
	out := make([]siteView, 0, len(list))
	ids := make([]string, 0, len(list))
	for _, st := range list {
		card, err := s.Stats.Card(r.Context(), st.ID, now)
		if err != nil {
			s.fail(w, err)
			return
		}
		live, _ := s.Stats.LiveVisitors(r.Context(), st.ID, now)
		out = append(out, siteView{Site: st, Card: card, Live: live})
		ids = append(ids, st.ID)
	}
	from, to := stats.AllSitesWindow(now)
	all, err := s.Stats.AllSites(r.Context(), ids, from, to)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"sites": out, "all": all})
}

func (s *Server) createSite(w http.ResponseWriter, r *http.Request) {
	var in sites.Input
	if !readJSON(w, r, &in) {
		return
	}
	// Only global admins may pin a site to a team at creation.
	if in.OwnerTeamID != nil && *in.OwnerTeamID != "" {
		id, ok := s.identify(r)
		if !ok || !id.global || (!id.envAdmin && id.role != users.RoleAdmin) {
			writeError(w, http.StatusForbidden, "forbidden", "admins only")
			return
		}
		if _, err := s.Users.GetTeam(r.Context(), *in.OwnerTeamID); err != nil {
			writeError(w, http.StatusUnprocessableEntity, "invalid", "no such team")
			return
		}
	}
	st, err := s.Sites.Create(r.Context(), in)
	if err != nil {
		s.fail(w, err)
		return
	}
	s.Log.Info("site.created", "id", st.ID, "domain", st.Domain)
	go s.fetchSiteFavicon(st)
	card, err := s.Stats.Card(r.Context(), st.ID, s.Now())
	if err != nil {
		s.fail(w, err)
		return
	}
	live, _ := s.Stats.LiveVisitors(r.Context(), st.ID, s.Now())
	writeJSON(w, http.StatusCreated, siteView{Site: st, Card: card, Live: live})
}

// fetchSiteFavicon runs in the background after create or on request.
func (s *Server) fetchSiteFavicon(st sites.Site) {
	ctx, cancel := bgContext()
	defer cancel()
	data, ctype, err := s.Favicons.ForDomain(ctx, st.Domain)
	if err != nil {
		s.Log.Debug("favicon.not_found", "domain", st.Domain, "error", err.Error())
		_ = s.Sites.SetFavicon(ctx, st.ID, nil, "")
		return
	}
	if err := s.Sites.SetFavicon(ctx, st.ID, data, ctype); err != nil {
		s.Log.Error("favicon.store_failed", "site", st.ID, "error", err.Error())
	}
}

func (s *Server) getSite(w http.ResponseWriter, r *http.Request) {
	st, err := s.Sites.Get(r.Context(), r.PathValue("id"))
	if err != nil {
		s.fail(w, err)
		return
	}
	card, err := s.Stats.Card(r.Context(), st.ID, s.Now())
	if err != nil {
		s.fail(w, err)
		return
	}
	live, _ := s.Stats.LiveVisitors(r.Context(), st.ID, s.Now())
	writeJSON(w, http.StatusOK, siteView{Site: st, Card: card, Live: live})
}

func (s *Server) updateSite(w http.ResponseWriter, r *http.Request) {
	var in sites.Input
	if !readJSON(w, r, &in) {
		return
	}
	// Only global admins may move a site between teams.
	if in.OwnerTeamID != nil {
		id, ok := s.identify(r)
		if !ok || !id.global || (!id.envAdmin && id.role != users.RoleAdmin) {
			writeError(w, http.StatusForbidden, "forbidden", "admins only")
			return
		}
		if *in.OwnerTeamID != "" {
			if _, err := s.Users.GetTeam(r.Context(), *in.OwnerTeamID); err != nil {
				writeError(w, http.StatusUnprocessableEntity, "invalid", "no such team")
				return
			}
		}
	}
	st, err := s.Sites.Update(r.Context(), r.PathValue("id"), in)
	if err != nil {
		s.fail(w, err)
		return
	}
	if in.Domain != nil {
		go s.fetchSiteFavicon(st)
	}
	card, err := s.Stats.Card(r.Context(), st.ID, s.Now())
	if err != nil {
		s.fail(w, err)
		return
	}
	live, _ := s.Stats.LiveVisitors(r.Context(), st.ID, s.Now())
	writeJSON(w, http.StatusOK, siteView{Site: st, Card: card, Live: live})
}

func (s *Server) deleteSite(w http.ResponseWriter, r *http.Request) {
	if !s.requireSiteAdmin(w, r) {
		return
	}
	id := r.PathValue("id")
	if err := s.Sites.Delete(r.Context(), id); err != nil {
		s.fail(w, err)
		return
	}
	if s.Notifications != nil {
		s.Notifications.Invalidate(id)
	}
	s.Log.Info("site.deleted", "id", id)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) reorderSites(w http.ResponseWriter, r *http.Request) {
	var in struct {
		IDs []string `json:"ids"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	if err := s.Sites.Reorder(r.Context(), in.IDs); err != nil {
		s.fail(w, err)
		return
	}
	s.listSites(w, r)
}

// siteRange resolves the range for a site request: the query parameter when
// given, else the range saved on the site, else the server default. It lets
// the dashboard open on a site's own default without a second round trip.
func siteRange(param string, st sites.Site) string {
	if param != "" {
		return param
	}
	if st.DefaultRange != "" {
		return st.DefaultRange
	}
	return stats.DefaultRange
}

// rangeLimit parses the range and limit query parameters shared by the
// per-site range views: the range resolves through siteRange and must be a
// supported non-custom range, and limit falls back to defLimit unless the
// client sends one in 1..500. An invalid range is written as a 400 and ok
// is false.
func rangeLimit(w http.ResponseWriter, r *http.Request, st sites.Site, defLimit int) (rng string, limit int, ok bool) {
	q := r.URL.Query()
	rng = siteRange(q.Get("range"), st)
	if !stats.ValidRange(rng) || rng == "custom" {
		writeError(w, http.StatusBadRequest, "invalid", "range must be one of "+strings.Join(stats.Ranges, ", "))
		return "", 0, false
	}
	limit = defLimit
	if v, err := strconv.Atoi(q.Get("limit")); err == nil && v > 0 && v <= 500 {
		limit = v
	}
	return rng, limit, true
}

func (s *Server) siteLive(w http.ResponseWriter, r *http.Request) {
	st, err := s.Sites.Get(r.Context(), r.PathValue("id"))
	if err != nil {
		s.fail(w, err)
		return
	}
	live, err := s.Stats.LiveSnapshot(r.Context(), st.ID, s.Now())
	if err != nil {
		s.fail(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, live)
}

func (s *Server) refreshFavicon(w http.ResponseWriter, r *http.Request) {
	st, err := s.Sites.Get(r.Context(), r.PathValue("id"))
	if err != nil {
		s.fail(w, err)
		return
	}
	s.fetchSiteFavicon(st)
	st, _ = s.Sites.Get(r.Context(), st.ID)
	card, err := s.Stats.Card(r.Context(), st.ID, s.Now())
	if err != nil {
		s.fail(w, err)
		return
	}
	live, _ := s.Stats.LiveVisitors(r.Context(), st.ID, s.Now())
	writeJSON(w, http.StatusOK, siteView{Site: st, Card: card, Live: live})
}

func (s *Server) siteFavicon(w http.ResponseWriter, r *http.Request) {
	data, ctype, err := s.Sites.Favicon(r.Context(), r.PathValue("id"))
	if err != nil {
		s.fail(w, err)
		return
	}
	serveIcon(w, r, data, ctype)
}

func (s *Server) refFavicon(w http.ResponseWriter, r *http.Request) {
	data, ctype, err := s.Favicons.Cached(r.Context(), r.URL.Query().Get("host"))
	if err != nil {
		w.Header().Set("Cache-Control", "private, max-age=3600")
		w.WriteHeader(http.StatusNotFound)
		return
	}
	serveIcon(w, r, data, ctype)
}

func serveIcon(w http.ResponseWriter, r *http.Request, data []byte, ctype string) {
	if len(data) == 0 {
		w.Header().Set("Cache-Control", "private, max-age=3600")
		w.WriteHeader(http.StatusNotFound)
		return
	}
	sum := sha256.Sum256(data)
	etag := `"` + hex.EncodeToString(sum[:8]) + `"`
	w.Header().Set("ETag", etag)
	w.Header().Set("Cache-Control", "private, max-age=604800")
	if r.Header.Get("If-None-Match") == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	if ctype == "" {
		ctype = "application/octet-stream"
	}
	w.Header().Set("Content-Type", ctype)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	_, _ = w.Write(data)
}

// ---- settings, tokens, theme ----

func (s *Server) theme(w http.ResponseWriter, r *http.Request) {
	g, err := s.Settings.General(r.Context(), s.RetentionDays, s.RetentionFromEnv)
	if err != nil {
		s.fail(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-cache")
	// first_weekday is the system-wide default (0 = Sunday); signed-in
	// users with their own preference get the effective value via /auth/me.
	writeJSON(w, http.StatusOK, map[string]any{"accent": g.Accent, "title": g.Title, "script_name": s.scriptNames()[0], "first_weekday": g.FirstWeekday})
}

// getSettings/updateSettings are the system settings: global admins only
// (requireAdmin still lets global API keys read them). The public theme
// endpoint above keeps serving accent/title to signed-out visitors.
func (s *Server) getSettings(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	g, err := s.Settings.General(r.Context(), s.RetentionDays, s.RetentionFromEnv)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, g)
}

func (s *Server) updateSettings(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	var p settings.Patch
	if !readJSON(w, r, &p) {
		return
	}
	g, err := s.Settings.Apply(r.Context(), p, s.RetentionDays, s.RetentionFromEnv)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, g)
}

// listTokens serves My profile by default: a signed-in user sees only the
// tokens they minted. ?all=1 (admins only) is the system-settings overview.
// Credentials with no user row (env admin, API keys) have no "own" tokens,
// so they get the full list, matching requireAdmin's GET semantics.
func (s *Server) listTokens(w http.ResponseWriter, r *http.Request) {
	id, ok := s.identify(r)
	if !ok {
		writeError(w, http.StatusUnauthorized, "login_required", "sign in to Umago")
		return
	}
	if id.mcpToken {
		writeError(w, http.StatusForbidden, "forbidden", "an MCP token cannot list tokens")
		return
	}
	all := r.URL.Query().Get("all") == "1"
	if all && !id.isAdmin {
		writeError(w, http.StatusForbidden, "forbidden", "admins only")
		return
	}
	var list []tokens.Token
	var err error
	switch {
	case all || id.userID == "":
		if !id.isAdmin && !id.global {
			writeError(w, http.StatusForbidden, "forbidden", "admins only")
			return
		}
		list, err = s.Tokens.List(r.Context())
	default:
		list, err = s.Tokens.ListForUser(r.Context(), id.userID)
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"tokens": list, "env_token_set": s.MCPToken != ""})
}

// createToken mints a token for the caller's own account (My profile).
// Admins acting without a user row (env login, admin API keys) mint
// ownerless tokens, which stay visible in the system overview.
func (s *Server) createToken(w http.ResponseWriter, r *http.Request) {
	id, ok := s.identify(r)
	if !ok {
		writeError(w, http.StatusUnauthorized, "login_required", "sign in to Umago")
		return
	}
	if id.mcpToken || (id.userID == "" && !id.isAdmin) {
		writeError(w, http.StatusForbidden, "forbidden", "sign in as a user (or admin) to mint a token")
		return
	}
	var in struct {
		Name string `json:"name"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	t, raw, err := s.Tokens.Create(r.Context(), id.userID, in.Name)
	if err != nil {
		s.fail(w, err)
		return
	}
	s.Log.Info("token.created", "id", t.ID, "name", t.Name, "user_id", id.userID)
	writeJSON(w, http.StatusCreated, map[string]any{"token": t, "secret": raw})
}

func (s *Server) deleteToken(w http.ResponseWriter, r *http.Request) {
	id, ok := s.identify(r)
	if !ok {
		writeError(w, http.StatusUnauthorized, "login_required", "sign in to Umago")
		return
	}
	var err error
	switch {
	case id.mcpToken:
		writeError(w, http.StatusForbidden, "forbidden", "an MCP token cannot revoke tokens")
		return
	case id.isAdmin:
		err = s.Tokens.Delete(r.Context(), r.PathValue("tid"))
	case id.userID != "":
		err = s.Tokens.DeleteForUser(r.Context(), r.PathValue("tid"), id.userID)
	default:
		writeError(w, http.StatusForbidden, "forbidden", "admins only")
		return
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ---- status & export ----

func (s *Server) status(w http.ResponseWriter, r *http.Request) {
	var sitesN, eventsN, dailyN int
	_ = s.DB.QueryRowContext(r.Context(), `SELECT COUNT(*) FROM sites`).Scan(&sitesN)
	_ = s.DB.QueryRowContext(r.Context(), `SELECT COUNT(*) FROM events`).Scan(&eventsN)
	_ = s.DB.QueryRowContext(r.Context(), `SELECT COUNT(*) FROM daily_stats`).Scan(&dailyN)
	var geoipBytes int64
	_ = s.DB.QueryRowContext(r.Context(), `SELECT COALESCE(size_bytes, 0) FROM geoip WHERE id = 'geoip'`).Scan(&geoipBytes)
	var dbBytes int64
	if s.DatabasePath != "" {
		if fi, err := os.Stat(s.DatabasePath); err == nil {
			dbBytes = fi.Size()
		}
	}
	uptime := int64(0)
	if !s.StartedAt.IsZero() {
		uptime = int64(time.Since(s.StartedAt).Seconds())
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"version": Version, "sites": sitesN, "raw_events": eventsN, "daily_rows": dailyN, "db_bytes": dbBytes, "geoip_bytes": geoipBytes, "uptime_seconds": uptime,
		"written": s.Writer.Written.Load(), "dropped": s.Writer.Dropped(), "admin_auth": s.Admin.Enabled(), "env_token_set": s.MCPToken != "",
	})
}

type exportDayRow struct {
	SiteID    string `json:"site_id"`
	Day       string `json:"day"`
	Dim       string `json:"dim"`
	Key       string `json:"key"`
	Pageviews int    `json:"pageviews"`
	Visitors  int    `json:"visitors"`
}

// streamDailyExport writes daily rollups ordered by site, day, dim and
// key as a JSON array, row by row, so an export never materialises the
// whole rollup table in memory. An empty siteID means every site (the
// global export). A mid-stream database error leaves a truncated
// document; it is logged loudly rather than hidden.
func (s *Server) streamDailyExport(w http.ResponseWriter, ctx context.Context, siteID string) {
	q := `SELECT site_id, day, dim, key, pageviews, visitors FROM daily_stats`
	var args []any
	if siteID != "" {
		q += ` WHERE site_id = ?`
		args = append(args, siteID)
	}
	q += ` ORDER BY site_id, day, dim, key`
	rows, err := s.DB.QueryContext(ctx, q, args...)
	if err != nil {
		s.Log.Error("export.daily_failed", "error", err.Error())
		_, _ = w.Write([]byte("]}"))
		return
	}
	defer rows.Close()
	first := true
	for rows.Next() {
		var d exportDayRow
		if err := rows.Scan(&d.SiteID, &d.Day, &d.Dim, &d.Key, &d.Pageviews, &d.Visitors); err != nil {
			s.Log.Error("export.daily_failed", "error", err.Error())
			break
		}
		b, err := json.Marshal(d)
		if err != nil {
			s.Log.Error("export.daily_failed", "error", err.Error())
			break
		}
		if !first {
			_, _ = w.Write([]byte(","))
		}
		first = false
		_, _ = w.Write(b)
	}
	if err := rows.Err(); err != nil {
		s.Log.Error("export.daily_failed", "error", err.Error())
	}
	_, _ = w.Write([]byte("]}"))
}

// writeExport streams one export document: sites JSON marshals small,
// daily rows stream via streamDailyExport.
func (s *Server) writeExport(w http.ResponseWriter, r *http.Request, fileSlug, siteKey string, siteValue any, siteID string) {
	sitesJSON, err := json.Marshal(siteValue)
	if err != nil {
		s.fail(w, err)
		return
	}
	now := s.Now().UTC()
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="`+exportFileName(fileSlug, now)+`"`)
	w.WriteHeader(http.StatusOK)
	head, _ := json.Marshal(map[string]any{"version": Version, "exported_at": now.Format(time.RFC3339)})
	_, _ = w.Write(head[:len(head)-1]) // drop the closing brace; fields follow
	_, _ = fmt.Fprintf(w, ",%q:%s,\"daily_stats\":[", siteKey, sitesJSON)
	s.streamDailyExport(w, r.Context(), siteID)
}

// exportFileName builds the download name for an export. slug is the site
// domain for a per-site export, empty for the global one.
func exportFileName(slug string, now time.Time) string {
	var b strings.Builder
	for _, c := range slug {
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '.', c == '-':
			b.WriteRune(c)
		default:
			b.WriteRune('-')
		}
	}
	name := "umago-export"
	if s := b.String(); s != "" {
		name += "-" + s
	}
	return name + "-" + now.Format("20060102") + ".json"
}

func (s *Server) export(w http.ResponseWriter, r *http.Request) {
	// The global export spans every site, so team/site scoping cannot
	// apply: it is a global-admin operation like the settings surface
	// (a team-scoped viewer or MCP token must not dump all tenants).
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	list, err := s.Sites.List(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	s.writeExport(w, r, "", "sites", list, "")
}

// exportSite downloads one site and its daily rollups. adminAuth has already
// enforced per-site access for {id}; a public share link must never be able
// to pull the bulk file, so it is refused here.
func (s *Server) exportSite(w http.ResponseWriter, r *http.Request) {
	if id, ok := s.identify(r); ok && id.share {
		writeError(w, http.StatusForbidden, "forbidden", "share links cannot export data")
		return
	}
	st, err := s.Sites.Get(r.Context(), r.PathValue("id"))
	if err != nil {
		s.fail(w, err)
		return
	}
	s.writeExport(w, r, st.Domain, "site", st, st.ID)
}

// rollupNow flushes the queue and rebuilds today's and yesterday's rollups
// so the dashboard reflects the last few minutes immediately.
func (s *Server) rollupNow(w http.ResponseWriter, r *http.Request) {
	if err := s.Writer.Flush(); err != nil {
		s.fail(w, err)
		return
	}
	if !s.isLeader() {
		// Follower: its events are durable now; the leader rebuilds
		// rollups on its minute tick. Running a duplicate rebuild here
		// would only contend with the leader's.
		w.WriteHeader(http.StatusNoContent)
		return
	}
	s.rollMu.Lock()
	defer s.rollMu.Unlock()
	if err := rollup.Run(r.Context(), s.DB, s.Log, s.Now()); err != nil {
		s.fail(w, err)
		return
	}
	s.checkNotifications(r.Context())
	w.WriteHeader(http.StatusNoContent)
}

// ---- helpers ----

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

type apiError struct {
	Error   string `json:"error"`
	Message string `json:"message"`
}

func writeError(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, apiError{Error: code, Message: msg})
}

func readJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	b, err := io.ReadAll(r.Body)
	if err != nil {
		writeError(w, http.StatusRequestEntityTooLarge, "too_large", "request body must be 1 MB or smaller")
		return false
	}
	if len(strings.TrimSpace(string(b))) == 0 {
		writeError(w, http.StatusBadRequest, "invalid_json", "request body must be a JSON object")
		return false
	}
	if err := json.Unmarshal(b, v); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "request body is not valid JSON: "+err.Error())
		return false
	}
	return true
}

// readJSONOptional accepts an empty body as a zero value, so older clients
// can keep minting a plain share link without sending JSON.
func readJSONOptional(w http.ResponseWriter, r *http.Request, v any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	b, err := io.ReadAll(r.Body)
	if err != nil {
		writeError(w, http.StatusRequestEntityTooLarge, "too_large", "request body must be 1 MB or smaller")
		return false
	}
	if len(strings.TrimSpace(string(b))) == 0 {
		return true
	}
	if err := json.Unmarshal(b, v); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "request body is not valid JSON: "+err.Error())
		return false
	}
	return true
}

func (s *Server) fail(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, sites.ErrNotFound), errors.Is(err, tokens.ErrNotFound), errors.Is(err, searchconsole.ErrNotConnected), errors.Is(err, polar.ErrNotConnected), errors.Is(err, links.ErrNotFound), errors.Is(err, funnels.ErrNotFound), errors.Is(err, annotations.ErrNotFound), errors.Is(err, users.ErrNotFound), errors.Is(err, notifications.ErrNotFound), errors.Is(err, segments.ErrNotFound), errors.Is(err, goals.ErrNotFound), errors.Is(err, passkeys.ErrNotFound), errors.Is(err, people.ErrNotFound):
		writeError(w, http.StatusNotFound, "not_found", err.Error())
	case errors.Is(err, polar.ErrInvalid):
		writeError(w, http.StatusUnprocessableEntity, "invalid", err.Error())
	case strings.HasPrefix(err.Error(), "polar returned"):
		writeError(w, http.StatusBadGateway, "polar", err.Error())
	case errors.Is(err, searchconsole.ErrReconnect):
		writeError(w, http.StatusConflict, "reconnect", err.Error())
	case strings.HasPrefix(err.Error(), "google returned"):
		writeError(w, http.StatusBadGateway, "google", err.Error())
	case errors.Is(err, segments.ErrForbidden):
		writeError(w, http.StatusForbidden, "forbidden", err.Error())
	case errors.Is(err, sites.ErrInvalid), errors.Is(err, tokens.ErrInvalid), errors.Is(err, settings.ErrInvalid), errors.Is(err, links.ErrInvalid), errors.Is(err, funnels.ErrInvalid), errors.Is(err, annotations.ErrInvalid), errors.Is(err, segments.ErrInvalid), errors.Is(err, users.ErrInvalid), errors.Is(err, mail.ErrInvalid), errors.Is(err, notifications.ErrInvalid), errors.Is(err, goals.ErrInvalid), errors.Is(err, passkeys.ErrInvalid), errors.Is(err, passkeys.ErrExpired):
		writeError(w, http.StatusUnprocessableEntity, "invalid", err.Error())
	default:
		s.Log.Error("http.error", "error", err.Error())
		writeError(w, http.StatusInternalServerError, "internal", "something went wrong")
	}
}

func (s *Server) health(w http.ResponseWriter, r *http.Request) {
	if err := s.DB.PingContext(r.Context()); err != nil {
		// Generic only: raw driver errors can carry DSN/host details,
		// and this legacy probe is unauthenticated (detail lives in
		// /readyz checks and the server log).
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"status": "degraded", "database": "unavailable"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "version": Version, "queued_drops": strconv.FormatInt(s.Writer.Dropped(), 10)})
}
