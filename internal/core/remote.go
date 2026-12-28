package core

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/itzmetanjim/merganser/internal/db"
)

var reRemote = regexp.MustCompile(`^[A-Za-z0-9_](?:[A-Za-z0-9_.-]{0,62}[A-Za-z0-9_])?@[a-z0-9.-]+(?::[0-9]+)?$`)

var errFar = Bad(422, "This account lives on another server, so it can't be given a role here.")

// SaveRemote keeps what an account of another instance says about itself. Its
// login is NAME@HOST, which nobody here can have.
func (a *Service) SaveRemote(ctx context.Context, u *User) (*User, error) {
	if u.Host == "" || u.ActorURL == "" || !reRemote.MatchString(u.Login) {
		return nil, Bad(400, "%q can't be the name of an account.", u.Login)
	}
	defer a.Lock("remote/" + u.ActorURL)()
	u.Kind, u.UpdatedAt = KindUser, db.Now()
	old, err := db.One[User](ctx, a.DB, "WHERE t.actor_url=? AND t.host<>''", u.ActorURL)
	if err != nil {
		u.Lower, u.Status, u.CreatedAt = lower(u.Login), "active", db.Now()
		if v, err := db.One[User](ctx, a.DB, "WHERE t.lower_login=? AND t.host=?", u.Lower, u.Host); err == nil {
			switch {
			case u.ActorKey == "": // An import names somebody who is known already.
				return v, nil
			case v.ActorKey == "": // An import knew them first.
				v.Name, v.Bio, v.Website, v.ActorURL, v.ActorKey, v.UpdatedAt = u.Name, u.Bio, u.Website, u.ActorURL, u.ActorKey, u.UpdatedAt
				a.users.Delete(v.ID)
				return v, db.Save(ctx, a.DB, v, "name", "bio", "website", "actor_url", "actor_key", "updated_at")
			}
			// The name belongs to another address now.
			a.DB.Exec(ctx, "UPDATE users SET lower_login=lower_login||'#'||id, login=login||'#'||id WHERE lower_login=? AND host=?", u.Lower, u.Host)
		}
		return u, db.Insert(ctx, a.DB, u)
	}
	old.Name, old.Bio, old.Website, old.ActorKey, old.UpdatedAt = u.Name, u.Bio, u.Website, u.ActorKey, u.UpdatedAt
	a.users.Delete(old.ID)
	return old, db.Save(ctx, a.DB, old, "name", "bio", "website", "actor_key", "updated_at")
}

// AddRemoteComment is a comment that was written on another instance.
func (a *Service) AddRemoteComment(ctx context.Context, r *Repo, i *Issue, body, address string) (*Comment, error) {
	return a.addComment(ctx, r, i, &Comment{Body: body, RemoteURL: address}, false)
}

// MovePull takes new commits, which the repository has already, into a pull
// request that comes from another instance.
func (a *Service) MovePull(ctx context.Context, r *Repo, p *Pull, id string, who *User) {
	if p.Issue.Open() && id != p.HeadID {
		a.setHead(ctx, r, p, id, who)
	}
}

// Remote is a git repository on another server, checked and ready for git.
type Remote struct {
	URL string
	Env []string
}

// Reach checks the address of a git repository elsewhere. It follows where the
// address leads now and holds git to the machine that it found, so that git
// can't be sent into the network of this server afterwards. The credentials
// stay out of the command, where other processes could see them.
func (a *Service) Reach(ctx context.Context, address, user, password string, private bool) (*Remote, error) {
	private = private || a.Cfg.Limits.WebhookPrivate
	c := Client(private, 30*time.Second)
	auth := ""
	if password != "" {
		if user == "" {
			user = "x-access-token"
		}
		auth = "Basic " + b64(user+":"+password)
	}
	const probe = "/info/refs?service=git-upload-pack"
	at := strings.TrimSuffix(address, "/") + probe
	home := ""
	for range 6 {
		u, err := url.Parse(at)
		if err != nil || u.Host == "" || u.Scheme != "https" && u.Scheme != "http" {
			return nil, Bad(422, "The address of a repository elsewhere has to start with https:// or http://.")
		}
		if home == "" {
			home = u.Host
		}
		if !private {
			if err := a.CheckAddress(ctx, u); err != nil {
				return nil, err
			}
		}
		q, err := http.NewRequestWithContext(ctx, "GET", at, nil)
		if err != nil {
			return nil, err
		}
		q.Header.Set("User-Agent", "git/2.50.0") // some servers show other programs a page
		if auth != "" && u.Host == home {
			q.Header.Set("Authorization", auth)
		}
		r, err := c.Do(q)
		if err != nil {
			return nil, Bad(502, "%s doesn't answer.", u.Host)
		}
		r.Body.Close()
		if r.StatusCode >= 300 && r.StatusCode < 400 {
			to, err := u.Parse(r.Header.Get("Location"))
			if err != nil || !strings.HasSuffix(to.String(), probe) || u.Scheme == "https" && to.Scheme != "https" {
				return nil, Bad(422, "There is no repository at %s.", address)
			}
			at = to.String()
			continue
		}
		switch r.StatusCode {
		case 200:
		case 401, 403, 404:
			return nil, Bad(422, "There is no repository at %s that this server may read.", address)
		default:
			return nil, Bad(502, "%s answered %d.", u.Host, r.StatusCode)
		}
		conf := [][2]string{{"http.followRedirects", "false"}, {"protocol.allow", "never"}, {"protocol." + u.Scheme + ".allow", "always"}}
		if auth != "" && u.Host == home {
			conf = append(conf, [2]string{"http.extraHeader", "Authorization: " + auth})
		}
		if p, _ := http.ProxyFromEnvironment(q); p == nil && !private {
			l, err := net.DefaultResolver.LookupNetIP(ctx, "ip", u.Hostname())
			if err != nil {
				return nil, Bad(502, "%s doesn't answer.", u.Host)
			}
			var ips []string
			for _, ip := range l {
				if publicIP(ip) {
					ips = append(ips, ip.Unmap().String())
				}
			}
			port := u.Port()
			if port == "" {
				port = map[string]string{"https": "443", "http": "80"}[u.Scheme]
			}
			conf = append(conf, [2]string{"http.curloptResolve", u.Hostname() + ":" + port + ":" + strings.Join(ips, ",")})
		}
		env := []string{fmt.Sprintf("GIT_CONFIG_COUNT=%d", len(conf))}
		for i, kv := range conf {
			env = append(env, fmt.Sprintf("GIT_CONFIG_KEY_%d=%s", i, kv[0]), fmt.Sprintf("GIT_CONFIG_VALUE_%d=%s", i, kv[1]))
		}
		return &Remote{strings.TrimSuffix(at, probe), env}, nil
	}
	return nil, Bad(422, "The address %s leads in circles.", address)
}
