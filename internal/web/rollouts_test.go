package web_test

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/nisagwn/paas/internal/store"
)

func TestRolloutPanel(t *testing.T) {
	u := setup(t)
	u.login()
	ctx := context.Background()
	u.post("/apps", url.Values{"name": {"blog"}, "repo": {"nisagwn/blog"}, "csrf": {u.csrf("/")}}, "self")
	app, _ := u.st.GetAppByName(ctx, "blog")
	ready := func(n int) store.Deployment {
		u.st.EnqueueDeployment(ctx, app.ID, sha(n), "main", "")
		d, err := u.st.ClaimNext(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err := u.st.MarkReady(ctx, d, []store.AliasSpec{
			{Hostname: "main-blog.paas.test", Kind: store.AliasPreview, Branch: "main"},
			{Hostname: "blog.paas.test", Kind: store.AliasProduction, Branch: "main"},
		}); err != nil {
			t.Fatal(err)
		}
		return d
	}
	ready(1)
	// The idle panel lives in Ayarlar; Genel only links to it.
	if _, body, _ := u.get("/apps/blog/settings"); !strings.Contains(body, "Şu an süren bir yayın yok") || !strings.Contains(body, "Anında") {
		t.Fatalf("idle panel:\n%s", body)
	}
	if _, body, _ := u.get("/apps/blog"); strings.Contains(body, "Şu an süren bir yayın yok") || !strings.Contains(body, `href="/apps/blog/settings#rollout"`) {
		t.Fatalf("idle panel:\n%s", body)
	}

	// Settings form: minutes and comma decimals; invalid values are refused.
	csrf := u.csrf("/apps/blog")
	form := url.Values{"csrf": {csrf}, "mode": {"canary"}, "steps": {"25, 100"}, "step_minutes": {"2"},
		"guard_minutes": {"10"}, "max_error_pct": {"2,5"}, "max_error_increase_pct": {"1"}, "max_p95_ms": {"0"},
		"max_p95_factor": {"2"}, "min_requests": {"20"}}
	if code, _, h := u.post("/apps/blog/rollout-settings", form, "self"); code != http.StatusSeeOther ||
		h.Get("Location") != "/apps/blog/settings?ok=rollout-settings#rollout" {
		t.Fatalf("settings: %d %v", code, h)
	}
	s, _ := u.st.GetRolloutSettings(ctx, app.ID)
	if s.Mode != store.RolloutCanary || store.FormatSteps(s.Steps) != "25,100" || s.StepSeconds != 120 || s.MaxErrorPct != 2.5 || s.MinRequests != 20 {
		t.Fatalf("stored: %+v", s)
	}
	// The error comes back in Turkish on Ayarlar, with the form open and
	// what was typed in it.
	bad := url.Values{"csrf": {csrf}, "mode": {"guarded"}, "steps": {"33,100"}, "step_minutes": {"1,5"}}
	code, body, _ := u.post("/apps/blog/rollout-settings", bad, "self")
	if code != http.StatusBadRequest {
		t.Fatalf("invalid settings: %d", code)
	}
	mustContain(t, "invalid settings", body, "Geçersiz ayar: Adım süresi 2 ile 1440 dakika arasında olmalı", `class="set-nav"`,
		"<details open>", `value="33,100"`, `value="1.5"`, `<option value="guarded" selected>`)
	_, body, _ = u.post("/apps/blog/rollout-settings", url.Values{"csrf": {csrf}, "mode": {"canary"}, "steps": {"on, yüz"}}, "self")
	mustContain(t, "unreadable steps", body, "Adımlar virgülle ayrılmış yüzdeler olmalı", `value="on, yüz"`)

	// A canary shows progress, both sides and the buttons; the deployment
	// list marks it.
	d2 := ready(2)
	_, body, _ = u.get("/apps/blog")
	// Genel refreshes as one block; the settings form is on Ayarlar only,
	// outside the card that polls that page.
	mustContain(t, "polled overview", body, `<div id="ov-live" hx-get="/apps/blog" hx-trigger="every 30s"`)
	mustNotContain(t, "polled overview", body, `id="ro-steps"`, `hx-select="#rollout-card"`)
	_, settings, _ := u.get("/apps/blog/settings")
	mustContain(t, "polled card", settings, `hx-get="/apps/blog/settings" hx-trigger="every 30s" hx-select="#rollout-card"`)
	if card, form := strings.Index(settings, `id="rollout-card"`), strings.Index(settings, `action="/apps/blog/rollout-settings"`); card < 0 ||
		form < card || strings.Count(settings[card:form], "<div")-strings.Count(settings[card:form], "</div>") != 0 {
		t.Fatalf("the settings form is inside the polled card:\n%s", settings[card:])
	}
	for _, want := range []string{"trafiğin %25 payını alıyor", "Hemen tamamla", ">Durdur<", ">Geri al<", "Canary %25", "Yeni deploy", "Sıradaki karar"} {
		if !strings.Contains(body, want) {
			t.Fatalf("panel lacks %q:\n%s", want, body)
		}
	}
	if code, _, h := u.post("/apps/blog/rollout/pause", url.Values{"csrf": {csrf}}, "self"); code != http.StatusSeeOther ||
		!strings.Contains(h.Get("Location"), "ok=rollout") {
		t.Fatalf("pause: %d", code)
	}
	if _, body, _ = u.get("/apps/blog"); !strings.Contains(body, ">Sürdür<") || !strings.Contains(body, "Duraklatıldı") {
		t.Fatal("paused panel")
	}
	if code, _, _ := u.post("/apps/blog/rollout/rollback", url.Values{"csrf": {csrf}}, "self"); code != http.StatusSeeOther {
		t.Fatalf("rollback: %d", code)
	}
	_, body, _ = u.get("/apps/blog")
	if !strings.Contains(body, "Canary geri alındı") {
		t.Fatalf("rolled back canary not marked:\n%s", body)
	}
	if _, body, _ = u.get("/apps/blog/settings"); !strings.Contains(body, "Şu an süren bir yayın yok") {
		t.Fatalf("settings after rollback:\n%s", body)
	}
	if code, _, _ := u.post("/apps/blog/rollout/promote", url.Values{"csrf": {csrf}}, "self"); code != http.StatusNotFound {
		t.Fatalf("no active rollout: %d", code)
	}
	if code, _, _ := u.post("/apps/blog/rollout/explode", url.Values{"csrf": {csrf}}, "self"); code != http.StatusNotFound {
		t.Fatalf("unknown action: %d", code)
	}
	r, _ := u.st.ListRollouts(ctx, app.ID, 1)
	if len(r) != 1 || r[0].ToDeploymentID != d2.ID || r[0].State != store.RolloutRolledBack {
		t.Fatalf("rollouts: %+v", r)
	}
}
