package api

import (
	"context"
	"net/http"
	"strings"

	"github.com/philippdormann/umago/server/internal/annotations"
	"github.com/philippdormann/umago/server/internal/auth"
	"github.com/philippdormann/umago/server/internal/ids"
	"github.com/philippdormann/umago/server/internal/stats"
	"github.com/philippdormann/umago/server/internal/users"
)

// ---- users (global admins only) ----

func (s *Server) listUsers(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	list, err := s.Users.List(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"users": list})
}

func (s *Server) createUser(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	var in struct {
		Username string `json:"username"`
		Password string `json:"password"`
		Role     string `json:"role"`
		Email    string `json:"email"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	u, err := s.Users.Create(r.Context(), in.Username, in.Password, in.Role)
	if err != nil {
		s.fail(w, err)
		return
	}
	if in.Email != "" {
		if _, err := s.DB.ExecContext(r.Context(), `UPDATE users SET email = ? WHERE id = ?`, in.Email, u.ID); err != nil {
			s.fail(w, err)
			return
		}
		u.Email = in.Email
	}
	writeJSON(w, http.StatusCreated, u)
}

func (s *Server) updateUser(w http.ResponseWriter, r *http.Request) {
	me, ok := s.requireAdmin(w, r)
	if !ok {
		return
	}
	var in struct {
		Role     *string `json:"role"`
		Password *string `json:"password"`
		Disabled *bool   `json:"disabled"`
		Email    *string `json:"email"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	uid := r.PathValue("uid")
	target, err := s.Users.Get(r.Context(), uid)
	if err != nil {
		s.fail(w, err)
		return
	}
	// Nobody changes their own role or disables their own account: both
	// can lock the caller out (the last-admin guards in the store are the
	// backstop for other admins and API-key callers).
	if me.userID != "" && me.userID == uid {
		if in.Role != nil && *in.Role != target.Role {
			writeError(w, http.StatusUnprocessableEntity, "invalid", "you cannot change your own role; ask another admin")
			return
		}
		if in.Disabled != nil && *in.Disabled {
			writeError(w, http.StatusUnprocessableEntity, "invalid", "you cannot disable your own account")
			return
		}
	}
	roleChanged := false
	if in.Role != nil {
		if err := s.Users.SetRole(r.Context(), uid, *in.Role); err != nil {
			s.fail(w, err)
			return
		}
		roleChanged = *in.Role != target.Role
	}
	passwordChanged := false
	if in.Password != nil {
		if err := s.Users.SetPassword(r.Context(), uid, *in.Password); err != nil {
			s.fail(w, err)
			return
		}
		passwordChanged = true
	}
	if in.Disabled != nil {
		if err := s.Users.SetDisabled(r.Context(), uid, *in.Disabled); err != nil {
			s.fail(w, err)
			return
		}
	}
	if in.Email != nil {
		if _, err := s.DB.ExecContext(r.Context(), `UPDATE users SET email = ? WHERE id = ?`, *in.Email, uid); err != nil {
			s.fail(w, err)
			return
		}
	}
	// Password changes, role changes and disabling kill live sessions
	// (the shared store is authoritative; Admin clears this replica's
	// cache). A demotion that left sessions alive would keep the old
	// role until expiry.
	if passwordChanged || roleChanged || (in.Disabled != nil && *in.Disabled) {
		if err := s.Admin.RevokeUserSessions(r.Context(), uid, ""); err != nil {
			s.Log.Error("user.sessions_revoke_failed", "user_id", uid, "error", err.Error())
		}
	}
	// An admin resetting another user's password is the compromised-
	// account response: their MCP tokens must not survive it either
	// (changing your own password keeps your own tokens).
	if passwordChanged && me.userID != uid && s.Tokens != nil {
		if err := s.Tokens.DeleteAllForUser(r.Context(), uid); err != nil {
			s.Log.Error("user.tokens_revoke_failed", "user_id", uid, "error", err.Error())
		}
	}
	u, err := s.Users.Get(r.Context(), uid)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, u)
}

func (s *Server) deleteUser(w http.ResponseWriter, r *http.Request) {
	me, ok := s.requireAdmin(w, r)
	if !ok {
		return
	}
	uid := r.PathValue("uid")
	if me.userID == uid {
		writeError(w, http.StatusUnprocessableEntity, "invalid", "cannot delete your own account")
		return
	}
	if err := s.Users.Delete(r.Context(), uid); err != nil {
		s.fail(w, err)
		return
	}
	// Deleting the row does not clear this replica's in-memory session
	// cache; without this the deleted user's cookie stays a live session
	// until expiry here.
	if err := s.Admin.RevokeUserSessions(r.Context(), uid, ""); err != nil {
		s.Log.Error("user.sessions_revoke_failed", "user_id", uid, "error", err.Error())
	}
	w.WriteHeader(http.StatusNoContent)
}

// ---- 2FA (the signed-in user) ----

func (s *Server) totpStatus(w http.ResponseWriter, r *http.Request) {
	id, ok := s.identify(r)
	if !ok || id.userID == "" {
		writeError(w, http.StatusUnauthorized, "login_required", "sign in to Umago")
		return
	}
	u, err := s.Users.Get(r.Context(), id.userID)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"enabled": u.TOTPEnabled})
}

func (s *Server) totpSetup(w http.ResponseWriter, r *http.Request) {
	id, ok := s.identify(r)
	if !ok || id.userID == "" {
		writeError(w, http.StatusUnauthorized, "login_required", "sign in to Umago")
		return
	}
	secret, url, qr, err := s.Users.TOTPSetup(r.Context(), id.userID, id.username)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"secret": secret, "otpauth_url": url, "qr": qr})
}

func (s *Server) totpConfirm(w http.ResponseWriter, r *http.Request) {
	id, ok := s.identify(r)
	if !ok || id.userID == "" {
		writeError(w, http.StatusUnauthorized, "login_required", "sign in to Umago")
		return
	}
	var in struct {
		Code string `json:"code"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	codes, err := s.Users.TOTPConfirm(r.Context(), id.userID, in.Code)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"enabled": true, "backup_codes": codes})
}

func (s *Server) totpDisable(w http.ResponseWriter, r *http.Request) {
	id, ok := s.identify(r)
	if !ok || id.userID == "" {
		writeError(w, http.StatusUnauthorized, "login_required", "sign in to Umago")
		return
	}
	var in struct {
		Password string `json:"password"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	h, err := s.Users.PassHash(r.Context(), id.userID)
	if err != nil || !users.CheckPassword(h, in.Password) {
		writeError(w, http.StatusUnauthorized, "bad_credentials", "wrong password")
		return
	}
	if err := s.Users.TOTPDisable(r.Context(), id.userID); err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"enabled": false})
}

// ---- teams (global admins only) ----

func (s *Server) listTeams(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	list, err := s.Users.ListTeams(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"teams": list})
}

func (s *Server) createTeam(w http.ResponseWriter, r *http.Request) {
	me, ok := s.requireAdmin(w, r)
	if !ok {
		return
	}
	var in struct {
		Name string `json:"name"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	t, err := s.Users.CreateTeam(r.Context(), in.Name, me.userID)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, t)
}

func (s *Server) renameTeam(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	var in struct {
		Name string `json:"name"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	if err := s.Users.RenameTeam(r.Context(), r.PathValue("tid"), in.Name); err != nil {
		s.fail(w, err)
		return
	}
	t, err := s.Users.GetTeam(r.Context(), r.PathValue("tid"))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, t)
}

func (s *Server) deleteTeam(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	if err := s.Users.DeleteTeam(r.Context(), r.PathValue("tid")); err != nil {
		s.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) listMembers(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	m, err := s.Users.Members(r.Context(), r.PathValue("tid"))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"members": m})
}

func (s *Server) addMember(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	var in struct {
		UserID string `json:"user_id"`
		Role   string `json:"role"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	if err := s.Users.AddMember(r.Context(), r.PathValue("tid"), in.UserID, in.Role); err != nil {
		s.fail(w, err)
		return
	}
	m, err := s.Users.Members(r.Context(), r.PathValue("tid"))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"members": m})
}

func (s *Server) removeMember(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	if err := s.Users.RemoveMember(r.Context(), r.PathValue("tid"), r.PathValue("uid")); err != nil {
		s.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ---- API keys (global admins only) ----

func (s *Server) listKeys(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	list, err := s.Keys.List(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"keys": list})
}

func (s *Server) createKey(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	var in struct {
		Name   string `json:"name"`
		Scopes string `json:"scopes"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	k, raw, err := s.Keys.Create(r.Context(), in.Name, in.Scopes)
	if err != nil {
		s.fail(w, err)
		return
	}
	s.Log.Info("key.created", "id", k.ID, "name", k.Name)
	writeJSON(w, http.StatusCreated, map[string]any{"key": k, "secret": raw})
}

func (s *Server) rotateKey(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	k, raw, err := s.Keys.Rotate(r.Context(), r.PathValue("id"))
	if err != nil {
		s.fail(w, err)
		return
	}
	s.Log.Info("key.rotated", "id", k.ID)
	writeJSON(w, http.StatusOK, map[string]any{"key": k, "secret": raw})
}

func (s *Server) deleteKey(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	if err := s.Keys.Delete(r.Context(), r.PathValue("id")); err != nil {
		s.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ---- shares ----

// shareCookieName is safe to build from a slug: users.Share validates the
// slug against [A-Za-z0-9_-].
func shareCookieName(slug string) string { return "umago_share_" + slug }

func shareUnlocked(r *http.Request, sh users.Share) bool {
	if !sh.PasswordProtected {
		return true
	}
	c, err := r.Cookie(shareCookieName(sh.Slug))
	return err == nil && c.Value != "" && auth.Equal(ids.Hash(c.Value), sh.Token())
}

func setShareCookie(w http.ResponseWriter, r *http.Request, slug, raw string) {
	secure := r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
	http.SetCookie(w, &http.Cookie{
		Name: shareCookieName(slug), Value: raw, Path: "/",
		MaxAge: 30 * 24 * 60 * 60, HttpOnly: true, Secure: secure, SameSite: http.SameSiteLaxMode,
	})
}

func (s *Server) enrichShare(ctx context.Context, sh *users.Share) {
	if sh.SegmentID == "" || s.Segments == nil {
		return
	}
	if seg, err := s.Segments.GetByID(ctx, sh.SegmentID); err == nil {
		sh.SegmentName = seg.Name
	}
}

func (s *Server) listShares(w http.ResponseWriter, r *http.Request) {
	list, err := s.Users.ListShares(r.Context(), r.PathValue("id"))
	if err != nil {
		s.fail(w, err)
		return
	}
	for i := range list {
		s.enrichShare(r.Context(), &list[i])
	}
	writeJSON(w, http.StatusOK, map[string]any{"shares": list})
}

func (s *Server) createShare(w http.ResponseWriter, r *http.Request) {
	id, ok := s.identify(r)
	if !ok {
		writeError(w, http.StatusUnauthorized, "login_required", "sign in to Umago")
		return
	}
	var in users.ShareInput
	if !readJSONOptional(w, r, &in) {
		return
	}
	if in.SegmentID != "" && s.Segments != nil {
		if _, err := s.Segments.Get(r.Context(), r.PathValue("id"), in.SegmentID); err != nil {
			s.fail(w, err)
			return
		}
	}
	sh, err := s.Users.CreateShare(r.Context(), r.PathValue("id"), creatorLabel(id), in)
	if err != nil {
		s.fail(w, err)
		return
	}
	s.enrichShare(r.Context(), &sh)
	writeJSON(w, http.StatusCreated, sh)
}

func (s *Server) updateShare(w http.ResponseWriter, r *http.Request) {
	var in users.ShareInput
	if !readJSONOptional(w, r, &in) {
		return
	}
	if in.SegmentID != "" && s.Segments != nil {
		if _, err := s.Segments.Get(r.Context(), r.PathValue("id"), in.SegmentID); err != nil {
			s.fail(w, err)
			return
		}
	}
	sh, err := s.Users.UpdateShare(r.Context(), r.PathValue("id"), r.PathValue("sid"), in)
	if err != nil {
		s.fail(w, err)
		return
	}
	s.enrichShare(r.Context(), &sh)
	writeJSON(w, http.StatusOK, sh)
}

func (s *Server) deleteShare(w http.ResponseWriter, r *http.Request) {
	if err := s.Users.DeleteShare(r.Context(), r.PathValue("id"), r.PathValue("sid")); err != nil {
		s.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// unlockShare checks a share password and sets a scoped, HttpOnly cookie.
func (s *Server) unlockShare(w http.ResponseWriter, r *http.Request) {
	sh, err := s.Users.ShareBySlug(r.Context(), r.PathValue("slug"))
	if err != nil || !sh.PasswordProtected {
		writeError(w, http.StatusNotFound, "not_found", "no such protected share")
		return
	}
	var in struct {
		Password string `json:"password"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	if !sh.CheckPassword(in.Password) {
		writeError(w, http.StatusUnauthorized, "invalid_password", "That password is not correct.")
		return
	}
	raw, err := s.Users.RotateUnlockToken(r.Context(), sh.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	setShareCookie(w, r, sh.Slug, raw)
	w.WriteHeader(http.StatusNoContent)
}

// shareWidget serves just the live visitor count for an iframe or a small
// widget. It is still subject to the link's password and segment lock.
func (s *Server) shareWidget(w http.ResponseWriter, r *http.Request) {
	sh, err := s.Users.ShareBySlug(r.Context(), r.PathValue("slug"))
	if err != nil || !shareUnlocked(r, sh) {
		writeError(w, http.StatusNotFound, "not_found", "no such share")
		return
	}
	st, err := s.Sites.Get(r.Context(), sh.SiteID)
	if err != nil {
		writeError(w, http.StatusNotFound, "not_found", "no such share")
		return
	}
	live, _ := s.Stats.LiveVisitors(r.Context(), st.ID, s.Now())
	writeJSON(w, http.StatusOK, map[string]any{"name": st.Name, "live": live})
}

// publicShare serves a site's default-range dashboard data for a slug.
func (s *Server) publicShare(w http.ResponseWriter, r *http.Request) {
	sh, err := s.Users.ShareBySlug(r.Context(), r.PathValue("slug"))
	if err != nil {
		writeError(w, http.StatusNotFound, "not_found", "no such share")
		return
	}
	if !shareUnlocked(r, sh) {
		writeError(w, http.StatusUnauthorized, "password_required", "This link is password protected.")
		return
	}
	st, err := s.Sites.Get(r.Context(), sh.SiteID)
	if err != nil {
		writeError(w, http.StatusNotFound, "not_found", "no such share")
		return
	}
	s.freshen(r.Context())
	now := s.Now()
	rng := siteRange(r.URL.Query().Get("range"), st)
	if !stats.ValidRange(rng) {
		rng = stats.DefaultRange
	}
	from, to, bucket := stats.Window(rng, now)
	var sum stats.Summary
	if sh.SegmentID != "" {
		if s.Segments == nil {
			writeError(w, http.StatusNotFound, "not_found", "this link's segment is unavailable")
			return
		}
		seg, err := s.Segments.GetByID(r.Context(), sh.SegmentID)
		if err != nil {
			writeError(w, http.StatusNotFound, "not_found", "this link's segment is unavailable")
			return
		}
		sum, err = s.Stats.SegmentedSummaryCustom(r.Context(), st.ID, rng, from, to, bucket, now, 10, seg.Conditions, s.retentionDays(r))
		if err != nil {
			s.fail(w, err)
			return
		}
	} else {
		sum, err = s.Stats.Summary(r.Context(), st.ID, rng, now, 10)
		if err != nil {
			s.fail(w, err)
			return
		}
	}
	live, _ := s.Stats.LiveVisitors(r.Context(), st.ID, now)
	notes := []annotations.Annotation{}
	if s.Annotations != nil {
		if a, err := s.Annotations.List(r.Context(), st.ID, from, to); err == nil {
			notes = a
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"site": map[string]any{"name": st.Name, "domain": st.Domain},
		"live": live, "stats": sum, "annotations": notes,
	})
}
