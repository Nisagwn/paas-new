package scale

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"slices"
	"strings"
	"time"
)

const (
	// HopHeader marks a request the activator re-sent through the ingress
	// controller. If it comes back to the activator, the controller still
	// routes to the activator, and LoopHeader tells the sender to retry.
	HopHeader  = "X-Paas-Activator"
	LoopHeader = "X-Paas-Activator-Loop"

	// MaxBody bounds the request body held in memory while waking.
	MaxBody = 10 << 20
)

// Activator receives requests for sleeping deployments: the Service of a
// sleeping deployment points here (deploy.Kubernetes.Sleep). It wakes the
// deployment, holds the request until a pod is ready and proxies it.
type Activator struct {
	Scaler  *Scaler
	Cluster Cluster
	// Upstream selects where a woken request goes: "" or "pod" proxies to
	// the pod IP (the control plane runs in the cluster); a URL such as
	// http://127.0.0.1:80 re-sends it through the ingress controller (the
	// control plane runs outside the cluster and cannot reach pod IPs).
	Upstream string
	// Timeout bounds waking plus proxying setup. Zero means 2 minutes.
	Timeout time.Duration
	// Limits over all requests together (limits.go); zero values take the
	// defaults. Requests beyond them get 503 with Retry-After.
	MaxWaiting  int
	MaxBuffered int64
	BodyTimeout time.Duration
	Log         *slog.Logger

	limits  limits
	ingress *url.URL
	proxy   *httputil.ReverseProxy
}

type targetKey struct{}

// bodyKey carries the request's *heldBody.
type bodyKey struct{}

// deadlineKey carries the time after which retryTransport stops retrying.
type deadlineKey struct{}

// Init validates Upstream and builds the proxy. Handler calls it.
func (a *Activator) Init() error {
	if a.Upstream != "" && a.Upstream != "pod" {
		u, err := url.Parse(a.Upstream)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return fmt.Errorf("activator upstream %q: want \"pod\" or an http(s) URL", a.Upstream)
		}
		a.ingress = u
	}
	base := http.DefaultTransport.(*http.Transport).Clone()
	// The ingress hop stays inside the platform; its certificate is the
	// wildcard for the app hosts, not for the address dialled.
	base.TLSClientConfig = &tls.Config{InsecureSkipVerify: true} //nolint:gosec
	a.proxy = &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			t := pr.In.Context().Value(targetKey{}).(*url.URL)
			pr.Out.URL.Scheme, pr.Out.URL.Host = t.Scheme, t.Host
			keepForwarded(pr)
			if a.ingress != nil {
				pr.Out.Header.Set(HopHeader, "1")
			}
		},
		Transport:     &retryTransport{base: base},
		FlushInterval: -1, // stream responses (SSE) as they come
		ModifyResponse: func(resp *http.Response) error {
			// Answered: the request is not sent again, only the response
			// (or the upgraded connection) goes on.
			if b, ok := resp.Request.Context().Value(bodyKey{}).(*heldBody); ok {
				b.drop()
			}
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			a.Log.Error("activator: proxy", "host", r.Host, "err", err)
			http.Error(w, "deployment woke up but did not answer", http.StatusBadGateway)
		},
	}
	return nil
}

// keepForwarded passes on what ReverseProxy drops before Rewrite: the
// forwarding headers Traefik set (the client's address, https) and the query
// as it was sent. SetXForwarded would replace them with this hop's values.
func keepForwarded(pr *httputil.ProxyRequest) {
	pr.Out.URL.RawQuery = pr.In.URL.RawQuery
	for _, h := range []string{"Forwarded", "X-Forwarded-For", "X-Forwarded-Host", "X-Forwarded-Proto"} {
		if v := pr.In.Header.Values(h); len(v) > 0 {
			pr.Out.Header[h] = slices.Clone(v)
		}
	}
	if ip, _, err := net.SplitHostPort(pr.In.RemoteAddr); err == nil {
		hops := append(pr.Out.Header.Values("X-Forwarded-For"), ip)
		pr.Out.Header.Set("X-Forwarded-For", strings.Join(hops, ", "))
	}
}

func (a *Activator) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get(HopHeader) != "" {
		// Our own re-sent request came back: the route still points here.
		w.Header().Set(LoopHeader, "1")
		http.Error(w, "waking up", http.StatusServiceUnavailable)
		return
	}
	if r.ContentLength != 0 {
		a.limitRead(w)
	}
	leave, ok := a.limits.wait(a.maxWaiting())
	if !ok {
		a.busy(w)
		return
	}
	defer leave()
	timeout := a.Timeout
	if timeout <= 0 {
		timeout = 2 * time.Minute
	}
	ctx, cancel := context.WithTimeout(r.Context(), timeout)
	defer cancel()

	host := r.Host
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	wl, err := backend(ctx, a.Cluster, host)
	if errors.Is(err, errNoRoute) {
		http.Error(w, "no deployment serves "+host, http.StatusNotFound)
		return
	}
	if err != nil {
		a.Log.Error("activator: route lookup", "host", host, "err", err)
		http.Error(w, "route lookup failed", http.StatusBadGateway)
		return
	}

	if !wl.Sleeping && !wl.AtActivator {
		// The ingress controller sends an awake deployment's requests to its
		// pods, through the protection check. Whoever asks here came by
		// another way, e.g. an app calling this port directly.
		a.Log.Debug("activator: deployment is awake, refusing", "host", host, "deployment", wl.Key())
		w.Header().Set("Retry-After", "1")
		http.Error(w, "this deployment is not served here", http.StatusServiceUnavailable)
		return
	}

	body, err := a.readBody(w, r)
	if err != nil {
		a.bodyError(w, err)
		return
	}
	defer body.drop()

	start := time.Now()
	if err := a.Scaler.Wake(ctx, wl); err != nil {
		a.Log.Error("activator: wake", "deployment", wl.Key(), "err", err)
		w.Header().Set("Retry-After", "5")
		http.Error(w, "deployment is waking up, try again shortly", http.StatusServiceUnavailable)
		return
	}
	target := a.ingress
	if target == nil {
		addr, err := a.Cluster.PodAddr(ctx, wl.Namespace, wl.Name)
		if err != nil {
			a.Log.Error("activator: pod address", "deployment", wl.Key(), "err", err)
			http.Error(w, "deployment has no ready pod", http.StatusBadGateway)
			return
		}
		target = &url.URL{Scheme: "http", Host: addr}
	}
	if wl.Sleeping {
		a.Log.Info("activator: serving woken request", "host", host, "deployment", wl.Key(),
			"wait_ms", time.Since(start).Milliseconds())
	}

	// Faz 20: the timeout bounds waking and connecting only. The proxied
	// request lives as long as the client's: a WebSocket (Upgrade, which
	// httputil.ReverseProxy tunnels) or an SSE stream that wakes a
	// deployment must not be cut when the timeout passes.
	leave()
	deadline, _ := ctx.Deadline()
	pctx, stop := context.WithCancel(r.Context())
	defer stop()
	expire := time.AfterFunc(time.Until(deadline), func() {
		// No retries from here on. An app that still has not taken the body
		// would keep it in memory for as long as it likes.
		body.drop()
		if body.sending() {
			stop()
		}
	})
	defer expire.Stop()
	pctx = context.WithValue(pctx, targetKey{}, target)
	pctx = context.WithValue(pctx, deadlineKey{}, deadline)
	pctx = context.WithValue(pctx, bodyKey{}, body)
	out := r.WithContext(pctx)
	out.Body, out.GetBody = http.NoBody, nil
	out.ContentLength, out.TransferEncoding = body.size, nil
	if body.size > 0 {
		out.GetBody = body.open // retryTransport opens one reader per attempt
	}
	a.proxy.ServeHTTP(w, out)
}

// retryTransport retries a request that looped back to the activator or
// could not connect: right after a wake the ingress controller or the pod
// may need a moment. It gives up when the request's context ends or the
// activator's timeout (deadlineKey) has passed.
type retryTransport struct {
	base http.RoundTripper
}

const retryPause = 100 * time.Millisecond

func (t *retryTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	for {
		req := r
		if r.GetBody != nil {
			b, err := r.GetBody()
			if err != nil {
				return nil, err
			}
			req = r.Clone(r.Context())
			req.Body = b
		}
		resp, err := t.base.RoundTrip(req)
		switch {
		case err == nil && resp.Header.Get(LoopHeader) == "":
			return resp, nil
		case err == nil:
			io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
		case !retryable(err):
			return nil, err
		}
		if dl, ok := r.Context().Value(deadlineKey{}).(time.Time); ok && !dl.IsZero() && time.Now().After(dl) {
			if err == nil {
				err = errors.New("route still points at the activator")
			}
			return nil, fmt.Errorf("%w (%v)", context.DeadlineExceeded, err)
		}
		select {
		case <-r.Context().Done():
			if err == nil {
				err = errors.New("route still points at the activator")
			}
			return nil, fmt.Errorf("%w (%v)", r.Context().Err(), err)
		case <-time.After(retryPause):
		}
	}
}

func retryable(err error) bool {
	var op *net.OpError
	return errors.As(err, &op) && op.Op == "dial" ||
		strings.Contains(err.Error(), "connection refused")
}
