package web

import (
	"net/http"
	"net/url"
	"strings"

	"github.com/nisagwn/paas/internal/auth"
)

// Ways back into the UI when a form cannot be answered in place: the
// session ended, or the address of a form's answer was opened again.

// signInAgain answers a form sent without a session. A browser goes to the
// sign-in page and from there back to the page the form was on; other
// clients get a plain 401.
func (s *Server) signInAgain(w http.ResponseWriter, r *http.Request) {
	page := r.Header.Get("HX-Current-URL")
	if page == "" {
		page = r.Header.Get("Referer")
	}
	next := "/"
	if u, err := url.Parse(page); err == nil && auth.SameOrigin(r) && strings.EqualFold(u.Host, r.Host) {
		next = safeNext(u.RequestURI())
	}
	login := "/login?next=" + url.QueryEscape(next)
	switch {
	case isHTMX(r):
		w.Header().Set("HX-Redirect", login)
		http.Error(w, "giriş yapmalısın", http.StatusUnauthorized)
	case strings.Contains(r.Header.Get("Accept"), "text/html"):
		http.Redirect(w, r, login, http.StatusSeeOther)
	default:
		http.Error(w, "giriş yapmalısın", http.StatusUnauthorized)
	}
}

// settingsSection maps the form addresses under /apps/{name}/ to the
// section of Ayarlar the form is in.
var settingsSection = map[string]string{
	"env": "env", "domains": "custom-domains", "hooks": "hooks", "protection": "protection",
	"rollout": "rollout", "rollout-settings": "rollout", "crons": "processes", "delete": "danger",
}

// formPage returns the page of a form whose POST address was opened with
// GET. Answers such as a new hook URL or a validation error are rendered at
// that address, so it ends up in the address bar and in the history.
func formPage(r *http.Request) (string, bool) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		return "", false
	}
	p := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	esc := url.PathEscape
	switch {
	case len(p) == 1 && (p[0] == "apps" || p[0] == "logout"):
		return "/", true
	case len(p) == 2 && p[0] == "tokens" && p[1] == "revoke":
		return "/tokens", true
	case len(p) > 1 && p[0] == "admin" && (p[1] == "teams" || p[1] == "users"):
		return "/admin", true
	case len(p) > 2 && p[0] == "teams" && p[2] == "members":
		return "/teams/" + esc(p[1]) + "#members", true
	case len(p) > 3 && p[0] == "teams" && p[2] == "notifications":
		return "/teams/" + esc(p[1]) + "/notifications", true
	case len(p) > 2 && p[0] == "apps":
		app := "/apps/" + esc(p[1])
		if sec, ok := settingsSection[p[2]]; ok {
			return app + "/settings#" + sec, true
		}
		switch p[2] {
		case "promote", "redeploy", "cancel", "rollback":
			return app + "/deployments", true
		case "databases":
			return app + "/databases", true
		}
	}
	return "", false
}
