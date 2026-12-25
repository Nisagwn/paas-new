package build

import (
	"context"
	"io"
	"strings"
	"testing"

	"github.com/nisagwn/paas/internal/store"
)

// echoEngine prints the Dockerfile, as BuildKit prints its steps.
type echoEngine struct{ fakeEngine }

func (e *echoEngine) Build(ctx context.Context, s Spec, out io.Writer) (string, error) {
	digest, err := e.fakeEngine.Build(ctx, s, out)
	io.WriteString(out, e.dockerfile)
	return digest, err
}

func TestCacheMountIDs(t *testing.T) {
	base, first, _ := gitRepo(t, "o/r", map[string]string{"go.mod": "module x\n", "main.go": "package main\n"})
	build := func(key string, appID int64, app string) (dockerfile, log string) {
		eng := &echoEngine{}
		b := &Builder{Engine: eng, Registry: "r", GitBaseURL: base, WorkDir: t.TempDir(), CacheKey: []byte(key)}
		var logs logSink
		d := store.Deployment{ID: 1, AppID: appID, AppName: app, Repo: "o/r", CommitSHA: first, Branch: "main"}
		if _, err := b.Build(context.Background(), d, store.BuildSettings{}, logs.log); err != nil {
			t.Fatal(err)
		}
		if id := b.cacheID(appID, app); strings.Contains(logs.text(), id) {
			t.Errorf("the log shows the cache id:\n%s", logs.text())
		}
		return eng.dockerfile, logs.text()
	}
	blog, _ := build("k", 1, "blog")
	id := (&Builder{CacheKey: []byte("k")}).cacheID(1, "blog")
	for _, want := range []string{"--mount=type=cache,id=" + id + "/go/pkg/mod,target=/go/pkg/mod",
		"--mount=type=cache,id=" + id + "/root/.cache/go-build,target=/root/.cache/go-build"} {
		if !strings.Contains(blog, want) {
			t.Errorf("Dockerfile lacks %q:\n%s", want, blog)
		}
	}
	if strings.Contains(blog, "type=cache,target") {
		t.Errorf("a cache mount has no id:\n%s", blog)
	}
	if again, _ := build("k", 1, "blog"); again != blog {
		t.Error("the id of an app changed between builds")
	}
	for name, other := range map[string][3]any{
		"another app": {"k", int64(1), "shop"}, "another key": {"k2", int64(1), "blog"},
		"the name reused": {"k", int64(2), "blog"}, "no key": {"", int64(1), "blog"},
	} {
		if df, _ := build(other[0].(string), other[1].(int64), other[2].(string)); df == blog {
			t.Errorf("%s has the same cache id", name)
		}
	}
	if noKey := (&Builder{}); noKey.cacheID(1, "a") == noKey.cacheID(2, "b") {
		t.Error("without a key two apps share an id")
	}
}

// A repository's own Dockerfile is not rewritten; its caches get a namespace.
func TestCacheNamespaceOfOwnDockerfile(t *testing.T) {
	base, first, _ := gitRepo(t, "o/r", map[string]string{"Dockerfile": "FROM scratch\n"})
	eng := &fakeEngine{}
	b := &Builder{Engine: eng, Registry: "r", GitBaseURL: base, WorkDir: t.TempDir(), CacheKey: []byte("k")}
	d := store.Deployment{ID: 1, AppID: 5, AppName: "blog", Repo: "o/r", CommitSHA: first, Branch: "main"}
	if _, err := b.Build(context.Background(), d, store.BuildSettings{}, func(string, ...any) {}); err != nil {
		t.Fatal(err)
	}
	if got := eng.spec.BuildArgs["BUILDKIT_CACHE_MOUNT_NS"]; got != b.cacheID(5, "blog") || eng.dockerfile != "FROM scratch\n" {
		t.Errorf("namespace = %q, Dockerfile = %q", got, eng.dockerfile)
	}
}
