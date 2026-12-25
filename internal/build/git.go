package build

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

// Checkout fetches exactly one commit (depth 1) into dir, which must not
// exist or be empty. Fetching by SHA instead of by branch means a push that
// lands while we are queued cannot change what gets built.
//
// token, if set, is sent as an HTTP Authorization header through git's
// environment so it never appears in argv, the remote URL or the logs.
//
// A commit whose files add up to more than maxCheckout is refused before
// anything is written: a small pack can unpack to any size.
func Checkout(ctx context.Context, repoURL, sha, token, dir string, out io.Writer) error {
	return checkout(ctx, repoURL, sha, token, dir, maxCheckout, out)
}

// maxCheckout bounds the working tree of a build; checkouts share the control
// plane's temp volume (4 GiB in infra/k8s/31-control-plane.yaml).
const maxCheckout = 1 << 30

func checkout(ctx context.Context, repoURL, sha, token, dir string, limit int64, out io.Writer) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	env := append(os.Environ(),
		"GIT_TERMINAL_PROMPT=0", // fail instead of asking for a password
		"GIT_CONFIG_NOSYSTEM=1",
	)
	if token != "" {
		basic := base64.StdEncoding.EncodeToString([]byte("x-access-token:" + token))
		env = append(env,
			"GIT_CONFIG_COUNT=1",
			"GIT_CONFIG_KEY_0=http.extraHeader",
			"GIT_CONFIG_VALUE_0=Authorization: Basic "+basic,
		)
	}
	git := func(args ...string) error {
		cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
		cmd.Env = env
		var stderr bytes.Buffer
		cmd.Stdout, cmd.Stderr = out, io.MultiWriter(out, &stderr)
		if err := cmd.Run(); err != nil {
			// git's last stderr line ("fatal: …") says far more than "exit status 128".
			if msg := lastLine(stderr.String()); msg != "" {
				return fmt.Errorf("git %s: %s", args[0], msg)
			}
			return fmt.Errorf("git %s: %w", args[0], err)
		}
		return nil
	}

	if err := git("init", "-q"); err != nil {
		return err
	}
	if err := git("fetch", "--depth=1", "--no-tags", "--no-progress", repoURL, sha); err != nil {
		return err
	}
	if err := checkTreeSize(ctx, dir, env, limit); err != nil {
		return err
	}
	if err := git("-c", "advice.detachedHead=false", "checkout", "-q", "FETCH_HEAD"); err != nil {
		return err
	}

	head, err := exec.CommandContext(ctx, "git", "-C", dir, "rev-parse", "HEAD").Output()
	if err != nil {
		return fmt.Errorf("git rev-parse: %w", err)
	}
	if got := strings.TrimSpace(string(head)); got != sha {
		return fmt.Errorf("checked out %s, expected %s", got, sha)
	}
	// The build context never needs history; leaving .git out keeps it small.
	return os.RemoveAll(filepath.Join(dir, ".git"))
}

// checkTreeSize sums the file sizes of the fetched commit.
func checkTreeSize(ctx context.Context, dir string, env []string, limit int64) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel() // stops git when the limit is passed early
	cmd := exec.CommandContext(ctx, "git", "-C", dir, "ls-tree", "-r", "-l", "FETCH_HEAD")
	cmd.Env = env
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("git ls-tree: %w", err)
	}
	var total int64
	sc := bufio.NewScanner(stdout)
	sc.Buffer(nil, 1<<20)
	for sc.Scan() {
		// "<mode> <type> <sha> <size>\t<path>"; the size of a submodule is "-".
		meta, _, _ := strings.Cut(sc.Text(), "\t")
		if f := strings.Fields(meta); len(f) == 4 {
			size, _ := strconv.ParseInt(f[3], 10, 64)
			total += size
		}
		if total > limit {
			cancel()
			cmd.Wait()
			return fmt.Errorf("the repository is too large: the files of this commit exceed %d MiB", limit>>20)
		}
	}
	if err := sc.Err(); err != nil {
		cancel()
		cmd.Wait()
		return fmt.Errorf("git ls-tree: %w", err)
	}
	if err := cmd.Wait(); err != nil {
		return fmt.Errorf("git ls-tree: %w", err)
	}
	return nil
}

func lastLine(s string) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	return strings.TrimSpace(lines[len(lines)-1])
}
