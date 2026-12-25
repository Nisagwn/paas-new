package web_test

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/nisagwn/paas/internal/store"
)

// A form sent after the session ended leads to the sign-in page and back,
// instead of emptying the page (htmx) or showing a bare line of text.
func TestFormWithoutSessionSignsInAgain(t *testing.T) {
	f := setupF20(t, nil)
	anon := f.ui
	send := func(headers map[string]string) *http.Response {
		req, _ := http.NewRequest("POST", anon.srv.URL+"/apps/blog/redeploy", strings.NewReader("deployment_id=1"))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		resp, err := anon.client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp
	}
	want := "/login?next=" + url.QueryEscape("/apps/blog?x=1")
	page := anon.srv.URL + "/apps/blog?x=1"
	if r := send(map[string]string{"HX-Request": "true", "HX-Current-URL": page}); r.StatusCode != 401 || r.Header.Get("HX-Redirect") != want {
		t.Errorf("htmx: %d %q", r.StatusCode, r.Header.Get("HX-Redirect"))
	}
	if r := send(map[string]string{"Accept": "text/html,*/*", "Referer": page}); r.StatusCode != 303 || r.Header.Get("Location") != want {
		t.Errorf("browser: %d %q", r.StatusCode, r.Header.Get("Location"))
	}
	if r := send(map[string]string{"Accept": "text/html", "Referer": "https://evil.example/apps"}); r.Header.Get("Location") != "/login?next=%2F" {
		t.Errorf("other site: %q", r.Header.Get("Location"))
	}
	if r := send(nil); r.StatusCode != 401 {
		t.Errorf("script: %d", r.StatusCode)
	}
}

// The address of a form's answer opened again shows the page of the form.
func TestFormAddressesOpenTheirPage(t *testing.T) {
	f := setupF20(t, nil)
	for path, want := range map[string]string{
		"/apps":                          "/",
		"/apps/blog/hooks":               "/apps/blog/settings#hooks",
		"/apps/blog/protection/share":    "/apps/blog/settings#protection",
		"/apps/blog/env/bulk":            "/apps/blog/settings#env",
		"/apps/blog/domains":             "/apps/blog/settings#custom-domains",
		"/apps/blog/redeploy":            "/apps/blog/deployments",
		"/apps/blog/databases/db/reveal": "/apps/blog/databases",
		"/teams/web/members":             "/teams/web#members",
	} {
		if code, _, h := f.owner.get(path); code != http.StatusSeeOther || h.Get("Location") != want {
			t.Errorf("GET %s: %d %q, want %q", path, code, h.Get("Location"), want)
		}
	}
	for _, path := range []string{"/nope", "/apps/blog/nope", "/teams/web/nope"} {
		if code, _, _ := f.owner.get(path); code != http.StatusNotFound {
			t.Errorf("GET %s: %d, want 404", path, code)
		}
	}
	// Every settings section a redirect names exists.
	_, body, _ := f.owner.get("/apps/blog/settings")
	for _, id := range []string{"env", "custom-domains", "hooks", "protection", "rollout", "processes", "danger"} {
		mustContain(t, "settings", body, `id="`+id+`"`)
	}
}

// Production and its rollback target stay visible behind a long list of
// newer previews.
func TestProductionOlderThanTheList(t *testing.T) {
	f := setupF20(t, nil)
	ctx := context.Background()
	run := func(n int, branch string) store.Deployment {
		t.Helper()
		if _, _, err := f.st.EnqueueDeployment(ctx, f.app.ID, fmt.Sprintf("%040x", n), branch, ""); err != nil {
			t.Fatal(err)
		}
		d, err := f.st.ClaimNext(ctx)
		if err != nil {
			t.Fatal(err)
		}
		alias := []store.AliasSpec{{Hostname: branch + "-blog.paas.test", Kind: store.AliasPreview, Branch: branch}}
		if branch == "main" {
			alias = append(alias, store.AliasSpec{Hostname: "blog.paas.test", Kind: store.AliasProduction, Branch: branch})
		}
		if err := f.st.MarkReady(ctx, d, alias); err != nil {
			t.Fatal(err)
		}
		return d
	}
	previous, live := run(1, "main"), run(2, "main")
	for n := 3; n < 56; n++ {
		run(n, "feature")
	}
	_, body, _ := f.owner.get("/apps/blog")
	mustContain(t, "overview", body, "https://blog.paas.test", fmt.Sprintf(`href="/deployments/%d"`, live.ID),
		`action="/apps/blog/rollback"`, fmt.Sprintf(`name="deployment_id" value="%d"`, previous.ID))
	if strings.Contains(body, "Henüz yayında değil") {
		t.Error("a live project is shown as not deployed")
	}
}
