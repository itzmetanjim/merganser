package core

import (
	"cmp"
	"context"
	"strings"
)

// Letter is what a mail says. The plain text comes from here, and Dress lays
// the same out as HTML.
type Letter struct {
	About    string `json:",omitempty"` // what it is about, such as harbor/tidepool #7
	AboutURL string `json:",omitempty"`
	Title    string
	Hello    string   `json:",omitempty"` // whom it greets
	Text     []string `json:",omitempty"` // paragraphs

	By   string `json:",omitempty"` // somebody
	Did  string `json:",omitempty"` // what they did
	Mark string `json:",omitempty"` // that in a word, such as Approved
	Tone string `json:",omitempty"` // good, bad or plum, for the mark
	Body string `json:",omitempty"` // Markdown that somebody wrote
	Bare string `json:",omitempty"` // the same for the plain text, where Markdown would show
	Repo int64  `json:",omitempty"` // where that stands
	For  int64  `json:",omitempty"` // who reads it

	Facts  [][2]string `json:",omitempty"`
	Button string
	URL    string
	After  []string `json:",omitempty"` // paragraphs below the button
	Why    string   `json:",omitempty"` // why they get it
}

// plain gives a letter as text.
func (l *Letter) plain(name, url string) string {
	var b strings.Builder
	para := func(s string) {
		if s = strings.TrimSpace(s); s != "" {
			b.WriteString(s + "\n\n")
		}
	}
	if l.Hello != "" {
		para("Hello " + l.Hello + ",")
	} else if l.By == "" && len(l.Text) == 0 {
		if l.Mark != "" {
			b.WriteString(l.Mark + ": ")
		}
		para(l.Title)
	}
	for _, s := range l.Text {
		para(s)
	}
	if l.By != "" {
		end := "."
		if strings.TrimSpace(l.Body) != "" {
			end = ":"
		}
		para(l.By + " " + l.Did + end)
	}
	para(cmp.Or(l.Bare, l.Body))
	var f []string
	for _, x := range l.Facts {
		f = append(f, x[0]+": "+x[1])
	}
	para(strings.Join(f, "\n"))
	para(l.Button + ":\n" + l.URL)
	for _, s := range l.After {
		para(s)
	}
	b.WriteString("-- \n" + name + ", " + url + "\n")
	if l.Why != "" {
		b.WriteString("You get this because " + l.Why + ". Change what you get at " + url + "/settings/notifications\n")
	}
	return b.String()
}

// SendLetter queues a letter. Without a mail server it does nothing.
func (a *Service) SendLetter(ctx context.Context, to, subject string, l *Letter) error {
	return a.SendMail(ctx, &Mail{To: to, Subject: subject, Letter: l})
}
