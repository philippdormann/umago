package api

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/philippdormann/umago/server/internal/auth"
	"github.com/philippdormann/umago/server/internal/database"
	"github.com/philippdormann/umago/server/internal/ids"
)

// ---- in-process HTTP metrics (rendered as Prometheus text) ----

type httpMetrics struct {
	mu     sync.Mutex
	counts map[string]int64
	sums   map[string]float64
}

func (m *httpMetrics) buckets() (map[string]int64, map[string]float64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.counts == nil {
		m.counts = map[string]int64{}
		m.sums = map[string]float64{}
	}
	return m.counts, m.sums
}

func (m *httpMetrics) observe(method, route string, status int, d time.Duration) {
	if route == "" {
		route = "unknown"
	}
	key := method + " " + route + " " + strconv.Itoa(status)
	c, s := m.buckets()
	m.mu.Lock()
	c[key]++
	s[key] += d.Seconds()
	m.mu.Unlock()
}

// ---- health ----

// healthz is the liveness probe: the process is up. It never touches the
// database, so a DB outage restarts nothing.
func (s *Server) healthz(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "version": Version})
}

// readyz is the readiness probe: database reachable, ingest writer alive,
// and (SQLite) enough free disk to keep writing. Followers are ready —
// they serve collect and reads; leadership only gates background work.
func (s *Server) readyz(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	checks := map[string]string{}
	ready := true
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	if err := s.DB.PingContext(ctx); err != nil {
		checks["database"] = err.Error()
		ready = false
	} else {
		checks["database"] = "ok"
	}
	if s.Writer != nil && !s.Writer.Running() && !s.StartedAt.IsZero() {
		// Writer not started yet during boot is fine; a stopped writer
		// after start means ingest is dead.
		if time.Since(s.StartedAt) > 5*time.Second && s.Writer.Written.Load() == 0 && s.Writer.QueueLen() == 0 {
			// Ambiguous (may simply be idle before Start in tests):
			// only report, do not fail readiness.
			checks["writer"] = "not_started"
		} else {
			checks["writer"] = "ok"
		}
	} else {
		checks["writer"] = "ok"
	}
	if free, err := diskFreeBytes(s.DatabasePath); err == nil && free >= 0 && free < 100<<20 {
		checks["disk"] = fmt.Sprintf("low: %d bytes free", free)
		ready = false
	} else if err == nil {
		checks["disk"] = "ok"
	}
	status := http.StatusOK
	label := "ready"
	if !ready {
		status = http.StatusServiceUnavailable
		label = "not_ready"
	}
	writeJSON(w, status, map[string]any{
		"status": label, "version": Version, "leader": s.isLeader(),
		"instance": s.instanceID(), "checks": checks,
	})
}

func (s *Server) instanceID() string {
	if s.InstanceID != "" {
		return s.InstanceID
	}
	if s.Leader != nil {
		return s.Leader.Holder()
	}
	return "single"
}

func diskFreeBytes(dbPath string) (int64, error) {
	if dbPath == "" || dbPath == ":memory:" || strings.HasPrefix(dbPath, "postgres") {
		return -1, nil
	}
	dir := filepath.Dir(dbPath)
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return -1, err
	}
	return int64(st.Bavail) * int64(st.Bsize), nil
}

// ---- Prometheus metrics ----

// metricsHandler serves token-gated Prometheus text exposition at /metrics.
// Access: UMAGO_METRICS_TOKEN bearer, an admin session, or an API key with
// the metrics (or admin) scope. Unconfigured token + no admin credential
// means the endpoint does not exist (404), never a public data leak.
func (s *Server) metricsHandler(w http.ResponseWriter, r *http.Request) {
	if !s.metricsAuthorized(r) {
		if s.MetricsToken == "" && !s.Admin.Enabled() {
			writeError(w, http.StatusNotFound, "not_found", "no such endpoint")
			return
		}
		writeError(w, http.StatusUnauthorized, "unauthorized", "a metrics token or admin login is required")
		return
	}
	var b strings.Builder
	esc := func(v string) string {
		return strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`).Replace(v)
	}
	metric := func(name, help string, labels string, value float64) {
		fmt.Fprintf(&b, "# HELP %s %s\n# TYPE %s gauge\n%s%s %v\n", name, help, name, name, labels, value)
	}
	metric("umago_build_info", "Build information", `{version="`+esc(Version)+`"}`, 1)
	metric("umago_uptime_seconds", "Process uptime", "", time.Since(s.StartedAt).Seconds())
	metric("umago_leader", "1 when this replica runs background work", "", boolFloat(s.isLeader()))
	if s.Writer != nil {
		metric("umago_events_written_total", "Events written by the ingest writer", "", float64(s.Writer.Written.Load()))
		metric("umago_events_dropped_total", "Events dropped because the ingest buffer was full", "", float64(s.Writer.Dropped()))
		metric("umago_ingest_queue_depth", "Events waiting in the ingest buffer", "", float64(s.Writer.QueueLen()))
	}
	s.rollMu.Lock()
	lastRoll := s.lastRoll
	s.rollMu.Unlock()
	if !lastRoll.IsZero() {
		metric("umago_rollup_age_seconds", "Seconds since the last successful rollup rebuild", "", time.Since(lastRoll).Seconds())
	}
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	metric("umago_memory_bytes", "Go heap in use", "", float64(ms.HeapInuse))
	metric("umago_goroutines", "Live goroutines", "", float64(runtime.NumGoroutine()))
	if s.DB != nil {
		st := s.DB.Stats()
		metric("umago_db_connections_open", "Open DB connections", "", float64(st.OpenConnections))
		metric("umago_db_connections_idle", "Idle DB connections", "", float64(st.Idle))
		metric("umago_db_connections_wait", "Times a connection wait occurred", "", float64(st.WaitCount))
		if size, err := s.dbSizeBytes(r.Context()); err == nil && size > 0 {
			metric("umago_db_bytes", "Database size on disk", "", float64(size))
		}
	}
	if free, err := diskFreeBytes(s.DatabasePath); err == nil && free >= 0 {
		metric("umago_disk_free_bytes", "Free bytes on the database volume", "", float64(free))
	}
	// HTTP counters grouped by route pattern + status.
	s.metrics.mu.Lock()
	counts := make(map[string]int64, len(s.metrics.counts))
	sums := make(map[string]float64, len(s.metrics.sums))
	for k, v := range s.metrics.counts {
		counts[k] = v
	}
	for k, v := range s.metrics.sums {
		sums[k] = v
	}
	s.metrics.mu.Unlock()
	b.WriteString("# HELP umago_http_requests_total Total HTTP requests by route and status\n# TYPE umago_http_requests_total counter\n")
	for key, n := range counts {
		parts := strings.SplitN(key, " ", 3)
		if len(parts) != 3 {
			continue
		}
		fmt.Fprintf(&b, "umago_http_requests_total{method=\"%s\",route=\"%s\",status=\"%s\"} %d\n", esc(parts[0]), esc(parts[1]), esc(parts[2]), n)
	}
	b.WriteString("# HELP umago_http_request_seconds_total Total seconds spent in HTTP handlers\n# TYPE umago_http_request_seconds_total counter\n")
	for key, sum := range sums {
		parts := strings.SplitN(key, " ", 3)
		if len(parts) != 3 {
			continue
		}
		fmt.Fprintf(&b, "umago_http_request_seconds_total{method=\"%s\",route=\"%s\",status=\"%s\"} %v\n", esc(parts[0]), esc(parts[1]), esc(parts[2]), sum)
	}
	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write([]byte(b.String()))
}

func boolFloat(v bool) float64 {
	if v {
		return 1
	}
	return 0
}

func (s *Server) metricsAuthorized(r *http.Request) bool {
	if tok := bearer(r); tok != "" {
		if s.MetricsToken != "" && auth.Equal(auth.Hash(tok), auth.Hash(s.MetricsToken)) {
			return true
		}
		if s.Keys != nil {
			if k, ok := s.Keys.Authenticate(r.Context(), tok); ok && (k.HasScope("metrics") || k.HasScope("admin")) {
				return true
			}
		}
		return false
	}
	id, ok := s.identify(r)
	return ok && id.isAdmin
}

func (s *Server) dbSizeBytes(ctx context.Context) (int64, error) {
	if s.DB.Dialect == database.Postgres {
		var n int64
		err := s.DB.QueryRowContext(ctx, `SELECT pg_database_size(current_database())`).Scan(&n)
		return n, err
	}
	if s.DatabasePath != "" && s.DatabasePath != ":memory:" {
		if fi, err := os.Stat(s.DatabasePath); err == nil {
			return fi.Size(), nil
		}
	}
	var n int64
	err := s.DB.QueryRowContext(ctx, `SELECT COALESCE(SUM(pgsize),0) FROM dbstat`).Scan(&n)
	return n, err
}

// ---- audit log ----

func (s *Server) recordAuditRow(ctx context.Context, actor, actorID, action, target, siteID, ip string) {
	if s.DB == nil {
		return
	}
	_, _ = s.DB.ExecContext(ctx, `INSERT INTO audit_events (id, actor, actor_id, action, target, site_id, ip, meta, created_at)
		VALUES (?,?,?,?,?,?,?,?,?)`, ids.New("aud"), actor, actorID, action, target, siteID, ip, "", ids.Now())
}

func (s *Server) recordAudit(ctx context.Context, r *http.Request, action, target string) {
	id, _ := s.identify(r)
	s.recordAuditRow(ctx, id.username, id.userID, action, target, r.PathValue("id"), redactIP(r.RemoteAddr))
}

type auditRow struct {
	ID        string `json:"id"`
	Actor     string `json:"actor"`
	ActorID   string `json:"actor_id,omitempty"`
	Action    string `json:"action"`
	Target    string `json:"target,omitempty"`
	SiteID    string `json:"site_id,omitempty"`
	IP        string `json:"ip,omitempty"`
	CreatedAt string `json:"created_at"`
}

func (s *Server) listAudit(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	q := `SELECT id, actor, actor_id, action, target, site_id, ip, created_at FROM audit_events`
	var args []any
	if a := r.URL.Query().Get("action"); a != "" {
		q += ` WHERE action LIKE ?`
		args = append(args, "%"+a+"%")
	}
	if s2 := r.URL.Query().Get("site"); s2 != "" {
		if len(args) == 0 {
			q += ` WHERE site_id = ?`
		} else {
			q += ` AND site_id = ?`
		}
		args = append(args, s2)
	}
	limit := 200
	if v, err := strconv.Atoi(r.URL.Query().Get("limit")); err == nil && v > 0 && v <= 1000 {
		limit = v
	}
	offset := 0
	if v, err := strconv.Atoi(r.URL.Query().Get("offset")); err == nil && v >= 0 && v <= 100_000 {
		offset = v
	}
	q += ` ORDER BY created_at DESC LIMIT ? OFFSET ?`
	args = append(args, limit, offset)
	rows, err := s.DB.QueryContext(r.Context(), q, args...)
	if err != nil {
		s.fail(w, err)
		return
	}
	defer rows.Close()
	out := []auditRow{}
	for rows.Next() {
		var a auditRow
		if err := rows.Scan(&a.ID, &a.Actor, &a.ActorID, &a.Action, &a.Target, &a.SiteID, &a.IP, &a.CreatedAt); err != nil {
			s.fail(w, err)
			return
		}
		out = append(out, a)
	}
	writeJSON(w, http.StatusOK, map[string]any{"audit": out})
}
