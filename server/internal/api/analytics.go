package api

import (
	"net/http"
	"strings"
	"time"

	"github.com/philippdormann/umago/server/internal/funnels"
	"github.com/philippdormann/umago/server/internal/sites"
	"github.com/philippdormann/umago/server/internal/stats"
)

// windowFor resolves range/custom/from/to into a window ending now.
func windowFor(r *http.Request, st sites.Site, now time.Time) (rng, bucket string, from, to time.Time, ok bool) {
	q := r.URL.Query()
	rng = siteRange(q.Get("range"), st)
	if rng == "custom" {
		from, to, bucket, ok = stats.ParseCustom(map[string]string{"from": q.Get("from"), "to": q.Get("to")})
		return rng, bucket, from, to, ok
	}
	if !stats.ValidRange(rng) {
		return "", "", time.Time{}, time.Time{}, false
	}
	from, to, bucket = stats.Window(rng, now)
	return rng, bucket, from, to, true
}

func rangeError(w http.ResponseWriter) {
	writeError(w, http.StatusBadRequest, "invalid", "range must be one of "+strings.Join(stats.Ranges, ", ")+", custom (with from/to YYYY-MM-DD or RFC 3339)")
}

func (s *Server) siteStats(w http.ResponseWriter, r *http.Request) {
	st, err := s.Sites.Get(r.Context(), r.PathValue("id"))
	if err != nil {
		s.fail(w, err)
		return
	}
	s.freshen(r.Context())
	now := s.Now()
	rng, bucket, from, to, ok := windowFor(r, st, now)
	if !ok {
		rangeError(w)
		return
	}
	conditions, err := stats.ParseConditions(r.URL.Query())
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid", err.Error())
		return
	}
	var sum stats.Summary
	if len(conditions) > 0 {
		sum, err = s.Stats.SegmentedSummaryCustom(r.Context(), st.ID, rng, from, to, bucket, now, 10, conditions, s.retentionDays(r))
	} else if rng == "custom" {
		sum, err = s.Stats.SummaryCustom(r.Context(), st.ID, from, to, bucket, 10)
	} else {
		sum, err = s.Stats.Summary(r.Context(), st.ID, rng, now, 10)
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	if cmp := strings.TrimSpace(r.URL.Query().Get("compare")); cmp != "" && len(sum.Filters) == 0 && len(sum.Conditions) == 0 {
		sumFrom, err := time.Parse(time.RFC3339, sum.From)
		if err != nil {
			s.fail(w, err)
			return
		}
		sumTo, err := time.Parse(time.RFC3339, sum.To)
		if err != nil {
			s.fail(w, err)
			return
		}
		q := r.URL.Query()
		window, ok := stats.CompareWindow(cmp, sumFrom, sumTo, map[string]string{
			"compare_from": q.Get("compare_from"), "compare_to": q.Get("compare_to"),
		})
		if !ok {
			writeError(w, http.StatusBadRequest, "invalid", "compare must be one of "+strings.Join(stats.CompareKinds, ", ")+"; custom needs compare_from and compare_to")
			return
		}
		if err := s.Stats.CompareOverlay(r.Context(), st.ID, &sum, window, 10); err != nil {
			s.fail(w, err)
			return
		}
	}
	live, _ := s.Stats.LiveVisitors(r.Context(), st.ID, now)
	writeJSON(w, http.StatusOK, map[string]any{"site": st, "live": live, "stats": sum})
}

// siteActivity builds the weekday x hour heatmap from hourly rollups. The
// default window is seven whole UTC days; longer standard ranges are allowed
// but each still returns one row per weekday/hour, never a raw-event scan.
func (s *Server) siteActivity(w http.ResponseWriter, r *http.Request) {
	st, err := s.Sites.Get(r.Context(), r.PathValue("id"))
	if err != nil {
		s.fail(w, err)
		return
	}
	rng := r.URL.Query().Get("range")
	if rng == "" {
		rng = "7d"
	}
	if !stats.ValidRange(rng) || rng == "custom" {
		rangeError(w)
		return
	}
	s.freshen(r.Context())
	now := s.Now()
	from, to, _ := stats.Window(rng, now)
	act, err := s.Stats.Activity(r.Context(), st.ID, from, to)
	if err != nil {
		s.fail(w, err)
		return
	}
	act.Range = rng
	writeJSON(w, http.StatusOK, act)
}

func (s *Server) siteBreakdown(w http.ResponseWriter, r *http.Request) {
	st, err := s.Sites.Get(r.Context(), r.PathValue("id"))
	if err != nil {
		s.fail(w, err)
		return
	}
	q := r.URL.Query()
	dim := q.Get("dim")
	if !stats.ValidDim(dim) {
		writeError(w, http.StatusBadRequest, "invalid", "dim must be one of "+strings.Join(stats.Dims, ", "))
		return
	}
	rng, _, from, to, ok := windowFor(r, st, s.Now())
	if !ok {
		rangeError(w)
		return
	}
	p, err := parsePage(q, maxPageSize, maxPageSize)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid", err.Error())
		return
	}
	conditions, err := stats.ParseConditions(q)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid", err.Error())
		return
	}
	var rows []stats.Row
	if len(conditions) > 0 {
		rows, err = s.Stats.SegmentedBreakdownCustom(r.Context(), st.ID, dim, from, to, p.limit, p.offset, conditions)
	} else {
		rows, err = s.Stats.BreakdownCustom(r.Context(), st.ID, dim, from, to, p.limit, p.offset)
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, p.addNext(map[string]any{"dim": dim, "range": rng, "rows": rows}, len(rows)))
}

// eventData lists property keys (or top values for ?key=) of a custom event.
func (s *Server) eventData(w http.ResponseWriter, r *http.Request) {
	st, err := s.Sites.Get(r.Context(), r.PathValue("id"))
	if err != nil {
		s.fail(w, err)
		return
	}
	q := r.URL.Query()
	event := strings.TrimSpace(q.Get("event"))
	if event == "" {
		writeError(w, http.StatusBadRequest, "invalid", "event is required")
		return
	}
	rng, _, from, to, ok := windowFor(r, st, s.Now())
	if !ok {
		rangeError(w)
		return
	}
	// Windows reaching past raw retention are read from the forever
	// behavior rollups instead of being clipped; in-retention windows keep
	// the exact raw-event reading.
	floor := s.Now().UTC().AddDate(0, 0, -s.retentionDays(r)).Truncate(24 * time.Hour)
	// `from` stays as requested either way: raw path is exact in-window,
	// rollup path carries the full window. Truncated stays false; the
	// source field says which reading answered.
	useRollup := floor.After(from)
	truncated := false
	p, err := parsePage(q, 100, maxPageSize)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid", err.Error())
		return
	}
	source := "raw"
	if useRollup {
		source = "rollup"
	}
	if key := q.Get("key"); key != "" {
		var vals []stats.ValueCount
		var total int
		if useRollup {
			vals, total, err = s.Stats.EventValuesRollup(r.Context(), st.ID, event, key, from, to, p.limit, p.offset)
		} else {
			vals, total, err = s.Stats.EventValues(r.Context(), st.ID, event, key, from, to, p.limit, p.offset)
		}
		if err != nil {
			s.fail(w, err)
			return
		}
		body := map[string]any{"event": event, "key": key, "range": rng, "values": vals, "grand_total": total, "truncated": truncated, "source": source}
		writeJSON(w, http.StatusOK, p.addNext(body, len(vals)))
		return
	}
	var keys []stats.KeyCount
	if useRollup {
		keys, err = s.Stats.EventKeysRollup(r.Context(), st.ID, event, from, to, p.limit, p.offset)
	} else {
		keys, err = s.Stats.EventKeys(r.Context(), st.ID, event, from, to, p.limit, p.offset)
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, p.addNext(map[string]any{"event": event, "range": rng, "keys": keys, "truncated": truncated, "source": source}, len(keys)))
}

// vitals reports Web Vitals percentiles.
func (s *Server) vitals(w http.ResponseWriter, r *http.Request) {
	st, err := s.Sites.Get(r.Context(), r.PathValue("id"))
	if err != nil {
		s.fail(w, err)
		return
	}
	rng, _, from, to, ok := windowFor(r, st, s.Now())
	if !ok {
		rangeError(w)
		return
	}
	rep, err := s.Stats.Vitals(r.Context(), st.ID, from, to)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"range": rng, "vitals": rep})
}

// sessions lists recent visits.
func (s *Server) sessions(w http.ResponseWriter, r *http.Request) {
	st, err := s.Sites.Get(r.Context(), r.PathValue("id"))
	if err != nil {
		s.fail(w, err)
		return
	}
	rng, _, from, to, ok := windowFor(r, st, s.Now())
	if !ok {
		rangeError(w)
		return
	}
	floor := s.Now().UTC().AddDate(0, 0, -s.retentionDays(r)).Truncate(24 * time.Hour)
	truncated := false
	if floor.After(from) {
		from, truncated = floor, true
	}
	p, err := parsePage(r.URL.Query(), 100, maxPageSize)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid", err.Error())
		return
	}
	rows, err := s.Stats.Sessions(r.Context(), st.ID, from, to, p.limit, p.offset)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, p.addNext(map[string]any{"range": rng, "sessions": rows, "truncated": truncated}, len(rows)))
}

// resetSite deletes a site's events and rollups but keeps the site itself.
func (s *Server) resetSite(w http.ResponseWriter, r *http.Request) {
	if !s.requireSiteAdmin(w, r) {
		return
	}
	id := r.PathValue("id")
	if _, err := s.Sites.Get(r.Context(), id); err != nil {
		s.fail(w, err)
		return
	}
	for _, q := range []string{
		`DELETE FROM event_data WHERE site_id = ?`,
		`DELETE FROM events WHERE site_id = ?`,
		`DELETE FROM visits WHERE site_id = ?`,
		`DELETE FROM hourly_stats WHERE site_id = ?`,
		`DELETE FROM daily_stats WHERE site_id = ?`,
		`DELETE FROM visit_stats WHERE site_id = ?`,
		`DELETE FROM daily_event_props WHERE site_id = ?`,
		`DELETE FROM daily_users WHERE site_id = ?`,
	} {
		if _, err := s.DB.ExecContext(r.Context(), q, id); err != nil {
			s.fail(w, err)
			return
		}
	}
	s.Log.Info("site.reset", "id", id)
	w.WriteHeader(http.StatusNoContent)
}

// ---- funnels ----

func (s *Server) listFunnels(w http.ResponseWriter, r *http.Request) {
	list, err := s.Funnels.List(r.Context(), r.PathValue("id"))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"funnels": list})
}

func (s *Server) createFunnel(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name  string         `json:"name"`
		Steps []funnels.Step `json:"steps"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	f, err := s.Funnels.Create(r.Context(), r.PathValue("id"), in.Name, in.Steps)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, f)
}

func (s *Server) updateFunnel(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name  string         `json:"name"`
		Steps []funnels.Step `json:"steps"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	f, err := s.Funnels.Update(r.Context(), r.PathValue("id"), r.PathValue("fid"), in.Name, in.Steps)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, f)
}

func (s *Server) deleteFunnel(w http.ResponseWriter, r *http.Request) {
	if err := s.Funnels.Delete(r.Context(), r.PathValue("id"), r.PathValue("fid")); err != nil {
		s.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) evaluateFunnel(w http.ResponseWriter, r *http.Request) {
	f, err := s.Funnels.Get(r.Context(), r.PathValue("id"), r.PathValue("fid"))
	if err != nil {
		s.fail(w, err)
		return
	}
	st, err := s.Sites.Get(r.Context(), r.PathValue("id"))
	if err != nil {
		s.fail(w, err)
		return
	}
	rng, _, from, to, ok := windowFor(r, st, s.Now())
	if !ok {
		rangeError(w)
		return
	}
	floor := s.Now().UTC().AddDate(0, 0, -s.retentionDays(r)).Truncate(24 * time.Hour)
	truncated := false
	if floor.After(from) {
		from, truncated = floor, true
	}
	res, err := s.Funnels.Evaluate(r.Context(), st.ID, f.Steps, from, to)
	if err != nil {
		s.fail(w, err)
		return
	}
	if truncated {
		res.Truncated = true
	}
	writeJSON(w, http.StatusOK, map[string]any{"funnel": f, "range": rng, "result": res})
}
