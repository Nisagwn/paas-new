package web

import (
	"testing"

	"github.com/nisagwn/paas/internal/store"
)

// Every refusal of store.RolloutSettings.Validate has a Turkish message.
func TestTranslateRolloutSettings(t *testing.T) {
	for name, edit := range map[string]func(*store.RolloutSettings){
		"mode":     func(s *store.RolloutSettings) { s.Mode = "x" },
		"count":    func(s *store.RolloutSettings) { s.Steps = []int{100} },
		"order":    func(s *store.RolloutSettings) { s.Steps = []int{50, 10, 100} },
		"step":     func(s *store.RolloutSettings) { s.StepSeconds = 1 },
		"guard":    func(s *store.RolloutSettings) { s.GuardSeconds = 1 },
		"error":    func(s *store.RolloutSettings) { s.MaxErrorPct = 0 },
		"increase": func(s *store.RolloutSettings) { s.MaxErrorIncreasePct = -1 },
		"p95":      func(s *store.RolloutSettings) { s.MaxP95Ms = -1 },
		"factor":   func(s *store.RolloutSettings) { s.MaxP95Factor = .5 },
		"requests": func(s *store.RolloutSettings) { s.MinRequests = 0 },
	} {
		s := store.DefaultRolloutSettings()
		edit(&s)
		err := s.Validate()
		if err == nil {
			t.Errorf("%s: accepted", name)
		} else if got := tr(err.Error()); got == err.Error() {
			t.Errorf("%s: %q is not translated", name, got)
		}
	}
}
