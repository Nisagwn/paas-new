package deploy

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nisagwn/paas/internal/store"
)

// A followed runtime log outlives the timeout of ordinary API requests.
func TestRuntimeLogsOutliveRequestTimeout(t *testing.T) {
	old := requestTimeout
	requestTimeout = 300 * time.Millisecond
	defer func() { requestTimeout = old }()

	const lines = 10 // one per 100 ms: three times the request timeout
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/pods") {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"kind":"PodList","apiVersion":"v1","items":[{"metadata":{"name":"web-1"}}]}`)
			return
		}
		for i := range lines {
			fmt.Fprintln(w, "line", i)
			w.(http.Flusher).Flush()
			time.Sleep(100 * time.Millisecond)
		}
	}))
	defer srv.Close()
	kubeconfig := filepath.Join(t.TempDir(), "config")
	cfg := fmt.Sprintf(`{"apiVersion":"v1","kind":"Config","current-context":"c",
		"clusters":[{"name":"c","cluster":{"server":%q}}],
		"contexts":[{"name":"c","context":{"cluster":"c","user":"u"}}],"users":[{"name":"u","user":{}}]}`, srv.URL)
	if err := os.WriteFile(kubeconfig, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	client, err := NewClient(kubeconfig)
	if err != nil {
		t.Fatal(err)
	}
	logs, err := NewStreamClient(kubeconfig)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	k := &Kubernetes{client: client, Logs: logs}
	d := store.Deployment{ID: 1, AppName: "blog", CommitSHA: strings.Repeat("a", 40)}
	if err := k.RuntimeLogs(context.Background(), d, true, 10, &out); err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(out.String(), "\n"); n != lines {
		t.Fatalf("%d lines, want %d", n, lines)
	}
}
