package git

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Convert copies all history from one repository into an empty one of another
// object format. It gives the new ID of every object by its old one.
// Signatures cover the old IDs, so they can't survive.
func Convert(ctx context.Context, from, to *Repo) (map[string]string, error) {
	if out, _ := from.Run(ctx, "log", "--all", "--format=", "--raw", "--no-abbrev", "-m", "--diff-filter=A", "--max-count=200000"); bytes.Contains(out, []byte(" 160000 ")) {
		return nil, errors.New("the repository has submodules, whose commits belong to another repository that keeps its format")
	}
	if from.IsEmpty(ctx) {
		return map[string]string{}, nil
	}
	dir, err := os.MkdirTemp("", "convert")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	a, b := filepath.Join(dir, "old"), filepath.Join(dir, "new")
	exp := from.Cmd(ctx, "fast-export", "--all", "--signed-tags=strip", "--tag-of-filtered-object=drop", "--reencode=no", "--export-marks="+a)
	imp := to.Cmd(ctx, "fast-import", "--quiet", "--force", "--export-marks="+b)
	pipe, err := exp.StdoutPipe()
	if err != nil {
		return nil, err
	}
	var e1, e2 bytes.Buffer
	exp.Stderr, imp.Stderr, imp.Stdin = &e1, &e2, pipe
	if err := exp.Start(); err != nil {
		return nil, err
	}
	ierr := imp.Run()
	if err := exp.Wait(); err != nil && ierr == nil {
		return nil, wrap(err, []string{"fast-export"}, e1.String())
	}
	if ierr != nil {
		return nil, wrap(ierr, []string{"fast-import"}, e2.String())
	}
	old, err := marks(a)
	if err != nil {
		return nil, err
	}
	neu, err := marks(b)
	if err != nil {
		return nil, err
	}
	out := make(map[string]string, len(old))
	for m, id := range old {
		if n := neu[m]; n != "" {
			out[id] = n
		}
	}
	refs, err := from.RefMap(ctx)
	if err != nil {
		return nil, err
	}
	have, err := to.RefMap(ctx)
	if err != nil {
		return nil, err
	}
	for name := range refs {
		if have[name] == "" {
			return nil, fmt.Errorf("%s didn't come through", name)
		}
	}
	_, err = to.Run(ctx, "gc", "--quiet")
	return out, err
}

func marks(p string) (map[string]string, error) {
	f, err := os.Open(p)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	out := map[string]string{}
	s := bufio.NewScanner(f)
	for s.Scan() {
		if m, id, ok := strings.Cut(s.Text(), " "); ok {
			out[m] = id
		}
	}
	return out, s.Err()
}
