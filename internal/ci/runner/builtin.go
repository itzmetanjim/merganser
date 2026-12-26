package runner

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/klauspost/compress/zstd"

	"github.com/itzmetanjim/merganser/internal/ci/flow"
	"github.com/itzmetanjim/merganser/internal/glob"
)

func basic(token string) string {
	return base64.StdEncoding.EncodeToString([]byte("x-access-token:" + token))
}

// inner is a call of a built-in action.
type inner struct {
	s    *scope
	l    *stepLog
	with map[string]string
	step map[string]string
	fx   *effects
	name string
}

func (c *inner) on(k string) bool { return strings.EqualFold(c.with[k], "true") }

type builtinFunc func(context.Context, *inner) error

// builtins stand in for actions that only work with the server they were made
// for, or that nearly every workflow uses. The short names are our own.
func builtin(uses string) builtinFunc {
	n, _, _ := strings.Cut(uses, "@")
	n = strings.TrimPrefix(strings.ToLower(n), "actions/")
	switch n {
	case "checkout":
		return checkout
	case "upload-artifact":
		return uploadArtifact
	case "download-artifact":
		return downloadArtifact
	case "cache":
		return func(ctx context.Context, c *inner) error { return cache(ctx, c, true, true) }
	case "cache/restore":
		return func(ctx context.Context, c *inner) error { return cache(ctx, c, true, false) }
	case "cache/save":
		return func(ctx context.Context, c *inner) error { return cache(ctx, c, false, true) }
	case "configure-pages":
		return configurePages
	case "upload-pages-artifact":
		return uploadPages
	case "deploy-pages":
		return deployPages
	}
	return nil
}

func checkout(ctx context.Context, c *inner) error {
	j := c.s.j
	g := j.github()
	own := flow.Text(g["repository"])
	repo := or(c.with["repository"], own)
	if !regexp.MustCompile(`^[\w.-]+/[\w.-]+$`).MatchString(repo) {
		return fmt.Errorf("%q isn't a repository", repo)
	}
	dir := j.space
	if p := c.with["path"]; p != "" {
		dir = filepath.Join(j.space, filepath.FromSlash(p))
		if r, err := filepath.Rel(j.space, dir); err != nil || strings.HasPrefix(r, "..") {
			return fmt.Errorf("the path %s is outside of the workspace", p)
		}
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	server := or(strings.TrimSuffix(c.with["github-server-url"], "/"), j.t.URL)
	token := c.with["token"]
	if token == "" && server == j.t.URL {
		token = j.t.Token
	}
	if token != "" {
		j.pub.hide(token)
		j.pub.hide(basic(token))
	}
	url := server + "/" + repo
	if j.t.URL == "" {
		url = flow.Text(g["clone_from"])
	}
	inHost := !j.m.has(ctx, "git")
	if inHost {
		url, server = outer(url), outer(server)
	}
	env := map[string]string{"GIT_TERMINAL_PROMPT": "0", "HOME": j.m.home()}
	if token != "" {
		env["GIT_CONFIG_COUNT"], env["GIT_CONFIG_KEY_0"], env["GIT_CONFIG_VALUE_0"] = "1", "http."+server+"/.extraheader", "AUTHORIZATION: basic "+basic(token)
	}
	quiet := false
	git := func(args ...string) error {
		var out io.Writer = c.l
		if quiet {
			out = io.Discard
		} else {
			fmt.Fprintf(c.l, "##[command]git %s\n", strings.Join(args, " "))
		}
		m, at := j.m, j.m.path(dir)
		if inHost {
			m, at = &local{}, dir
		}
		n, err := m.run(ctx, command{args: append([]string{"git", "-c", "safe.directory=*"}, args...), env: env, dir: at, out: out})
		if err == nil && n != 0 {
			for len(args) > 2 && args[0] == "-c" {
				args = args[2:]
			}
			err = fmt.Errorf("git %s ended with exit code %d", args[0], n)
		}
		return err
	}
	ref, sha := c.with["ref"], ""
	if ref == "" && repo == own {
		ref, sha = flow.Text(g["ref"]), flow.Text(g["sha"])
	}
	if isCommit(ref) {
		ref, sha = "", ref
	}
	format := "sha1"
	if s := or(sha, map[bool]string{true: flow.Text(g["sha"])}[repo == own]); s != "" {
		if len(s) == 64 {
			format = "sha256"
		}
	} else {
		var b bytes.Buffer
		x := exec.CommandContext(ctx, "git", "ls-remote", outer(url), "HEAD")
		x.Env, x.Stdout = gitEnv(outer(server), token), &b
		if x.Run() == nil && len(strings.Fields(b.String() + " x")[0]) == 64 {
			format = "sha256"
		}
	}
	if err := git("init", "-q", "--object-format="+format, "."); err != nil {
		return err
	}
	if quiet = true; git("remote", "add", "origin", url) != nil {
		if err := git("remote", "set-url", "origin", url); err != nil {
			return err
		}
	}
	git("config", "gc.auto", "0")
	quiet = false
	depth := 1
	if d := c.with["fetch-depth"]; d != "" {
		n, err := strconv.Atoi(d)
		if err != nil {
			return errors.New("fetch-depth has to be a number")
		}
		depth = n
	}
	fetch := []string{"-c", "protocol.version=2", "fetch", "--prune", "--no-recurse-submodules"}
	if !strings.EqualFold(c.with["show-progress"], "true") {
		fetch = append(fetch, "-q")
	}
	if f := c.with["filter"]; f != "" {
		fetch = append(fetch, "--filter="+f)
	} else if c.with["sparse-checkout"] != "" {
		fetch = append(fetch, "--filter=blob:none")
	}
	if depth > 0 {
		fetch = append(fetch, "--depth="+strconv.Itoa(depth))
	} else if _, err := os.Stat(filepath.Join(dir, ".git", "shallow")); err == nil {
		fetch = append(fetch, "--unshallow")
	}
	if c.on("fetch-tags") || depth == 0 {
		fetch = append(fetch, "--tags")
	} else {
		fetch = append(fetch, "--no-tags")
	}
	// What to check out: a branch with a name, or a commit without one.
	start, branch := "", ""
	specs := []string{}
	take := func(full string) {
		if b, ok := strings.CutPrefix(full, "refs/heads/"); ok {
			branch, start = b, "refs/remotes/origin/"+b
			specs = append(specs, "+"+or(sha, full)+":"+start)
		} else if t, ok := strings.CutPrefix(full, "refs/tags/"); ok {
			start = "refs/tags/" + t
			specs = append(specs, "+"+full+":"+start)
		} else {
			start = "refs/remotes/" + strings.TrimPrefix(full, "refs/")
			specs = append(specs, "+"+or(sha, full)+":"+start)
		}
	}
	switch {
	case strings.HasPrefix(ref, "refs/"):
		take(ref)
	case ref != "":
		var b bytes.Buffer
		x := exec.CommandContext(ctx, "git", "ls-remote", outer(url), "refs/heads/"+ref, "refs/tags/"+ref)
		x.Env, x.Stdout = gitEnv(outer(server), token), &b
		x.Run()
		if f := strings.Fields(b.String()); len(f) > 1 {
			take(f[1])
		} else {
			start = "FETCH_HEAD"
			specs = append(specs, ref)
		}
	case sha != "":
		start = sha
		specs = append(specs, sha)
	default:
		start = "FETCH_HEAD"
		specs = append(specs, "HEAD")
	}
	var err error
	try := func(args ...string) error {
		for range 3 {
			if err = git(args...); err == nil || ctx.Err() != nil {
				break
			}
		}
		return err
	}
	if depth == 0 {
		// The commit comes after all of the branches, since a branch can have
		// moved on, and git doesn't take two commits for one name.
		if err := try(append(fetch, "origin", "+refs/heads/*:refs/remotes/origin/*")...); err != nil {
			return err
		}
		fetch = []string{"-c", "protocol.version=2", "fetch", "--no-tags", "--no-recurse-submodules", "-q"}
		if f := c.with["filter"]; f != "" {
			fetch = append(fetch, "--filter="+f)
		}
	}
	if err := try(append(append(fetch, "origin"), specs...)...); err != nil {
		return err
	}
	if sc := strings.Fields(c.with["sparse-checkout"]); len(sc) > 0 {
		mode := "--cone"
		if strings.EqualFold(c.with["sparse-checkout-cone-mode"], "false") {
			mode = "--no-cone"
		}
		if err := git(append([]string{"sparse-checkout", "set", mode}, sc...)...); err != nil {
			return err
		}
	}
	if c.on("lfs") {
		if err := git("lfs", "install", "--local"); err != nil {
			return err
		}
	}
	if branch != "" {
		err = git("checkout", "-q", "--force", "-B", branch, start)
	} else {
		err = git("-c", "advice.detachedHead=false", "checkout", "-q", "--force", start)
	}
	if err != nil {
		return err
	}
	if v := c.with["submodules"]; strings.EqualFold(v, "true") || strings.EqualFold(v, "recursive") {
		a := []string{"submodule", "update", "--init", "--force"}
		if depth > 0 {
			a = append(a, "--depth="+strconv.Itoa(depth))
		}
		if strings.EqualFold(v, "recursive") {
			a = append(a, "--recursive")
		}
		if err := git(a...); err != nil {
			return err
		}
	}
	var b bytes.Buffer
	x := exec.CommandContext(ctx, "git", "-c", "safe.directory=*", "rev-parse", "HEAD")
	x.Dir, x.Stdout = dir, &b
	x.Run()
	c.fx.outputs["commit"], c.fx.outputs["ref"] = strings.TrimSpace(b.String()), or(c.with["ref"], ref)
	fmt.Fprintf(c.l, "HEAD is now at %s\n", c.fx.outputs["commit"])
	if token != "" && !strings.EqualFold(c.with["persist-credentials"], "false") {
		quiet = true
		// Later git commands of the job use the token too, until it ends.
		if err := git("config", "--local", "http."+server+"/.extraheader", "AUTHORIZATION: basic "+basic(token)); err != nil {
			return err
		}
		j.after(&post{name: c.name, s: c.s, run: func(ctx2 context.Context, l *stepLog) error {
			ctx = ctx2
			git("config", "--local", "--unset-all", "http."+server+"/.extraheader")
			return nil
		}})
	}
	return nil
}

// reach gives a path of the runner for one that a step named.
func (c *inner) reach(ctx context.Context, p string) (string, error) {
	j := c.s.j
	if p == "~" || strings.HasPrefix(p, "~/") {
		p = j.m.home() + p[1:]
	}
	if !path.IsAbs(filepath.ToSlash(p)) && !filepath.IsAbs(p) {
		return filepath.Join(j.space, filepath.FromSlash(p)), nil
	}
	if h := j.m.host(p); h != "" {
		return h, nil
	}
	b, ok := j.m.(*box)
	if !ok {
		return p, nil
	}
	to := filepath.Join(j.temp, "_out-"+short())
	if err := os.MkdirAll(to, 0o755); err != nil {
		return "", err
	}
	if _, err := dockerOut(ctx, "cp", b.id+":"+p, to); err != nil {
		return "", err
	}
	return filepath.Join(to, path.Base(p)), nil
}

type found struct{ file, name string }

// gather finds the files that path: names. Their names in the archive start
// where all of them are together.
func (c *inner) gather(ctx context.Context, hidden bool) ([]found, error) {
	var in, not []string
	for _, l := range strings.Split(c.with["path"], "\n") {
		if l = strings.TrimSpace(l); l == "" {
			continue
		}
		if x, ok := strings.CutPrefix(l, "!"); ok {
			not = append(not, x)
		} else {
			in = append(in, l)
		}
	}
	if len(in) == 0 {
		return nil, errors.New("path is needed")
	}
	abs := func(p string) string {
		if !filepath.IsAbs(p) {
			p = filepath.Join(c.s.j.space, p)
		}
		return filepath.ToSlash(filepath.Clean(p))
	}
	seen := map[string]bool{}
	var files []string
	root := ""
	for _, p := range in {
		fixed, _, wild := p, "", strings.ContainsAny(p, "*?[")
		if wild {
			fixed = p[:strings.IndexAny(p, "*?[")]
			fixed = fixed[:strings.LastIndexByte(fixed, '/')+1]
		}
		at, err := c.reach(ctx, or(strings.TrimSuffix(fixed, "/"), "."))
		if err != nil {
			return nil, err
		}
		at = filepath.ToSlash(at)
		base := at
		filepath.WalkDir(at, func(f string, d os.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			f = filepath.ToSlash(f)
			if !hidden && f != at && strings.HasPrefix(d.Name(), ".") {
				if d.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			if s, err := os.Stat(f); err != nil || !s.Mode().IsRegular() {
				return nil
			}
			if f == at {
				base = path.Dir(at)
			}
			rel := strings.TrimPrefix(strings.TrimPrefix(f, at), "/")
			if tail := strings.TrimPrefix(p, fixed); wild && !glob.Match(tail, rel) && !glob.Match(strings.TrimSuffix(tail, "/")+"/**", rel) {
				return nil
			}
			for _, n := range not {
				if a := abs(n); glob.Match(a, f) || glob.Match(strings.TrimSuffix(a, "/")+"/**", f) {
					return nil
				}
			}
			if !seen[f] {
				seen[f] = true
				files = append(files, f)
			}
			return nil
		})
		if root == "" {
			root = base
		}
		for root != "/" && base != root && !strings.HasPrefix(base+"/", root+"/") {
			root = path.Dir(root)
		}
	}
	var out []found
	for _, f := range files {
		out = append(out, found{f, strings.TrimPrefix(strings.TrimPrefix(f, root), "/")})
	}
	return out, nil
}

func (c *inner) none(kind string) error {
	m := "No files were found at " + strings.Join(strings.Fields(c.with["path"]), ", ")
	switch or(kind, "warn") {
	case "error":
		return errors.New(m)
	case "ignore":
		fmt.Fprintln(c.l, m)
	default:
		c.s.j.pub.note(Note{Level: "warning", Message: m, Step: c.l.st.Number})
		fmt.Fprintln(c.l, "##[warning]"+m)
	}
	return nil
}

func uploadArtifact(ctx context.Context, c *inner) error {
	name := or(c.with["name"], "artifact")
	if strings.ContainsAny(name, "\":<>|*?\r\n\\/") {
		return fmt.Errorf("an artifact can't be called %q", name)
	}
	l, err := c.gather(ctx, c.on("include-hidden-files"))
	if err != nil {
		return err
	}
	if len(l) == 0 {
		return c.none(c.with["if-no-files-found"])
	}
	level := 6
	if n, err := strconv.Atoi(c.with["compression-level"]); err == nil {
		level = n
	}
	f, err := os.CreateTemp(c.s.j.temp, "artifact-*.zip")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	z := zip.NewWriter(f)
	for _, x := range l {
		s, err := os.Stat(x.file)
		if err != nil {
			return err
		}
		h, _ := zip.FileInfoHeader(s)
		h.Name = x.name
		if h.Method = zip.Deflate; level == 0 {
			h.Method = zip.Store
		}
		w, err := z.CreateHeader(h)
		if err != nil {
			return err
		}
		r, err := os.Open(x.file)
		if err != nil {
			return err
		}
		_, err = io.Copy(w, r)
		r.Close()
		if err != nil {
			return err
		}
	}
	if err := z.Close(); err != nil {
		return err
	}
	return c.send(ctx, name, f, len(l))
}

func (c *inner) send(ctx context.Context, name string, f *os.File, n int) error {
	size, err := f.Seek(0, io.SeekEnd)
	if err != nil {
		return err
	}
	f.Seek(0, io.SeekStart)
	days, _ := strconv.Atoi(c.with["retention-days"])
	a, err := c.s.j.h.SaveArtifact(ctx, name, days, c.on("overwrite"), size, f)
	if err != nil {
		return err
	}
	c.fx.outputs["artifact-id"], c.fx.outputs["artifact-url"], c.fx.outputs["artifact-digest"] = strconv.FormatInt(a.ID, 10), a.URL, a.Sum
	fmt.Fprintf(c.l, "Kept %d files as the artifact %q (%d bytes)\n", n, name, size)
	return nil
}

func downloadArtifact(ctx context.Context, c *inner) error {
	j := c.s.j
	repo, run, token := c.with["repository"], c.with["run-id"], c.with["github-token"]
	l, err := j.h.Artifacts(ctx, repo, run, token)
	if err != nil {
		return err
	}
	want := func(a Artifact) bool {
		if ids := c.with["artifact-ids"]; ids != "" {
			return slices.Contains(strings.FieldsFunc(ids, func(r rune) bool { return r == ',' || r == ' ' }), strconv.FormatInt(a.ID, 10))
		}
		if n := c.with["name"]; n != "" {
			return a.Name == n
		}
		return c.with["pattern"] == "" || glob.Match(c.with["pattern"], a.Name)
	}
	to := filepath.Join(j.space, filepath.FromSlash(c.with["path"]))
	if p := c.with["path"]; filepath.IsAbs(p) {
		if to = j.m.host(p); to == "" {
			return fmt.Errorf("%s can't be reached; use a path in the workspace", p)
		}
	}
	n := 0
	for _, a := range l {
		if !want(a) {
			continue
		}
		n++
		dir := to
		if c.with["name"] == "" && !c.on("merge-multiple") && (c.with["artifact-ids"] == "" || strings.ContainsAny(c.with["artifact-ids"], ", ")) {
			dir = filepath.Join(to, a.Name)
		}
		r, err := j.h.OpenArtifact(ctx, repo, token, a.ID)
		if err != nil {
			return err
		}
		f, err := os.CreateTemp(j.temp, "artifact-*.zip")
		if err == nil {
			_, err = io.Copy(f, r)
			f.Close()
		}
		r.Close()
		if err == nil {
			err = unzip(f.Name(), dir)
		}
		os.Remove(f.Name())
		if err != nil {
			return fmt.Errorf("the artifact %s: %w", a.Name, err)
		}
		fmt.Fprintf(c.l, "Fetched the artifact %q\n", a.Name)
	}
	if n == 0 && c.with["name"] != "" {
		return fmt.Errorf("there is no artifact %q", c.with["name"])
	}
	c.fx.outputs["download-path"] = j.m.path(to)
	return nil
}

func unzip(file, dir string) error {
	z, err := zip.OpenReader(file)
	if err != nil {
		return err
	}
	defer z.Close()
	for _, f := range z.File {
		n := filepath.FromSlash(f.Name)
		if !filepath.IsLocal(n) {
			return fmt.Errorf("it has a file that would land outside: %s", f.Name)
		}
		if strings.HasSuffix(f.Name, "/") || !f.Mode().IsRegular() {
			continue
		}
		to := filepath.Join(dir, n)
		if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
			return err
		}
		r, err := f.Open()
		if err != nil {
			return err
		}
		w, err := os.OpenFile(to, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644|f.Mode().Perm()&0o111)
		if err == nil {
			_, err = io.Copy(w, r)
			if e := w.Close(); err == nil {
				err = e
			}
		}
		r.Close()
		if err != nil {
			return err
		}
	}
	return nil
}

var reSafe = regexp.MustCompile(`^[\w./~*?@+=, -]+$`)

// cachePaths turns path: into what tar gets, as the steps see it.
func (c *inner) cachePaths(ctx context.Context) ([]string, error) {
	j := c.s.j
	var out []string
	var here []string
	for _, l := range strings.Split(c.with["path"], "\n") {
		if l = strings.TrimSpace(l); l == "" {
			continue
		}
		bare := strings.TrimPrefix(l, "!")
		if path.IsAbs(bare) || strings.HasPrefix(bare, "~") {
			if l[0] == '!' {
				continue
			}
			if !reSafe.MatchString(l) || strings.Contains(l, "**") {
				return nil, fmt.Errorf("the path %q can't be kept", l)
			}
			var b bytes.Buffer
			q := strings.ReplaceAll(l, " ", `\ `)
			if _, err := j.m.run(ctx, command{args: []string{"sh", "-c", `for p in ` + q + `; do [ -e "$p" ] && printf '%s\n' "$p"; done; true`}, env: map[string]string{"HOME": j.m.home()}, out: &b}); err != nil {
				return nil, err
			}
			out = append(out, strings.Fields(b.String())...)
			continue
		}
		here = append(here, l)
	}
	if len(here) > 0 {
		if !slices.ContainsFunc(here, func(s string) bool { return strings.ContainsAny(s, "*?[!") }) {
			for _, l := range here {
				if _, err := os.Lstat(filepath.Join(j.space, filepath.FromSlash(l))); err == nil {
					out = append(out, path.Join(j.m.path(j.space), l))
				}
			}
			return out, nil
		}
		l, err := find(j.space, here)
		if err != nil {
			return nil, err
		}
		for _, f := range l {
			out = append(out, j.m.path(f))
		}
	}
	return out, nil
}

func cache(ctx context.Context, c *inner, restore, save bool) error {
	j := c.s.j
	key := c.with["key"]
	if key == "" || len(key) > 512 || strings.Contains(key, ",") {
		return errors.New("a cache needs a key of up to 512 letters without a comma")
	}
	sum := sha256.Sum256([]byte("1\x00" + strings.Join(strings.Fields(c.with["path"]), "\n") + "\x00" + osName() + archName()))
	version := hex.EncodeToString(sum[:])
	hit := ""
	if restore {
		keys := []string{key}
		for _, k := range strings.Split(c.with["restore-keys"], "\n") {
			if k = strings.TrimSpace(k); k != "" {
				keys = append(keys, k)
			}
		}
		var err error
		if hit, err = c.restore(ctx, keys, version); err != nil {
			fmt.Fprintf(c.l, "##[warning]The cache can't be read: %v\n", err)
		}
		c.fx.outputs["cache-hit"] = strconv.FormatBool(hit == key)
		if hit == "" {
			c.fx.outputs["cache-hit"] = ""
		}
		c.fx.outputs["cache-primary-key"], c.fx.outputs["cache-matched-key"] = key, hit
		if hit == "" {
			if c.on("fail-on-cache-miss") {
				return fmt.Errorf("there is no cache for %s", key)
			}
			fmt.Fprintf(c.l, "There is no cache for %s\n", strings.Join(keys, ", "))
		} else {
			fmt.Fprintf(c.l, "Restored from %s\n", hit)
		}
	}
	if !save {
		return nil
	}
	if !restore {
		return c.save(ctx, c.l, key, version)
	}
	if hit != key {
		cond := "success()"
		if c.on("save-always") {
			cond = "always()"
		}
		j.after(&post{name: c.name, cond: cond, s: c.s, run: func(ctx context.Context, l *stepLog) error {
			return c.save(ctx, l, key, version)
		}})
	}
	return nil
}

func (c *inner) restore(ctx context.Context, keys []string, version string) (string, error) {
	hit, r, err := c.s.j.h.FindCache(ctx, keys, version)
	if err != nil || hit == "" {
		return "", err
	}
	if c.on("lookup-only") {
		r.Close()
		return hit, nil
	}
	defer r.Close()
	z, err := zstd.NewReader(r)
	if err != nil {
		return "", err
	}
	defer z.Close()
	n, err := c.s.j.m.run(ctx, command{args: []string{"tar", "-C", "/", "-xpf", "-"}, in: z, out: c.l})
	if err == nil && n != 0 {
		err = fmt.Errorf("tar ended with exit code %d", n)
	}
	return hit, err
}

func (c *inner) save(ctx context.Context, l *stepLog, key, version string) error {
	j := c.s.j
	if m := j.t.Cache; m == "read" || m == "none" {
		fmt.Fprintf(l, "This job may not save caches (cache-mode: %s).\n", m)
		return nil
	}
	ps, err := c.cachePaths(ctx)
	if err != nil {
		return err
	}
	if len(ps) == 0 {
		fmt.Fprintln(l, "##[warning]There is nothing to keep at these paths.")
		return nil
	}
	f, err := os.CreateTemp(j.temp, "cache-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	z, _ := zstd.NewWriter(f, zstd.WithEncoderLevel(zstd.SpeedDefault))
	for i := range ps {
		ps[i] = strings.TrimPrefix(ps[i], "/")
	}
	var bad bytes.Buffer
	n, err := j.m.run(ctx, command{args: []string{"sh", "-c", `exec tar -C / -cf - --null -T - 2>/dev/null`}, in: strings.NewReader(strings.Join(ps, "\x00") + "\x00"), out: z})
	if e := z.Close(); err == nil {
		err = e
	}
	if err != nil || n > 1 {
		return fmt.Errorf("the cache can't be made: tar ended with %d %v%s", n, err, bad.String())
	}
	size, _ := f.Seek(0, io.SeekEnd)
	f.Seek(0, io.SeekStart)
	if err := j.h.SaveCache(ctx, key, version, size, f); err != nil {
		fmt.Fprintf(l, "##[warning]The cache isn't saved: %v\n", err)
		return nil
	}
	fmt.Fprintf(l, "Saved %d bytes as %s\n", size, key)
	return nil
}

func configurePages(_ context.Context, c *inner) error {
	g := c.s.j.github()
	u := flow.Text(g["pages_url"])
	c.fx.outputs["base_url"] = u
	if i := strings.Index(u, "://"); i > 0 {
		host, p, _ := strings.Cut(u[i+3:], "/")
		c.fx.outputs["origin"], c.fx.outputs["host"] = u[:i+3]+host, host
		c.fx.outputs["base_path"] = strings.TrimSuffix("/"+p, "/")
	}
	return nil
}

// uploadPages packs a site the way that the action of that name does: a tar
// file in an artifact.
func uploadPages(ctx context.Context, c *inner) error {
	j := c.s.j
	dir, err := c.reach(ctx, or(c.with["path"], "_site"))
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(j.temp, "site-*.zip")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	z := zip.NewWriter(f)
	w, err := z.Create("artifact.tar")
	if err != nil {
		return err
	}
	t := tar.NewWriter(w)
	n := 0
	err = filepath.Walk(dir, func(p string, s os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		r, _ := filepath.Rel(dir, p)
		if s.IsDir() && (s.Name() == ".git" || s.Name() == ".github" || s.Name() == ".forge") {
			return filepath.SkipDir
		}
		if s, err = os.Stat(p); err != nil || !s.Mode().IsRegular() {
			return nil
		}
		h, _ := tar.FileInfoHeader(s, "")
		h.Name, h.Uname, h.Gname, h.Uid, h.Gid = filepath.ToSlash(r), "", "", 0, 0
		if err := t.WriteHeader(h); err != nil {
			return err
		}
		x, err := os.Open(p)
		if err != nil {
			return err
		}
		defer x.Close()
		n++
		_, err = io.Copy(t, x)
		return err
	})
	if err == nil {
		err = t.Close()
	}
	if err == nil {
		err = z.Close()
	}
	if err != nil {
		return err
	}
	c.with["overwrite"] = "true"
	err = c.send(ctx, or(c.with["name"], "github-pages"), f, n)
	c.fx.outputs["artifact_id"] = c.fx.outputs["artifact-id"]
	return err
}

func deployPages(ctx context.Context, c *inner) error {
	u, err := c.s.j.h.PublishPages(ctx, or(c.with["artifact_name"], "github-pages"))
	if err != nil {
		return err
	}
	c.fx.outputs["page_url"] = u
	fmt.Fprintf(c.l, "The site is at %s\n", u)
	return nil
}
