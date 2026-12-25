package deploy

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	networkingv1 "k8s.io/api/networking/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/nisagwn/paas/internal/store"
)

// calls counts the client's requests of one verb and resource.
func calls(cs *fake.Clientset, verb, resource string) int {
	n := 0
	for _, a := range cs.Actions() {
		if a.Matches(verb, resource) {
			n++
		}
	}
	return n
}

// restarted is k after a restart of the control plane: nothing remembered.
func restarted(k *Kubernetes) *Kubernetes {
	return &Kubernetes{client: k.client, env: k.env, cfg: k.cfg, q: k.q}
}

// Requests with made-up hosts must not list the cluster every time.
func TestBackendUnknownHostsListOnce(t *testing.T) {
	k, cs := sleepyDeployer(t)
	k = restarted(k)
	cs.ClearActions()
	var wg sync.WaitGroup
	for i := range 200 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := k.Backend(context.Background(), fmt.Sprintf("x%d.paas.test", i)); !errors.Is(err, ErrNotFound) {
				t.Errorf("host %d: %v", i, err)
			}
		}()
	}
	wg.Wait()
	if n, m := calls(cs, "list", "namespaces"), calls(cs, "list", "ingresses"); n != 1 || m != 1 {
		t.Fatalf("listed namespaces %d times and ingresses %d times, want once", n, m)
	}
	// A real host is found from the same listing.
	if w, err := k.Backend(context.Background(), "a3f9c1d-blog.paas.test"); err != nil || w.DeploymentID != 42 {
		t.Fatalf("known host: %+v %v", w, err)
	}
	if n := calls(cs, "list", "ingresses"); n != 1 {
		t.Fatalf("known host listed again (%d)", n)
	}
	// After the gap a miss lists again, and finds a route made elsewhere.
	k.routes.listed = time.Now().Add(-routeRefreshGap)
	if _, err := k.Backend(context.Background(), "x0.paas.test"); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	if n := calls(cs, "list", "ingresses"); n != 2 {
		t.Fatalf("listed %d times after the gap, want 2", n)
	}
}

func TestBackendConcurrentRequestsShareLookup(t *testing.T) {
	k, cs := sleepyDeployer(t)
	if err := k.Sleep(context.Background(), ns, name); err != nil {
		t.Fatal(err)
	}
	cs.ClearActions()
	var wg sync.WaitGroup
	for range 100 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if w, err := k.Backend(context.Background(), "a3f9c1d-blog.paas.test"); err != nil || !w.Sleeping {
				t.Errorf("%+v %v", w, err)
			}
		}()
	}
	wg.Wait()
	// One lookup, or two when the result expired in between.
	if n := calls(cs, "get", "deployments"); n > 2 || calls(cs, "list", "ingresses") != 0 {
		t.Fatalf("%d deployment reads, %d listings", n, calls(cs, "list", "ingresses"))
	}
}

// Custom domains resolve too, at once after they are applied, and a moved
// or removed route is never answered from memory.
func TestBackendFollowsRoutes(t *testing.T) {
	k, cs := sleepyDeployer(t)
	ctx := context.Background()
	if _, err := k.Backend(ctx, "www.example.com"); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	route := store.AliasRoute{Hostname: "www.example.com", Kind: store.AliasCustom, Branch: "main",
		DeploymentID: 42, CommitSHA: dep.CommitSHA}
	if err := k.ApplyAliases(ctx, "blog", []store.AliasRoute{route}); err != nil {
		t.Fatal(err)
	}
	if w, err := k.Backend(ctx, "WWW.example.com"); err != nil || w.Key() != ns+"/"+name {
		t.Fatalf("custom domain: %+v %v", w, err)
	}
	// The same after a restart, from the listing.
	if w, err := restarted(k).Backend(ctx, "www.example.com"); err != nil || w.Key() != ns+"/"+name {
		t.Fatalf("custom domain after a restart: %+v %v", w, err)
	}
	if err := cs.NetworkingV1().Ingresses(ns).Delete(ctx, domainIngressName("www.example.com"), metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	k.backends.reset() // backendTTL passed
	if _, err := k.Backend(ctx, "www.example.com"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("removed domain: %v", err)
	}
}

func TestBackendListingErrors(t *testing.T) {
	k, cs := sleepyDeployer(t)
	k = restarted(k)
	fail := true
	cs.PrependReactor("list", "ingresses", func(k8stesting.Action) (bool, runtime.Object, error) {
		if !fail {
			return false, nil, nil
		}
		return true, &networkingv1.IngressList{}, apierrors.NewForbidden(schema.GroupResource{Resource: "ingresses"}, "", errors.New("no"))
	})
	host := "a3f9c1d-blog.paas.test"
	if _, err := k.Backend(context.Background(), host); err == nil || errors.Is(err, ErrNotFound) {
		t.Fatalf("a failed listing must not look like an unknown host: %v", err)
	}
	fail = false
	k.routes.listed = time.Now().Add(-routeRefreshGap)
	if _, err := k.Backend(context.Background(), host); err != nil {
		t.Fatal(err)
	}
}

// AtActivator is true from the moment the Service points at the activator
// until a while after the wake.
func TestBackendAtActivator(t *testing.T) {
	k, cs := sleepyDeployer(t)
	ctx := context.Background()
	at := func(k *Kubernetes) bool {
		t.Helper()
		w, err := k.Backend(ctx, "a3f9c1d-blog.paas.test")
		if err != nil {
			t.Fatal(err)
		}
		return w.AtActivator
	}
	if at(k) {
		t.Fatal("an awake deployment is not served by the activator")
	}
	// Falling asleep: the route moves before the annotation is written.
	if err := k.pointAtActivator(ctx, getDep(t, cs)); err != nil {
		t.Fatal(err)
	}
	if !at(k) || !at(restarted(k)) {
		t.Fatal("route already points at the activator")
	}
	if err := k.Sleep(ctx, ns, name); err != nil {
		t.Fatal(err)
	}
	if !at(k) {
		t.Fatal("asleep")
	}
	if err := k.Wake(ctx, ns, name); err != nil {
		t.Fatal(err)
	}
	if !at(k) {
		t.Fatal("right after the wake the ingress controller still sends requests here")
	}
	k.handovers.at[ns+"/"+name] = time.Now().Add(-2 * handoverGrace)
	k.workloadChanged()
	if at(k) {
		t.Fatal("still served long after the wake")
	}
}
