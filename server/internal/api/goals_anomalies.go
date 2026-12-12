package api

import (
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/philippdormann/umago/server/internal/goals"
	"github.com/philippdormann/umago/server/internal/stats"
)

// ---- goals ----

func (s *Server) goalsStore(w http.ResponseWriter) bool {
	if s.Goals == nil {
		writeError(w, http.StatusNotFound, "not_found", "goals are unavailable")
		return false
	}
	return true
}

func (s *Server) listGoals(w http.ResponseWriter, r *http.Request) {
	if !s.goalsStore(w) {
		return
	}
	siteID := r.PathValue("id")
	// With a range, evaluate every enabled goal over that window.
	if rng := r.URL.Query().Get("range"); rng != "" {
		st, err := s.Sites.Get(r.Context(), siteID)
		if err != nil {
			s.fail(w, err)
			return
		}
		rng = siteRange(rng, st)
		if !stats.ValidRange(rng) || rng == "custom" {
			from, to, _, ok := stats.ParseCustom(map[string]string{"from": r.URL.Query().Get("from"), "to": r.URL.Query().Get("to")})
			if !ok {
				writeError(w, http.StatusBadRequest, "invalid", "range must be one of "+strings.Join(stats.Ranges, ", "))
				return
			}
			res, err := s.evaluateGoals(r, siteID, from, to)
			if err != nil {
				s.fail(w, err)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"results": res, "range": "custom"})
			return
		}
		from, to, _ := stats.Window(rng, s.Now())
		res, err := s.evaluateGoals(r, siteID, from, to)
		if err != nil {
			s.fail(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"results": res, "range": rng})
		return
	}
	list, err := s.Goals.List(r.Context(), siteID)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"goals": list})
}

func (s *Server) evaluateGoals(r *http.Request, siteID string, from, to time.Time) ([]goals.Result, error) {
	var total int
	if sum, err := s.Stats.SummaryCustom(r.Context(), siteID, from, to, "day", 1); err == nil {
		total = sum.Totals.Visitors
	}
	return s.Goals.Evaluate(r.Context(), siteID, from, to, total)
}

func (s *Server) createGoal(w http.ResponseWriter, r *http.Request) {
	if !s.goalsStore(w) {
		return
	}
	var in goals.Input
	if !readJSON(w, r, &in) {
		return
	}
	g, err := s.Goals.Create(r.Context(), r.PathValue("id"), in)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, g)
}

func (s *Server) updateGoal(w http.ResponseWriter, r *http.Request) {
	if !s.goalsStore(w) {
		return
	}
	var in goals.Input
	if !readJSON(w, r, &in) {
		return
	}
	g, err := s.Goals.Update(r.Context(), r.PathValue("id"), r.PathValue("gid"), in)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, g)
}

func (s *Server) deleteGoal(w http.ResponseWriter, r *http.Request) {
	if !s.goalsStore(w) {
		return
	}
	if err := s.Goals.Delete(r.Context(), r.PathValue("id"), r.PathValue("gid")); err != nil {
		s.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) goalStats(w http.ResponseWriter, r *http.Request) {
	if !s.goalsStore(w) {
		return
	}
	siteID, gid := r.PathValue("id"), r.PathValue("gid")
	g, err := s.Goals.Get(r.Context(), siteID, gid)
	if err != nil {
		s.fail(w, err)
		return
	}
	st, err := s.Sites.Get(r.Context(), siteID)
	if err != nil {
		s.fail(w, err)
		return
	}
	rng := siteRange(r.URL.Query().Get("range"), st)
	var from, to time.Time
	if rng == "custom" {
		f, t, _, ok := stats.ParseCustom(map[string]string{"from": r.URL.Query().Get("from"), "to": r.URL.Query().Get("to")})
		if !ok {
			writeError(w, http.StatusBadRequest, "invalid", "custom range needs from/to")
			return
		}
		from, to = f, t
	} else {
		if !stats.ValidRange(rng) {
			rng = stats.DefaultRange
		}
		from, to, _ = stats.Window(rng, s.Now())
	}
	var total int
	if sum, err := s.Stats.SummaryCustom(r.Context(), siteID, from, to, "day", 1); err == nil {
		total = sum.Totals.Visitors
	}
	all, err := s.Goals.Evaluate(r.Context(), siteID, from, to, total)
	if err != nil {
		s.fail(w, err)
		return
	}
	for _, res := range all {
		if res.Goal.ID == g.ID {
			// Optional property breakdown for event goals, from the
			// forever event-prop rollups (works past raw retention).
			if key := strings.TrimSpace(r.URL.Query().Get("prop_key")); key != "" && g.Type == "event" {
				vals, _, verr := s.Stats.EventValuesRollup(r.Context(), siteID, g.EventName, key, from, to, 100, 0)
				if verr != nil {
					s.fail(w, verr)
					return
				}
				res.PropKey = key
				res.PropBreakdown = []goals.PropValue{}
				for _, v := range vals {
					res.PropBreakdown = append(res.PropBreakdown, goals.PropValue{
						Value: v.Value, Count: v.Count, Visitors: v.Visitors, Users: v.Users,
					})
				}
			}
			writeJSON(w, http.StatusOK, res)
			return
		}
	}
	// Disabled goals are excluded from Evaluate; report zeroes.
	writeJSON(w, http.StatusOK, goals.Result{Goal: g})
}

// ---- anomalies ----

func (s *Server) siteAnomalies(w http.ResponseWriter, r *http.Request) {
	if s.Anomalies == nil {
		writeError(w, http.StatusNotFound, "not_found", "anomaly detection is unavailable")
		return
	}
	siteID := r.PathValue("id")
	window := strings.ToLower(r.URL.Query().Get("window"))
	if window == "" {
		window = "daily"
	}
	minPercent := 30.0
	if v, err := strconv.ParseFloat(r.URL.Query().Get("min_percent"), 64); err == nil && v >= 0 {
		minPercent = v
	}
	minExpected := 10.0
	if v, err := strconv.ParseFloat(r.URL.Query().Get("min_expected"), 64); err == nil && v >= 0 {
		minExpected = v
	}
	now := s.Now().UTC()
	var out any
	var err error
	if window == "hourly" {
		hour := now.Truncate(time.Hour).Add(-time.Hour)
		out, err = s.Anomalies.ScanHourly(r.Context(), siteID, hour, minExpected, minPercent)
	} else {
		day := now.Truncate(24*time.Hour).AddDate(0, 0, -1)
		out, err = s.Anomalies.ScanDaily(r.Context(), siteID, day, minExpected, minPercent)
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"window": window, "anomalies": out})
}

func (s *Server) checkAnomaliesNow(w http.ResponseWriter, r *http.Request) {
	if s.Notifications == nil {
		writeError(w, http.StatusNotFound, "not_found", "notifications are unavailable")
		return
	}
	if !s.isLeader() {
		writeError(w, http.StatusConflict, "not_leader", "anomaly checks run on the leader replica")
		return
	}
	if err := s.Notifications.CheckAnomalies(r.Context(), s.Now()); err != nil {
		s.Log.Warn("anomaly.check_failed", "error", err.Error())
		writeError(w, http.StatusInternalServerError, "internal", "anomaly check failed")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
