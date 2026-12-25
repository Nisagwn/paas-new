package scale

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const prevHost = "1111111-blog.paas.test"

// limitedActivator serves a sleeping deployment whose pod is app.
func limitedActivator(t *testing.T, e *env, app http.HandlerFunc, tweak func(*Activator)) (*Activator, *httptest.Server) {
	t.Helper()
	e.cluster.Sleep(context.Background(), "app-blog", "d-1111111")
	pod := httptest.NewServer(app)
	e.cluster.podAddr = strings.TrimPrefix(pod.URL, "http://")
	a := &Activator{Scaler: e.s, Cluster: e.cluster, Upstream: "pod", Timeout: 5 * time.Second, Log: quiet}
	tweak(a)
	if err := a.Init(); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(a)
	t.Cleanup(func() { srv.CloseClientConnections(); srv.Close(); pod.CloseClientConnections(); pod.Close() })
	return a, srv
}

func (l *limits) now() (int, int64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.waiting, l.buffered
}

func waitIdle(t *testing.T, a *Activator) {
	t.Helper()
	waitFor(t, "limits released", func() bool { w, b := a.limits.now(); return w == 0 && b == 0 })
}

func echo(w http.ResponseWriter, r *http.Request) {
	b, err := io.ReadAll(r.Body)
	fmt.Fprintf(w, "%d %v", len(b), err)
}

func TestActivatorWaitingLimit(t *testing.T) {
	e := newEnv(t, false)
	e.cluster.wakeDelay = 500 * time.Millisecond
	a, srv := limitedActivator(t, e, echo, func(a *Activator) { a.MaxWaiting = 3 })

	type result struct {
		code  int
		retry string
	}
	results := make(chan result, 10)
	for range 10 {
		go func() {
			req, _ := http.NewRequest(http.MethodGet, srv.URL, nil)
			req.Host = prevHost
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Error(err)
				results <- result{}
				return
			}
			resp.Body.Close()
			results <- result{resp.StatusCode, resp.Header.Get("Retry-After")}
		}()
	}
	served, refused := 0, 0
	for range 10 {
		switch r := <-results; {
		case r.code == http.StatusOK:
			served++
		case r.code == http.StatusServiceUnavailable && r.retry != "":
			refused++
		default:
			t.Errorf("%+v", r)
		}
	}
	if served != 3 || refused != 7 {
		t.Fatalf("served %d, refused %d; want 3 and 7", served, refused)
	}
	waitIdle(t, a)
}

func TestActivatorBodyBudget(t *testing.T) {
	e := newEnv(t, false)
	e.cluster.wakeDelay = 500 * time.Millisecond
	a, srv := limitedActivator(t, e, echo, func(a *Activator) { a.MaxBuffered = 1 << 20 })

	first := make(chan string, 1)
	go func() {
		_, body := request(t, srv, prevHost, strings.Repeat("a", 700<<10))
		first <- body
	}()
	waitFor(t, "first body held", func() bool { _, b := a.limits.now(); return b == 700<<10 })
	resp, _ := request(t, srv, prevHost, strings.Repeat("b", 700<<10))
	if resp.StatusCode != http.StatusServiceUnavailable || resp.Header.Get("Retry-After") == "" {
		t.Fatalf("over the budget: %d", resp.StatusCode)
	}
	if got := <-first; got != fmt.Sprintf("%d <nil>", 700<<10) {
		t.Fatalf("first request: %q", got)
	}
	waitIdle(t, a)
}

// Bodies without a Content-Length arrive whole, up to MaxBody.
func TestActivatorChunkedBody(t *testing.T) {
	e := newEnv(t, false)
	a, srv := limitedActivator(t, e, echo, func(*Activator) {})
	for _, c := range []struct{ size, code int }{{1, 200}, {4 << 10, 200}, {300_000, 200}, {MaxBody, 200}, {MaxBody + 1, 413}} {
		for _, chunked := range []bool{true, false} {
			var body io.Reader = bytes.NewReader(make([]byte, c.size))
			if chunked {
				body = io.MultiReader(body) // hides the length
			}
			req, _ := http.NewRequest(http.MethodPost, srv.URL, body)
			req.Host = prevHost
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				if c.code == 413 {
					continue // the server closed the connection while we were sending
				}
				t.Fatal(err)
			}
			b, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if resp.StatusCode != c.code || (c.code == 200 && string(b) != fmt.Sprintf("%d <nil>", c.size)) {
				t.Fatalf("%d bytes (chunked %v): %d %q", c.size, chunked, resp.StatusCode, b)
			}
		}
	}
	waitIdle(t, a)
}

// A client that sends its body too slowly is cut off; only what it sent
// counts against the budget.
func TestActivatorSlowBody(t *testing.T) {
	e := newEnv(t, false)
	a, srv := limitedActivator(t, e, echo, func(a *Activator) { a.BodyTimeout = 300 * time.Millisecond })
	send := func(host string, length int) net.Conn {
		conn, err := net.Dial("tcp", strings.TrimPrefix(srv.URL, "http://"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { conn.Close() })
		conn.SetDeadline(time.Now().Add(5 * time.Second))
		fmt.Fprintf(conn, "POST / HTTP/1.1\r\nHost: %s\r\nContent-Length: %d\r\n\r\nabc", host, length)
		return conn
	}
	status := func(conn net.Conn) int {
		t.Helper()
		resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
		if err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode
	}
	conn := send(prevHost, 9_000_000)
	waitFor(t, "body started", func() bool { _, b := a.limits.now(); return b > 0 })
	if _, b := a.limits.now(); b > minChunk {
		t.Fatalf("%d bytes taken for 3 received", b)
	}
	if code := status(conn); code != http.StatusRequestTimeout {
		t.Fatalf("status %d, want 408", code)
	}
	// Short enough for the server to read the rest itself before it answers.
	if code := status(send(prevHost, 1000)); code != http.StatusRequestTimeout {
		t.Fatalf("short body: %d, want 408", code)
	}
	if code := status(send("unknown.paas.test", 1000)); code != http.StatusNotFound {
		t.Fatalf("refused early: %d, want 404", code)
	}
	if e.cluster.wakes.Load() != 0 {
		t.Fatal("woken for an incomplete request")
	}
	waitIdle(t, a)
}

// An SSE response to a POST outlives the body deadline and the activator's
// timeout, and holds neither a place nor the request's body.
func TestActivatorStreamHoldsNothing(t *testing.T) {
	e := newEnv(t, false)
	next := make(chan string)
	a, srv := limitedActivator(t, e, func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(200)
		w.(http.Flusher).Flush()
		for s := range next {
			fmt.Fprintf(w, "data: %s\n\n", s)
			w.(http.Flusher).Flush()
		}
	}, func(a *Activator) { a.Timeout, a.BodyTimeout = 300*time.Millisecond, 200*time.Millisecond })
	defer close(next)

	req, _ := http.NewRequest(http.MethodPost, srv.URL, strings.NewReader(strings.Repeat("q", 100<<10)))
	req.Host = prevHost
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	waitIdle(t, a)
	time.Sleep(600 * time.Millisecond)
	next <- "late"
	if line, err := bufio.NewReader(resp.Body).ReadString('\n'); err != nil || line != "data: late\n" {
		t.Fatalf("%q %v", line, err)
	}
}

// An app that never takes the body cannot keep it in memory.
func TestActivatorUnreadBodyReleased(t *testing.T) {
	e := newEnv(t, false)
	done := make(chan struct{})
	a, srv := limitedActivator(t, e, func(http.ResponseWriter, *http.Request) { <-done },
		func(a *Activator) { a.Timeout = 500 * time.Millisecond })
	defer close(done)
	resp, _ := request(t, srv, prevHost, strings.Repeat("x", MaxBody))
	if resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("status %d, want 502", resp.StatusCode)
	}
	waitIdle(t, a)
}

// A deployment that did not come from sleep is not served: the request did
// not pass the ingress controller and its protection check.
func TestActivatorRefusesAwakeDeployment(t *testing.T) {
	e := newEnv(t, false)
	hits := 0
	pod := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits++ }))
	defer pod.Close()
	e.cluster.podAddr = strings.TrimPrefix(pod.URL, "http://")
	srv := newActivator(t, e, "pod")
	resp, _ := request(t, srv, prevHost, "")
	if resp.StatusCode != http.StatusServiceUnavailable || resp.Header.Get("Retry-After") == "" || hits != 0 {
		t.Fatalf("awake: %d, %d hits", resp.StatusCode, hits)
	}
	// Just woken: requests still on their way here are served.
	e.cluster.Sleep(context.Background(), "app-blog", "d-1111111")
	for i := range 2 {
		if resp, _ := request(t, srv, prevHost, ""); resp.StatusCode != http.StatusOK {
			t.Fatalf("request %d after the wake: %d", i, resp.StatusCode)
		}
	}
}
