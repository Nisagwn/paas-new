package build

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"regexp"
)

// All apps build on one buildkitd, and a cache mount without an id is shared
// by every build that mounts the same path: a tenant could plant packages in
// another tenant's cache. Every app therefore gets its own id. It is an HMAC
// because a build may name any id (in its own Dockerfile or in a command), so
// an id that can be guessed protects nothing.

// cacheID identifies the caches of one app. The app's database id is part of
// it, so an app that takes over the name of a deleted one starts empty.
func (b *Builder) cacheID(appID int64, app string) string {
	mac := hmac.New(sha256.New, b.CacheKey)
	fmt.Fprintf(mac, "cache mount\n%d\n%s", appID, app)
	return hex.EncodeToString(mac.Sum(nil))[:32]
}

var cacheMount = regexp.MustCompile(`--mount=type=cache,target=([^\s,]+)`)

// withCacheID gives the cache mounts of a generated Dockerfile the app's id,
// one cache per target as before.
func withCacheID(dockerfile, id string) string {
	return cacheMount.ReplaceAllString(dockerfile, "--mount=type=cache,id="+id+"${1},target=${1}")
}
