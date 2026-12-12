package notifications

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/philippdormann/umago/server/internal/anomalies"
	"github.com/philippdormann/umago/server/internal/events"
	"github.com/philippdormann/umago/server/internal/netguard"
)

const (
	defaultTimeout  = 5 * time.Second
	defaultRetries  = 2
	defaultBackoff  = 200 * time.Millisecond
	defaultWorkers  = 2
	ruleCacheTTL    = 30 * time.Second
	eventCooldown   = time.Minute
	outgoingBuffer  = 256
	candidateBuffer = 1024
	maxMessageLen   = 4000
)

// Message is the templated alert payload. Every field is safe to include:
// site name, metric label, its value and a timestamp, never raw visitor data.
type Message struct {
	Site      string
	Event     string
	Metric    string
	Value     string
	Time      string
	Expected  string
	Direction string
	Dim       string
}

// Render fills the supported tokens. Unknown tokens are left alone; the body
// is capped so a configured template cannot produce an oversized request.
func Render(tmpl string, m Message) string {
	if strings.TrimSpace(tmpl) == "" {
		tmpl = DefaultTemplate
	}
	text := strings.NewReplacer(
		"{{site}}", m.Site,
		"{{event}}", m.Event,
		"{{metric}}", m.Metric,
		"{{value}}", m.Value,
		"{{time}}", m.Time,
		"{{expected}}", m.Expected,
		"{{direction}}", m.Direction,
		"{{dim}}", m.Dim,
	).Replace(tmpl)
	if len(text) > maxMessageLen {
		text = text[:maxMessageLen]
	}
	return text
}

// Candidate is an event handed over by ingest. Enqueue never waits on a rule
// lookup or a network call.
type Candidate struct {
	SiteID string
	Name   string
	Props  map[string]any
	At     time.Time
}

// Client is the only network surface of the dispatcher; tests pass an
// httptest server's client instead of a real transport.
type Client interface {
	Do(*http.Request) (*http.Response, error)
}

type delivery struct {
	rule Rule
	msg  Message
}

type cacheEntry struct {
	rules []Rule
	at    time.Time
}

// Dispatcher matches events and rollup thresholds to rules and delivers
// messages off the ingest path.
type Dispatcher struct {
	Store  *Store
	Log    *slog.Logger
	Client Client // nil uses a guarded http.Client with the configured timeout
	// AllowPrivateTargets keeps the default client unguarded for explicitly
	// configured internal destinations.
	AllowPrivateTargets bool
	Timeout             time.Duration
	Retries             int
	Backoff             time.Duration
	Workers             int
	// Detector evaluates anomaly rules in CheckAnomalies; nil disables
	// anomaly alerts (tests that wire no detector).
	Detector *anomalies.Detector
	// Annotate, when set, pins a chart annotation for each fired anomaly.
	Annotate func(ctx context.Context, siteID string, at time.Time, text, color string)

	candidates chan Candidate
	outgoing   chan delivery
	mu         sync.Mutex
	rules      map[string]cacheEntry
	cooldown   map[string]time.Time
	started    bool
	wg         sync.WaitGroup
	// Drop warnings are throttled like the ingest writer's: under a
	// custom-event flood every drop would otherwise pay a synchronous
	// log line on the collect handler, proportional to attack rate.
	dropped  atomic.Int64
	lastDrop atomic.Int64 // unix seconds
}

const dropLogPeriod = time.Minute

// logDrop throttles drop warnings to one per dropLogPeriod, carrying
// the running total like the events writer does.
func (d *Dispatcher) logDrop(kind string, attrs ...any) {
	n := d.dropped.Add(1)
	now := time.Now().Unix()
	if last := d.lastDrop.Load(); now-last >= int64(dropLogPeriod.Seconds()) && d.lastDrop.CompareAndSwap(last, now) {
		d.Log.Warn(kind, append(attrs, "total_dropped", n)...)
	}
}

// NewDispatcher returns a Dispatcher. Call Start before feeding candidates.
func NewDispatcher(store *Store, log *slog.Logger) *Dispatcher {
	allowPrivate := store != nil && store.AllowPrivateTargets
	return &Dispatcher{
		Store: store, Log: log, AllowPrivateTargets: allowPrivate,
		Timeout: defaultTimeout, Retries: defaultRetries, Backoff: defaultBackoff, Workers: defaultWorkers,
		candidates: make(chan Candidate, candidateBuffer),
		outgoing:   make(chan delivery, outgoingBuffer),
		rules:      map[string]cacheEntry{},
		cooldown:   map[string]time.Time{},
	}
}

// Start launches the matching and delivery workers until ctx is cancelled.
func (d *Dispatcher) Start(ctx context.Context) {
	d.mu.Lock()
	if d.started {
		d.mu.Unlock()
		return
	}
	d.started = true
	d.mu.Unlock()
	for i := 0; i < d.workers(); i++ {
		d.wg.Add(1)
		go d.deliverLoop(ctx)
	}
	d.wg.Add(1)
	go d.matchLoop(ctx)
}

// Wait blocks until every worker has exited.
func (d *Dispatcher) Wait() { d.wg.Wait() }

func (d *Dispatcher) workers() int {
	if d.Workers > 0 {
		return d.Workers
	}
	return defaultWorkers
}

func (d *Dispatcher) timeout() time.Duration {
	if d.Timeout > 0 {
		return d.Timeout
	}
	return defaultTimeout
}

func (d *Dispatcher) retries() int {
	if d.Retries >= 0 {
		return d.Retries
	}
	return defaultRetries
}

func (d *Dispatcher) backoff() time.Duration {
	if d.Backoff > 0 {
		return d.Backoff
	}
	return defaultBackoff
}

// Invalidate drops a site's cached rules after a CRUD change.
func (d *Dispatcher) Invalidate(siteID string) {
	d.mu.Lock()
	delete(d.rules, siteID)
	d.mu.Unlock()
}

// NotifyEvent hands an event to the matcher. It never blocks: a full buffer
// drops the notification rather than the incoming hit.
func (d *Dispatcher) NotifyEvent(c Candidate) {
	select {
	case d.candidates <- c:
	default:
		d.logDrop("notification.candidate_dropped", "site", c.SiteID, "event", c.Name)
	}
}

// SendTest queues one delivery without waiting for the target.
func (d *Dispatcher) SendTest(rule Rule, msg Message) {
	d.enqueue(delivery{rule: rule, msg: msg})
}

func (d *Dispatcher) cachedRules(ctx context.Context, siteID string) []Rule {
	d.mu.Lock()
	entry, ok := d.rules[siteID]
	d.mu.Unlock()
	if ok && time.Since(entry.at) < ruleCacheTTL {
		return entry.rules
	}
	list, err := d.Store.List(ctx, siteID)
	if err != nil {
		d.Log.Warn("notification.rules_failed", "site", siteID, "error", err.Error())
		return nil
	}
	d.mu.Lock()
	d.rules[siteID] = cacheEntry{rules: list, at: time.Now()}
	d.mu.Unlock()
	return list
}

func (d *Dispatcher) matchLoop(ctx context.Context) {
	defer d.wg.Done()
	for {
		select {
		case <-ctx.Done():
			return
		case c := <-d.candidates:
			for _, r := range d.cachedRules(ctx, c.SiteID) {
				if !r.Enabled || r.Trigger != TriggerEvent || r.EventName != c.Name || !propsMatch(r.PropFilters, c.Props) {
					continue
				}
				// One alert per rule per minute, whatever the event rate.
				d.mu.Lock()
				last := d.cooldown[r.ID]
				recent := time.Since(last) < eventCooldown
				if !recent {
					d.cooldown[r.ID] = time.Now()
				}
				d.mu.Unlock()
				if recent {
					continue
				}
				d.enqueue(delivery{rule: r, msg: Message{
					Site: r.SiteName, Event: c.Name, Metric: "event", Value: c.Name,
					Time: c.At.UTC().Format(time.RFC3339),
				}})
			}
		}
	}
}

// propsMatch compares the configured JSON filters with the flattened event
// properties. Values use the same scalar form as event_data labels.
func propsMatch(filters string, props map[string]any) bool {
	if filters == "" || filters == "{}" {
		return true
	}
	var want map[string]any
	if err := json.Unmarshal([]byte(filters), &want); err != nil || len(want) == 0 {
		return true
	}
	flat := flatten(props, 0)
	for k, v := range want {
		if flat[k] != events.Scalar(v) {
			return false
		}
	}
	return true
}

func flatten(props map[string]any, depth int) map[string]string {
	out := map[string]string{}
	for k, v := range props {
		if child, ok := v.(map[string]any); ok && depth < 2 {
			for k2, v2 := range flatten(child, depth+1) {
				out[k+"."+k2] = v2
			}
			continue
		}
		out[k] = events.Scalar(v)
	}
	return out
}

func (d *Dispatcher) enqueue(item delivery) {
	select {
	case d.outgoing <- item:
	default:
		d.logDrop("notification.queue_full", "rule", item.rule.ID, "channel", item.rule.Channel)
	}
}

func (d *Dispatcher) deliverLoop(ctx context.Context) {
	defer d.wg.Done()
	for {
		select {
		case <-ctx.Done():
			return
		case item := <-d.outgoing:
			err := d.Deliver(ctx, item.rule, item.msg)
			if err != nil {
				d.Log.Warn("notification.delivery_failed", "rule", item.rule.ID, "channel", item.rule.Channel,
					"target_hash", item.rule.TargetHash, "reason", safeReason(err))
				continue
			}
			d.Log.Info("notification.delivered", "rule", item.rule.ID, "channel", item.rule.Channel,
				"target_hash", item.rule.TargetHash)
		}
	}
}

// safeReason keeps transport errors out of logs: Go includes the full URL,
// and a webhook URL or bot token is a credential.
func safeReason(err error) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, ErrInvalid):
		return err.Error()
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return "timeout"
	}
	if msg := err.Error(); strings.HasPrefix(msg, "HTTP ") {
		return msg
	}
	return "request failed"
}

type slackPayload struct {
	Text string `json:"text"`
}

type mattermostPayload struct {
	Text     string `json:"text"`
	Username string `json:"username"`
}

type telegramPayload struct {
	ChatID string `json:"chat_id"`
	Text   string `json:"text"`
}

type webhookPayload struct {
	Site      string `json:"site"`
	Event     string `json:"event,omitempty"`
	Metric    string `json:"metric"`
	Value     string `json:"value"`
	Time      string `json:"time"`
	Text      string `json:"text"`
	Expected  string `json:"expected,omitempty"`
	Direction string `json:"direction,omitempty"`
	Dim       string `json:"dim,omitempty"`
}

// payloadFor builds the destination and JSON body for one channel.
func payloadFor(rule Rule, msg Message, text string) (string, []byte, error) {
	var body any
	target := rule.URL
	switch rule.Channel {
	case ChannelSlack:
		body = slackPayload{Text: text}
	case ChannelMattermost:
		body = mattermostPayload{Text: text, Username: "Umago"}
	case ChannelTelegram:
		if rule.Token == "" || rule.ChatID == "" {
			return "", nil, fmt.Errorf("%w: telegram rule needs a token and chat_id", ErrInvalid)
		}
		base := rule.URL
		if base == "" {
			base = "https://api.telegram.org"
		}
		target = strings.TrimRight(base, "/") + "/bot" + rule.Token + "/sendMessage"
		body = telegramPayload{ChatID: rule.ChatID, Text: text}
	case ChannelWebhook:
		body = webhookPayload{Site: msg.Site, Event: msg.Event, Metric: msg.Metric, Value: msg.Value, Time: msg.Time, Text: text, Expected: msg.Expected, Direction: msg.Direction, Dim: msg.Dim}
	default:
		return "", nil, fmt.Errorf("%w: unknown channel %q", ErrInvalid, rule.Channel)
	}
	b, err := json.Marshal(body)
	return target, b, err
}

// Deliver renders and sends one message with a short per-attempt timeout and
// at most Retries retries. It is also used by the test-send endpoint.
func (d *Dispatcher) Deliver(ctx context.Context, rule Rule, msg Message) error {
	text := Render(rule.Template, msg)
	target, body, err := payloadFor(rule, msg, text)
	if err != nil {
		return err
	}
	var last error
	for attempt := 0; attempt <= d.retries(); attempt++ {
		if attempt > 0 {
			t := time.NewTimer(d.backoff())
			select {
			case <-ctx.Done():
				t.Stop()
				return ctx.Err()
			case <-t.C:
			}
		}
		last = d.sendOnce(ctx, target, body)
		if last == nil {
			return nil
		}
		d.Log.Debug("notification.retry", "rule", rule.ID, "attempt", attempt+1,
			"target_hash", rule.TargetHash, "reason", safeReason(last))
	}
	return last
}

func (d *Dispatcher) sendOnce(ctx context.Context, target string, body []byte) error {
	reqCtx, cancel := context.WithTimeout(ctx, d.timeout())
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, target, bytes.NewReader(body))
	if err != nil {
		cancel()
		return fmt.Errorf("%w: bad target", ErrInvalid)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "umago-notifications/1")
	client := d.Client
	if client == nil {
		if d.AllowPrivateTargets {
			client = &http.Client{Timeout: d.timeout()}
		} else {
			client = netguard.Client(d.timeout())
		}
	}
	resp, err := client.Do(req)
	if err != nil {
		cancel()
		return err
	}
	// Drain a little so the connection can be reused; never log a response
	// body, which may echo the request or the target.
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	_ = resp.Body.Close()
	code := resp.StatusCode
	cancel()
	if code < 200 || code >= 300 {
		return fmt.Errorf("HTTP %d", code)
	}
	return nil
}

// CheckRollups evaluates every enabled rollup rule against the last complete
// hour and yesterday, and queues one alert per rule per period. It runs from
// the maintenance loop, never from ingest.
func (d *Dispatcher) CheckRollups(ctx context.Context, now time.Time) error {
	rules, err := d.Store.AllTraffic(ctx)
	if err != nil {
		return err
	}
	now = now.UTC()
	for _, r := range rules {
		var current, previous, query, metricCol string
		if r.Window == WindowDaily {
			day := now.Truncate(24*time.Hour).AddDate(0, 0, -1)
			current, previous = day.Format("2006-01-02"), day.AddDate(0, 0, -1).Format("2006-01-02")
			query = `SELECT pageviews, visitors FROM daily_stats WHERE site_id = ? AND day = ? AND dim = 'total'`
		} else {
			hour := now.Truncate(time.Hour).Add(-time.Hour)
			current, previous = hour.Format("2006-01-02T15"), hour.Add(-time.Hour).Format("2006-01-02T15")
			query = `SELECT pageviews, visitors FROM hourly_stats WHERE site_id = ? AND hour = ?`
		}
		metricCol = "pageviews"
		if r.Metric == MetricVisitors {
			metricCol = "visitors"
		}
		value, ok := d.metricValue(ctx, r.SiteID, query, current, metricCol)
		if !ok || value <= 0 {
			continue
		}
		fired := false
		switch r.Mode {
		case ModeThreshold:
			fired = value >= r.Threshold
		case ModeSpike:
			prev, hasPrev := d.metricValue(ctx, r.SiteID, query, previous, metricCol)
			fired = hasPrev && prev > 0 && value*100 >= prev*(100+r.SpikePercent) &&
				(r.Threshold == 0 || value >= r.Threshold)
		}
		if !fired {
			continue
		}
		claimed, err := d.Store.MarkFired(ctx, r.ID, current)
		if err != nil {
			d.Log.Warn("notification.mark_fired_failed", "rule", r.ID, "error", err.Error())
			continue
		}
		if !claimed {
			continue
		}
		d.Log.Info("notification.traffic_fired", "rule", r.ID, "channel", r.Channel,
			"target_hash", r.TargetHash, "metric", r.Metric, "value", value, "period", current)
		d.enqueue(delivery{rule: r, msg: Message{
			Site: r.SiteName, Metric: r.Metric, Value: strconv.Itoa(value), Time: current,
		}})
	}
	return nil
}

// CheckAnomalies evaluates every enabled anomaly rule against yesterday
// (daily) or the last complete hour (hourly), comparing with the median
// of the same slot over previous weeks. A breach claims the period once,
// pins a chart annotation, and queues one alert. Leader-only: callers
// gate on leadership so replicas never double-fire.
func (d *Dispatcher) CheckAnomalies(ctx context.Context, now time.Time) error {
	if d.Detector == nil {
		return nil
	}
	rules, err := d.Store.AllAnomalies(ctx)
	if err != nil {
		return err
	}
	now = now.UTC()
	for _, r := range rules {
		var det anomalies.Detection
		var ok bool
		var derr error
		if r.Window == WindowDaily {
			day := now.Truncate(24*time.Hour).AddDate(0, 0, -1)
			det, ok, derr = d.Detector.DetectDaily(ctx, r.SiteID, r.Metric, r.Dim, r.DimKey, day)
		} else {
			hour := now.Truncate(time.Hour).Add(-time.Hour)
			det, ok, derr = d.Detector.DetectHourly(ctx, r.SiteID, r.Metric, hour)
		}
		if derr != nil {
			d.Log.Warn("notification.anomaly_detect_failed", "rule", r.ID, "error", derr.Error())
			continue
		}
		if !ok {
			continue
		}
		direction := r.Direction
		if direction == "" {
			direction = DirectionBoth
		}
		minExpected := float64(r.Threshold)
		if !anomalies.Breach(det, minExpected, float64(r.SpikePercent), direction) {
			continue
		}
		claimed, err := d.Store.MarkFired(ctx, r.ID, det.At)
		if err != nil {
			d.Log.Warn("notification.mark_fired_failed", "rule", r.ID, "error", err.Error())
			continue
		}
		if !claimed {
			continue
		}
		dimLabel := det.Dim
		if det.DimKey != "" {
			dimLabel = det.Dim + "=" + det.DimKey
		}
		value := fmt.Sprintf("%d", int(det.Actual))
		expected := fmt.Sprintf("%d", int(det.Expected))
		text := fmt.Sprintf("Anomaly: %s %s %s at %s (expected %s, %+.0f%%)",
			det.Metric, dimLabel, value, det.At, expected, det.DeviationPercent)
		d.Log.Info("notification.anomaly_fired", "rule", r.ID, "channel", r.Channel,
			"target_hash", r.TargetHash, "metric", det.Metric, "value", det.Actual, "expected", det.Expected, "period", det.At)
		if d.Annotate != nil {
			at, perr := time.Parse("2006-01-02", det.At)
			if perr != nil {
				at, _ = time.Parse("2006-01-02T15", det.At)
			}
			if at.IsZero() {
				at = now
			}
			d.Annotate(ctx, r.SiteID, at, text, "#e11d48")
		}
		d.enqueue(delivery{rule: r, msg: Message{
			Site: r.SiteName, Metric: det.Metric, Value: value, Time: det.At,
			Expected: expected, Direction: det.Direction, Dim: dimLabel,
		}})
	}
	return nil
}

func (d *Dispatcher) metricValue(ctx context.Context, siteID, query, period, col string) (int, bool) {
	var pageviews, visitors int
	err := d.Store.db.QueryRowContext(ctx, query, siteID, period).Scan(&pageviews, &visitors)
	if err != nil {
		return 0, false
	}
	if col == "visitors" {
		return visitors, true
	}
	return pageviews, true
}
