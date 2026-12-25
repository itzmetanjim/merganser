package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strings"
	"text/template"
	"time"
	"unicode/utf8"

	"github.com/itchyny/gojq"
	"github.com/mattn/go-runewidth"
	"github.com/spf13/cobra"
	"golang.org/x/term"
)

// Colours, by what they mean.
func (a *app) paint(code, s string) string {
	if !a.color || s == "" {
		return s
	}
	return "\x1b[" + code + "m" + s + "\x1b[0m"
}
func (a *app) bold(s string) string  { return a.paint("1", s) }
func (a *app) dim(s string) string   { return a.paint("2", s) }
func (a *app) good(s string) string  { return a.paint("32", s) }
func (a *app) wrong(s string) string { return a.paint("31", s) }
func (a *app) wait(s string) string  { return a.paint("33", s) }
func (a *app) cool(s string) string  { return a.paint("36", s) }
func (a *app) plum(s string) string  { return a.paint("35", s) }

// note tells a person what was done. Programs don't see it.
func (a *app) note(format string, args ...any) {
	if a.tty {
		fmt.Fprintf(a.err, a.good("✓ ")+format+"\n", args...)
	}
}

func (a *app) warn(format string, args ...any) {
	fmt.Fprintf(a.err, a.wait("! ")+format+"\n", args...)
}

func (a *app) width() int {
	if w, _, err := term.GetSize(int(os.Stdout.Fd())); err == nil && w > 0 {
		return w
	}
	return 100
}

// page sends the output through a pager when a person reads it.
func (a *app) page() {
	p := a.conf.get("pager")
	if v, ok := os.LookupEnv("MERG_PAGER"); ok {
		p = v
	} else if p == "" {
		p = os.Getenv("PAGER")
	}
	if !a.tty || p == "" || p == "cat" || a.pager != nil || os.Getenv("MERG_FORCE_TTY") != "" {
		return
	}
	l, err := words(p)
	if err != nil {
		return
	}
	c := exec.Command(l[0], l[1:]...)
	c.Env = os.Environ()
	if os.Getenv("LESS") == "" {
		c.Env = append(c.Env, "LESS=FRX")
	}
	c.Stdout, c.Stderr = os.Stdout, os.Stderr
	w, err := c.StdinPipe()
	if err != nil || c.Start() != nil {
		return
	}
	a.out, a.pager = w, closer(func() error { w.Close(); return c.Wait() })
}

type closer func() error

func (c closer) Close() error { return c() }

// table shows rows. A person gets columns that line up, with a head; a
// program gets fields with tabs between them.
type table struct {
	a    *app
	head []string
	rows [][]cell
}

type cell struct {
	text  string
	color string
	keep  bool // never cut short
}

func (a *app) table(head ...string) *table { return &table{a: a, head: head} }

func (t *table) row(cells ...any) {
	var r []cell
	for _, c := range cells {
		switch x := c.(type) {
		case cell:
			r = append(r, x)
		default:
			r = append(r, cell{text: fmt.Sprint(x)})
		}
	}
	t.rows = append(t.rows, r)
}

func paintCell(code string, v any) cell { return cell{fmt.Sprint(v), code, true} }

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

func (t *table) print() {
	a := t.a
	if !a.tty {
		for _, r := range t.rows {
			for i, c := range r {
				if i > 0 {
					fmt.Fprint(a.out, "\t")
				}
				fmt.Fprint(a.out, oneLine(c.text))
			}
			fmt.Fprintln(a.out)
		}
		return
	}
	if len(t.rows) == 0 {
		return
	}
	w := make([]int, len(t.head))
	for i, h := range t.head {
		w[i] = len(h)
	}
	for _, r := range t.rows {
		for i, c := range r {
			w[i] = max(w[i], runewidth.StringWidth(oneLine(c.text)))
		}
	}
	// The widest column that may be cut gives way.
	keep := make([]bool, len(w))
	for _, r := range t.rows {
		for i, c := range r {
			keep[i] = keep[i] || c.keep
		}
	}
	for {
		sum, big := 2*(len(w)-1), -1
		for i, n := range w {
			sum += n
			if !keep[i] && n > 12 && (big < 0 || n > w[big]) {
				big = i
			}
		}
		if sum <= a.width() || big < 0 {
			break
		}
		w[big]--
	}
	line := func(r []cell) {
		for i, c := range r {
			s := runewidth.Truncate(oneLine(c.text), w[i], "…")
			pad := w[i] - runewidth.StringWidth(s)
			if c.color != "" {
				s = a.paint(c.color, s)
			}
			if i < len(r)-1 {
				s += strings.Repeat(" ", pad+2)
			}
			fmt.Fprint(a.out, s)
		}
		fmt.Fprintln(a.out)
	}
	h := []cell{}
	for _, x := range t.head {
		h = append(h, cell{text: strings.ToUpper(x), color: "2;4"})
	}
	line(h)
	for _, r := range t.rows {
		line(r)
	}
}

// ago says how long something is back.
func ago(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	d := time.Since(t)
	n := func(n int, w string) string {
		if n != 1 {
			w += "s"
		}
		return fmt.Sprintf("about %d %s ago", n, w)
	}
	switch {
	case d < time.Minute:
		return "less than a minute ago"
	case d < time.Hour:
		return n(int(d.Minutes()), "minute")
	case d < 24*time.Hour:
		return n(int(d.Hours()), "hour")
	case d < 30*24*time.Hour:
		return n(int(d.Hours()/24), "day")
	case d < 365*24*time.Hour:
		return n(int(d.Hours()/24/30), "month")
	}
	return n(int(d.Hours()/24/365), "year")
}

// time shows a time: how long ago for people, exactly for programs.
func (a *app) time(v any, path ...string) string {
	s := str(v, path...)
	if !a.tty {
		return s
	}
	return ago(when(v, path...))
}

func count(n int64, one string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %ss", n, one)
}

// output is the choice of --json, --jq and --template.
type output struct {
	json, jq, tpl string
	fields        []string
	long          bool // -t means something else here
	c             *cobra.Command
}

func (o *output) flags(fields ...string) func(*cobra.Command) {
	o.fields = fields
	return func(c *cobra.Command) {
		o.c = c
		c.Flags().StringVar(&o.json, "json", "", "print these `fields` as JSON")
		c.Flags().StringVarP(&o.jq, "jq", "q", "", "filter the JSON with a jq `expression`")
		short := "t"
		if o.long {
			short = ""
		}
		c.Flags().StringVarP(&o.tpl, "template", short, "", "print the JSON with a Go `template`")
		c.Annotations = map[string]string{"fields": strings.Join(fields, " ")}
	}
}

// want lists the fields that were asked for, or nil.
func (o *output) want() ([]string, error) {
	if o.c == nil || !o.c.Flags().Changed("json") {
		if o.jq != "" || o.tpl != "" {
			return nil, bad("--jq and --template need --json")
		}
		return nil, nil
	}
	var out []string
	for _, f := range strings.Split(o.json, ",") {
		if f = strings.TrimSpace(f); f == "" {
			continue
		}
		if !slices.Contains(o.fields, f) {
			return nil, fieldHint(fmt.Sprintf("There is no field %q. These are there:", f), o.fields)
		}
		out = append(out, f)
	}
	return out, nil
}

func fieldHint(s string, fields []string) error {
	l := slices.Clone(fields)
	slices.Sort(l)
	return errors.New(s + "\n  " + strings.Join(l, "\n  "))
}

func pick(m M, fields []string) M {
	out := M{}
	for _, f := range fields {
		out[f] = m[f]
	}
	return out
}

func (o *output) print(a *app, v any) error { return a.printJSON(v, o.jq, o.tpl) }

func (a *app) printJSON(v any, jq, tpl string) error {
	switch {
	case jq != "":
		return a.jq(v, jq)
	case tpl != "":
		return a.template(v, tpl)
	}
	return a.writeJSON(v)
}

func (a *app) writeJSON(v any) error {
	var b bytes.Buffer
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	if a.tty {
		e.SetIndent("", "  ")
	}
	if err := e.Encode(v); err != nil {
		return err
	}
	_, err := a.out.Write(b.Bytes())
	return err
}

// plain turns numbers of the decoder into those that jq and templates know.
func plain(v any) any {
	switch x := v.(type) {
	case json.Number:
		if n, err := x.Int64(); err == nil && n >= math.MinInt32 && n <= math.MaxInt {
			return int(n)
		}
		f, _ := x.Float64()
		return f
	case int64:
		return int(x)
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, y := range x {
			out[k] = plain(y)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, y := range x {
			out[i] = plain(y)
		}
		return out
	case []M:
		out := make([]any, len(x))
		for i, y := range x {
			out[i] = plain(y)
		}
		return out
	case []string:
		out := make([]any, len(x))
		for i, y := range x {
			out[i] = y
		}
		return out
	}
	return v
}

func (a *app) jq(v any, expr string) error {
	q, err := gojq.Parse(expr)
	if err != nil {
		return fmt.Errorf("the jq expression can't be read: %w", err)
	}
	c, err := gojq.Compile(q, gojq.WithEnvironLoader(os.Environ))
	if err != nil {
		return err
	}
	for it := c.Run(plain(v)); ; {
		x, ok := it.Next()
		if !ok {
			return nil
		}
		if err, ok := x.(error); ok {
			var h *gojq.HaltError
			if errors.As(err, &h) && h.Value() == nil {
				return nil
			}
			return err
		}
		switch y := x.(type) {
		case string:
			fmt.Fprintln(a.out, y)
		case nil:
			fmt.Fprintln(a.out)
		default:
			if err := a.writeJSON(y); err != nil {
				return err
			}
		}
	}
}

func (a *app) template(v any, s string) error {
	rows := a.table()
	codes := map[string]string{"black": "30", "red": "31", "green": "32", "yellow": "33", "blue": "34", "magenta": "35", "cyan": "36", "white": "37", "gray": "90", "bold": "1"}
	color := func(c string, v any) string {
		var l []string
		for _, x := range strings.Split(c, "+") {
			if k := codes[x]; k != "" {
				l = append(l, k)
			}
		}
		return a.paint(strings.Join(l, ";"), fmt.Sprint(v))
	}
	flush := func() string {
		var b bytes.Buffer
		o := a.out
		a.out = &b
		n := 0
		for _, r := range rows.rows {
			n = max(n, len(r))
		}
		w := make([]int, n)
		for _, r := range rows.rows {
			for i, c := range r {
				w[i] = max(w[i], utf8.RuneCountInString(c.text))
			}
		}
		for _, r := range rows.rows {
			for i, c := range r {
				if i < len(r)-1 {
					fmt.Fprintf(&b, "%-*s  ", w[i], c.text)
				} else {
					fmt.Fprint(&b, c.text)
				}
			}
			fmt.Fprintln(&b)
		}
		rows.rows = nil
		a.out = o
		return b.String()
	}
	t, err := template.New("").Funcs(template.FuncMap{
		"color": color, "autocolor": color,
		"join": func(sep string, l []any) string {
			var out []string
			for _, x := range l {
				out = append(out, fmt.Sprint(x))
			}
			return strings.Join(out, sep)
		},
		"pluck": func(f string, l []any) []any {
			var out []any
			for _, x := range l {
				out = append(out, at(x, f))
			}
			return out
		},
		"tablerow":    func(c ...any) string { rows.row(c...); return "" },
		"tablerender": flush,
		"timeago":     func(s string) string { return ago(when(s)) },
		"timefmt":     func(f, s string) string { return when(s).Format(f) },
		"truncate": func(n int, v any) string {
			if v == nil {
				return ""
			}
			return runewidth.Truncate(fmt.Sprint(v), n, "…")
		},
		"hyperlink": func(u, s string) string {
			if !a.tty {
				return s
			}
			return "\x1b]8;;" + u + "\x1b\\" + s + "\x1b]8;;\x1b\\"
		},
		"contains": func(sub, s string) bool { return strings.Contains(s, sub) }, "hasPrefix": func(p, s string) bool { return strings.HasPrefix(s, p) }, "hasSuffix": func(p, s string) bool { return strings.HasSuffix(s, p) },
	}).Parse(s)
	if err != nil {
		return err
	}
	if err := t.Execute(a.out, plain(v)); err != nil {
		return err
	}
	if len(rows.rows) > 0 {
		fmt.Fprint(a.out, flush())
	}
	return nil
}

// Asking the person.

func (a *app) question(q, def string) (string, error) {
	if !a.ask {
		return def, nil
	}
	if def != "" {
		fmt.Fprintf(a.err, "%s %s ", a.bold(q), a.dim("("+def+")"))
	} else {
		fmt.Fprintf(a.err, "%s ", a.bold(q))
	}
	s, err := readLine(a.in)
	if err != nil {
		return "", err
	}
	if s = strings.TrimSpace(s); s == "" {
		return def, nil
	}
	return s, nil
}

func readLine(r io.Reader) (string, error) {
	var b strings.Builder
	x := make([]byte, 1)
	for {
		n, err := r.Read(x)
		if n > 0 {
			if x[0] == '\n' {
				return strings.TrimSuffix(b.String(), "\r"), nil
			}
			b.WriteByte(x[0])
		}
		if err != nil {
			if err == io.EOF && b.Len() > 0 {
				return b.String(), nil
			}
			return "", err
		}
	}
}

// sure asks for a yes. Without a person, a flag has to say it.
func (a *app) sure(yes bool, flag, format string, args ...any) error {
	if yes {
		return nil
	}
	if !a.ask {
		return bad("say %s to confirm when nobody can be asked", flag)
	}
	s, err := a.question(fmt.Sprintf(format, args...)+" [y/N]", "")
	if err != nil {
		return err
	}
	if !strings.HasPrefix(strings.ToLower(s), "y") {
		return quiet(2)
	}
	return nil
}

// text reads a text from a flag, a file or an editor.
type text struct {
	body, file string
	editor     bool
	c          *cobra.Command
}

func (t *text) flags(what string) func(*cobra.Command) {
	return func(c *cobra.Command) {
		t.c = c
		c.Flags().StringVarP(&t.body, "body", "b", "", "`text` of the "+what)
		c.Flags().StringVarP(&t.file, "body-file", "F", "", "read the text from a `file`, or - for standard input")
	}
}

func (t *text) withEditor(c *cobra.Command) {
	c.Flags().BoolVarP(&t.editor, "editor", "e", false, "write the text in an editor")
}

func (t *text) set() bool { return t.c.Flags().Changed("body") || t.file != "" || t.editor }

func (t *text) read(a *app, start string) (string, error) {
	switch {
	case t.file != "" && t.c.Flags().Changed("body"):
		return "", bad("use one of --body and --body-file")
	case t.file != "":
		return a.file(t.file)
	case t.c.Flags().Changed("body"):
		return t.body, nil
	case t.editor:
		return a.edit(start)
	}
	return "", nil
}

func (a *app) file(name string) (string, error) {
	if name == "-" {
		b, err := io.ReadAll(a.in)
		return string(b), err
	}
	b, err := os.ReadFile(name)
	return string(b), err
}

// edit opens an editor with a text in it.
func (a *app) edit(start string) (string, error) {
	e := a.conf.get("editor")
	for _, k := range []string{"MERG_EDITOR", "GIT_EDITOR", "VISUAL", "EDITOR"} {
		if v := os.Getenv(k); v != "" && (e == "" || k == "MERG_EDITOR") {
			e = v
		}
	}
	if e == "" {
		if e, _ = git("config", "core.editor"); e == "" {
			e = map[bool]string{true: "notepad", false: "nano"}[runtime.GOOS == "windows"]
		}
	}
	f, err := os.CreateTemp("", "merg-*.md")
	if err != nil {
		return "", err
	}
	defer os.Remove(f.Name())
	f.WriteString(start)
	f.Close()
	l, err := words(e)
	if err != nil {
		return "", err
	}
	c := exec.Command(l[0], append(l[1:], f.Name())...)
	c.Stdin, c.Stdout, c.Stderr = os.Stdin, os.Stderr, os.Stderr
	if err := c.Run(); err != nil {
		return "", err
	}
	b, err := os.ReadFile(f.Name())
	return string(b), err
}

// open shows a page in a browser.
func (a *app) open(u string) error {
	if a.tty {
		fmt.Fprintf(a.err, "Opening %s in your browser.\n", u)
	}
	b := os.Getenv("MERG_BROWSER")
	if b == "" {
		b = a.conf.get("browser")
	}
	if b == "" {
		b = os.Getenv("BROWSER")
	}
	var c *exec.Cmd
	if l, err := words(b); err == nil && len(l) > 0 {
		c = exec.Command(l[0], append(l[1:], u)...)
	} else {
		switch runtime.GOOS {
		case "darwin":
			c = exec.Command("open", u)
		case "windows":
			c = exec.Command("rundll32", "url.dll,FileProtocolHandler", u)
		default:
			c = exec.Command("xdg-open", u)
		}
	}
	if err := c.Run(); err != nil {
		return fmt.Errorf("no browser could be opened; the address is %s", u)
	}
	return nil
}

func (a *app) copy(s string) error {
	for _, l := range [][]string{{"pbcopy"}, {"wl-copy"}, {"xclip", "-selection", "clipboard"}, {"clip"}} {
		if _, err := exec.LookPath(l[0]); err == nil {
			c := exec.Command(l[0], l[1:]...)
			c.Stdin = strings.NewReader(s)
			return c.Run()
		}
	}
	return errors.New("no clipboard was found")
}

func (a *app) secret(q string) (string, error) {
	fmt.Fprint(a.err, a.bold(q)+" ")
	b, err := term.ReadPassword(int(os.Stdin.Fd()))
	fmt.Fprintln(a.err)
	return strings.TrimSpace(string(b)), err
}
