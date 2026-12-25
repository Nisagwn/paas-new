package api_test

import (
	"bytes"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nisagwn/paas/internal/api"
	"github.com/nisagwn/paas/internal/testdb"
)

// A deploy hook's token is a credential: the request log must not have it.
func TestRequestLogHidesHookToken(t *testing.T) {
	var buf bytes.Buffer
	srv := (&api.Server{Store: testdb.Open(t), Domain: domain, APIToken: token, WebhookSecret: secret,
		Log: slog.New(slog.NewTextHandler(&buf, nil))}).Handler()
	const hook = api.HookTokenPrefix + "topsecret"
	for _, p := range []string{"/api/hooks/deploy/" + hook, "//api/hooks//deploy/" + hook, "/api/hooks/deploy/" + hook + "/x",
		"/api/hooks/deploy/%70aas_hook_topsecret", "/healthz"} {
		srv.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "http://paas.test"+p, nil))
	}
	log := buf.String()
	if strings.Contains(log, "topsecret") {
		t.Fatalf("token in the log:\n%s", log)
	}
	if strings.Count(log, "/api/hooks/deploy/[redacted]") != 4 || !strings.Contains(log, "path=/healthz") {
		t.Fatalf("log:\n%s", log)
	}
}
