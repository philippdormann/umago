package api

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"

	"github.com/philippdormann/umago/server/internal/notifications"
)

// ---- per-site notification rules ----

func (s *Server) notificationRules(w http.ResponseWriter, r *http.Request) {
	list, err := s.Notifications.Store.List(r.Context(), r.PathValue("id"))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"notifications": list})
}

func (s *Server) createNotification(w http.ResponseWriter, r *http.Request) {
	siteID := r.PathValue("id")
	if _, err := s.Sites.Get(r.Context(), siteID); err != nil {
		s.fail(w, err)
		return
	}
	var in notifications.Input
	if !readJSON(w, r, &in) {
		return
	}
	rule, err := s.Notifications.Store.Create(r.Context(), siteID, in)
	if err != nil {
		s.fail(w, err)
		return
	}
	s.Notifications.Invalidate(siteID)
	s.Log.Info("notification.created", "id", rule.ID, "site", siteID, "channel", rule.Channel,
		"target_hash", rule.TargetHash)
	writeJSON(w, http.StatusCreated, rule)
}

func (s *Server) getNotification(w http.ResponseWriter, r *http.Request) {
	rule, err := s.Notifications.Store.Get(r.Context(), r.PathValue("id"), r.PathValue("rid"))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, rule)
}

func (s *Server) updateNotification(w http.ResponseWriter, r *http.Request) {
	siteID := r.PathValue("id")
	var in notifications.Input
	if !readJSON(w, r, &in) {
		return
	}
	rule, err := s.Notifications.Store.Update(r.Context(), siteID, r.PathValue("rid"), in)
	if err != nil {
		s.fail(w, err)
		return
	}
	s.Notifications.Invalidate(siteID)
	s.Log.Info("notification.updated", "id", rule.ID, "site", siteID, "channel", rule.Channel,
		"enabled", rule.Enabled, "target_hash", rule.TargetHash)
	writeJSON(w, http.StatusOK, rule)
}

func (s *Server) deleteNotification(w http.ResponseWriter, r *http.Request) {
	siteID := r.PathValue("id")
	if err := s.Notifications.Store.Delete(r.Context(), siteID, r.PathValue("rid")); err != nil {
		s.fail(w, err)
		return
	}
	s.Notifications.Invalidate(siteID)
	s.Log.Info("notification.deleted", "id", r.PathValue("rid"), "site", siteID)
	w.WriteHeader(http.StatusNoContent)
}

// testNotification queues one sample message through the rule's channel. The
// optional JSON body can override the sample metric/value for previewing a
// template. It never echoes the channel's URL or token back.
func (s *Server) testNotification(w http.ResponseWriter, r *http.Request) {
	rule, err := s.Notifications.Store.Get(r.Context(), r.PathValue("id"), r.PathValue("rid"))
	if err != nil {
		s.fail(w, err)
		return
	}
	var in struct {
		Event  string `json:"event"`
		Metric string `json:"metric"`
		Value  string `json:"value"`
		Time   string `json:"time"`
	}
	b, err := io.ReadAll(io.LimitReader(r.Body, 64<<10))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "cannot read request body")
		return
	}
	if trimmed := strings.TrimSpace(string(b)); trimmed != "" {
		if err := json.Unmarshal([]byte(trimmed), &in); err != nil {
			writeError(w, http.StatusBadRequest, "invalid_json", "test body is not valid JSON")
			return
		}
	}
	msg := notifications.Message{
		Site: rule.SiteName, Event: "test", Metric: "test", Value: "test", Time: s.Now().UTC().Format("2006-01-02T15:04:05Z"),
	}
	if in.Event != "" {
		msg.Event = in.Event
	}
	if in.Metric != "" {
		msg.Metric = in.Metric
	}
	if in.Value != "" {
		msg.Value = in.Value
	}
	if in.Time != "" {
		msg.Time = in.Time
	}
	s.Notifications.SendTest(rule, msg)
	s.Log.Info("notification.test_queued", "id", rule.ID, "site", rule.SiteID, "channel", rule.Channel,
		"target_hash", rule.TargetHash)
	writeJSON(w, http.StatusAccepted, map[string]any{"queued": true})
}
