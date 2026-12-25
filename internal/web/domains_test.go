package web_test

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/nisagwn/paas/internal/auth"
	"github.com/nisagwn/paas/internal/domains"
	"github.com/nisagwn/paas/internal/store"
	"github.com/nisagwn/paas/internal/testdb"
	"github.com/nisagwn/paas/internal/web"
)

type domainUI struct {
	*ui
	checks *domains.Verifier
}

func setupDomains(t *testing.T) *domainUI {
	st := testdb.Open(t)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	checks := &domains.Verifier{Store: st, Domain: "paas.test", Mode: domains.ModeSkip, Log: log}
	s := &web.Server{
		Store: st, Sessions: auth.New(token), Domain: "paas.test", Log: log,
		Domains: checks,
	}
	srv := httptest.NewServer(s.Handler())
	t.Cleanup(srv.Close)
	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	return &domainUI{ui: &ui{t: t, st: st, srv: srv, client: client}, checks: checks}
}

func TestDomainForms(t *testing.T) {
	u := setupDomains(t)
	u.login()
	ctx := context.Background()
	app, _ := u.st.CreateApp(ctx, "blog", "nisagwn/blog", "main")

	code, body, _ := u.get("/apps/blog/settings")
	if code != 200 || !strings.Contains(body, "Alan adları") || !strings.Contains(body, "Henüz alan adı yok.") {
		t.Fatalf("app page: %d", code)
	}
	csrf := u.csrf("/apps/blog/settings")

	// CSRF and same-origin are required.
	if code, _, _ := u.post("/apps/blog/domains", url.Values{"hostname": {"www.example.com"}}, "self"); code != http.StatusForbidden {
		t.Fatalf("add without CSRF: %d", code)
	}
	if code, _, _ := u.post("/apps/blog/domains", url.Values{"hostname": {"www.example.com"}, "csrf": {csrf}}, "https://evil.example"); code != http.StatusForbidden {
		t.Fatalf("cross-origin add: %d", code)
	}

	// Invalid hostnames are explained on the page.
	code, body, _ = u.post("/apps/blog/domains", url.Values{"hostname": {"x.paas.test"}, "csrf": {csrf}}, "self")
	if code != http.StatusBadRequest || !strings.Contains(body, "platforma ait") {
		t.Fatalf("platform hostname: %d", code)
	}

	code, _, h := u.post("/apps/blog/domains", url.Values{"hostname": {"www.example.com"}, "csrf": {csrf}}, "self")
	if code != http.StatusSeeOther || h.Get("Location") != "/apps/blog/settings?ok=domain#custom-domains" {
		t.Fatalf("add: %d %q", code, h.Get("Location"))
	}
	d, err := u.st.GetDomain(ctx, app.ID, "www.example.com")
	if err != nil || d.Status != store.DomainVerified || !d.Routed {
		t.Fatalf("stored domain: %+v %v", d, err)
	}

	// The page lists it with its status and the DNS records to create.
	_, body, _ = u.get("/apps/blog/settings")
	for _, want := range []string{"www.example.com", "s-verified", "İlk canlı deploy bekleniyor",
		"_paas-challenge.www.example.com", d.Token, "blog.paas.test", "Alan adları güncellendi."} {
		if want == "Alan adları güncellendi." {
			_, body, _ = u.get("/apps/blog/settings?ok=domain")
		}
		if !strings.Contains(body, want) {
			t.Errorf("app page lacks %q", want)
		}
	}

	// A new domain is checked every minute, one pending for a day every hour;
	// the reasons are in Turkish.
	d.Status, d.Routed, d.VerifiedAt, d.VerifiedBy = store.DomainPending, false, nil, ""
	d.Error = "no CNAME record; TXT _paas-challenge.www.example.com: no such host"
	if _, err := u.st.SaveDomainCheck(ctx, d); err != nil {
		t.Fatal(err)
	}
	_, body, _ = u.get("/apps/blog/settings")
	mustContain(t, "pending domain", body, "CNAME kaydı yok; TXT _paas-challenge.www.example.com: böyle bir kayıt yok", "her dakika kontrol edilir")
	u.checks.Now = func() time.Time { return time.Now().Add(25 * time.Hour) }
	_, body, _ = u.get("/apps/blog/settings")
	mustContain(t, "old pending domain", body, "saatte bir kontrol edilir")
	mustNotContain(t, "old pending domain", body, "her dakika")

	// htmx gets the fragment back.
	req, _ := http.NewRequest("POST", u.srv.URL+"/apps/blog/domains/verify",
		strings.NewReader(url.Values{"hostname": {"www.example.com"}, "csrf": {csrf}}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", u.srv.URL)
	req.Header.Set("HX-Request", "true")
	resp, err := u.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || !strings.HasPrefix(strings.TrimSpace(string(b)), `<div id="domains-card"`) {
		t.Fatalf("htmx verify: %d\n%s", resp.StatusCode, b)
	}

	code, _, _ = u.post("/apps/blog/domains/delete", url.Values{"hostname": {"www.example.com"}, "csrf": {csrf}}, "self")
	if code != http.StatusSeeOther {
		t.Fatalf("delete: %d", code)
	}
	if _, err := u.st.GetDomain(ctx, app.ID, "www.example.com"); err == nil {
		t.Fatal("domain not deleted")
	}
	if code, _, _ := u.post("/apps/blog/domains/delete", url.Values{"hostname": {"www.example.com"}, "csrf": {csrf}}, "self"); code != http.StatusNotFound {
		t.Fatalf("delete missing: %d", code)
	}
}
