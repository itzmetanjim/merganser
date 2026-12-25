package git

import (
	"bytes"
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/itzmetanjim/merganser/internal/oid"
)

// Line is one line of a diff. Kind is ' ', '+' or '-'.
type Line struct {
	Kind     byte
	Old, New int
	Text     string
	NoEOL    bool
}

// Hunk is a run of changed lines.
type Hunk struct {
	OldStart, OldLines int
	NewStart, NewLines int
	Section            string
	Lines              []Line
}

// Header is the line git prints above the hunk.
func (h *Hunk) Header() string {
	s := fmt.Sprintf("@@ -%s +%s @@", span(h.OldStart, h.OldLines), span(h.NewStart, h.NewLines))
	if h.Section != "" {
		s += " " + h.Section
	}
	return s
}

func span(a, n int) string {
	if n == 1 {
		return strconv.Itoa(a)
	}
	return fmt.Sprintf("%d,%d", a, n)
}

// FileDiff is what happened to one file.
type FileDiff struct {
	Old, New         string // paths
	OldID, NewID     string
	OldMode, NewMode string
	Status           string // added, removed, modified, renamed, copied, changed
	Similarity       int
	Additions        int
	Deletions        int
	Binary           bool
	TooBig           bool
	Hunks            []*Hunk
	Patch            string // hunks as text
}

// Path is the name to show.
func (f *FileDiff) Path() string {
	if f.Status == "removed" {
		return f.Old
	}
	return f.New
}

// Changes is the number of lines touched.
func (f *FileDiff) Changes() int { return f.Additions + f.Deletions }

// DiffOptions controls a diff.
type DiffOptions struct {
	Paths       []string
	IgnoreSpace bool
	Context     int // 0 is three lines
	MaxFiles    int
	MaxLines    int // per file
	StatOnly    bool
}

// Diff compares two trees or commits. An empty or all-zero base compares with
// nothing.
func (r *Repo) Diff(ctx context.Context, base, head string, o DiffOptions) ([]*FileDiff, error) {
	if oid.IsZero(base) {
		base = r.Format.EmptyTree()
	}
	files, err := r.diffRaw(ctx, base, head, o)
	if err != nil || o.StatOnly {
		return files, err
	}
	args := []string{"diff-tree", "-r", "-p", "-M", "--full-index", "--no-color", "--no-ext-diff", "--no-textconv"}
	if o.IgnoreSpace {
		args = append(args, "-w")
	}
	if o.Context > 0 {
		args = append(args, fmt.Sprintf("-U%d", o.Context))
	}
	args = append(args, base, head, "--")
	args = append(args, o.Paths...)
	out, err := r.Run(ctx, args...)
	if err != nil {
		return nil, err
	}
	byName := map[string]*FileDiff{}
	for _, f := range files {
		byName[f.Old+"\x00"+f.New] = f
	}
	i := 0
	for _, chunk := range splitDiff(string(out)) {
		// Files come in the same order as in the raw listing. With
		// whitespace ignored, unchanged ones are left out.
		body := chunk
		if k := strings.Index(chunk, "\n@@ "); k >= 0 {
			body = chunk[k+1:]
		} else {
			body = ""
		}
		var f *FileDiff
		for ; i < len(files); i++ {
			if strings.HasPrefix(chunk, "diff --git "+quoteName("a/", files[i].Old)+" "+quoteName("b/", files[i].New)+"\n") {
				f = files[i]
				i++
				break
			}
		}
		if f == nil {
			break
		}
		if strings.Contains(chunk, "\nBinary files ") || strings.Contains(chunk, "\nGIT binary patch") {
			f.Binary = true
			continue
		}
		if o.MaxLines > 0 && f.Changes() > o.MaxLines {
			f.TooBig = true
			continue
		}
		f.Patch = strings.TrimSuffix(body, "\n")
		f.Hunks = parseHunks(body)
	}
	return files, nil
}

func quoteName(prefix, s string) string {
	s = prefix + s
	if !strings.ContainsAny(s, "\"\\\n\t\r") && !hasControl(s) {
		return s
	}
	var b strings.Builder
	b.WriteByte('"')
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case c == '"' || c == '\\':
			b.WriteByte('\\')
			b.WriteByte(c)
		case c == '\n':
			b.WriteString("\\n")
		case c == '\t':
			b.WriteString("\\t")
		case c == '\r':
			b.WriteString("\\r")
		case c < 32 || c == 127:
			fmt.Fprintf(&b, "\\%03o", c)
		default:
			b.WriteByte(c)
		}
	}
	b.WriteByte('"')
	return b.String()
}

func hasControl(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 32 || s[i] == 127 {
			return true
		}
	}
	return false
}

func splitDiff(s string) []string {
	var out []string
	for s != "" {
		k := strings.Index(s, "\ndiff --git ")
		if k < 0 {
			out = append(out, s)
			break
		}
		out = append(out, s[:k+1])
		s = s[k+1:]
	}
	if len(out) > 0 && !strings.HasPrefix(out[0], "diff --git ") {
		if k := strings.Index(out[0], "diff --git "); k >= 0 {
			out[0] = out[0][k:]
		} else {
			out = out[1:]
		}
	}
	return out
}

func parseHunks(s string) []*Hunk {
	var out []*Hunk
	var h *Hunk
	var o, n int
	for _, l := range strings.Split(strings.TrimSuffix(s, "\n"), "\n") {
		if strings.HasPrefix(l, "@@ ") {
			h = &Hunk{}
			rest := l[3:]
			ranges, sec, _ := strings.Cut(rest, " @@")
			h.Section = strings.TrimSpace(sec)
			a, b, _ := strings.Cut(ranges, " ")
			h.OldStart, h.OldLines = parseSpan(strings.TrimPrefix(a, "-"))
			h.NewStart, h.NewLines = parseSpan(strings.TrimPrefix(b, "+"))
			o, n = h.OldStart, h.NewStart
			out = append(out, h)
			continue
		}
		if h == nil {
			continue
		}
		if strings.HasPrefix(l, "\\") {
			if k := len(h.Lines); k > 0 {
				h.Lines[k-1].NoEOL = true
			}
			continue
		}
		if l == "" {
			l = " "
		}
		x := Line{Kind: l[0], Text: l[1:]}
		switch l[0] {
		case '+':
			x.New = n
			n++
		case '-':
			x.Old = o
			o++
		default:
			x.Old, x.New = o, n
			o++
			n++
		}
		h.Lines = append(h.Lines, x)
	}
	return out
}

func parseSpan(s string) (int, int) {
	a, b, ok := strings.Cut(s, ",")
	x, _ := strconv.Atoi(a)
	if !ok {
		return x, 1
	}
	y, _ := strconv.Atoi(b)
	return x, y
}

func (r *Repo) diffRaw(ctx context.Context, base, head string, o DiffOptions) ([]*FileDiff, error) {
	args := []string{"diff-tree", "-r", "-M", "--raw", "--numstat", "-z", "--full-index", "--abbrev=64", base, head, "--"}
	out, err := r.Run(ctx, append(args, o.Paths...)...)
	if err != nil {
		return nil, err
	}
	tok := bytes.Split(out, []byte{0})
	var files []*FileDiff
	next := func() string {
		if len(tok) == 0 {
			return ""
		}
		s := string(tok[0])
		tok = tok[1:]
		return s
	}
	for len(tok) > 0 && len(tok[0]) > 0 && tok[0][0] == ':' {
		f := strings.Fields(next()[1:])
		if len(f) != 5 {
			return nil, fmt.Errorf("git: can't read diff")
		}
		d := &FileDiff{OldMode: f[0], NewMode: f[1], OldID: f[2], NewID: f[3]}
		d.Old = next()
		d.New = d.Old
		switch f[4][0] {
		case 'A':
			d.Status = "added"
		case 'D':
			d.Status = "removed"
		case 'R', 'C':
			d.Status = map[byte]string{'R': "renamed", 'C': "copied"}[f[4][0]]
			d.Similarity, _ = strconv.Atoi(f[4][1:])
			d.New = next()
		case 'T':
			d.Status = "changed"
		default:
			d.Status = "modified"
		}
		files = append(files, d)
	}
	for _, d := range files {
		f := strings.SplitN(next(), "\t", 3)
		if len(f) != 3 {
			break
		}
		if f[0] == "-" {
			d.Binary = true
		}
		d.Additions, _ = strconv.Atoi(f[0])
		d.Deletions, _ = strconv.Atoi(f[1])
		if f[2] == "" {
			next()
			next()
		}
	}
	if o.MaxFiles > 0 && len(files) > o.MaxFiles {
		files = files[:o.MaxFiles]
	}
	return files, nil
}

// Stat sums up a diff.
func Stat(files []*FileDiff) (add, del int) {
	for _, f := range files {
		add += f.Additions
		del += f.Deletions
	}
	return
}

// DiffText gives a diff as git prints it.
func (r *Repo) DiffText(ctx context.Context, base, head string) ([]byte, error) {
	if oid.IsZero(base) {
		base = r.Format.EmptyTree()
	}
	return r.Run(ctx, "diff-tree", "-r", "-p", "-M", "--full-index", "--binary", base, head)
}

// Patches gives commits as mail patches, as git format-patch does.
func (r *Repo) Patches(ctx context.Context, base, head string) ([]byte, error) {
	rng := base + ".." + head
	if oid.IsZero(base) {
		return r.Run(ctx, "format-patch", "--stdout", "--full-index", "--root", "-1", head)
	}
	return r.Run(ctx, "format-patch", "--stdout", "--full-index", rng)
}

// RangeDiff compares two versions of a series of commits.
func (r *Repo) RangeDiff(ctx context.Context, base1, head1, base2, head2 string) (string, error) {
	return r.Line(ctx, "range-diff", "--no-color", base1+".."+head1, base2+".."+head2)
}

// BlameLine says which commit last changed a line.
type BlameLine struct {
	Commit   *Commit
	Line     int
	OrigLine int
	Path     string
	Previous string // commit before this one, for stepping back
	Text     string
}

// Blame explains each line of a file.
func (r *Repo) Blame(ctx context.Context, rev, p string) ([]BlameLine, error) {
	args := []string{"blame", "--porcelain"}
	if o, err := r.Blob(rev, ".git-blame-ignore-revs"); err == nil && o.Size > 0 {
		for _, l := range strings.Fields(string(o.Data)) {
			if r.Format.Valid(l) {
				args = append(args, "--ignore-rev="+l)
			}
		}
	}
	out, err := r.Run(ctx, append(args, rev, "--", p)...)
	if err != nil {
		return nil, err
	}
	commits := map[string]*Commit{}
	paths := map[string]string{}
	prev := map[string]string{}
	var res []BlameLine
	var cur BlameLine
	id := ""
	for _, l := range strings.Split(string(out), "\n") {
		if text, ok := strings.CutPrefix(l, "\t"); ok {
			cur.Commit, cur.Path, cur.Previous, cur.Text = commits[id], paths[id], prev[id], text
			res = append(res, cur)
			continue
		}
		f := strings.Fields(l)
		if len(f) >= 3 && r.Format.Valid(f[0]) {
			id = f[0]
			cur = BlameLine{}
			cur.OrigLine, _ = strconv.Atoi(f[1])
			cur.Line, _ = strconv.Atoi(f[2])
			if commits[id] == nil {
				if o, err := r.Read(id); err == nil {
					commits[id] = parseCommit(id, r.Format, o.Data)
				} else {
					commits[id] = &Commit{ID: id}
				}
			}
			continue
		}
		if v, ok := strings.CutPrefix(l, "filename "); ok {
			paths[id] = v
		}
		if v, ok := strings.CutPrefix(l, "previous "); ok {
			prev[id], _, _ = strings.Cut(v, " ")
		}
	}
	return res, nil
}

// Match is a search hit.
type Match struct {
	Path string
	Line int
	Text string
}

// Grep searches file contents at a revision.
func (r *Repo) Grep(ctx context.Context, rev, pattern string, regex bool, limit int, paths ...string) ([]Match, error) {
	args := []string{"grep", "-z", "-n", "-I", "--ignore-case", "--no-color", "-m", "5"}
	if regex {
		args = append(args, "-E")
	} else {
		args = append(args, "-F")
	}
	args = append(append(args, "-e", pattern, rev, "--"), paths...)
	out, err := r.Run(ctx, args...)
	if err != nil && exitCode(err) != 1 {
		return nil, err
	}
	var ms []Match
	for _, l := range strings.Split(string(out), "\n") {
		f := strings.SplitN(l, "\x00", 3)
		if len(f) != 3 {
			continue
		}
		n, _ := strconv.Atoi(f[1])
		ms = append(ms, Match{Path: strings.TrimPrefix(f[0], rev+":"), Line: n, Text: f[2]})
		if limit > 0 && len(ms) >= limit {
			break
		}
	}
	return ms, nil
}

// BiggestNew finds the largest file among objects that no ref had before.
func (r *Repo) BiggestNew(ctx context.Context, ids []string) (string, int64) {
	if len(ids) == 0 {
		return "", 0
	}
	args := append([]string{"rev-list", "--objects"}, ids...)
	out, err := r.Run(ctx, append(args, "--not", "--all")...)
	if err != nil {
		return "", 0
	}
	var in bytes.Buffer
	names := map[string]string{}
	for _, l := range strings.Split(string(out), "\n") {
		if id, name, ok := strings.Cut(l, " "); ok && name != "" {
			names[id] = name
			in.WriteString(id + "\n")
		}
	}
	res, err := r.RunIn(ctx, &in, nil, "cat-file", "--batch-check=%(objecttype) %(objectsize) %(objectname)")
	if err != nil {
		return "", 0
	}
	var best int64
	var path string
	for _, l := range strings.Split(string(res), "\n") {
		f := strings.Fields(l)
		if len(f) != 3 || f[0] != "blob" {
			continue
		}
		if n, _ := strconv.ParseInt(f[1], 10, 64); n > best {
			best, path = n, names[f[2]]
		}
	}
	return path, best
}
