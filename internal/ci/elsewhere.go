package ci

import (
	"context"
	"os"
	"path/filepath"
	"time"

	"github.com/itzmetanjim/merganser/internal/ci/runner"
	"github.com/itzmetanjim/merganser/internal/core"
)

// fetched reads a file at a version of a repository on another host.
func (c *CI) fetched(ctx context.Context, url, ref, file string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	dir, err := os.MkdirTemp(filepath.Join(c.S.Cfg.Instance.Data, "tmp"), "library-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	if err := runner.Fetch(ctx, dir, url, ref, ""); err != nil {
		return nil, core.Bad(404, "%s at %s can't be fetched: %v", url, ref, err)
	}
	if !filepath.IsLocal(filepath.FromSlash(file)) {
		return nil, core.ErrNotFound
	}
	f := filepath.Join(dir, filepath.FromSlash(file))
	if s, err := os.Lstat(f); err != nil || !s.Mode().IsRegular() || s.Size() > 1<<20 {
		return nil, core.Bad(404, "there is no file %s in %s", file, url)
	}
	return os.ReadFile(f)
}
