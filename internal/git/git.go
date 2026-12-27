// Package git drives the installed git program. Everything about pack files,
// object formats, merging and diffing is git's business; this package only
// speaks to it and parses what it says.
package git

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/itzmetanjim/merganser/internal/oid"
)

// Repo is a bare repository on disk.
type Repo struct {
	Path   string
	Format oid.Format
	Env    []string // extra environment, for objects of an unfinished push
}

// key separates helpers that see different objects.
func (r *Repo) key() string { return r.Path + "\x00" + strings.Join(r.Env, "\x00") }

// ErrNotFound means a ref, object or path doesn't exist.
var ErrNotFound = errors.New("git: not found")

// Error is a failed git command.
type Error struct {
	Args   []string
	Stderr string
	Code   int
}

func (e *Error) Error() string {
	msg := strings.TrimSpace(e.Stderr)
	if msg == "" {
		msg = "exit status " + strconv.Itoa(e.Code)
	}
	return "git " + e.Args[0] + ": " + msg
}

var (
	globalConfig string
	hooksDir     string
)

// Setup writes the git configuration that every command uses, so that nothing
// on the machine changes how the server behaves. hooks is a directory of hook
// programs, or empty.
func Setup(dir, hooks string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	hooksDir = hooks
	globalConfig = filepath.Join(dir, "gitconfig")
	cfg := `[user]
	name = server
	email = server@localhost
[core]
	logAllRefUpdates = true
	quotePath = false
	commitGraph = true
[init]
	defaultBranch = main
[gc]
	auto = 0
	writeCommitGraph = true
[safe]
	directory = *
[uploadpack]
	allowFilter = true
	allowAnySHA1InWant = true
[receive]
	advertisePushOptions = true
	fsckObjects = true
	autogc = false
	denyDeleteCurrent = ignore
	denyCurrentBranch = ignore
[transfer]
	hideRefs = refs/internal
	hideRefs = !refs/internal/none
	advertiseObjectInfo = true
[receive "fsck"]
	zeroPaddedFilemode = warn
	missingSpaceBeforeDate = warn
	badTimezone = warn
	missingEmail = warn
[diff]
	renameLimit = 2000
	algorithm = histogram
[merge]
	conflictStyle = merge
`
	if hooks != "" {
		cfg += "[core]\n\thooksPath = " + strconv.Quote(hooks) + "\n"
	}
	out, err := exec.Command("git", "version").Output()
	if err != nil {
		return fmt.Errorf("git is needed and wasn't found: %w", err)
	}
	if !versionAtLeast(string(out), 2, 40) {
		return fmt.Errorf("git 2.40 or newer is needed, found %s", strings.TrimSpace(string(out)))
	}
	Version = strings.TrimPrefix(strings.TrimSpace(string(out)), "git version ")
	return WriteWhole(globalConfig, []byte(cfg), 0o644)
}

// WriteWhole puts a file in place in one go. Commands start while a server
// runs, and git there must never read half of a file.
func WriteWhole(path string, b []byte, mode os.FileMode) error {
	if old, err := os.ReadFile(path); err == nil && bytes.Equal(old, b) {
		return os.Chmod(path, mode)
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".new-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(b); err == nil {
		err = f.Chmod(mode)
	}
	if e := f.Close(); err == nil {
		err = e
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

// Version is the version of the git program in use.
var Version string

// Maintain packs a repository and removes what nothing needs any more.
func (r *Repo) Maintain(ctx context.Context) error {
	if _, err := r.Run(ctx, "gc", "--quiet"); err != nil {
		return err
	}
	_, err := r.Run(ctx, "commit-graph", "write", "--reachable", "--changed-paths")
	return err
}

var reVersion = regexp.MustCompile(`(\d+)\.(\d+)`)

func versionAtLeast(s string, major, minor int) bool {
	m := reVersion.FindStringSubmatch(s)
	if m == nil {
		return false
	}
	a, _ := strconv.Atoi(m[1])
	b, _ := strconv.Atoi(m[2])
	return a > major || a == major && b >= minor
}

// Env is the environment for git commands.
func Env(extra ...string) []string {
	env := []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + filepath.Dir(globalConfig),
		"LC_ALL=C",
		"TZ=UTC",
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_GLOBAL=" + globalConfig,
		"GIT_TERMINAL_PROMPT=0",
		"GIT_OPTIONAL_LOCKS=0",
	}
	for _, k := range []string{"HTTPS_PROXY", "NO_PROXY", "SSL_CERT_FILE", "GIT_SSL_CAINFO"} {
		if v := os.Getenv(k); v != "" {
			env = append(env, k+"="+v)
		}
	}
	return append(env, extra...)
}

// RemoteFormat finds out how a repository elsewhere names its objects.
func RemoteFormat(ctx context.Context, address string, env []string) (string, error) {
	c := exec.CommandContext(ctx, "git", "ls-remote", "--refs", "--", address)
	c.Env = Env(env...)
	var errb bytes.Buffer
	c.Stderr = &errb
	out, err := c.Output()
	if err != nil {
		return "", wrap(err, []string{"ls-remote"}, errb.String())
	}
	if id, _, _ := strings.Cut(string(out), "\t"); len(id) == 64 {
		return "sha256", nil
	}
	return "sha1", nil
}

// Cmd prepares a git command in the repository.
func (r *Repo) Cmd(ctx context.Context, args ...string) *exec.Cmd {
	c := exec.CommandContext(ctx, "git", args...)
	c.Dir = r.Path
	c.Env = append(Env("GIT_DIR="+r.Path), r.Env...)
	return c
}

// Run runs git and gives its output.
func (r *Repo) Run(ctx context.Context, args ...string) ([]byte, error) {
	return r.RunIn(ctx, nil, nil, args...)
}

// Line runs git and gives its output without the final newline.
func (r *Repo) Line(ctx context.Context, args ...string) (string, error) {
	b, err := r.Run(ctx, args...)
	return strings.TrimRight(string(b), "\n"), err
}

// RunIn runs git with input and extra environment.
func (r *Repo) RunIn(ctx context.Context, stdin io.Reader, env []string, args ...string) ([]byte, error) {
	c := r.Cmd(ctx, args...)
	c.Env = append(c.Env, env...)
	c.Stdin = stdin
	var out, errb bytes.Buffer
	c.Stdout, c.Stderr = &out, &errb
	if err := c.Run(); err != nil {
		return out.Bytes(), wrap(err, args, errb.String())
	}
	return out.Bytes(), nil
}

func wrap(err error, args []string, stderr string) error {
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return &Error{Args: args, Stderr: stderr, Code: ee.ExitCode()}
	}
	return err
}

func exitCode(err error) int {
	var ge *Error
	if errors.As(err, &ge) {
		return ge.Code
	}
	return -1
}

// Init makes an empty bare repository.
func Init(ctx context.Context, path string, f oid.Format, branch string) (*Repo, error) {
	if err := os.MkdirAll(path, 0o755); err != nil {
		return nil, err
	}
	r := &Repo{Path: path, Format: f}
	c := exec.CommandContext(ctx, "git", "init", "--quiet", "--bare", "--object-format="+string(f), "--initial-branch="+branch, path)
	c.Env = Env()
	if out, err := c.CombinedOutput(); err != nil {
		return nil, fmt.Errorf("git init: %s", bytes.TrimSpace(out))
	}
	return r, nil
}

// Clone copies a repository from a local path or address into path. A mirror
// keeps every ref.
func Clone(ctx context.Context, src, path string, mirror bool, env ...string) (*Repo, error) {
	args := []string{"clone", "--quiet", "--bare"}
	if mirror {
		args = append(args, "--mirror")
	}
	c := exec.CommandContext(ctx, "git", append(args, "--", src, path)...)
	c.Env = Env(env...)
	var errb bytes.Buffer
	c.Stderr = &errb
	if err := c.Run(); err != nil {
		return nil, wrap(err, args, errb.String())
	}
	r := &Repo{Path: path}
	f, err := r.Line(ctx, "rev-parse", "--show-object-format")
	r.Format = oid.Format(f)
	return r, err
}

// batch is one running cat-file process.
type batch struct {
	mu   sync.Mutex
	in   io.WriteCloser
	out  *bufReader
	cmd  *exec.Cmd
	used time.Time
	dead bool
}

var pool = struct {
	sync.Mutex
	m map[string][]*batch
	n int
}{m: map[string][]*batch{}}

func init() {
	go func() {
		for range time.Tick(20 * time.Second) {
			sweep(30 * time.Second)
		}
	}()
}

func sweep(idle time.Duration) {
	pool.Lock()
	defer pool.Unlock()
	for p, l := range pool.m {
		keep := l[:0]
		for _, b := range l {
			if time.Since(b.used) >= idle {
				b.close()
				pool.n--
			} else {
				keep = append(keep, b)
			}
		}
		if len(keep) == 0 {
			delete(pool.m, p)
		} else {
			pool.m[p] = keep
		}
	}
}

// Forget stops the helpers of a repository, before it is moved or deleted.
func Forget(path string) {
	pool.Lock()
	defer pool.Unlock()
	for k, l := range pool.m {
		if k == path+"\x00" || strings.HasPrefix(k, path+"\x00") {
			for _, b := range l {
				b.close()
				pool.n--
			}
			delete(pool.m, k)
		}
	}
}

// Shutdown stops every helper process.
func Shutdown() { sweep(0) }

func (b *batch) close() {
	b.in.Close()
	go b.cmd.Wait()
}

func (r *Repo) getBatch() (*batch, error) {
	pool.Lock()
	if l := pool.m[r.key()]; len(l) > 0 {
		b := l[len(l)-1]
		pool.m[r.key()] = l[:len(l)-1]
		pool.n--
		pool.Unlock()
		return b, nil
	}
	pool.Unlock()
	c := r.Cmd(context.Background(), "cat-file", "--batch-command", "--buffer")
	in, err := c.StdinPipe()
	if err != nil {
		return nil, err
	}
	out, err := c.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := c.Start(); err != nil {
		return nil, err
	}
	return &batch{in: in, out: newBufReader(out), cmd: c}, nil
}

func (r *Repo) putBatch(b *batch) {
	if b.dead {
		b.close()
		return
	}
	b.used = time.Now()
	pool.Lock()
	defer pool.Unlock()
	if pool.n >= 64 {
		b.close()
		return
	}
	pool.m[r.key()] = append(pool.m[r.key()], b)
	pool.n++
}

// Object is a git object with its content.
type Object struct {
	ID   string
	Type string
	Size int64
	Data []byte
}

func (r *Repo) ask(verb, spec string, body bool) (*Object, error) {
	if strings.ContainsAny(spec, "\n\x00") || spec == "" {
		return nil, ErrNotFound
	}
	b, err := r.getBatch()
	if err != nil {
		return nil, err
	}
	defer r.putBatch(b)
	if _, err := io.WriteString(b.in, verb+" "+spec+"\nflush\n"); err != nil {
		b.dead = true
		return nil, err
	}
	head, err := b.out.line()
	if err != nil {
		b.dead = true
		return nil, err
	}
	f := strings.Fields(head)
	if len(f) != 3 || strings.HasSuffix(head, " missing") || strings.HasSuffix(head, " ambiguous") {
		return nil, ErrNotFound
	}
	o := &Object{ID: f[0], Type: f[1]}
	if o.Size, err = strconv.ParseInt(f[2], 10, 64); err != nil {
		// "ID missing" with a spec that has spaces ends up here.
		return nil, ErrNotFound
	}
	if body {
		if o.Data, err = b.out.exact(o.Size + 1); err != nil {
			b.dead = true
			return nil, err
		}
		o.Data = o.Data[:o.Size]
	}
	return o, nil
}

// Stat finds an object without reading it.
func (r *Repo) Stat(spec string) (*Object, error) { return r.ask("info", spec, false) }

// Read loads an object into memory.
func (r *Repo) Read(spec string) (*Object, error) { return r.ask("contents", spec, true) }

// Has reports whether an object is here.
func (r *Repo) Has(id string) bool { _, err := r.Stat(id); return err == nil }

// Stream copies a blob to w without holding it in memory.
func (r *Repo) Stream(ctx context.Context, id string, w io.Writer) error {
	c := r.Cmd(ctx, "cat-file", "blob", id)
	c.Stdout = w
	var errb bytes.Buffer
	c.Stderr = &errb
	if err := c.Run(); err != nil {
		return wrap(err, []string{"cat-file"}, errb.String())
	}
	return nil
}

// Blob reads a file at a revision.
func (r *Repo) Blob(rev, path string) (*Object, error) {
	o, err := r.Read(rev + ":" + path)
	if err != nil {
		return nil, err
	}
	if o.Type != "blob" {
		return nil, ErrNotFound
	}
	return o, nil
}

// Resolve finds the commit that a branch, tag, or ID stands for.
func (r *Repo) Resolve(rev string) (string, error) {
	if rev == "" || strings.HasPrefix(rev, "-") || strings.Contains(rev, "..") || strings.Contains(rev, "@{") || strings.ContainsAny(rev, " :?*[\\^~") {
		return "", ErrNotFound
	}
	if r.Format.Valid(rev) {
		if o, err := r.Stat(rev + "^{commit}"); err == nil {
			return o.ID, nil
		}
	}
	for _, p := range []string{"refs/heads/", "refs/tags/", ""} {
		if p == "" && !strings.HasPrefix(rev, "refs/") && rev != "HEAD" && !oid.IsAbbrev(rev) {
			break
		}
		if o, err := r.Stat(p + rev + "^{commit}"); err == nil {
			return o.ID, nil
		}
	}
	return "", ErrNotFound
}

type bufReader struct {
	r    io.Reader
	buf  []byte
	i, n int
}

func newBufReader(r io.Reader) *bufReader { return &bufReader{r: r, buf: make([]byte, 32<<10)} }

func (b *bufReader) fill() error {
	if b.i < b.n {
		return nil
	}
	n, err := b.r.Read(b.buf)
	if n > 0 {
		b.i, b.n = 0, n
		return nil
	}
	if err == nil {
		err = io.ErrNoProgress
	}
	return err
}

func (b *bufReader) line() (string, error) {
	var out []byte
	for {
		if err := b.fill(); err != nil {
			return "", err
		}
		if k := bytes.IndexByte(b.buf[b.i:b.n], '\n'); k >= 0 {
			out = append(out, b.buf[b.i:b.i+k]...)
			b.i += k + 1
			return string(out), nil
		}
		out = append(out, b.buf[b.i:b.n]...)
		b.i = b.n
	}
}

func (b *bufReader) exact(n int64) ([]byte, error) {
	out := make([]byte, n)
	k := copy(out, b.buf[b.i:b.n])
	b.i += k
	_, err := io.ReadFull(b.r, out[k:])
	return out, err
}
