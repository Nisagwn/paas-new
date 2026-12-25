package store_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/nisagwn/paas/internal/store"
	"github.com/nisagwn/paas/internal/testdb"
)

// A project is created by typing "owner/repo", so the name must not unlock
// the credentials of the team that connected the repository.
func TestRepoAccess(t *testing.T) {
	st := testdb.Open(t)
	ctx := context.Background()
	victim, _ := st.CreateTeam(ctx, "victim", "Victim", 0)
	other, _ := st.CreateTeam(ctx, "other", "Other", 0)
	for id, repo := range map[int64]string{1: "acme/private", 2: "loose/repo"} {
		if err := st.UpsertInstallation(ctx, store.Installation{ID: id, AccountLogin: "acme", AccountType: "Organization"}); err != nil {
			t.Fatal(err)
		}
		if err := st.SetInstallationRepos(ctx, id, []store.InstallationRepo{{RepoID: id, FullName: repo, Private: true}}); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.ClaimInstallation(ctx, 1, victim.ID); err != nil {
		t.Fatal(err)
	}
	if taken, err := st.RepoOfOtherTeam(ctx, "Acme/Private", other.ID); err != nil || !taken {
		t.Fatalf("claimed by another team: %v %v", taken, err)
	}
	if taken, _ := st.RepoOfOtherTeam(ctx, "acme/private", victim.ID); taken {
		t.Fatal("the team's own repository counted as another team's")
	}
	st.CreateAppInTeam(ctx, other.ID, "thief", "Acme/Private", "main")
	st.CreateAppInTeam(ctx, other.ID, "loose", "loose/repo", "main")

	check := func(name string, got bool, err error, want bool) {
		t.Helper()
		if err != nil || got != want {
			t.Errorf("%s: %v %v, want %v", name, got, err, want)
		}
	}
	for _, open := range []bool{false, true} {
		ok, err := st.MayUseInstallation(ctx, "acme/private", 1, open)
		check("another team's installation", ok, err, false)
		ok, err = st.MayUsePlatformToken(ctx, "acme/private", open)
		check("platform token on another team's repository", ok, err, false)
		ok, err = st.MayUseInstallation(ctx, "loose/repo", 2, open)
		check("unclaimed installation", ok, err, !open)
		ok, err = st.MayUsePlatformToken(ctx, "loose/repo", open)
		check("platform token", ok, err, !open)
	}
	if err := st.SetTeamPlan(ctx, other.ID, store.PlanUnlimited, nil); err != nil {
		t.Fatal(err)
	}
	ok, err := st.MayUsePlatformToken(ctx, "loose/repo", true)
	check("platform token on the unlimited plan", ok, err, true)
	if err := st.ClaimInstallation(ctx, 2, other.ID); err != nil {
		t.Fatal(err)
	}
	ok, err = st.MayUseInstallation(ctx, "loose/repo", 2, true)
	check("own installation", ok, err, true)
}

// All apps share one level of hostnames.
func TestAliasesStayWithTheirApp(t *testing.T) {
	st := testdb.Open(t)
	ctx := context.Background()
	blog, _ := st.CreateApp(ctx, "blog", "o/blog", "main")
	shop, err := st.CreateApp(ctx, "shop-blog", "o/shop", "main")
	if err != nil {
		t.Fatal(err)
	}
	deploy(t, st, shop, 1, "main")

	// Branch "shop" of blog has the address of app shop-blog.
	deploy(t, st, blog, 2, "shop")
	aliases, _ := st.ListAliases(ctx, blog.ID)
	if len(aliases) != 0 {
		t.Fatalf("blog took %+v", aliases)
	}
	own, taken, err := st.OwnAliases(ctx, blog.ID, []store.AliasSpec{{Hostname: "shop-blog.paas.test"}, {Hostname: "free-blog.paas.test"}})
	if err != nil || len(own) != 1 || len(taken) != 1 || taken[0].Hostname != "shop-blog.paas.test" {
		t.Fatalf("own %v taken %v: %v", own, taken, err)
	}

	// The reverse: a new app may not take an address in use.
	deploy(t, st, blog, 3, "docs")
	for _, name := range []string{"docs-blog", "abcdef1-blog", "abcdef1-2-blog"} {
		if _, err := st.CreateApp(ctx, name, "o/"+name, "main"); !errors.Is(err, store.ErrConflict) || errors.Is(err, store.ErrAppDeleting) {
			t.Errorf("app %s: %v, want a conflict", name, err)
		}
	}
}

// A worker that lost its lease must not overwrite the next attempt.
func TestLateAttemptIsRefused(t *testing.T) {
	st := testdb.Open(t)
	ctx := context.Background()
	app := mustApp(t, st, "blog")
	st.EnqueueDeployment(ctx, app.ID, sha(1), "main", "")
	first, err := st.ClaimNext(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.RecoverStale(ctx, 0, 3, "crashed"); err != nil {
		t.Fatal(err)
	}
	late := func(when string) {
		t.Helper()
		for name, err := range map[string]error{
			"status": st.SetStatus(ctx, first, store.StatusDeploying),
			"image":  st.SetImage(ctx, first, "old"),
			"failed": st.MarkFailed(ctx, first, "old"),
			"ready":  st.MarkReady(ctx, first, nil),
		} {
			if !errors.Is(err, store.ErrLeaseLost) {
				t.Errorf("%s, %s: %v", when, name, err)
			}
		}
	}
	late("queued again")
	second, err := st.ClaimNext(ctx)
	if err != nil || second.ID != first.ID || second.Attempts != 2 {
		t.Fatalf("second attempt: %+v %v", second, err)
	}
	late("running again")
	if err := st.MarkReady(ctx, second, nil); err != nil {
		t.Fatal(err)
	}
	late("finished")

	// Canceled while waiting for its second attempt: the first one left
	// objects, so the cleanup must still visit it.
	st.EnqueueDeployment(ctx, app.ID, sha(2), "main", "")
	d, _ := st.ClaimNext(ctx)
	st.RecoverStale(ctx, 0, 3, "crashed")
	if _, err := st.CancelDeployment(ctx, d.ID); err != nil {
		t.Fatal(err)
	}
	if pending, err := st.PendingCleanup(ctx, app.ID, 10); err != nil || len(pending) != 1 || pending[0].ID != d.ID {
		t.Fatalf("pending cleanup: %+v %v", pending, err)
	}
}

func TestDeletingProjectKeepsUsage(t *testing.T) {
	st := testdb.Open(t)
	ctx := context.Background()
	team, _ := st.CreateTeam(ctx, "web", "Web", 0)
	app, _ := st.CreateAppInTeam(ctx, team.ID, "blog", "o/blog", "main")
	deploy(t, st, app, 1, "main")
	deploy(t, st, app, 2, "main")
	now := time.Now().UTC()
	day := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	month := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
	before, err := st.TeamUsage(ctx, team.ID, month, day)
	if err != nil || before.DeploymentsToday != 2 {
		t.Fatalf("before: %+v %v", before, err)
	}
	del, err := st.BeginAppDeletion(ctx, app.ID, store.DeletionActor{Login: "x"})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.DeleteAppRows(ctx, del); err != nil {
		t.Fatal(err)
	}
	after, err := st.TeamUsage(ctx, team.ID, month, day)
	if err != nil || after.DeploymentsToday != 2 || after.BuildSeconds != before.BuildSeconds || after.Projects != 0 {
		t.Fatalf("after: %+v %v, before %+v", after, err, before)
	}
}

// MarkReady, Rollback and UpdateRollout touch the same rows; run together
// they must not deadlock.
func TestProductionLockOrder(t *testing.T) {
	st := testdb.Open(t)
	ctx := context.Background()
	app := mustApp(t, st, "blog")
	d := deploy(t, st, app, 1, "main")
	var wg sync.WaitGroup
	errs := make(chan error, 100)
	for i := 2; i < 22; i++ {
		st.EnqueueDeployment(ctx, app.ID, sha(i), "main", "")
		next, err := st.ClaimNext(ctx)
		if err != nil {
			t.Fatal(err)
		}
		wg.Add(2)
		go func() {
			defer wg.Done()
			errs <- st.MarkReady(ctx, next, []store.AliasSpec{{Hostname: "blog.paas.test", Kind: store.AliasProduction, Branch: "main"}})
		}()
		go func() {
			defer wg.Done()
			_, err := st.Rollback(ctx, app.ID, d.ID)
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Error(err)
		}
	}
}

func TestPruneLogs(t *testing.T) {
	st := testdb.Open(t)
	ctx := context.Background()
	app := mustApp(t, st, "blog")
	old := deploy(t, st, app, 1, "main")
	live := deploy(t, st, app, 2, "main")
	for _, d := range []store.Deployment{old, live} {
		for i := 0; i < 3; i++ {
			st.AppendLog(ctx, d.ID, "line")
		}
	}
	if n, err := st.PruneLogs(ctx, time.Now().Add(-time.Hour), 100); err != nil || n != 0 {
		t.Fatalf("inside retention: %d %v", n, err)
	}
	if n, err := st.PruneLogs(ctx, time.Now().Add(time.Hour), 2); err != nil || n != 2 {
		t.Fatalf("first batch: %d %v", n, err)
	}
	if n, err := st.PruneLogs(ctx, time.Now().Add(time.Hour), 100); err != nil || n != 1 {
		t.Fatalf("rest: %d %v (the live deployment keeps its log)", n, err)
	}
}
