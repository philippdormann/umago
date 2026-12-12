// Command umago runs the Umago analytics server.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/philippdormann/umago/server/internal/annotations"
	"github.com/philippdormann/umago/server/internal/anomalies"
	"github.com/philippdormann/umago/server/internal/api"
	"github.com/philippdormann/umago/server/internal/auth"
	"github.com/philippdormann/umago/server/internal/config"
	"github.com/philippdormann/umago/server/internal/database"
	"github.com/philippdormann/umago/server/internal/events"
	"github.com/philippdormann/umago/server/internal/favicons"
	"github.com/philippdormann/umago/server/internal/funnels"
	"github.com/philippdormann/umago/server/internal/geoip"
	"github.com/philippdormann/umago/server/internal/goals"
	"github.com/philippdormann/umago/server/internal/ids"
	"github.com/philippdormann/umago/server/internal/imports"
	"github.com/philippdormann/umago/server/internal/journeys"
	"github.com/philippdormann/umago/server/internal/leader"
	"github.com/philippdormann/umago/server/internal/links"
	"github.com/philippdormann/umago/server/internal/mail"
	"github.com/philippdormann/umago/server/internal/notifications"
	"github.com/philippdormann/umago/server/internal/oidc"
	"github.com/philippdormann/umago/server/internal/passkeys"
	"github.com/philippdormann/umago/server/internal/people"
	"github.com/philippdormann/umago/server/internal/polar"
	"github.com/philippdormann/umago/server/internal/rollup"
	"github.com/philippdormann/umago/server/internal/searchconsole"
	"github.com/philippdormann/umago/server/internal/secret"
	"github.com/philippdormann/umago/server/internal/segments"
	"github.com/philippdormann/umago/server/internal/settings"
	"github.com/philippdormann/umago/server/internal/sites"
	"github.com/philippdormann/umago/server/internal/stats"
	"github.com/philippdormann/umago/server/internal/tokens"
	"github.com/philippdormann/umago/server/internal/users"
	"github.com/philippdormann/umago/server/internal/web"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "umago:", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	log := newLogger(cfg.LogLevel)

	dbName := cfg.DatabasePath
	var db *database.DB
	if cfg.DatabaseURL != "" {
		dbName = "postgres"
		db, err = database.OpenPostgres(cfg.DatabaseURL)
		if err != nil {
			return err
		}
	} else {
		db, err = database.OpenSQLite(cfg.DatabasePath)
		if err != nil {
			return fmt.Errorf("open database %s: %w", cfg.DatabasePath, err)
		}
	}
	defer db.Close()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	admin := auth.NewAdmin(cfg.AdminUser, cfg.AdminPassword, auth.NewSessionStore(db))
	admin.SetSecureCookies(cfg.SecureCookies, cfg.SecureCookiesSet)
	accounts := users.New(db)
	admin.SetUsers(accounts)
	if err := accounts.Bootstrap(ctx, cfg.AdminUser, cfg.AdminPassword); err != nil {
		return fmt.Errorf("bootstrap admin: %w", err)
	}
	if cfg.AdminUser != "" {
		if u, err := accounts.GetByUsername(ctx, cfg.AdminUser); err == nil {
			if h, herr := accounts.PassHash(ctx, u.ID); herr == nil && !users.CheckPassword(h, cfg.AdminPassword) {
				log.Warn("auth.env_admin_password_mismatch", "user", cfg.AdminUser,
					"hint", "UMAGO_ADMIN_PASSWORD no longer matches the stored admin password (rotated in the environment, or changed in the UI after bootstrap); the stored password is the effective one")
			}
		}
	}
	if cfg.MCPToken != "" {
		log.Info("mcp.enabled", "endpoint", "/mcp")
	}
	if admin.Enabled() {
		log.Info("auth.enabled", "user", cfg.AdminUser)
	} else {
		log.Warn("auth.disabled", "hint", "set UMAGO_ADMIN_USER and UMAGO_ADMIN_PASSWORD to protect the dashboard")
	}

	writer := events.NewWriter(db, log)
	siteStore := sites.New(db)
	fetcher := favicons.New(db)

	st := settings.New(db)
	box, err := secret.FromString(cfg.EncryptionKey)
	if err != nil {
		return fmt.Errorf("UMAGO_ENCRYPTION_KEY: %w", err)
	}
	accounts.SetBox(box)
	if box != nil {
		if err := accounts.SealAllTOTPSecrets(ctx); err != nil {
			return fmt.Errorf("encrypt stored TOTP secrets: %w", err)
		}
	}
	notificationStore := notifications.New(db, box)
	notificationStore.AllowPrivateTargets = cfg.NotificationsAllowPrivateTargets
	notificationStore.RequireEncryption = true
	notifier := notifications.NewDispatcher(notificationStore, log)
	detector := anomalies.New(db)
	notifier.Detector = detector
	annotationStore := annotations.New(db)
	notifier.Annotate = func(actx context.Context, siteID string, at time.Time, text, color string) {
		if len(text) > 500 {
			text = text[:500]
		}
		if _, err := annotationStore.Create(actx, siteID, annotations.CreateInput{
			Ts: ids.Format(at), Text: text, Color: color,
		}); err != nil {
			log.Warn("anomaly.annotation_failed", "site", siteID, "error", err.Error())
		}
	}
	googleStore := searchconsole.NewStore(db, box)
	googleStore.RequireEncryption = true
	if box != nil {
		if err := googleStore.SealAll(ctx); err != nil {
			return fmt.Errorf("encrypt stored google tokens: %w", err)
		}
	}
	google := searchconsole.NewService(googleStore, searchconsole.NewClient(cfg.GoogleClientID, cfg.GoogleClientSecret), log)
	if google.Configured() {
		log.Info("google.enabled", "callback", "/api/v1/google/callback")
		if box == nil {
			log.Warn("google.tokens_unencrypted", "hint", "set UMAGO_ENCRYPTION_KEY to encrypt stored OAuth tokens at rest")
		}
	}
	polarStore := polar.NewStore(db, box)
	polarStore.RequireEncryption = true
	if box != nil {
		if err := polarStore.SealAll(ctx); err != nil {
			return fmt.Errorf("encrypt stored polar credentials: %w", err)
		}
	}
	polarSvc := polar.NewService(polarStore, polar.NewClient(), log)
	polarSvc.Domain = func(ctx context.Context, id string) string {
		st, err := siteStore.Get(ctx, id)
		if err != nil {
			return ""
		}
		return st.Domain
	}
	reportLoc, err := time.LoadLocation(cfg.ReportTimezone)
	if err != nil {
		return fmt.Errorf("UMAGO_REPORT_TIMEZONE: %w", err)
	}
	var mailSender mail.Sender
	if cfg.SMTPHost != "" && cfg.SMTPFrom != "" {
		mailSender = &mail.SMTP{Config: mail.Config{
			Host: cfg.SMTPHost, Port: cfg.SMTPPort, User: cfg.SMTPUser,
			Password: cfg.SMTPPassword, From: cfg.SMTPFrom, TLSMode: cfg.SMTPTLS,
		}}
		log.Info("mail.enabled", "host", cfg.SMTPHost, "tls", cfg.SMTPTLS)
	}
	mailStore := mail.New(db, mail.Config{Host: cfg.SMTPHost, From: cfg.SMTPFrom, Location: reportLoc, Log: log}, mailSender)

	geoStore := geoip.New(db, log)
	geoStore.Box = box

	// Leader election: one replica (Postgres by default) runs rollups,
	// pruning, mail and provider syncs; all replicas ingest and serve.
	var lease *leader.Lease
	if cfg.LeaderElection {
		lease = leader.New(db, cfg.InstanceID)
		go lease.Run(ctx)
		log.Info("leader.election_enabled", "instance", lease.Holder(), "database", dbName)
	}
	instanceID := cfg.InstanceID
	if lease != nil {
		instanceID = lease.Holder()
	}

	// Passkeys: build now when the RP id is resolvable (explicit config
	// or a BaseURL); otherwise the API builds a per-request store from
	// the request host.
	var pkStore *passkeys.Store
	{
		rpID := cfg.WebAuthnRPID
		origins := cfg.WebAuthnOrigins
		if cfg.BaseURL != "" {
			if len(origins) == 0 {
				origins = []string{cfg.BaseURL}
			}
			if rpID == "" {
				rpID = baseURLHost(cfg.BaseURL)
			}
		}
		if rpID != "" {
			if pk, err := passkeys.New(db, rpID, cfg.WebAuthnRPName, origins); err == nil {
				pkStore = pk
			} else {
				log.Warn("webauthn.unavailable", "error", err.Error())
			}
		}
	}
	// OIDC client: build now when the redirect URI is resolvable.
	var oidcClient *oidc.Client
	{
		redirect := cfg.OIDCRedirectURL
		if redirect == "" && cfg.BaseURL != "" {
			redirect = cfg.BaseURL + "/api/v1/auth/oidc/callback"
		}
		if cfg.OIDCIssuer != "" && redirect != "" {
			c := oidc.New(oidc.Config{
				Issuer: cfg.OIDCIssuer, ClientID: cfg.OIDCClientID, ClientSecret: cfg.OIDCClientSecret,
				RedirectURL: redirect, Scopes: cfg.OIDCScope, GroupClaim: cfg.OIDCGroupClaim,
			})
			if c.Enabled() {
				oidcClient = c
				log.Info("oidc.enabled", "issuer", cfg.OIDCIssuer)
			}
		}
	}

	srv := &api.Server{
		DB: db, Log: log, Sites: siteStore, Settings: st, Writer: writer, Stats: stats.New(db), Mail: mailStore,
		Favicons: fetcher, Admin: admin, Web: web.Handler(), TrustProxy: cfg.TrustProxy, MCPToken: cfg.MCPToken,
		Tokens: tokens.New(db), Links: links.New(db), Funnels: funnels.New(db), Journeys: journeys.New(db), Segments: segments.New(db),
		GeoIP: geoStore, Annotations: annotationStore,
		Users: accounts, Keys: users.NewKeyStore(db), RetentionDays: cfg.RetentionDays, RetentionFromEnv: cfg.RetentionDaysSet, StartedAt: time.Now(), DatabasePath: cfg.DatabasePath, Google: google, Polar: polarSvc,
		Notifications: notifier,
		ScriptNames:   cfg.ScriptNames,
		PropsOptions:  propsOptions(cfg),
		Leader:        lease, InstanceID: instanceID, MetricsToken: cfg.MetricsToken,
		Goals: goals.New(db), Anomalies: detector, People: people.New(db),
		Passkeys: pkStore, WebAuthnRPID: cfg.WebAuthnRPID, WebAuthnRPName: cfg.WebAuthnRPName, WebAuthnOrigins: cfg.WebAuthnOrigins,
		BaseURL: cfg.BaseURL,
		OIDC:    oidcClient, OIDCIssuer: cfg.OIDCIssuer, OIDCClientID: cfg.OIDCClientID, OIDCClientSecret: cfg.OIDCClientSecret,
		OIDCRedirectURL: cfg.OIDCRedirectURL, OIDCScope: cfg.OIDCScope, OIDCAutoCreate: cfg.OIDCAutoCreate,
		OIDCDefaultRole: cfg.OIDCDefaultRole, OIDCGroupClaim: cfg.OIDCGroupClaim,
		OIDCAdminGroups: cfg.OIDCAdminGroups, OIDCMemberGroups: cfg.OIDCMemberGroups, OIDCSyncTeams: cfg.OIDCSyncTeams,
		RequireEncryption: true, EncryptionAvailable: box != nil,
	}
	// Enrichment (user-agent parsing, bot dropping, GeoIP) runs in the
	// writer's flush loop, off the ingest path. It must be hooked up before
	// writer.Start below, which reads Enrich without synchronization.
	writer.Enrich = srv.EnrichBatch
	importsSvc := imports.New(db, st, log)
	importsSvc.PropsOptions = srv.PropsOptions
	srv.Imports = importsSvc

	srv.GeoIP.FilePath = cfg.GeoIPPath
	srv.GeoIP.Mode, srv.GeoIP.ModeSet = cfg.GeoIPMode, cfg.GeoIPModeSet
	srv.GeoIP.Source, srv.GeoIP.SourceSet = cfg.GeoIPSource, cfg.GeoIPSourceSet
	srv.GeoIP.EnvKey = cfg.MaxMindKey
	srv.GeoIP.EnsureLoaded(context.Background())

	writer.Start(ctx)
	notifier.Start(ctx)

	go maintenance(ctx, log, db, siteStore, st, fetcher, cfg, mailStore, notifier, lease)
	go searchConsoleSync(ctx, google, lease)
	go polarSync(ctx, polarSvc, lease)

	httpServer := &http.Server{
		Addr:              net.JoinHostPort("", strconv.Itoa(cfg.Port)),
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
	errCh := make(chan error, 1)
	go func() { errCh <- httpServer.ListenAndServe() }()
	log.Info("server.started", "port", cfg.Port, "database", dbName, "version", api.Version)

	select {
	case err := <-errCh:
		if !errors.Is(err, http.ErrServerClosed) {
			return err
		}
	case <-ctx.Done():
	}
	log.Info("server.stopping")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = httpServer.Shutdown(shutdownCtx)
	stop()
	writer.Wait()
	// Final rollup so nothing written in the last minutes is lost to the
	// UI. Followers skip it: the leader rebuilds from the shared store.
	if lease == nil || lease.IsLeader() {
		_ = rollup.Run(context.Background(), db, log, time.Now())
	}
	notifier.Wait()
	return nil
}

// maintenance rolls up every minute, prunes raw events hourly and refreshes
// site favicons weekly.
func maintenance(ctx context.Context, log *slog.Logger, db *sqlDB, siteStore *sites.Store, st *settings.Store, fetcher *favicons.Fetcher, cfg config.Config, mailStore *mail.Store, notifier *notifications.Dispatcher, lease *leader.Lease) {
	isLeader := func() bool { return lease == nil || lease.IsLeader() }
	roll := func() {
		if !isLeader() {
			return
		}
		if err := rollup.Run(ctx, db, log, time.Now()); err != nil && ctx.Err() == nil {
			log.Error("rollup.failed", "error", err.Error())
		}
		// Traffic and anomaly rules read rollups, so they are checked
		// only after a rebuild and never on the ingest path.
		if err := notifier.CheckRollups(ctx, time.Now()); err != nil && ctx.Err() == nil {
			log.Warn("notification.rollup_check_failed", "error", err.Error())
		}
		if err := notifier.CheckAnomalies(ctx, time.Now()); err != nil && ctx.Err() == nil {
			log.Warn("notification.anomaly_check_failed", "error", err.Error())
		}
	}
	prune := func() {
		if !isLeader() {
			return
		}
		days, rollupDays := cfg.RetentionDays, settings.DefaultRollupRetentionDays
		if g, err := st.General(ctx, cfg.RetentionDays, cfg.RetentionDaysSet); err == nil {
			days, rollupDays = g.RetentionDays, g.RollupRetentionDays
		}
		n, err := events.Prune(ctx, db, days, time.Now())
		if err != nil && ctx.Err() == nil {
			log.Error("prune.failed", "error", err.Error())
		} else if n > 0 {
			log.Info("prune.completed", "deleted", n)
		}
		if n, err := rollup.Prune(ctx, db, rollupDays, time.Now()); err != nil && ctx.Err() == nil {
			log.Error("rollup.prune.failed", "error", err.Error())
		} else if n > 0 {
			log.Info("rollup.pruned", "deleted", n)
		}
		_ = auth.NewSessionStore(db).Prune(ctx, time.Now())
		if n, err := fetcher.Prune(ctx); err != nil {
			if ctx.Err() == nil {
				log.Error("favicon.prune_failed", "error", err.Error())
			}
		} else if n > 0 {
			log.Info("favicon.prune_completed", "deleted", n)
		}
		stale, err := siteStore.StaleFavicons(ctx, ids.Format(time.Now().AddDate(0, 0, -7)))
		if err != nil {
			return
		}
		for _, st := range stale {
			fctx, cancel := context.WithTimeout(ctx, 15*time.Second)
			data, ctype, err := fetcher.ForDomain(fctx, st.Domain)
			cancel()
			if err != nil {
				_ = siteStore.SetFavicon(ctx, st.ID, nil, "")
				continue
			}
			_ = siteStore.SetFavicon(ctx, st.ID, data, ctype)
		}
	}
	roll()
	prune()
	if isLeader() {
		mailTick(ctx, log, mailStore)
	}
	rt := time.NewTicker(time.Minute)
	pt := time.NewTicker(time.Hour)
	defer rt.Stop()
	defer pt.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-rt.C:
			roll()
			if isLeader() {
				mailTick(ctx, log, mailStore)
			}
		case <-pt.C:
			prune()
		}
	}
}

// mailTick sends the reports due at this minute. Only sites with a saved
// schedule and data in the finished period produce mail.
func mailTick(ctx context.Context, log *slog.Logger, svc *mail.Store) {
	res, err := svc.RunOnce(ctx, time.Now())
	if err != nil {
		if ctx.Err() == nil {
			log.Error("mail.reports_failed", "error", err.Error())
		}
		return
	}
	if res.Sent > 0 {
		log.Info("mail.reports_sent", "sent", res.Sent, "skipped", res.Skipped, "failed", res.Failed)
	}
}

type sqlDB = database.DB

// polarSync reconciles orders for every connected site once a day, so
// refunds and missed webhooks are picked up.
func polarSync(ctx context.Context, svc *polar.Service, lease *leader.Lease) {
	t := time.NewTicker(time.Hour)
	defer t.Stop()
	sync := func() {
		if lease == nil || lease.IsLeader() {
			svc.SyncStale(ctx, 20*time.Hour)
		}
	}
	sync()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			sync()
		}
	}
}

// searchConsoleSync pulls search terms for every connected site once a day.
// Google's data trails by a few days, so the cadence is checked hourly but
// each site is refreshed only when its last pull is over 20 hours old.
func searchConsoleSync(ctx context.Context, google *searchconsole.Service, lease *leader.Lease) {
	if !google.Configured() {
		return
	}
	t := time.NewTicker(time.Hour)
	defer t.Stop()
	sync := func() {
		if lease == nil || lease.IsLeader() {
			google.SyncStale(ctx, 20*time.Hour)
		}
	}
	sync()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			sync()
		}
	}
}

func baseURLHost(base string) string {
	u := base
	u = strings.TrimPrefix(u, "https://")
	u = strings.TrimPrefix(u, "http://")
	if i := strings.Index(u, "/"); i >= 0 {
		u = u[:i]
	}
	if i := strings.LastIndex(u, ":"); i > 0 {
		u = u[:i]
	}
	return u
}

// propsOptions carries the operator's configured props limits into the
// ingest and import paths. Zero values keep the events package defaults
// (see events.PropsOptions).
func propsOptions(cfg config.Config) events.PropsOptions {
	return events.PropsOptions{MaxBytes: cfg.PropsMaxBytes, AllowedKeys: cfg.PropsAllowedKeys}
}

func newLogger(level string) *slog.Logger {
	var l slog.Level
	switch level {
	case "debug":
		l = slog.LevelDebug
	case "warn":
		l = slog.LevelWarn
	case "error":
		l = slog.LevelError
	default:
		l = slog.LevelInfo
	}
	return slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: l}))
}
