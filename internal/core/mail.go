package core

import (
	"bytes"
	"context"
	"crypto/tls"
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
}

// SendMail queues a message. Without a mail server it does nothing.
func (a *Service) SendMail(ctx context.Context, m *Mail) error {
	if a.Cfg.Mail.Host == "" || m.To == "" {
		return nil
	}
	return a.Later(ctx, "mail", "", m, 0)
}

func (a *Service) mailTask(ctx context.Context, t *Task) error {
	var m Mail
	if err := json.Unmarshal([]byte(t.Payload), &m); err != nil {
		return nil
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
	if m.HTML != "" {
		part(w, "text/html", m.HTML)
	}
	w.Close()
	return b.Bytes()
}

func (a *Service) sendSMTP(ctx context.Context, m *Mail) error {
	c := a.Cfg.Mail
	addr := net.JoinHostPort(c.Host, strconv.Itoa(c.Port))
	d := &net.Dialer{Timeout: 20 * time.Second}
	var conn net.Conn
	var err error
	if c.TLS == "tls" {
		conn, err = tls.DialWithDialer(d, "tcp", addr, &tls.Config{ServerName: c.Host})
	} else {
		conn, err = d.DialContext(ctx, "tcp", addr)
	}
	if err != nil {
		return err
	}
	conn.SetDeadline(time.Now().Add(time.Minute))
	s, err := smtp.NewClient(conn, c.Host)
	if err != nil {
		conn.Close()
		return err
	}
	defer s.Close()
	if c.TLS == "starttls" {
		if err := s.StartTLS(&tls.Config{ServerName: c.Host}); err != nil {
			return fmt.Errorf("the mail server doesn't take TLS: %w", err)
		}
	}
	if c.User != "" {
		if err := s.Auth(smtp.PlainAuth("", c.User, c.Password, c.Host)); err != nil {
			return err
		}
	}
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
