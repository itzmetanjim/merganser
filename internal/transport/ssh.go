package transport

import (
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/itzmetanjim/merganser/internal/core"
)

// SSH is the built-in SSH server. It only runs git.
type SSH struct {
	S    *core.Service
	cfg  *ssh.ServerConfig
	keys []ssh.Signer
	l    net.Listener
	wg   sync.WaitGroup
	sem  chan struct{}
}

type hostKey struct {
	file string
	make func() (any, error)
}

// Host keys, in the order clients should prefer them. The first one also
// holds against quantum computers and is a normal Ed25519 key at the same
// time.
var hostKeys = []hostKey{
	{"ssh_host_mldsa44_ed25519_key", func() (any, error) { return ssh.GenerateCompositeKey(ssh.KeyAlgoMLDSA44Ed25519) }},
	{"ssh_host_ed25519_key", func() (any, error) { _, k, err := ed25519.GenerateKey(rand.Reader); return k, err }},
	{"ssh_host_ecdsa_key", func() (any, error) { return ecdsa.GenerateKey(elliptic.P256(), rand.Reader) }},
}

// NewSSH prepares the server and makes host keys that are missing.
func NewSSH(s *core.Service) (*SSH, error) {
	x := &SSH{S: s, sem: make(chan struct{}, 512)}
	x.cfg = &ssh.ServerConfig{ServerVersion: "SSH-2.0-Forge", MaxAuthTries: 12}
	x.cfg.PublicKeyCallback = x.auth
	for _, k := range hostKeys {
		p := filepath.Join(s.Cfg.Instance.Data, "ssh", k.file)
		b, err := os.ReadFile(p)
		if errors.Is(err, os.ErrNotExist) {
			key, err := k.make()
			if err != nil {
				return nil, err
			}
			blk, err := ssh.MarshalPrivateKey(key, s.Cfg.Hostname())
			if err != nil {
				return nil, err
			}
			b = pem.EncodeToMemory(blk)
			if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
				return nil, err
			}
			if err := os.WriteFile(p, b, 0o600); err != nil {
				return nil, err
			}
		} else if err != nil {
			return nil, err
		}
		sg, err := ssh.ParsePrivateKey(b)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", p, err)
		}
		x.keys = append(x.keys, sg)
		x.cfg.AddHostKey(sg)
	}
	return x, nil
}

// PublicKeys lists the host keys as in a known_hosts file.
func (x *SSH) PublicKeys() []string {
	var out []string
	for _, k := range x.keys {
		out = append(out, strings.TrimSpace(string(ssh.MarshalAuthorizedKey(k.PublicKey()))))
	}
	return out
}

// Fingerprints lists the host keys by type.
func (x *SSH) Fingerprints() map[string]string {
	out := map[string]string{}
	for _, k := range x.keys {
		out[k.PublicKey().Type()] = ssh.FingerprintSHA256(k.PublicKey())
	}
	return out
}

func (x *SSH) auth(c ssh.ConnMetadata, k ssh.PublicKey) (*ssh.Permissions, error) {
	_, key, err := x.S.ViewerBySSH(context.Background(), k)
	if err != nil {
		return nil, err
	}
	if c.User() != x.S.Cfg.SSH.User && c.User() != "git" {
		return nil, fmt.Errorf("sign in as %s", x.S.Cfg.SSH.User)
	}
	_ = key
	return &ssh.Permissions{Extensions: map[string]string{"key": string(k.Marshal())}}, nil
}

// Serve takes connections until Close.
func (x *SSH) Serve(l net.Listener) error {
	x.l = l
	for {
		c, err := l.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return nil
			}
			time.Sleep(50 * time.Millisecond)
			continue
		}
		x.wg.Add(1)
		go func() {
			defer x.wg.Done()
			x.sem <- struct{}{}
			defer func() { <-x.sem }()
			x.handle(c)
		}()
	}
}

// Close stops taking connections and waits a little for those that are open.
func (x *SSH) Close() {
	if x.l != nil {
		x.l.Close()
	}
	done := make(chan struct{})
	go func() { x.wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
	}
}

func (x *SSH) handle(nc net.Conn) {
	defer nc.Close()
	nc.SetDeadline(time.Now().Add(30 * time.Second))
	conn, chans, reqs, err := ssh.NewServerConn(nc, x.cfg)
	if err != nil {
		x.S.Log.Debug("ssh handshake", "from", nc.RemoteAddr(), "error", err)
		return
	}
	defer conn.Close()
	nc.SetDeadline(time.Time{})
	pk, err := ssh.ParsePublicKey([]byte(conn.Permissions.Extensions["key"]))
	if err != nil {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go x.global(conn, reqs)
	x.announce(conn)
	for nch := range chans {
		if nch.ChannelType() != "session" {
			nch.Reject(ssh.UnknownChannelType, "only sessions are supported")
			continue
		}
		ch, rs, err := nch.Accept()
		if err != nil {
			return
		}
		go x.session(ctx, conn, pk, ch, rs)
	}
}

// announce tells clients about the other host keys, so that they can learn
// newer kinds without being asked again.
func (x *SSH) announce(conn *ssh.ServerConn) {
	var b []byte
	for _, k := range x.keys {
		b = append(b, ssh.Marshal(struct{ K []byte }{k.PublicKey().Marshal()})...)
	}
	conn.SendRequest("hostkeys-00@openssh.com", false, b)
}

func (x *SSH) global(conn *ssh.ServerConn, reqs <-chan *ssh.Request) {
	for r := range reqs {
		if r.Type != "hostkeys-prove-00@openssh.com" {
			if r.WantReply {
				r.Reply(false, nil)
			}
			continue
		}
		rest, out, ok := r.Payload, []byte{}, true
		for len(rest) > 0 && ok {
			var m struct {
				K    []byte
				Rest []byte `ssh:"rest"`
			}
			if ssh.Unmarshal(rest, &m) != nil {
				ok = false
				break
			}
			rest = m.Rest
			found := false
			for _, k := range x.keys {
				if string(k.PublicKey().Marshal()) != string(m.K) {
					continue
				}
				sig, err := k.Sign(rand.Reader, ssh.Marshal(struct {
					Name    string
					Session []byte
					Key     []byte
				}{"hostkeys-prove-00@openssh.com", conn.SessionID(), m.K}))
				if err == nil {
					found = true
					out = append(out, ssh.Marshal(struct{ S []byte }{ssh.Marshal(sig)})...)
				}
			}
			ok = found
		}
		r.Reply(ok, out)
	}
}

func (x *SSH) session(ctx context.Context, conn *ssh.ServerConn, pk ssh.PublicKey, ch ssh.Channel, reqs <-chan *ssh.Request) {
	defer ch.Close()
	proto := ""
	for r := range reqs {
		switch r.Type {
		case "env":
			var m struct{ Name, Value string }
			if ssh.Unmarshal(r.Payload, &m) == nil && m.Name == "GIT_PROTOCOL" && len(m.Value) < 256 && !strings.ContainsAny(m.Value, "\x00\n") {
				proto = m.Value
			}
			r.Reply(true, nil)
		case "exec", "shell":
			var m struct{ Command string }
			if r.Type == "exec" {
				ssh.Unmarshal(r.Payload, &m)
			}
			r.Reply(true, nil)
			go func() {
				for r := range reqs {
					r.Reply(false, nil)
				}
			}()
			code := x.run(ctx, conn, pk, ch, m.Command, proto)
			ch.SendRequest("exit-status", false, ssh.Marshal(struct{ C uint32 }{uint32(code)}))
			return
		case "pty-req":
			r.Reply(true, nil)
		default:
			r.Reply(false, nil)
		}
	}
}

func (x *SSH) run(ctx context.Context, conn *ssh.ServerConn, pk ssh.PublicKey, ch ssh.Channel, cmd, proto string) int {
	say := func(s string) { io.WriteString(ch.Stderr(), strings.ReplaceAll(s, "\n", "\r\n")+"\r\n") }
	v, key, err := x.S.ViewerBySSH(ctx, pk)
	if err != nil {
		say("This key isn't known here any more.")
		return 1
	}
	v.IP = conn.RemoteAddr().String()
	ctx = core.With(ctx, v)
	words := splitCommand(cmd)
	name := x.S.Cfg.Instance.Name
	if len(words) == 0 {
		who := "there"
		if v.User != nil {
			who = v.User.Login
		} else if key.RepoID != 0 {
			if r, err := x.S.RepoByID(ctx, key.RepoID); err == nil {
				who = r.Full()
			}
		}
		say(fmt.Sprintf("Hi %s! You've successfully authenticated, but %s does not provide shell access.", who, name))
		return 1
	}
	if words[0] == "git" && len(words) > 1 {
		words = append([]string{"git-" + words[1]}, words[2:]...)
	}
	fail := func(err error) int {
		code := core.StatusOf(err)
		switch {
		case code == 404 || code == 401:
			say("ERROR: Repository not found.")
		case code >= 500:
			x.S.Log.Error("git over ssh", "command", cmd, "error", err)
			say("ERROR: Something went wrong on the server.")
		default:
			say("ERROR: " + err.Error())
		}
		return 1
	}
	if len(words) < 2 {
		say("That command isn't available here.")
		return 1
	}
	switch words[0] {
	case "git-upload-pack", "git-receive-pack":
		t, err := target(ctx, x.S, words[1], words[0] == "git-receive-pack")
		if err != nil {
			return fail(err)
		}
		run := x.S.UploadPack
		if words[0] == "git-receive-pack" {
			run = x.S.ReceivePack
		}
		if err := run(ctx, t, ch, ch, ch.Stderr(), proto); err != nil {
			return 1
		}
		return 0
	case "git-upload-archive":
		t, err := target(ctx, x.S, words[1], false)
		if err != nil {
			return fail(err)
		}
		if err := x.S.UploadArchive(ctx, t, ch, ch, ch.Stderr()); err != nil {
			return 1
		}
		return 0
	case "git-lfs-authenticate":
		if len(words) < 3 || !x.S.Cfg.Components.LFS {
			say("Large file storage isn't available.")
			return 1
		}
		t, err := target(ctx, x.S, words[1], words[2] == "upload")
		if err == nil && t.Repo == nil {
			err = core.ErrNotFound
		}
		if err != nil {
			return fail(err)
		}
		href, head, life := LFSAuth(x.S, t.Repo, v.ID(), words[2])
		json.NewEncoder(ch).Encode(map[string]any{"href": href, "header": head, "expires_in": life, "expires_at": time.Now().Add(time.Hour).UTC().Format(time.RFC3339)})
		return 0
	}
	say("That command isn't available here.")
	return 1
}

// splitCommand splits a command line with simple quoting, as git sends it.
func splitCommand(s string) []string {
	var out []string
	var b strings.Builder
	in, open := false, false
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '\'':
			open, in = !open, true
		case c == '\\' && !open && i+1 < len(s):
			i++
			b.WriteByte(s[i])
			in = true
		case c == ' ' && !open:
			if in {
				out = append(out, b.String())
				b.Reset()
				in = false
			}
		default:
			b.WriteByte(c)
			in = true
		}
	}
	if in {
		out = append(out, b.String())
	}
	return out
}
