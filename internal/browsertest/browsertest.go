// Package browsertest drives a real browser in tests, over the protocol of
// Chrome's own tools. It takes Chromium or Chrome; without one the tests that
// need it are skipped.
package browsertest

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// Find gives the program: what FORGE_TEST_BROWSER names, or one that is
// installed. It is empty when there is none.
func Find() string {
	names := []string{"chromium", "chromium-browser", "google-chrome", "google-chrome-stable", "chrome", "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome", "/Applications/Chromium.app/Contents/MacOS/Chromium"}
	if x := os.Getenv("FORGE_TEST_BROWSER"); x != "" {
		names = []string{x}
	}
	for _, x := range names {
		if p, err := exec.LookPath(x); err == nil {
			return p
		}
	}
	return ""
}

// Browser is a running program.
type Browser struct {
	t    testing.TB
	in   io.Writer
	mu   sync.Mutex
	n    int
	wait map[int]chan answer
	on   map[string]func(method string, p json.RawMessage) // by session
	gone chan struct{}
}

type answer struct {
	Result json.RawMessage
	Error  *struct{ Message string }
}

// Start runs the browser until the test ends.
func Start(t testing.TB) *Browser {
	t.Helper()
	exe := Find()
	if exe == "" {
		if os.Getenv("FORGE_TEST_BROWSER") != "" {
			t.Fatal("FORGE_TEST_BROWSER doesn't name a program")
		}
		t.Skip("needs Chromium or Chrome; FORGE_TEST_BROWSER can say where it is")
	}
	toR, toW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	fromR, fromW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	c := exec.Command(exe, "--headless", "--no-sandbox", "--disable-gpu", "--disable-dev-shm-usage", "--no-first-run", "--no-default-browser-check", "--disable-background-networking", "--disable-component-update", "--disable-sync", "--mute-audio", "--no-proxy-server",
		"--remote-debugging-pipe", "--user-data-dir="+t.TempDir(), "about:blank")
	c.ExtraFiles = []*os.File{toR, fromW} // it reads from 3 and writes to 4
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	toR.Close()
	fromW.Close()
	b := &Browser{t: t, in: toW, wait: map[int]chan answer{}, on: map[string]func(string, json.RawMessage){}, gone: make(chan struct{})}
	go b.read(fromR)
	t.Cleanup(func() {
		b.try("", "Browser.close", nil, 5*time.Second)
		done := make(chan struct{})
		go func() { c.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			c.Process.Kill()
			<-done
		}
		toW.Close()
		fromR.Close()
	})
	return b
}

func (b *Browser) read(r io.Reader) {
	defer close(b.gone)
	for l := bufio.NewReaderSize(r, 1<<20); ; {
		m, err := l.ReadBytes(0)
		if err != nil {
			return
		}
		var x struct {
			ID        int
			Method    string
			SessionID string
			Params    json.RawMessage
			answer
		}
		if json.Unmarshal(m[:len(m)-1], &x) != nil {
			continue
		}
		b.mu.Lock()
		f, w := b.on[x.SessionID], b.wait[x.ID]
		delete(b.wait, x.ID)
		b.mu.Unlock()
		if x.Method != "" && f != nil {
			f(x.Method, x.Params)
		} else if w != nil {
			w <- x.answer
		}
	}
}

func (b *Browser) try(session, method string, params any, limit time.Duration) (json.RawMessage, error) {
	if params == nil {
		params = struct{}{}
	}
	w := make(chan answer, 1)
	b.mu.Lock()
	b.n++
	m := map[string]any{"id": b.n, "method": method, "params": params}
	if session != "" {
		m["sessionId"] = session
	}
	b.wait[b.n] = w
	j, err := json.Marshal(m)
	if err == nil {
		_, err = b.in.Write(append(j, 0))
	}
	b.mu.Unlock()
	if err != nil {
		return nil, err
	}
	select {
	case a := <-w:
		if a.Error != nil {
			return nil, fmt.Errorf("%s: %s", method, a.Error.Message)
		}
		return a.Result, nil
	case <-b.gone:
		return nil, fmt.Errorf("%s: the browser is gone", method)
	case <-time.After(limit):
		return nil, fmt.Errorf("%s: no answer after %s", method, limit)
	}
}

// Person opens a page of somebody with cookies of their own.
func (b *Browser) Person(t testing.TB, base string) *Page {
	t.Helper()
	p := &Page{T: t, b: b, base: base, busy: map[string]bool{}}
	var c struct{ BrowserContextID string }
	p.get("", "Target.createBrowserContext", nil, &c)
	p.context = c.BrowserContextID
	p.open()
	return p
}

// Page is a tab of a person.
type Page struct {
	T       testing.TB
	b       *Browser
	base    string
	context string
	target  string
	session string
	mu      sync.Mutex
	loads   int
	busy    map[string]bool // requests on their way
	errs    []string
}

func (p *Page) open() {
	p.T.Helper()
	var x struct{ TargetID, SessionID string }
	p.get("", "Target.createTarget", map[string]any{"url": "about:blank", "browserContextId": p.context}, &x)
	p.target = x.TargetID
	p.get("", "Target.attachToTarget", map[string]any{"targetId": p.target, "flatten": true}, &x)
	p.session = x.SessionID
	p.b.mu.Lock()
	p.b.on[p.session] = p.event
	p.b.mu.Unlock()
	for _, m := range []string{"Page.enable", "Runtime.enable", "Log.enable", "Network.enable", "WebAuthn.enable"} {
		p.Do(m, nil)
	}
	p.Size(1180, 900)
}

func (p *Page) get(session, method string, params, out any) {
	p.T.Helper()
	r, err := p.b.try(session, method, params, 30*time.Second)
	if err != nil {
		p.T.Fatal(err)
	}
	if out != nil {
		if err := json.Unmarshal(r, out); err != nil {
			p.T.Fatal(err)
		}
	}
}

// Do gives the browser a command.
func (p *Page) Do(method string, params any) json.RawMessage {
	p.T.Helper()
	var r json.RawMessage
	p.get(p.session, method, params, &r)
	return r
}

func request(m json.RawMessage) string {
	var x struct{ RequestID string }
	json.Unmarshal(m, &x)
	return x.RequestID
}

func (p *Page) event(method string, m json.RawMessage) {
	p.mu.Lock()
	defer p.mu.Unlock()
	switch method {
	case "Page.loadEventFired":
		p.loads++
	case "Network.requestWillBeSent":
		p.busy[request(m)] = true
	case "Network.loadingFinished", "Network.loadingFailed":
		delete(p.busy, request(m))
	case "Page.frameStartedLoading":
		clear(p.busy) // of the page before
	case "Page.javascriptDialogOpening": // a page that asks whether to leave
		go p.b.try(p.session, "Page.handleJavaScriptDialog", map[string]any{"accept": true}, 5*time.Second)
	case "Runtime.exceptionThrown":
		var x struct {
			ExceptionDetails struct {
				Text, URL                string
				LineNumber, ColumnNumber int
				Exception                struct{ Description string }
			}
		}
		json.Unmarshal(m, &x)
		d := x.ExceptionDetails
		p.errs = append(p.errs, fmt.Sprintf("%s %s (%s:%d:%d)", d.Text, d.Exception.Description, d.URL, d.LineNumber+1, d.ColumnNumber+1))
	case "Runtime.consoleAPICalled":
		var x struct {
			Type string
			Args []struct {
				Value       any
				Description string
			}
		}
		if json.Unmarshal(m, &x); x.Type == "error" || x.Type == "warning" || x.Type == "assert" {
			p.errs = append(p.errs, fmt.Sprintf("console: %v", x.Args))
		}
	case "Log.entryAdded":
		var x struct {
			Entry struct{ Level, Text, URL string }
		}
		// A refused form is an answer like others; the browser logs it though.
		if json.Unmarshal(m, &x); x.Entry.Level == "error" && !strings.Contains(x.Entry.Text, "responded with a status of 4") {
			p.errs = append(p.errs, x.Entry.Text+" "+x.Entry.URL)
		}
	}
}

// Errors gives what went wrong in scripts since the last time.
func (p *Page) Errors() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	l := p.errs
	p.errs = nil
	return l
}

// Size sets the size of the window. A narrow one counts as a phone.
func (p *Page) Size(w, h int) {
	p.T.Helper()
	p.Do("Emulation.setDeviceMetricsOverride", map[string]any{"width": w, "height": h, "deviceScaleFactor": 1, "mobile": w < 600})
}

// Dark turns the dark colors on or off.
func (p *Page) Dark(on bool) {
	p.T.Helper()
	p.Do("Emulation.setEmulatedMedia", map[string]any{"features": []map[string]string{{"name": "prefers-color-scheme", "value": map[bool]string{true: "dark", false: "light"}[on]}}})
}

// Open goes to an address of the instance and waits until it is there.
func (p *Page) Open(path string) {
	p.T.Helper()
	p.leave(func() {
		var x struct{ ErrorText string }
		if json.Unmarshal(p.Do("Page.navigate", map[string]any{"url": p.base + path}), &x); x.ErrorText != "" {
			p.T.Fatalf("%s: %s", path, x.ErrorText)
		}
	})
}

// leave does something that loads another page.
func (p *Page) leave(f func()) {
	p.T.Helper()
	p.mu.Lock()
	was := p.loads
	p.mu.Unlock()
	f()
	p.until("the next page", func() bool { p.mu.Lock(); defer p.mu.Unlock(); return p.loads > was })
	p.Settle()
}

// Settle waits until nothing is on its way any more.
func (p *Page) Settle() {
	p.T.Helper()
	for quiet, end := 0, time.Now().Add(20*time.Second); quiet < 4 && time.Now().Before(end); time.Sleep(25 * time.Millisecond) {
		p.mu.Lock()
		busy := len(p.busy) > 0
		p.mu.Unlock()
		if quiet++; busy {
			quiet = 0
		}
	}
	p.Wait("document.readyState === 'complete'")
}

func (p *Page) until(what string, ok func() bool) {
	p.T.Helper()
	for end := time.Now().Add(20 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if ok() {
			return
		}
		if time.Now().After(end) {
			p.T.Fatalf("waited in vain for %s\nat %s\n%v", what, p.At(), p.Errors())
		}
	}
}

// JS runs a script as if the person had pressed something, waits for its
// promise and gives the value.
func (p *Page) JS(script string, args ...any) any {
	p.T.Helper()
	v, err := p.soon(script, args...)
	if err != nil {
		p.T.Fatalf("%v\nin %s", err, script)
	}
	return v
}

// soon is Try with some patience: on a busy machine the next page can come in
// between, and what one looks for is there a moment later.
func (p *Page) soon(script string, args ...any) (any, error) {
	for end := time.Now().Add(3 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		v, err := p.Try(script, args...)
		if err == nil || time.Now().After(end) || !strings.Contains(err.Error(), "navigated or closed") && !strings.Contains(err.Error(), "context") && !strings.Contains(err.Error(), "no field ") && !strings.Contains(err.Error(), "nothing to press at ") {
			return v, err
		}
	}
}

// Try is JS that may fail.
func (p *Page) Try(script string, args ...any) (any, error) {
	if len(args) > 0 {
		var l []string
		for _, a := range args {
			b, _ := json.Marshal(a)
			l = append(l, string(b))
		}
		script = "(" + script + ")(" + strings.Join(l, ",") + ")"
	}
	r, err := p.b.try(p.session, "Runtime.evaluate", map[string]any{"expression": script, "awaitPromise": true, "returnByValue": true, "userGesture": true}, 30*time.Second)
	if err != nil {
		return nil, err
	}
	var x struct {
		Result           struct{ Value any }
		ExceptionDetails *struct {
			Text      string
			Exception struct{ Description string }
		}
	}
	if err := json.Unmarshal(r, &x); err != nil {
		return nil, err
	}
	if e := x.ExceptionDetails; e != nil {
		return nil, fmt.Errorf("%s %s", e.Text, e.Exception.Description)
	}
	return x.Result.Value, nil
}

// Str is JS for a text.
func (p *Page) Str(script string, args ...any) string {
	p.T.Helper()
	s, _ := p.JS(script, args...).(string)
	return s
}

// Num is JS for a number.
func (p *Page) Num(script string, args ...any) int {
	p.T.Helper()
	n, _ := p.JS(script, args...).(float64)
	return int(n)
}

// Wait waits until a condition of the page holds. It may change pages
// meanwhile.
func (p *Page) Wait(cond string) {
	p.T.Helper()
	p.until(cond, func() bool { v, err := p.Try("!!(" + cond + ")"); return err == nil && v == true })
}

// At is the address, without that of the instance.
func (p *Page) At() string {
	v, _ := p.Try("location.pathname + location.search")
	s, _ := v.(string)
	return s
}

// Text is what one can read in the first element for a selector, on one line.
func (p *Page) Text(sel string) string {
	p.T.Helper()
	return p.Str(`s => (document.querySelector(s)?.innerText ?? "").replace(/\s+/g, " ").trim()`, sel)
}

// Count counts the elements that one can see.
func (p *Page) Count(sel string) int {
	p.T.Helper()
	return p.Num(`s => [...document.querySelectorAll(s)].filter(x => x.checkVisibility()).length`, sel)
}

// Fill writes into a field, like somebody who types.
func (p *Page) Fill(sel, text string) {
	p.T.Helper()
	p.JS(`(s, v) => {
		const x = [...document.querySelectorAll(s)].find(x => x.checkVisibility());
		if (!x) throw new Error("no field " + s);
		x.focus();
		if (x.matches("select")) { x.value = v; if (x.value !== v) throw new Error("no choice " + v); x.dispatchEvent(new Event("change", { bubbles: true })); return; }
		x.select(); document.execCommand("insertText", false, v) || (x.value = v);
	}`, sel, text)
}

// Click presses the middle of the first element that one can see, with the
// mouse. With a second text it takes the first that says so.
func (p *Page) Click(sel string, says ...string) {
	p.T.Helper()
	at, err := p.soon(`(s, says) => {
		const x = [...document.querySelectorAll(s)].find(x => x.checkVisibility() && (!says || x.innerText.trim() === says));
		if (!x) throw new Error("nothing to press at " + s + " " + (says || ""));
		x.scrollIntoView({ block: "center", behavior: "instant" });
		const r = x.getBoundingClientRect(), c = [r.left + Math.min(r.width / 2, 200), r.top + r.height / 2], top = document.elementFromPoint(...c);
		if (!top || !(x.contains(top) || top.contains(x))) throw new Error(s + " is covered by " + top?.outerHTML.slice(0, 100));
		return c;
	}`, sel, strings.Join(says, ""))
	if err != nil {
		p.T.Fatalf("%v\nat %s", err, p.At())
	}
	c := at.([]any)
	for _, k := range []string{"mousePressed", "mouseReleased"} {
		p.Do("Input.dispatchMouseEvent", map[string]any{"type": k, "x": c[0], "y": c[1], "button": "left", "clickCount": 1})
	}
}

// Go is a click that leads to another page, or to the same one again.
func (p *Page) Go(sel string, says ...string) {
	p.T.Helper()
	p.leave(func() { p.Click(sel, says...) })
}

// keys are the ones that tests press, with their codes.
var keys = map[string][2]any{"Enter": {13, "\r"}, " ": {32, " "}, "Tab": {9, ""}, "Escape": {27, ""}, "ArrowUp": {38, ""}, "ArrowDown": {40, ""}}

// Key presses a key.
func (p *Page) Key(k string) {
	p.T.Helper()
	c, ok := keys[k]
	if !ok {
		p.T.Fatalf("Key knows only %v", slices.Sorted(maps.Keys(keys)))
	}
	m := map[string]any{"type": "keyDown", "key": k, "code": map[bool]string{true: "Space", false: k}[k == " "], "windowsVirtualKeyCode": c[0]}
	if c[1] != "" {
		m["text"] = c[1]
	}
	p.Do("Input.dispatchKeyEvent", m)
	m["type"] = "keyUp"
	delete(m, "text")
	p.Do("Input.dispatchKeyEvent", m)
}

// Authenticator puts a device into the browser that keeps passkeys and always
// says yes.
func (p *Page) Authenticator() string {
	p.T.Helper()
	var x struct{ AuthenticatorID string }
	p.get(p.session, "WebAuthn.addVirtualAuthenticator", map[string]any{"options": map[string]any{"protocol": "ctap2", "transport": "internal", "hasResidentKey": true, "hasUserVerification": true, "isUserVerified": true, "automaticPresenceSimulation": true}}, &x)
	return x.AuthenticatorID
}

// Held counts the passkeys in such a device.
func (p *Page) Held(id string) int {
	p.T.Helper()
	var x struct{ Credentials []any }
	p.get(p.session, "WebAuthn.getCredentials", map[string]any{"authenticatorId": id}, &x)
	return len(x.Credentials)
}
