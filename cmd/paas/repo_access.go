package main

import (
	"context"

	"github.com/nisagwn/paas/internal/store"
)

// repoAccess is github.RepoAccess from the database: which team connected
// the repository, and whether strangers can sign up at all.
type repoAccess struct {
	st         *store.Store
	openSignup bool
}

func (a repoAccess) MayUseInstallation(ctx context.Context, repo string, id int64) (bool, error) {
	return a.st.MayUseInstallation(ctx, repo, id, a.openSignup)
}

func (a repoAccess) MayUseToken(ctx context.Context, repo string) (bool, error) {
	return a.st.MayUsePlatformToken(ctx, repo, a.openSignup)
}
