package runner

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

// Here stands in for a server when workflows run on one's own computer.
// Artifacts and caches are kept in a directory.
type Here struct {
	Dir   string
	Print func(step *Step, line string) // gets every line of the log
	Ended func(step *Step)

	mu    sync.Mutex
	last  *Update
	done  map[int]bool
	Notes []Note
}

// Last gives the last update, which has the outputs once the job is over.
func (h *Here) Last() *Update { h.mu.Lock(); defer h.mu.Unlock(); return h.last }

func (h *Here) Sync(_ context.Context, u *Update) (Reply, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.last = u
	h.Notes = u.Notes
	slices.SortFunc(u.Logs, func(a, b Chunk) int { return a.Step - b.Step })
	for _, c := range u.Logs {
		for _, l := range strings.Split(strings.TrimSuffix(c.Data, "\n"), "\n") {
			if h.Print != nil {
				_, l, _ = strings.Cut(l, " ")
				h.Print(u.Steps[c.Step-1], l)
			}
		}
	}
	for _, s := range u.Steps {
		if s.Status == "completed" && !h.done[s.Number] {
			if h.done == nil {
				h.done = map[int]bool{}
			}
			h.done[s.Number] = true
			if h.Ended != nil {
				h.Ended(s)
			}
		}
	}
	return Reply{}, nil
}

func (h *Here) file(kind, name string) string {
	s := sha256.Sum256([]byte(name))
	return filepath.Join(h.Dir, kind, hex.EncodeToString(s[:12]))
}

func (h *Here) index(kind string) map[string]string {
	m := map[string]string{}
	b, _ := os.ReadFile(filepath.Join(h.Dir, kind, "index.json"))
	json.Unmarshal(b, &m)
	return m
}

func (h *Here) save(kind, name string, body io.Reader) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	f := h.file(kind, name)
	if err := os.MkdirAll(filepath.Dir(f), 0o755); err != nil {
		return err
	}
	w, err := os.Create(f)
	if err != nil {
		return err
	}
	_, err = io.Copy(w, body)
	if e := w.Close(); err == nil {
		err = e
	}
	if err != nil {
		return err
	}
	m := h.index(kind)
	m[name] = time.Now().UTC().Format(time.RFC3339Nano)
	b, _ := json.Marshal(m)
	return os.WriteFile(filepath.Join(h.Dir, kind, "index.json"), b, 0o644)
}

func (h *Here) SaveArtifact(_ context.Context, name string, _ int, replace bool, _ int64, body io.Reader) (*Artifact, error) {
	if _, ok := h.index("artifacts")[name]; ok && !replace {
		return nil, fmt.Errorf("there is an artifact %q already; set overwrite to replace it", name)
	}
	return &Artifact{ID: 1, Name: name, URL: h.file("artifacts", name)}, h.save("artifacts", name, body)
}

func (h *Here) Artifacts(_ context.Context, repo, run, _ string) ([]Artifact, error) {
	if repo != "" || run != "" {
		return nil, errors.New("artifacts of other runs aren't there on this computer")
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []Artifact
	m := h.index("artifacts")
	var l []string
	for n := range m {
		l = append(l, n)
	}
	slices.Sort(l)
	for i, n := range l {
		out = append(out, Artifact{ID: int64(i + 1), Name: n})
	}
	return out, nil
}

func (h *Here) OpenArtifact(ctx context.Context, _, _ string, id int64) (io.ReadCloser, error) {
	l, _ := h.Artifacts(ctx, "", "", "")
	if id < 1 || int(id) > len(l) {
		return nil, os.ErrNotExist
	}
	return os.Open(h.file("artifacts", l[id-1].Name))
}

func (h *Here) FindCache(_ context.Context, keys []string, version string) (string, io.ReadCloser, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	m := h.index("caches")
	for i, k := range keys {
		best, at := "", ""
		for n, t := range m {
			v, key, _ := strings.Cut(n, " ")
			if v == version && (key == k || i > 0 && strings.HasPrefix(key, k)) && t > at {
				best, at = key, t
			}
		}
		if best != "" {
			f, err := os.Open(h.file("caches", version+" "+best))
			return best, f, err
		}
	}
	return "", nil, nil
}

func (h *Here) SaveCache(_ context.Context, key, version string, _ int64, body io.Reader) error {
	return h.save("caches", version+" "+key, body)
}

func (h *Here) PublishPages(context.Context, string) (string, error) {
	return "", errors.New("sites can't be published from this computer")
}
