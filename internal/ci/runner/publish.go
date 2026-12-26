package runner

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// publisher tells the server about steps and logs, about once a second.
type publisher struct {
	h        Host
	t        *Task
	onCancel func(kill bool)

	mu      sync.Mutex
	steps   []*Step
	logs    map[int]*pending
	notes   []Note
	sent    int // notes
	dirty   bool
	secrets []string
	summary strings.Builder
	over    chan struct{}
	ended   chan struct{}
	last    *Update

	matchers []*matcher
	files    matchFiles
}

type pending struct {
	sent int64
	data []byte
	size int64
}

// maxLog is how much of the output of one step is kept.
const maxLog = 64 << 20

func newPublisher(h Host, t *Task) *publisher {
	p := &publisher{h: h, t: t, logs: map[int]*pending{}, over: make(chan struct{}), ended: make(chan struct{})}
	p.hide(t.Token)
	p.hide(t.Runtime)
	for _, v := range t.Secrets {
		p.hide(v)
	}
	return p
}

// hide makes a text appear as stars from now on, also line by line.
func (p *publisher) hide(s string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, l := range append(strings.Split(s, "\n"), s) {
		if l = strings.TrimSpace(l); len(l) >= 3 && !slices.Contains(p.secrets, l) {
			p.secrets = append(p.secrets, l)
		}
	}
	slices.SortFunc(p.secrets, func(a, b string) int { return len(b) - len(a) })
}

func (p *publisher) mask(s string) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, x := range p.secrets {
		if strings.Contains(s, x) {
			s = strings.ReplaceAll(s, x, "***")
		}
	}
	return s
}

func (p *publisher) add(name string) *Step {
	p.mu.Lock()
	defer p.mu.Unlock()
	s := &Step{Number: len(p.steps) + 1, Name: name, Status: "queued"}
	p.steps = append(p.steps, s)
	p.dirty = true
	return s
}

func (p *publisher) change(f func()) { p.mu.Lock(); f(); p.dirty = true; p.mu.Unlock() }

func (p *publisher) rename(s *Step, n string) { p.change(func() { s.Name = n }) }
func (p *publisher) start(s *Step) {
	p.change(func() { s.Status, s.Started = "in_progress", time.Now().Unix() })
}
func (p *publisher) finish(s *Step, c string) {
	p.change(func() {
		if s.Status != "completed" {
			s.Status, s.Conclusion, s.Completed = "completed", c, time.Now().Unix()
			if s.Started == 0 {
				s.Started = s.Completed
			}
		}
	})
}

func (p *publisher) skipQueued() {
	p.mu.Lock()
	l := slices.Clone(p.steps)
	p.mu.Unlock()
	for _, s := range l {
		if s.Status == "queued" {
			p.finish(s, "skipped")
		}
	}
}

func (p *publisher) note(n Note) {
	n.Message = p.mask(n.Message)
	p.change(func() {
		if len(p.notes) < 100 {
			p.notes = append(p.notes, n)
		}
	})
}

func (p *publisher) write(step int, line string) {
	at := time.Now().UTC().Format("2006-01-02T15:04:05.0000000Z ")
	line = at + strings.ReplaceAll(p.mask(line), "\n", "\n"+at) + "\n"
	p.mu.Lock()
	defer p.mu.Unlock()
	l := p.logs[step]
	if l == nil {
		l = &pending{}
		p.logs[step] = l
	}
	if l.size > maxLog {
		return
	}
	if l.size += int64(len(line)); l.size > maxLog {
		line = at + "##[warning]The log is too long, so the rest is left out.\n"
	}
	l.data = append(l.data, line...)
}

func (p *publisher) loop(ctx context.Context) {
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	defer close(p.ended)
	beat := time.Now()
	told := false
	for {
		over := false
		select {
		case <-tick.C:
		case <-p.over:
			over = true
		}
		p.mu.Lock()
		work := p.dirty || over
		for _, l := range p.logs {
			work = work || len(l.data) > 0
		}
		p.mu.Unlock()
		if !work && time.Since(beat) < 10*time.Second {
			continue
		}
		beat = time.Now()
		bg := context.WithoutCancel(ctx)
		if over {
			for tries := 0; tries < 30; {
				p.mu.Lock()
				rest := false
				for _, l := range p.logs {
					rest = rest || len(l.data) > 0
				}
				p.mu.Unlock()
				_, err := p.sync(bg, !rest)
				if err == nil && !rest {
					return
				}
				if err != nil {
					tries++
					time.Sleep(time.Duration(min(tries, 10)) * time.Second)
				}
			}
			return
		}
		r, _ := p.sync(bg, false)
		if r.Cancel && !told || r.Kill {
			told = true
			p.onCancel(r.Kill)
		}
	}
}

// sync sends what is new. What couldn't be sent stays for the next time.
func (p *publisher) sync(ctx context.Context, final bool) (Reply, error) {
	p.mu.Lock()
	u := &Update{}
	if final {
		u = p.last
	}
	u.Steps, u.Notes = nil, slices.Clone(p.notes)
	for _, s := range p.steps {
		c := *s
		c.Name = strings.ToValidUTF8(c.Name, "?")
		u.Steps = append(u.Steps, &c)
	}
	taken, total := map[int]int{}, 0
	for n, l := range p.logs {
		if len(l.data) == 0 || total > 8<<20 {
			continue
		}
		d := l.data[:min(len(l.data), 4<<20)]
		total += len(d)
		taken[n] = len(d)
		u.Logs = append(u.Logs, Chunk{n, l.sent, string(d)})
	}
	p.dirty = false
	p.mu.Unlock()
	r, err := p.h.Sync(ctx, u)
	p.mu.Lock()
	defer p.mu.Unlock()
	if err != nil {
		p.dirty = true
		return r, err
	}
	for n, k := range taken {
		l := p.logs[n]
		l.sent += int64(k)
		l.data = slices.Clone(l.data[k:])
	}
	return r, nil
}

func (p *publisher) end(conclusion string, outputs map[string]string, env string) {
	p.mu.Lock()
	p.last = &Update{Done: true, Conclusion: conclusion, Outputs: outputs, Summary: p.summary.String(), EnvURL: env}
	p.mu.Unlock()
	close(p.over)
	<-p.ended
}

// stepLog turns the output of a step into lines, and obeys the commands in it.
type stepLog struct {
	p     *publisher
	st    *Step
	mu    sync.Mutex
	buf   []byte
	fx    *effects
	stop  string // until this word, commands are only text
	debug bool
}

func (p *publisher) log(st *Step) *stepLog { return &stepLog{p: p, st: st, debug: p.t.Debug} }

func (l *stepLog) Write(b []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := len(b)
	for {
		i := bytes.IndexByte(b, '\n')
		if i < 0 {
			break
		}
		l.line(string(append(l.buf, b[:i]...)))
		l.buf = l.buf[:0]
		b = b[i+1:]
	}
	if l.buf = append(l.buf, b...); len(l.buf) > 256<<10 {
		l.line(string(l.buf))
		l.buf = l.buf[:0]
	}
	return n, nil
}

func (l *stepLog) close() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.buf) > 0 {
		l.line(string(l.buf))
		l.buf = l.buf[:0]
	}
}

func (l *stepLog) errorf(f string, args ...any) {
	l.close()
	m := fmt.Sprintf(f, args...)
	l.p.note(Note{Level: "failure", Message: m, Step: l.st.Number, File: ".forge"})
	for _, x := range strings.Split(m, "\n") {
		l.p.write(l.st.Number, "##[error]"+x)
	}
}

var reCommand = regexp.MustCompile(`^\s*::([a-z-]+)(?:\s+([^\n]*?))?::(.*)$`)

func unescape(s string, prop bool) string {
	r := []string{"%0D", "\r", "%0A", "\n", "%25", "%"}
	if prop {
		r = append([]string{"%3A", ":", "%2C", ","}, r...)
	}
	return strings.NewReplacer(r...).Replace(s)
}

func (l *stepLog) line(s string) {
	if i := strings.LastIndexByte(strings.TrimRight(s, "\r"), '\r'); i >= 0 {
		s = strings.TrimRight(s, "\r")[i+1:] // progress bars write a line over and over
	}
	s = strings.TrimRight(s, "\r")
	if l.stop != "" {
		if strings.TrimSpace(s) == "::"+l.stop+"::" {
			l.stop = ""
			return
		}
		l.p.write(l.st.Number, s)
		return
	}
	m := reCommand.FindStringSubmatch(s)
	if m == nil || l.fx == nil && m[1] != "group" && m[1] != "endgroup" {
		l.p.write(l.st.Number, s)
		l.match(s)
		return
	}
	p := map[string]string{}
	for _, x := range strings.Split(m[2], ",") {
		if k, v, ok := strings.Cut(strings.TrimSpace(x), "="); ok {
			p[k] = unescape(v, true)
		}
	}
	v := unescape(m[3], false)
	switch m[1] {
	case "set-output":
		l.fx.outputs[p["name"]] = v
	case "save-state":
		l.fx.state[p["name"]] = v
	case "add-mask":
		l.p.hide(v)
	case "stop-commands":
		l.stop = v
	case "echo":
	case "debug":
		if l.debug {
			l.p.write(l.st.Number, "##[debug]"+v)
		}
	case "group", "endgroup":
		l.p.write(l.st.Number, "##["+m[1]+"]"+v)
	case "error", "warning", "notice":
		n := Note{Level: map[string]string{"error": "failure"}[m[1]], Message: v, Title: p["title"], File: p["file"], Step: l.st.Number}
		if n.Level == "" {
			n.Level = m[1]
		}
		n.Line, _ = strconv.Atoi(p["line"])
		n.End, _ = strconv.Atoi(p["endLine"])
		n.Col, _ = strconv.Atoi(p["col"])
		n.EndCol, _ = strconv.Atoi(p["endColumn"])
		l.p.note(n)
		l.p.write(l.st.Number, "##["+m[1]+"]"+v)
	case "add-matcher":
		l.addMatcher(v)
	case "remove-matcher":
		l.p.change(func() {
			l.p.matchers = slices.DeleteFunc(slices.Clone(l.p.matchers), func(x *matcher) bool { return x.owner == p["owner"] })
		})
	case "set-env", "add-path":
		l.p.write(l.st.Number, "##[error]"+m[1]+" isn't supported, as any output could use it. Write to $GITHUB_ENV or $GITHUB_PATH instead.")
	default:
		l.p.write(l.st.Number, s)
	}
}

func (p *publisher) addSummary(s string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if s = strings.TrimSpace(s); s != "" && p.summary.Len()+len(s) < 4<<20 {
		if p.summary.Len() > 0 {
			p.summary.WriteString("\n\n")
		}
		p.summary.WriteString(s)
	}
}

var _ io.Writer = (*stepLog)(nil)
