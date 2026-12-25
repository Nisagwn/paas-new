package deploy

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	networkingv1 "k8s.io/api/networking/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// The activator asks Backend for every request of a sleeping deployment,
// and anybody can send it any Host header. Listing the Ingresses of all app
// namespaces per request would let visitors use up the API server budget of
// the whole control plane, so:
//
//   - hostRoutes remembers which Ingress serves a host. It is filled by
//     every Ingress this process applies and by a listing that at most one
//     request runs at a time, and never again within routeRefreshGap;
//   - a remembered Ingress is read again before it is used, so a moved or
//     deleted route is never served from memory;
//   - memo shares one lookup between concurrent requests for a host and
//     keeps its result for backendTTL.
const (
	routeRefreshGap = 5 * time.Second
	backendTTL      = time.Second
	// lookupTimeout bounds a shared lookup, which outlives its callers.
	lookupTimeout = 30 * time.Second
	// handoverGrace: after a wake the ingress controller needs a moment to
	// see the new endpoints; until then requests still reach the activator.
	handoverGrace = 30 * time.Second
)

type routeRef struct {
	ns, name string // the Ingress
	learned  time.Time
}

// hostRoutes is the host → Ingress table. The zero value is ready.
type hostRoutes struct {
	mu      sync.Mutex
	byHost  map[string]routeRef
	listed  time.Time // end of the last listing
	err     error     // its error
	running chan struct{}
}

func (h *hostRoutes) get(host string) (routeRef, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	r, ok := h.byHost[host]
	return r, ok
}

// learn records the hosts of an Ingress this process just applied.
func (h *hostRoutes) learn(ing *networkingv1.Ingress) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.byHost == nil {
		h.byHost = map[string]routeRef{}
	}
	for _, r := range ing.Spec.Rules {
		if r.Host != "" {
			h.byHost[strings.ToLower(r.Host)] = routeRef{ing.Namespace, ing.Name, time.Now()}
		}
	}
}

// forget drops host unless it was recorded again since ref was read.
func (h *hostRoutes) forget(host string, ref routeRef) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.byHost[host] == ref {
		delete(h.byHost, host)
	}
}

// refresh lists the routes again, or waits for the listing already running.
// Within routeRefreshGap of the last listing it does nothing. The error is
// that of the last listing. list returns what it found even with an error.
func (h *hostRoutes) refresh(ctx context.Context, list func(context.Context) (map[string]routeRef, error)) error {
	h.mu.Lock()
	if h.running == nil && !h.listed.IsZero() && time.Since(h.listed) < routeRefreshGap {
		defer h.mu.Unlock()
		return h.err
	}
	done := h.running
	if done == nil {
		done = make(chan struct{})
		h.running = done
		go func() {
			start := time.Now()
			lctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), lookupTimeout)
			defer cancel()
			found, err := list(lctx)
			h.mu.Lock()
			for host, ref := range h.byHost {
				// Learned during the listing, or perhaps in the part that failed.
				if _, ok := found[host]; ref.learned.After(start) || (err != nil && !ok) {
					found[host] = ref
				}
			}
			h.byHost, h.err, h.listed, h.running = found, err, time.Now(), nil
			h.mu.Unlock()
			close(done)
		}()
	}
	h.mu.Unlock()
	select {
	case <-done:
		h.mu.Lock()
		defer h.mu.Unlock()
		return h.err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// listRoutes reads the Ingresses of every app namespace. A namespace that
// cannot be read does not hide the routes of the others.
func (k *Kubernetes) listRoutes(ctx context.Context) (map[string]routeRef, error) {
	out := map[string]routeRef{}
	names, err := k.AppNamespaces(ctx)
	if err != nil {
		return out, err
	}
	var errs []error
	for _, ns := range names {
		list, err := k.client.NetworkingV1().Ingresses(ns).List(ctx, metav1.ListOptions{
			LabelSelector: LabelManagedBy + "=" + ManagedBy,
		})
		if err != nil {
			errs = append(errs, fmt.Errorf("ingresses %s: %w", ns, err))
			continue
		}
		for _, ing := range list.Items {
			for _, r := range ing.Spec.Rules {
				host := strings.ToLower(r.Host)
				if _, dup := out[host]; host != "" && !dup {
					out[host] = routeRef{ns: ing.Namespace, name: ing.Name}
				}
			}
		}
	}
	return out, errors.Join(errs...)
}

// errStaleRoute: the remembered Ingress does not serve the host any more.
var errStaleRoute = errors.New("route moved")

// routeWorkload reads the Ingress ref and the deployment host points at.
func (k *Kubernetes) routeWorkload(ctx context.Context, ref routeRef, host string) (Workload, error) {
	ing, err := k.client.NetworkingV1().Ingresses(ref.ns).Get(ctx, ref.name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) || (err == nil && ing.Labels[LabelManagedBy] != ManagedBy) {
		return Workload{}, errStaleRoute
	}
	if err != nil {
		return Workload{}, fmt.Errorf("ingress %s/%s: %w", ref.ns, ref.name, err)
	}
	for _, r := range ing.Spec.Rules {
		if !strings.EqualFold(r.Host, host) || r.HTTP == nil {
			continue
		}
		for _, p := range r.HTTP.Paths {
			if p.Backend.Service == nil {
				continue
			}
			dep, err := k.managedDeployment(ctx, ing.Namespace, p.Backend.Service.Name)
			if err != nil {
				return Workload{}, err
			}
			w := workloadOf(dep)
			w.AtActivator, err = k.atActivator(ctx, w)
			return w, err
		}
	}
	return Workload{}, errStaleRoute
}

// atActivator reports whether the ingress controller may send w's requests
// to the activator: w sleeps, its Service still has the activator's
// endpoints (being put to sleep or woken right now), or it had them until a
// moment ago.
func (k *Kubernetes) atActivator(ctx context.Context, w Workload) (bool, error) {
	here := w.Sleeping
	if !here {
		_, err := k.client.DiscoveryV1().EndpointSlices(w.Namespace).Get(ctx, activatorSliceName(w.Name), metav1.GetOptions{})
		if err != nil && !apierrors.IsNotFound(err) {
			return false, fmt.Errorf("activator endpoints %s: %w", w.Key(), err)
		}
		here = err == nil
	}
	if here {
		k.handovers.mark(w.Key())
		return true, nil
	}
	return k.handovers.recent(w.Key()), nil
}

// handovers remembers when a workload last had the activator's endpoints.
type handovers struct {
	mu sync.Mutex
	at map[string]time.Time
}

func (h *handovers) mark(key string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	now := time.Now()
	if h.at == nil {
		h.at = map[string]time.Time{}
	}
	for k, t := range h.at {
		if now.Sub(t) > handoverGrace {
			delete(h.at, k)
		}
	}
	h.at[key] = now
}

func (h *handovers) recent(key string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	t, ok := h.at[key]
	return ok && time.Since(t) <= handoverGrace
}

// memo shares one call per key between concurrent callers and keeps a
// successful result for a moment. The zero value is ready.
type memo[T any] struct {
	mu    sync.Mutex
	calls map[string]*memoCall[T]
}

type memoCall[T any] struct {
	done  chan struct{}
	val   T
	err   error
	until time.Time // zero while running
}

func (m *memo[T]) do(ctx context.Context, key string, ttl time.Duration, fn func(context.Context) (T, error)) (T, error) {
	m.mu.Lock()
	c := m.calls[key]
	if c != nil && !c.until.IsZero() && time.Now().After(c.until) {
		c = nil
	}
	if c == nil {
		if m.calls == nil {
			m.calls = map[string]*memoCall[T]{}
		}
		if len(m.calls) >= 256 {
			now := time.Now()
			for k, old := range m.calls {
				if !old.until.IsZero() && now.After(old.until) {
					delete(m.calls, k)
				}
			}
		}
		c = &memoCall[T]{done: make(chan struct{})}
		m.calls[key] = c
		go func() {
			// The call serves every waiting request, not only the first one.
			fctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), lookupTimeout)
			defer cancel()
			val, err := fn(fctx)
			m.mu.Lock()
			c.val, c.err, c.until = val, err, time.Now().Add(ttl)
			if err != nil && m.calls[key] == c {
				delete(m.calls, key)
			}
			m.mu.Unlock()
			close(c.done)
		}()
	}
	m.mu.Unlock()
	select {
	case <-c.done:
		return c.val, c.err
	case <-ctx.Done():
		var zero T
		return zero, ctx.Err()
	}
}

// reset forgets every result; calls still running are not reused either.
func (m *memo[T]) reset() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls = nil
}

// workloadChanged drops the remembered lookups after a change of a route
// or of a workload's sleeping state.
func (k *Kubernetes) workloadChanged() {
	k.backends.reset()
	k.podAddrs.reset()
}
