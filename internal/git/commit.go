package git

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/itzmetanjim/merganser/internal/oid"
)

// Person is a name in a commit or tag.
type Person struct {
	Name  string
	Email string
	When  time.Time
}

func (p Person) String() string {
	clean := func(s string) string {
		return strings.TrimSpace(strings.Map(func(r rune) rune {
			if r == '<' || r == '>' || r == '\n' || r == 0 {
				return -1
			}
			return r
		}, s))
	}
	name := clean(p.Name)
	if name == "" {
		name = "unknown"
	}
	return fmt.Sprintf("%s <%s> %d %s", name, clean(p.Email), p.When.Unix(), p.When.Format("-0700"))
}

func parsePerson(s string) Person {
	var p Person
	i, j := strings.LastIndex(s, "<"), strings.LastIndex(s, ">")
	if i < 0 || j < i {
		p.Name = strings.TrimSpace(s)
		return p
	}
	p.Name, p.Email = strings.TrimSpace(s[:i]), s[i+1:j]
	f := strings.Fields(s[j+1:])
	if len(f) == 0 {
		return p
	}
	p.When = unix(f[0])
	if len(f) > 1 {
		if n, err := strconv.Atoi(f[1]); err == nil {
			p.When = p.When.In(time.FixedZone("", (n/100*60+n%100)*60))
		}
	}
	return p
}

func unix(s string) time.Time {
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return time.Time{}
	}
	return time.Unix(n, 0).UTC()
}

// Commit is a parsed commit.
type Commit struct {
	ID        string
	Tree      string
	Parents   []string
	Author    Person
	Committer Person
	Message   string
	Signature string // detached signature, armored
	Signed    []byte // the bytes the signature covers
	ChangeID  string // stable identity that tools such as Jujutsu keep
}

// Title is the first line of the message.
func (c *Commit) Title() string { t, _, _ := strings.Cut(c.Message, "\n"); return strings.TrimSpace(t) }

// Body is the message without its title.
func (c *Commit) Body() string {
	_, b, _ := strings.Cut(c.Message, "\n")
	return strings.TrimSpace(b)
}

// Parent is the first parent, or empty.
func (c *Commit) Parent() string {
	if len(c.Parents) == 0 {
		return ""
	}
	return c.Parents[0]
}

// CoAuthors reads Co-authored-by trailers.
func (c *Commit) CoAuthors() []Person {
	var out []Person
	for _, l := range strings.Split(c.Message, "\n") {
		k, v, ok := strings.Cut(l, ":")
		if ok && strings.EqualFold(strings.TrimSpace(k), "co-authored-by") {
			if p := parsePerson(v); p.Email != "" {
				out = append(out, p)
			}
		}
	}
	return out
}

func parseCommit(id string, f oid.Format, data []byte) *Commit {
	c := &Commit{ID: id}
	sig := f.SignatureHeader()
	head, msg, _ := bytes.Cut(data, []byte("\n\n"))
	c.Message = string(msg)
	var signed bytes.Buffer
	lines := strings.Split(string(head), "\n")
	for i := 0; i < len(lines); i++ {
		k, v, _ := strings.Cut(lines[i], " ")
		full := lines[i]
		for i+1 < len(lines) && strings.HasPrefix(lines[i+1], " ") {
			i++
			v += "\n" + lines[i][1:]
			full += "\n" + lines[i]
		}
		switch k {
		case "tree":
			c.Tree = v
		case "parent":
			c.Parents = append(c.Parents, v)
		case "author":
			c.Author = parsePerson(v)
		case "committer":
			c.Committer = parsePerson(v)
		case "change-id":
			c.ChangeID = v
		case sig:
			c.Signature = v
			continue
		case "gpgsig", "gpgsig-sha256":
			// A signature over the other format. It isn't part of what
			// this one covers.
			continue
		}
		signed.WriteString(full + "\n")
	}
	if c.Signature != "" {
		signed.WriteString("\n")
		signed.Write(msg)
		c.Signed = signed.Bytes()
	}
	return c
}

// Commit loads one commit by branch, tag or ID.
func (r *Repo) Commit(rev string) (*Commit, error) {
	id, err := r.Resolve(rev)
	if err != nil {
		return nil, err
	}
	o, err := r.Read(id)
	if err != nil {
		return nil, err
	}
	return parseCommit(o.ID, r.Format, o.Data), nil
}

// Tag is an annotated tag.
type Tag struct {
	ID, Object, Type, Name string
	Tagger                 Person
	Message, Signature     string
	Signed                 []byte
}

// Tag loads an annotated tag object.
func (r *Repo) Tag(id string) (*Tag, error) {
	o, err := r.Read(id)
	if err != nil {
		return nil, err
	}
	if o.Type != "tag" {
		return nil, ErrNotFound
	}
	t := &Tag{ID: o.ID}
	head, msg, _ := bytes.Cut(o.Data, []byte("\n\n"))
	for _, l := range strings.Split(string(head), "\n") {
		k, v, _ := strings.Cut(l, " ")
		switch k {
		case "object":
			t.Object = v
		case "type":
			t.Type = v
		case "tag":
			t.Name = v
		case "tagger":
			t.Tagger = parsePerson(v)
		}
	}
	t.Message = string(msg)
	for _, m := range []string{"-----BEGIN SSH SIGNATURE-----", "-----BEGIN PGP SIGNATURE-----"} {
		if i := strings.Index(t.Message, m); i >= 0 {
			t.Signature = t.Message[i:]
			t.Signed = append(append(append([]byte{}, head...), "\n\n"...), t.Message[:i]...)
			t.Message = t.Message[:i]
			break
		}
	}
	return t, nil
}

// LogOptions filters history.
type LogOptions struct {
	Rev         string
	Not         []string
	Path        string
	Authors     []string // any of them; a part of the name or address is enough
	Committers  []string
	Grep        string
	Since       time.Time
	Until       time.Time
	Skip        int
	Limit       int
	Reverse     bool
	FirstParent bool
	Topo        bool
	Follow      bool
}

func (o LogOptions) args() []string {
	var a []string
	if o.Skip > 0 {
		a = append(a, fmt.Sprintf("--skip=%d", o.Skip))
	}
	if o.Limit > 0 {
		a = append(a, fmt.Sprintf("--max-count=%d", o.Limit))
	}
	for _, x := range o.Authors {
		a = append(a, "--author="+x, "--regexp-ignore-case", "--fixed-strings")
	}
	for _, x := range o.Committers {
		a = append(a, "--committer="+x, "--regexp-ignore-case", "--fixed-strings")
	}
	if o.Grep != "" {
		a = append(a, "--grep="+o.Grep, "--regexp-ignore-case", "--fixed-strings")
	}
	if !o.Since.IsZero() {
		a = append(a, fmt.Sprintf("--since=%d", o.Since.Unix()))
	}
	if !o.Until.IsZero() {
		a = append(a, fmt.Sprintf("--until=%d", o.Until.Unix()))
	}
	if o.Reverse {
		a = append(a, "--reverse")
	}
	if o.FirstParent {
		a = append(a, "--first-parent")
	}
	if o.Topo {
		a = append(a, "--topo-order")
	}
	a = append(a, o.Rev)
	for _, n := range o.Not {
		if !oid.IsZero(n) {
			a = append(a, "^"+n)
		}
	}
	a = append(a, "--")
	if o.Path != "" {
		a = append(a, o.Path)
	}
	return a
}

// LogIDs lists commit IDs.
func (r *Repo) LogIDs(ctx context.Context, o LogOptions) ([]string, error) {
	args := append([]string{"rev-list"}, o.args()...)
	if o.Follow && o.Path != "" {
		args = append([]string{"log", "--follow", "--format=%H"}, o.args()...)
	}
	out, err := r.Run(ctx, args...)
	return strings.Fields(string(out)), err
}

// Log lists commits.
func (r *Repo) Log(ctx context.Context, o LogOptions) ([]*Commit, error) {
	ids, err := r.LogIDs(ctx, o)
	if err != nil {
		return nil, err
	}
	return r.Commits(ids)
}

// Commits loads commits by ID.
func (r *Repo) Commits(ids []string) ([]*Commit, error) {
	out := make([]*Commit, 0, len(ids))
	for _, id := range ids {
		o, err := r.Read(id)
		if err != nil {
			return nil, err
		}
		out = append(out, parseCommit(o.ID, r.Format, o.Data))
	}
	return out, nil
}

// Count counts the commits that Log would list.
func (r *Repo) Count(ctx context.Context, o LogOptions) (int, error) {
	s, err := r.Line(ctx, append([]string{"rev-list", "--count"}, o.args()...)...)
	if err != nil {
		return 0, err
	}
	return strconv.Atoi(s)
}

// Entry is one name in a tree.
type Entry struct {
	Mode string
	Type string // blob, tree or commit
	ID   string
	Size int64
	Path string // relative to the root of the repository
}

// Name is the last part of the path.
func (e *Entry) Name() string { return path.Base(e.Path) }

// IsDir, IsLink and IsSubmodule describe the entry.
func (e *Entry) IsDir() bool       { return e.Type == "tree" }
func (e *Entry) IsLink() bool      { return e.Mode == "120000" }
func (e *Entry) IsSubmodule() bool { return e.Type == "commit" }

// Tree lists a directory, folders first.
func (r *Repo) Tree(ctx context.Context, rev, dir string, recursive bool) ([]*Entry, error) {
	args := []string{"ls-tree", "-z", "--long"}
	if recursive {
		args = append(args, "-r", "-t")
	}
	args = append(args, "--full-tree", rev)
	if dir = strings.Trim(dir, "/"); dir != "" {
		args = append(args, "--", dir+"/")
	}
	out, err := r.Run(ctx, args...)
	if err != nil {
		return nil, ErrNotFound
	}
	var es []*Entry
	for _, l := range strings.Split(string(out), "\x00") {
		h, p, ok := strings.Cut(l, "\t")
		f := strings.Fields(h)
		if !ok || len(f) != 4 {
			continue
		}
		e := &Entry{Mode: f[0], Type: f[1], ID: f[2], Path: p}
		e.Size, _ = strconv.ParseInt(f[3], 10, 64)
		es = append(es, e)
	}
	if len(es) == 0 && dir != "" {
		return nil, ErrNotFound
	}
	if !recursive {
		sort.SliceStable(es, func(i, j int) bool { return es[i].IsDir() && !es[j].IsDir() })
	}
	return es, nil
}

// Entry finds one path at a revision.
func (r *Repo) Entry(ctx context.Context, rev, p string) (*Entry, error) {
	p = strings.Trim(p, "/")
	if p == "" {
		o, err := r.Stat(rev + "^{tree}")
		if err != nil {
			return nil, err
		}
		return &Entry{Mode: "040000", Type: "tree", ID: o.ID}, nil
	}
	out, err := r.Run(ctx, "ls-tree", "-z", "--long", "--full-tree", rev, "--", p)
	if err != nil {
		return nil, ErrNotFound
	}
	h, name, ok := strings.Cut(strings.TrimRight(string(out), "\x00"), "\t")
	f := strings.Fields(h)
	if !ok || len(f) != 4 || name != p {
		return nil, ErrNotFound
	}
	e := &Entry{Mode: f[0], Type: f[1], ID: f[2], Path: p}
	e.Size, _ = strconv.ParseInt(f[3], 10, 64)
	return e, nil
}

// LastChanges finds the newest commit that touched each entry of a directory.
// It walks history once and gives up after a while on very old files.
func (r *Repo) LastChanges(ctx context.Context, rev, dir string, names []string) (map[string]*Commit, error) {
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	want := map[string]bool{}
	for _, n := range names {
		want[n] = true
	}
	prefix := strings.Trim(dir, "/")
	args := []string{"log", "--format=%x01%H", "--name-only", "-z", "--no-renames", "-m", "--first-parent", rev, "--"}
	if prefix != "" {
		args = append(args, prefix)
		prefix += "/"
	}
	c := r.Cmd(ctx, args...)
	out, err := c.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := c.Start(); err != nil {
		return nil, err
	}
	found := map[string]string{}
	br := newBufReader(out)
	cur := ""
	for len(want) > 0 {
		tok, err := br.until(0)
		if err != nil {
			break
		}
		for _, part := range strings.Split(tok, "\n") {
			if id, ok := strings.CutPrefix(part, "\x01"); ok {
				cur = id
				continue
			}
			rest, ok := strings.CutPrefix(part, prefix)
			if !ok || part == "" {
				continue
			}
			name, _, _ := strings.Cut(rest, "/")
			if want[name] {
				found[name] = cur
				delete(want, name)
			}
		}
	}
	cancel()
	c.Wait()
	res := map[string]*Commit{}
	seen := map[string]*Commit{}
	for n, id := range found {
		if seen[id] == nil {
			o, err := r.Read(id)
			if err != nil {
				continue
			}
			seen[id] = parseCommit(id, r.Format, o.Data)
		}
		res[n] = seen[id]
	}
	return res, nil
}

func (b *bufReader) until(delim byte) (string, error) {
	var out []byte
	for {
		if err := b.fill(); err != nil {
			if len(out) > 0 {
				return string(out), nil
			}
			return "", err
		}
		if k := bytes.IndexByte(b.buf[b.i:b.n], delim); k >= 0 {
			out = append(out, b.buf[b.i:b.i+k]...)
			b.i += k + 1
			return string(out), nil
		}
		out = append(out, b.buf[b.i:b.n]...)
		b.i = b.n
	}
}

// WriteBlob stores a file.
func (r *Repo) WriteBlob(ctx context.Context, data []byte) (string, error) {
	out, err := r.RunIn(ctx, bytes.NewReader(data), nil, "hash-object", "-w", "--stdin")
	return strings.TrimSpace(string(out)), err
}

// WriteObject stores a raw object after checking its form.
func (r *Repo) WriteObject(ctx context.Context, kind string, data []byte) (string, error) {
	out, err := r.RunIn(ctx, bytes.NewReader(data), nil, "hash-object", "-w", "--stdin", "-t", kind)
	return strings.TrimSpace(string(out)), err
}

// Change is one file in an edit.
type Change struct {
	Path   string
	Mode   string // defaults to the old mode, or 100644
	ID     string // blob, or tree entry of any kind
	Data   []byte // written when ID is empty
	Delete bool
}

// CleanPath checks a path that came from outside.
func CleanPath(p string) (string, error) {
	c := path.Clean("/" + strings.ReplaceAll(p, "\\", "/"))[1:]
	if c == "" || strings.ContainsAny(c, "\x00\n") {
		return "", fmt.Errorf("%q isn't a usable path", p)
	}
	for _, part := range strings.Split(c, "/") {
		if l := strings.ToLower(part); l == ".git" || l == ".." || l == "git~1" {
			return "", fmt.Errorf("%q isn't a usable path", p)
		}
	}
	return c, nil
}

// WriteTree applies changes to a tree and gives the new tree. base may be
// empty for a tree from nothing.
func (r *Repo) WriteTree(ctx context.Context, base string, changes []Change) (string, error) {
	dir, err := os.MkdirTemp("", "forge-index")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(dir)
	env := []string{"GIT_INDEX_FILE=" + filepath.Join(dir, "index")}
	if base != "" {
		if _, err := r.RunIn(ctx, nil, env, "read-tree", base); err != nil {
			return "", err
		}
	}
	var in bytes.Buffer
	for _, c := range changes {
		p, err := CleanPath(c.Path)
		if err != nil {
			return "", err
		}
		if c.Delete {
			fmt.Fprintf(&in, "0 %s\t%s\x00", r.Zero(), p)
			continue
		}
		if c.ID == "" {
			if c.ID, err = r.WriteBlob(ctx, c.Data); err != nil {
				return "", err
			}
		}
		if c.Mode == "" {
			c.Mode = "100644"
			if base != "" {
				if e, err := r.Entry(ctx, base, p); err == nil && e.Type == "blob" {
					c.Mode = e.Mode
				}
			}
		}
		if c.Mode == "040000" {
			if _, err := r.RunIn(ctx, nil, env, "read-tree", "--prefix="+p+"/", c.ID); err != nil {
				return "", err
			}
			continue
		}
		fmt.Fprintf(&in, "%s %s\t%s\x00", c.Mode, c.ID, p)
	}
	if in.Len() > 0 {
		if _, err := r.RunIn(ctx, &in, env, "update-index", "-z", "--replace", "--index-info"); err != nil {
			return "", err
		}
	}
	out, err := r.RunIn(ctx, nil, env, "write-tree")
	return strings.TrimSpace(string(out)), err
}

// Signer makes an armored signature.
type Signer func([]byte) (string, error)

// CommitTree writes a commit.
func (r *Repo) CommitTree(ctx context.Context, tree string, parents []string, author, committer Person, message string, sign Signer) (string, error) {
	var head bytes.Buffer
	fmt.Fprintf(&head, "tree %s\n", tree)
	for _, p := range parents {
		fmt.Fprintf(&head, "parent %s\n", p)
	}
	fmt.Fprintf(&head, "author %s\ncommitter %s\n", author, committer)
	if !strings.HasSuffix(message, "\n") {
		message += "\n"
	}
	data := append(append([]byte{}, head.Bytes()...), "\n"+message...)
	if sign != nil {
		s, err := sign(data)
		if err != nil {
			return "", err
		}
		data = AddSignature(r.Format, data, s)
	}
	return r.WriteObject(ctx, "commit", data)
}

// AddSignature puts a signature into the headers of a commit.
func AddSignature(f oid.Format, commit []byte, sig string) []byte {
	head, msg, _ := bytes.Cut(commit, []byte("\n\n"))
	var b bytes.Buffer
	b.Write(head)
	b.WriteString("\n" + f.SignatureHeader() + " " + strings.ReplaceAll(strings.TrimRight(sig, "\n"), "\n", "\n ") + "\n\n")
	b.Write(msg)
	return b.Bytes()
}

// Merge is the outcome of a merge that touches no checkout.
type Merge struct {
	Tree      string
	Conflicts []string
}

// MergeTree merges two commits. base replaces the computed common ancestor
// when it isn't empty.
func (r *Repo) MergeTree(ctx context.Context, base, ours, theirs string) (*Merge, error) {
	args := []string{"merge-tree", "--write-tree", "--name-only", "-z", "--no-messages", "--allow-unrelated-histories"}
	if base != "" {
		args = append(args, "--merge-base="+base)
	}
	out, err := r.Run(ctx, append(args, ours, theirs)...)
	if err != nil && exitCode(err) != 1 {
		return nil, err
	}
	f := strings.Split(string(out), "\x00")
	m := &Merge{Tree: strings.TrimSpace(f[0])}
	if err != nil {
		for _, p := range f[1:] {
			if p == "" {
				break
			}
			m.Conflicts = append(m.Conflicts, p)
		}
		if len(m.Conflicts) == 0 {
			m.Conflicts = []string{"?"}
		}
	}
	return m, nil
}

// ErrConflict says which files stopped a merge.
type ErrConflict struct{ Files []string }

func (e *ErrConflict) Error() string { return "conflicts in " + strings.Join(e.Files, ", ") }

// Replay puts commits on top of a new parent, in order, as a rebase would.
// rewrite may change each message.
func (r *Repo) Replay(ctx context.Context, onto string, ids []string, committer Person, sign Signer, rewrite func(*Commit) string) (string, error) {
	cs, err := r.Commits(ids)
	if err != nil {
		return "", err
	}
	for _, c := range cs {
		if len(c.Parents) > 1 {
			continue
		}
		base := c.Parent()
		if base == onto && sign == nil {
			onto = c.ID
			continue
		}
		var tree string
		if base == "" {
			base = r.Format.EmptyTree()
		}
		m, err := r.MergeTree(ctx, base, onto, c.ID)
		if err != nil {
			return "", err
		}
		if len(m.Conflicts) > 0 {
			return "", &ErrConflict{m.Conflicts}
		}
		tree = m.Tree
		msg := c.Message
		if rewrite != nil {
			msg = rewrite(c)
		}
		if onto, err = r.CommitTree(ctx, tree, []string{onto}, c.Author, committer, msg, sign); err != nil {
			return "", err
		}
	}
	return onto, nil
}

// Archive writes a tar.gz or zip of a revision.
func (r *Repo) Archive(ctx context.Context, rev, format, prefix string, w interface{ Write([]byte) (int, error) }) error {
	c := r.Cmd(ctx, "archive", "--format="+format, "--prefix="+prefix+"/", rev)
	c.Stdout = w
	var errb bytes.Buffer
	c.Stderr = &errb
	if err := c.Run(); err != nil {
		return wrap(err, []string{"archive"}, errb.String())
	}
	return nil
}

// Size is the disk space the objects take, in kilobytes.
func (r *Repo) Size(ctx context.Context) int64 {
	out, _ := r.Run(ctx, "count-objects", "-v")
	var total int64
	for _, l := range strings.Split(string(out), "\n") {
		k, v, _ := strings.Cut(l, ": ")
		if k == "size" || k == "size-pack" {
			n, _ := strconv.ParseInt(v, 10, 64)
			total += n
		}
	}
	return total
}
