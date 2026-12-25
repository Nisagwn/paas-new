package process

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReadRepoFile(t *testing.T) {
	dir := write(t, map[string]string{"ok.json": "{}", "big.json": strings.Repeat("x", 2049)})
	outside := write(t, map[string]string{"secret": "s3cret"})
	os.Mkdir(filepath.Join(dir, "sub"), 0o755)
	for link, target := range map[string]string{
		"inside": "ok.json", "zero": "/dev/zero", "abs": filepath.Join(outside, "secret"),
		"rel": "../" + filepath.Base(outside) + "/secret", "out": outside,
	} {
		if err := os.Symlink(target, filepath.Join(dir, link)); err != nil {
			t.Skip("symlinks not available:", err)
		}
	}
	for _, name := range []string{"ok.json", "inside"} {
		if b, err := ReadRepoFile(dir, name, 2048); err != nil || string(b) != "{}" {
			t.Errorf("%s = %q, %v", name, b, err)
		}
	}
	for name, msg := range map[string]string{
		"big.json": "larger than 2 KiB", "sub": "not a regular file",
		"zero": "symbolic link", "abs": "symbolic link", "rel": "symbolic link", "out/secret": "symbolic link",
	} {
		b, err := ReadRepoFile(dir, name, 2048)
		if err == nil || !strings.Contains(err.Error(), msg) {
			t.Errorf("%s = %q, %v; want %q", name, b, err, msg)
		}
	}
	if _, err := ReadRepoFile(dir, "missing", 2048); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("missing: %v", err)
	}
}

// The process configuration cannot be read from outside the checkout.
func TestLoadSymlinkEscape(t *testing.T) {
	outside := write(t, map[string]string{"x.yaml": "processes: {web: secret}"})
	for _, f := range []string{"paas.yaml", "Procfile"} {
		dir := t.TempDir()
		if err := os.Symlink(filepath.Join(outside, "x.yaml"), filepath.Join(dir, f)); err != nil {
			t.Skip("symlinks not available:", err)
		}
		if _, err := Load(dir); err == nil || !strings.Contains(err.Error(), "symbolic link") {
			t.Errorf("%s: err = %v", f, err)
		}
	}
}
