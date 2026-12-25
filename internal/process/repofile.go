package process

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

// ReadRepoFile reads name (slash-separated, relative to dir) of a checked-out
// project. The repository belongs to a user, so the file must be a regular one
// of at most max bytes, and no symlink may lead out of dir: package.json could
// point at /dev/zero or at a file of the control plane. A missing file is an
// fs.ErrNotExist error.
func ReadRepoFile(dir, name string, max int64) ([]byte, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	path := filepath.FromSlash(name)
	fi, err := root.Stat(path)
	if os.IsNotExist(err) {
		return nil, err
	}
	if err != nil {
		return nil, fmt.Errorf("a symbolic link must stay inside the project directory: %w", err)
	}
	if !fi.Mode().IsRegular() {
		return nil, errors.New("not a regular file")
	}
	f, err := root.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, max+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > max {
		return nil, fmt.Errorf("larger than %d KiB", max>>10)
	}
	return b, nil
}
