package core

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net"
	"net/mail"
	"net/smtp"
	"net/textproto"
	"strconv"
	"strings"
	"time"
)

// Mail is an outgoing message.
type Mail struct {
	To      string
	Subject string
	Text    string
	HTML    string
	Headers map[string]string
	Letter  *Letter    `json:",omitempty"` // laid out when the mail goes out
	Files   []MailFile `json:"-"`
}

// MailFile is a picture that the HTML shows as cid:ID.
type MailFile struct {
	ID, Name, Type string
	Data           []byte
}

// SendMail queues a message. Without a mail server it does nothing.
func (a *Service) SendMail(ctx context.Context, m *Mail) error {
	if a.Cfg.Mail.Host == "" || m.To == "" {
		return nil
	}
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	return a.Later(ctx, "mail", "", sealedMail{a.Seal(string(b))}, 0)
}

// sealedMail is how a message waits in the database: encrypted, as some hold
// links that let whoever has them in.
type sealedMail struct{ Sealed string }

func (a *Service) mailTask(ctx context.Context, t *Task) error {
	var m Mail
	var x sealedMail
	b := []byte(t.Payload) // plain in what older versions left
	if json.Unmarshal(b, &x) == nil && x.Sealed != "" {
		s, err := a.Unseal(x.Sealed)
		if err != nil {
			a.Log.Error("a waiting mail is lost", "error", err)
			return nil
		}
		b = []byte(s)
	}
	if err := json.Unmarshal(b, &m); err != nil {
		return nil
	}
	if m.Letter != nil {
		m.Text = m.Letter.plain(a.Cfg.Instance.Name, a.Cfg.Instance.URL)
		if a.Dress != nil {
			if err := a.Dress(ctx, &m); err != nil {
				a.Log.Error("mail", "error", err) // the text goes out alone
				m.HTML, m.Files = "", nil
			}
		}
	}
	return a.Mailer(ctx, &m)
}

func (a *Service) from() mail.Address {
	f := a.Cfg.Mail.From
	if f == "" {
		f = "noreply@" + a.Cfg.Hostname()
	}
	if p, err := mail.ParseAddress(f); err == nil {
		if p.Name == "" {
			p.Name = a.Cfg.Instance.Name
		}
		return *p
	}
	return mail.Address{Name: a.Cfg.Instance.Name, Address: f}
}

// Bytes renders a message.
func (m *Mail) Bytes(from mail.Address, host string) []byte {
	var b bytes.Buffer
	clean := strings.NewReplacer("\r", " ", "\n", " ")
	head := func(k, v string) { b.WriteString(k + ": " + clean.Replace(v) + "\r\n") }
	head("From", from.String())
	head("To", m.To)
	head("Subject", mime.QEncoding.Encode("utf-8", clean.Replace(m.Subject)))
	head("Date", time.Now().Format(time.RFC1123Z))
	if m.Headers["Message-ID"] == "" {
		head("Message-ID", "<"+RandHex(16)+"@"+host+">")
	}
	if m.Headers["Auto-Submitted"] == "" {
		head("Auto-Submitted", "auto-generated")
	}
	for k, v := range m.Headers {
		head(k, v)
	}
	head("MIME-Version", "1.0")
	part := func(w *multipart.Writer, t, s string) {
		p, _ := w.CreatePart(textproto.MIMEHeader{"Content-Type": {t + "; charset=utf-8"}, "Content-Transfer-Encoding": {"quoted-printable"}})
		q := quotedprintable.NewWriter(p)
		q.Write([]byte(s))
		q.Close()
	}
	w := multipart.NewWriter(&b)
	head("Content-Type", "multipart/alternative; boundary="+w.Boundary())
	b.WriteString("\r\n")
	part(w, "text/plain", m.Text)
	switch {
	case m.HTML != "" && len(m.Files) == 0:
		part(w, "text/html", m.HTML)
	case m.HTML != "":
		var in bytes.Buffer
		r := multipart.NewWriter(&in)
		part(r, "text/html", m.HTML)
		for _, f := range m.Files {
			p, _ := r.CreatePart(textproto.MIMEHeader{"Content-Type": {f.Type + "; name=" + strconv.Quote(f.Name)}, "Content-Transfer-Encoding": {"base64"}, "Content-ID": {"<" + f.ID + ">"}, "Content-Disposition": {"inline; filename=" + strconv.Quote(f.Name)}})
			for s := base64.StdEncoding.EncodeToString(f.Data); s != ""; {
				n := min(len(s), 76)
				p.Write([]byte(s[:n] + "\r\n"))
				s = s[n:]
			}
		}
		r.Close()
		p, _ := w.CreatePart(textproto.MIMEHeader{"Content-Type": {`multipart/related; type="text/html"; boundary=` + r.Boundary()}})
		p.Write(in.Bytes())
	}
	w.Close()
	return b.Bytes()
}

// dialMail reaches the mail server and signs in there.
func (a *Service) dialMail(ctx context.Context) (*smtp.Client, error) {
	c := a.Cfg.Mail
	addr := net.JoinHostPort(c.Host, strconv.Itoa(c.Port))
	d := &net.Dialer{Timeout: 20 * time.Second}
	var conn net.Conn
	var err error
	if c.TLS == "tls" {
		conn, err = (&tls.Dialer{NetDialer: d, Config: &tls.Config{ServerName: c.Host}}).DialContext(ctx, "tcp", addr)
	} else {
		conn, err = d.DialContext(ctx, "tcp", addr)
	}
	if err != nil {
		return nil, err
	}
	defer context.AfterFunc(ctx, func() { conn.Close() })() // a silent server doesn't hold up the end
	conn.SetDeadline(time.Now().Add(time.Minute))
	s, err := smtp.NewClient(conn, c.Host)
	if err != nil {
		conn.Close()
		return nil, err
	}
	if c.TLS == "starttls" {
		if err := s.StartTLS(&tls.Config{ServerName: c.Host}); err != nil {
			s.Close()
			return nil, fmt.Errorf("the mail server doesn't take TLS: %w", err)
		}
	}
	if c.User != "" {
		if err := s.Auth(smtp.PlainAuth("", c.User, c.Password, c.Host)); err != nil {
			s.Close()
			return nil, err
		}
	}
	return s, nil
}

func (a *Service) sendSMTP(ctx context.Context, m *Mail) error {
	s, err := a.dialMail(ctx)
	if err != nil {
		return err
	}
	defer s.Close()
	from := a.from()
	if err := s.Mail(from.Address); err != nil {
		return err
	}
	if err := s.Rcpt(m.To); err != nil {
		return err
	}
	w, err := s.Data()
	if err != nil {
		return err
	}
	if _, err := w.Write(m.Bytes(from, a.Cfg.Hostname())); err != nil {
		return err
	}
	if err := w.Close(); err != nil {
		return err
	}
	return s.Quit()
}
