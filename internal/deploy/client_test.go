package deploy

import (
	"os"
	"path/filepath"
	"testing"
)

func TestRestConfigRateLimit(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config")
	os.WriteFile(path, []byte(`apiVersion: v1
kind: Config
current-context: c
contexts: [{name: c, context: {cluster: k, user: u}}]
clusters: [{name: k, cluster: {server: "http://127.0.0.1:1"}}]
users: [{name: u, user: {}}]
`), 0o600)
	cfg, err := restConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.QPS != 50 || cfg.Burst != 100 || cfg.Timeout != requestTimeout {
		t.Fatalf("qps %v burst %d timeout %s", cfg.QPS, cfg.Burst, cfg.Timeout)
	}
}
