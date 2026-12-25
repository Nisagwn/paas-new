package api_test

import (
	"context"
	"strings"
	"testing"

	"github.com/nisagwn/paas/internal/api"
	"github.com/nisagwn/paas/internal/store"
)

func TestValidBranch(t *testing.T) {
	for _, b := range []string{"main", "feature/x-1", "v1.2", "ü"} {
		if !api.ValidBranch(b) {
			t.Errorf("%q refused", b)
		}
	}
	for _, b := range []string{"", "a b", "a\x00", "a\n", "a..b", "a~1", "-x", "/x", "x/", "x//y", "x.lock", "x.", "a@{1}", strings.Repeat("a", 256)} {
		if api.ValidBranch(b) {
			t.Errorf("%q accepted", b)
		}
	}
}

// Another team's connected repository cannot be claimed by its name.
func TestCreateAppWithAnotherTeamsRepo(t *testing.T) {
	f := setupTeams(t)
	ops, _ := f.st.GetTeamBySlug(context.Background(), "ops")
	f.claimInstallation(44, ops.ID, "ops/tool")
	code, b := f.call("alice", "POST", "/api/apps", map[string]string{"name": "tool", "repo": "ops/tool", "team": "web"})
	if code != 403 || !strings.Contains(b, "another team") {
		t.Fatalf("%d %s", code, b)
	}
	if code, b := f.call("alice", "POST", "/api/apps", map[string]string{"name": "x", "repo": "web/x", "team": "web", "production_branch": "a..b"}); code != 400 {
		t.Fatalf("bad branch: %d %s", code, b)
	}
	if code, b := f.call("alice", "POST", "/api/apps", map[string]string{"name": "x\x00", "repo": "web/x", "team": "web"}); code != 400 {
		t.Fatalf("NUL: %d %s", code, b)
	}
}

// A user's own installation is linked by itself only to a team that is
// theirs alone; a shared team would gain their private repositories.
func TestOwnInstallationIsNotGivenToASharedTeam(t *testing.T) {
	f := setupTeams(t)
	ctx := context.Background()
	install := func(id int64, login string) {
		t.Helper()
		if err := f.st.UpsertInstallation(ctx, store.Installation{ID: id, AccountLogin: login, AccountType: "User"}); err != nil {
			t.Fatal(err)
		}
	}
	install(70, "bob") // bob is a member of alice's team
	f.call("bob", "GET", "/api/github/repos", nil)
	if in, _ := f.st.GetInstallation(ctx, 70); in.TeamID != nil {
		t.Fatalf("claimed for shared team %d", *in.TeamID)
	}
	own, err := f.st.CreateTeam(ctx, "bobs", "Bob", f.users["bob"].ID)
	if err != nil {
		t.Fatal(err)
	}
	f.call("bob", "GET", "/api/github/repos", nil)
	if in, _ := f.st.GetInstallation(ctx, 70); in.TeamID == nil || *in.TeamID != own.ID {
		t.Fatalf("not claimed for bob's own team: %+v", in)
	}
}
