package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/nisagwn/paas/internal/api"
	"github.com/nisagwn/paas/internal/auth"
	"github.com/nisagwn/paas/internal/notify"
	"github.com/nisagwn/paas/internal/store"
)

// Faz 21: the rollout panel of the app page (templates/rollout.html):
// progress through the canary steps, both sides' 5xx rate and p95, the
// actions (Hemen tamamla / Durdur / Sürdür / Geri al) and the settings form.

var rolloutStateLabels = map[string]string{
	store.RolloutRunning:    "Sürüyor",
	store.RolloutPaused:     "Duraklatıldı",
	store.RolloutPromoted:   "Tamamlandı",
	store.RolloutRolledBack: "Geri alındı",
	store.RolloutAborted:    "Durduruldu",
	store.RolloutSuperseded: "Yerini yenisi aldı",
}

var rolloutModeLabels = map[string]string{
	store.RolloutInstant: "Anında",
	store.RolloutGuarded: "İzlemeli geçiş",
	store.RolloutCanary:  "Kademeli (canary)",
}

var rolloutActionLabels = map[string]string{
	"start": "Başladı", "advance": "İlerledi", "promote": "Tamamlandı", "rollback": "Geri alındı",
	"abort": "Durduruldu", "pause": "Duraklatıldı", "resume": "Sürdürüldü", "supersede": "Yerini yenisi aldı",
}

// rolloutBadge maps a state to an existing badge colour class.
var rolloutBadge = map[string]string{
	store.RolloutRunning:    "s-building",
	store.RolloutPaused:     "s-verified",
	store.RolloutPromoted:   "s-ready",
	store.RolloutRolledBack: "s-failed",
	store.RolloutAborted:    "s-failed",
	store.RolloutSuperseded: "s-retired",
}

// rolloutMessages translate store.RolloutSettings.Validate; limits given in
// seconds are shown in the form's minutes.
var rolloutMessages = map[string]string{
	`mode must be "instant", "guarded" or "canary"`:                                                                        "Biçim Anında, İzlemeli geçiş ya da Kademeli olmalı.",
	fmt.Sprintf("steps must have 2 to %d weights, e.g. 10,50,100", store.MaxCanarySteps):                                   fmt.Sprintf("Adımlar 2 ile %d arasında yüzdeden oluşmalı, ör. 10,50,100.", store.MaxCanarySteps),
	"steps must be strictly increasing percentages between 1 and 99, ending with 100":                                      "Adımlar 1 ile 99 arasında, giderek artan yüzdeler olmalı ve 100 ile bitmeli.",
	fmt.Sprintf("step_seconds must be between %d and %d (metrics are collected per minute)", rolloutMinSec, rolloutMaxSec): fmt.Sprintf("Adım süresi %d ile %d dakika arasında olmalı (metrikler dakikalık toplanır).", rolloutMinSec/60, rolloutMaxSec/60),
	fmt.Sprintf("guard_seconds must be between %d and %d", rolloutMinSec, rolloutMaxSec):                                   fmt.Sprintf("İzleme süresi %d ile %d dakika arasında olmalı.", rolloutMinSec/60, rolloutMaxSec/60),
	"max_error_pct must be in (0, 100]":                                                                                    "En fazla 5xx oranı 0'dan büyük, en çok 100 olmalı.",
	"max_error_increase_pct must be in [0, 100]":                                                                           "Production'dan en fazla fark 0 ile 100 arasında olmalı.",
	"max_p95_ms must be between 0 (off) and 600000":                                                                        "En fazla p95 0 (kapalı) ile 600000 ms arasında olmalı.",
	"max_p95_factor must be 0 (off) or between 1 and 100":                                                                  "p95 çarpanı 0 (kapalı) ya da 1 ile 100 arasında olmalı.",
	"min_requests must be between 1 and 1000000":                                                                           "En az istek sayısı 1 ile 1000000 arasında olmalı.",
}

const (
	rolloutMinSec = int(store.MinRolloutStep / time.Second)
	rolloutMaxSec = int(store.MaxRolloutStep / time.Second)
)

func init() {
	for k, v := range rolloutMessages {
		normMessages[norm(k)] = v
	}
	funcs["rolloutState"] = label(rolloutStateLabels)
	funcs["rolloutMode"] = label(rolloutModeLabels)
	funcs["rolloutAction"] = label(rolloutActionLabels)
	funcs["rolloutBadge"] = label(rolloutBadge)
	funcs["errPct"] = func(s store.RolloutSample) string {
		if s.Requests == 0 {
			return "—"
		}
		return fmt.Sprintf("%%%.1f", s.ErrorPct())
	}
	funcs["p95"] = func(s store.RolloutSample) string {
		if s.P95Ms == nil {
			return "—"
		}
		return fmt.Sprintf("%.0f ms", *s.P95Ms)
	}
	funcs["seconds"] = func(n int64) string { return shortDuration(time.Duration(n) * time.Second) }
	funcs["stepsText"] = store.FormatSteps
	funcs["minutes"] = func(sec int) string { return strconv.FormatFloat(float64(sec)/60, 'f', -1, 64) }
}

type rolloutStep struct {
	Weight        int
	Done, Current bool
}

// rolloutForm is the settings form as text, durations in minutes.
type rolloutForm struct {
	Mode, Steps, StepMinutes, GuardMinutes string
	MaxErrorPct, MaxErrorIncreasePct       string
	MaxP95Ms, MaxP95Factor, MinRequests    string
	// Open keeps the form unfolded after an error.
	Open bool
}

func rolloutFormOf(s store.RolloutSettings) rolloutForm {
	f := func(v float64) string { return strconv.FormatFloat(v, 'f', -1, 64) }
	return rolloutForm{Mode: s.Mode, Steps: store.FormatSteps(s.Steps),
		StepMinutes: f(float64(s.StepSeconds) / 60), GuardMinutes: f(float64(s.GuardSeconds) / 60),
		MaxErrorPct: f(s.MaxErrorPct), MaxErrorIncreasePct: f(s.MaxErrorIncreasePct),
		MaxP95Ms: strconv.Itoa(s.MaxP95Ms), MaxP95Factor: f(s.MaxP95Factor), MinRequests: strconv.Itoa(s.MinRequests)}
}

// submittedRolloutForm is the form as typed. Decimal commas become points:
// a number input shows nothing else.
func submittedRolloutForm(r *http.Request) rolloutForm {
	num := func(field string) string {
		return strings.TrimSpace(strings.ReplaceAll(r.PostFormValue(field), ",", "."))
	}
	return rolloutForm{Mode: r.PostFormValue("mode"), Steps: r.PostFormValue("steps"),
		StepMinutes: num("step_minutes"), GuardMinutes: num("guard_minutes"),
		MaxErrorPct: num("max_error_pct"), MaxErrorIncreasePct: num("max_error_increase_pct"),
		MaxP95Ms: num("max_p95_ms"), MaxP95Factor: num("max_p95_factor"), MinRequests: num("min_requests"), Open: true}
}

// rolloutPanel is the data of the rollout panel.
type rolloutPanel struct {
	api.RolloutStatus
	// Form is the settings form: the stored settings, or what was typed
	// after an error.
	Form rolloutForm
	// Steps of the active canary, for the progress bar.
	Steps []rolloutStep
	// Recent are the finished rollouts (at most 5).
	Recent []api.RolloutView
	// ByDeployment: the latest rollout state of each new deployment, for
	// the deployment list.
	ByDeployment map[int64]store.Rollout
}

func (s *Server) rolloutPanel(ctx context.Context, app store.App) (*rolloutPanel, error) {
	st, err := api.LoadRolloutStatus(ctx, s.Store, app, s.Scheme, s.Domain, time.Now())
	if err != nil {
		return nil, err
	}
	p := &rolloutPanel{RolloutStatus: st, Form: rolloutFormOf(st.Settings), ByDeployment: map[int64]store.Rollout{}}
	for _, r := range st.Recent {
		if _, seen := p.ByDeployment[r.ToDeploymentID]; !seen {
			p.ByDeployment[r.ToDeploymentID] = r.Rollout
		}
		if !r.Active() && len(p.Recent) < 5 {
			p.Recent = append(p.Recent, r)
		}
	}
	if a := st.Active; a != nil && a.Mode == store.RolloutCanary {
		for i, w := range a.Settings.Steps {
			p.Steps = append(p.Steps, rolloutStep{Weight: w, Done: i < a.Step, Current: i == a.Step})
		}
	}
	return p, nil
}

// rolloutAction serves the panel's buttons.
func (s *Server) rolloutAction(w http.ResponseWriter, r *http.Request) {
	app, ok := s.loadApp(w, r)
	if !ok {
		return
	}
	action := r.PathValue("action")
	switch action {
	case store.ActionPromote, store.ActionPause, store.ActionResume, store.ActionRollback, store.ActionAbort:
	default:
		s.errorPage(w, r, http.StatusNotFound, "Sayfa bulunamadı.")
		return
	}
	me, _ := auth.From(r.Context())
	ro, err := api.RolloutAction(r.Context(), s.Store, s.Router, app, action, me.Login)
	if err == nil || errors.Is(err, api.ErrRouteSync) {
		s.productionChanged(r, notify.RolloutProductionTarget(ro), notify.ReasonRollout)
	}
	switch {
	case errors.Is(err, api.ErrRouteSync):
		s.Log.Error("rollout action: route sync", "app", app.Name, "err", err)
		s.renderTabOf(w, r, app, http.StatusBadGateway, tabOverview, "Kaydedildi ama yönlendirme güncellenemedi; otomatik olarak tekrar denenecek.", nil)
		return
	case errors.Is(err, store.ErrNotFound):
		s.renderTabOf(w, r, app, http.StatusNotFound, tabOverview, "Süren bir yayın yok; sayfa güncel olmayabilir.", nil)
		return
	case errors.Is(err, store.ErrInvalid), errors.Is(err, store.ErrStale):
		s.renderTabOf(w, r, app, http.StatusConflict, tabOverview, "Yayının durumu bu sırada değişti; sayfayı yenileyip tekrar dene.", nil)
		return
	case errors.Is(err, store.ErrRetired), errors.Is(err, store.ErrNotReady):
		s.renderTabOf(w, r, app, http.StatusConflict, tabOverview, "Hedef deploy artık çalışmıyor.", nil)
		return
	case err != nil:
		s.internalError(w, r, err)
		return
	}
	s.Log.Info("rollout action", "app", app.Name, "action", action, "via", "web")
	redirect(w, r, "/apps/"+app.Name+"?ok=rollout#rollout")
}

// rolloutSettings saves the settings form.
func (s *Server) rolloutSettings(w http.ResponseWriter, r *http.Request) {
	app, ok := s.loadApp(w, r)
	if !ok {
		return
	}
	cur, err := s.Store.GetRolloutSettings(r.Context(), app.ID)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	next, msg := parseRolloutForm(r, cur)
	if msg == "" {
		if err := next.Validate(); err != nil {
			msg = "Geçersiz ayar: " + tr(err.Error())
		}
	}
	if msg != "" {
		s.renderTabOf(w, r, app, http.StatusBadRequest, tabSettings, msg, func(v *appDetail) {
			v.Rollout.Form = submittedRolloutForm(r)
		})
		return
	}
	if _, err := s.Store.SetRolloutSettings(r.Context(), app.ID, next); err != nil {
		s.internalError(w, r, err)
		return
	}
	s.Log.Info("rollout settings", "app", app.Name, "mode", next.Mode, "via", "web")
	redirect(w, r, "/apps/"+app.Name+"/settings?ok=rollout-settings#rollout")
}

// parseRolloutForm reads the form; durations are in minutes there.
func parseRolloutForm(r *http.Request, s store.RolloutSettings) (store.RolloutSettings, string) {
	s.Mode = r.PostFormValue("mode")
	steps, err := store.ParseSteps(r.PostFormValue("steps"))
	if err != nil {
		return s, "Adımlar virgülle ayrılmış yüzdeler olmalı, örneğin 10,50,100."
	}
	s.Steps = steps
	num := func(field string, dst *float64) bool {
		v := strings.TrimSpace(strings.ReplaceAll(r.PostFormValue(field), ",", "."))
		if v == "" {
			return true
		}
		f, err := strconv.ParseFloat(v, 64)
		if err != nil {
			return false
		}
		*dst = f
		return true
	}
	stepMin, guardMin := float64(s.StepSeconds)/60, float64(s.GuardSeconds)/60
	p95, minReq := float64(s.MaxP95Ms), float64(s.MinRequests)
	for _, f := range []struct {
		name string
		dst  *float64
	}{
		{"step_minutes", &stepMin}, {"guard_minutes", &guardMin}, {"max_error_pct", &s.MaxErrorPct},
		{"max_error_increase_pct", &s.MaxErrorIncreasePct}, {"max_p95_ms", &p95}, {"max_p95_factor", &s.MaxP95Factor},
		{"min_requests", &minReq},
	} {
		if !num(f.name, f.dst) {
			return s, "Sayısal alanlara yalnızca sayı yazılabilir."
		}
	}
	s.StepSeconds, s.GuardSeconds = int(stepMin*60), int(guardMin*60)
	s.MaxP95Ms, s.MinRequests = int(p95), int(minReq)
	return s, ""
}
