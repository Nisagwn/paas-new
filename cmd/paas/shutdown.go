package main

import (
	"context"
	"log/slog"
	"net/http"
	"sync"
	"time"
)

// httpGrace is how long requests in progress may take once shutdown starts.
const httpGrace = 15 * time.Second

// closeServers shuts the servers down side by side: they stop listening at
// once, requests in progress get grace, and what is left then (a stream
// proxied by the activator) is cut off. Shutdown alone would leave those
// connections open while the worker finishes its deployments, up to
// PAAS_DEPLOY_TIMEOUT. Nil servers are skipped.
func closeServers(log *slog.Logger, grace time.Duration, servers ...*http.Server) {
	ctx, cancel := context.WithTimeout(context.Background(), grace)
	defer cancel()
	var wg sync.WaitGroup
	for _, srv := range servers {
		if srv == nil {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := srv.Shutdown(ctx); err != nil {
				log.Warn("http shutdown: closing open connections", "addr", srv.Addr, "err", err)
				srv.Close()
			}
		}()
	}
	wg.Wait()
}
