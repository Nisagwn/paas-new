package store_test

import (
	"context"
	"sync"
	"testing"

	"github.com/nisagwn/paas/internal/store"
	"github.com/nisagwn/paas/internal/testdb"
)

// finish runs a queued deployment to ready with the aliases of its target.
func finish(t *testing.T, st *store.Store, app store.App, want store.Deployment) {
	t.Helper()
	ctx := context.Background()
	d, err := st.ClaimNext(ctx)
	if err != nil || d.ID != want.ID {
		t.Fatalf("claimed %d (%v), want %d", d.ID, err, want.ID)
	}
	aliases := []store.AliasSpec{{Hostname: d.Branch + "-" + app.Name + ".paas.test", Kind: store.AliasPreview, Branch: d.Branch}}
	if d.Target == store.EnvProduction {
		aliases = append(aliases, store.AliasSpec{Hostname: app.Name + ".paas.test", Kind: store.AliasProduction, Branch: d.Branch})
	}
	if err := st.MarkReady(ctx, d, aliases); err != nil {
		t.Fatal(err)
	}
}

func liveID(t *testing.T, st *store.Store, app store.App) int64 {
	t.Helper()
	aliases, err := st.ListAliases(context.Background(), app.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range aliases {
		if a.Kind == store.AliasProduction {
			return a.DeploymentID
		}
	}
	return 0
}

// A commit previewed on a feature branch reaches main by fast-forward: the
// push has a known SHA but must still deploy production.
func TestFastForwardMergeDeploysProduction(t *testing.T) {
	st := testdb.Open(t)
	ctx := context.Background()
	app, _ := st.CreateApp(ctx, "blog", "nisagwn/blog", "main")
	deploy(t, st, app, 1, "main")
	preview := deploy(t, st, app, 2, "feature")

	d, created, err := st.EnqueuePush(ctx, app.ID, sha(2), sha(1), "main", "merge")
	if err != nil || !created {
		t.Fatalf("push to main: created=%v %v", created, err)
	}
	if d.ID == preview.ID || d.Target != store.EnvProduction || d.Branch != "main" || d.Generation != 1 || d.Image != "" {
		t.Fatalf("production deployment = %+v", d)
	}
	finish(t, st, app, d)
	if got := liveID(t, st, app); got != d.ID {
		t.Fatalf("production = %d, want %d", got, d.ID)
	}
	if p, _ := st.GetDeployment(ctx, preview.ID); p.Status != store.StatusReady || p.Branch != "feature" {
		t.Fatalf("the preview changed: %+v", p)
	}
	// Both deliveries again: nothing new.
	for branch, want := range map[string]int64{"main": d.ID, "feature": preview.ID} {
		if again, created, err := st.EnqueuePush(ctx, app.ID, sha(2), sha(1), branch, ""); err != nil || created || again.ID != want {
			t.Fatalf("redelivery on %s: %d created=%v %v, want %d", branch, again.ID, created, err, want)
		}
	}
}

// main is force-pushed back to an older commit: production follows, while a
// repeated old delivery changes nothing.
func TestBranchResetToOlderCommit(t *testing.T) {
	st := testdb.Open(t)
	ctx := context.Background()
	app, _ := st.CreateApp(ctx, "blog", "nisagwn/blog", "main")
	first := deploy(t, st, app, 1, "main")
	second := deploy(t, st, app, 2, "main")

	zero := "0000000000000000000000000000000000000000"
	if d, created, err := st.EnqueuePush(ctx, app.ID, sha(1), zero, "main", ""); err != nil || created || d.ID != first.ID {
		t.Fatalf("old delivery again: %d created=%v %v", d.ID, created, err)
	}
	d, created, err := st.EnqueuePush(ctx, app.ID, sha(1), sha(2), "main", "")
	if err != nil || !created || d.ID <= second.ID {
		t.Fatalf("reset: %+v created=%v %v", d, created, err)
	}
	if again, created, err := st.EnqueuePush(ctx, app.ID, sha(1), sha(2), "main", ""); err != nil || created {
		t.Fatalf("reset delivered twice: %d created=%v %v", again.ID, created, err)
	}
	finish(t, st, app, d)
	if got := liveID(t, st, app); got != d.ID {
		t.Fatalf("production = %d, want %d", got, d.ID)
	}
}

// One delivery sent several times at once queues one deployment.
func TestConcurrentKnownCommit(t *testing.T) {
	st := testdb.Open(t)
	ctx := context.Background()
	app, _ := st.CreateApp(ctx, "blog", "nisagwn/blog", "main")
	deploy(t, st, app, 1, "feature")

	var wg sync.WaitGroup
	var mu sync.Mutex
	n := 0
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, created, err := st.EnqueuePush(ctx, app.ID, sha(1), "", "main", "")
			if err != nil {
				t.Error(err)
			}
			mu.Lock()
			defer mu.Unlock()
			if created {
				n++
			}
		}()
	}
	wg.Wait()
	if n != 1 {
		t.Fatalf("%d deployments queued, want 1", n)
	}
}

// Previews: an existing branch fast-forwarded to another branch's commit
// shows it; a branch only just created there builds nothing.
func TestKnownCommitOnPreviewBranch(t *testing.T) {
	st := testdb.Open(t)
	ctx := context.Background()
	app, _ := st.CreateApp(ctx, "blog", "nisagwn/blog", "main")
	deploy(t, st, app, 1, "staging")
	feature := deploy(t, st, app, 2, "feature")

	zero := "0000000000000000000000000000000000000000"
	if d, created, err := st.EnqueuePush(ctx, app.ID, sha(2), zero, "copy", ""); err != nil || created || d.ID != feature.ID {
		t.Fatalf("new branch: %d created=%v %v", d.ID, created, err)
	}
	d, created, err := st.EnqueuePush(ctx, app.ID, sha(2), sha(1), "staging", "")
	if err != nil || !created || d.Branch != "staging" || d.Target != store.EnvPreview {
		t.Fatalf("staging: %+v created=%v %v", d, created, err)
	}
	finish(t, st, app, d)
}
