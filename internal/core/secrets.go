package core

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/itzmetanjim/merganser/internal/git"
)

// SecretType is a credential format that scanning knows.
type SecretType struct {
	ID, Name string
	re       *regexp.Regexp
	hint     string // text that has to be there before the pattern is tried
}

func secretType(id, name, hint, re string) SecretType {
	return SecretType{id, name, regexp.MustCompile(re), hint}
}

// SecretTypes lists the formats that scanning finds. All of them have a fixed
// prefix or a checked shape, so that ordinary code sets off no alarm.
var SecretTypes = []SecretType{
	secretType("instance_token", "Access token of this kind of server", "mg", `\bmg[pfouijr]_[A-Za-z0-9]{36}\b`),
	secretType("github_personal_access_token", "GitHub access token", "gh", `\b(?:gh[pousr]_[A-Za-z0-9]{36,255}|github_pat_[A-Za-z0-9_]{82})\b`),
	secretType("gitlab_access_token", "GitLab access token", "glpat-", `\bglpat-[A-Za-z0-9_-]{20,}\b`),
	secretType("aws_access_key_id", "AWS access key", "A", `\b(?:AKIA|ASIA)[A-Z2-7]{16}\b`),
	secretType("google_api_key", "Google API key", "AIza", `\bAIza[A-Za-z0-9_-]{35}\b`),
	secretType("google_oauth_client_secret", "Google OAuth client secret", "GOCSPX-", `\bGOCSPX-[A-Za-z0-9_-]{28}\b`),
	secretType("google_cloud_private_key_id", "Google Cloud service account key", `"private_key_id"`, `"private_key_id":\s*"[0-9a-f]{40}"`),
	secretType("slack_api_token", "Slack token", "xox", `\bxox[abposr]-[A-Za-z0-9-]{20,}\b`),
	secretType("slack_incoming_webhook_url", "Slack webhook address", "hooks.slack.com", `https://hooks\.slack\.com/services/T[A-Z0-9]{8,}/B[A-Z0-9]{8,}/[A-Za-z0-9]{24}`),
	secretType("stripe_api_key", "Stripe key", "_live_", `\b[sr]k_live_[A-Za-z0-9]{20,}\b`),
	secretType("npm_access_token", "npm access token", "npm_", `\bnpm_[A-Za-z0-9]{36}\b`),
	secretType("pypi_api_token", "PyPI API token", "pypi-", `\bpypi-AgEIcHlwaS5vcmc[A-Za-z0-9_-]{50,}`),
	secretType("rubygems_api_key", "RubyGems API key", "rubygems_", `\brubygems_[0-9a-f]{48}\b`),
	secretType("anthropic_api_key", "Anthropic API key", "sk-ant-", `\bsk-ant-(?:api|admin)\d{2}-[A-Za-z0-9_-]{80,}`),
	secretType("openai_api_key", "OpenAI API key", "T3BlbkFJ", `\bsk-[A-Za-z0-9_-]{20,}T3BlbkFJ[A-Za-z0-9_-]{20,}`),
	secretType("sendgrid_api_key", "SendGrid API key", "SG.", `\bSG\.[A-Za-z0-9_-]{22}\.[A-Za-z0-9_-]{43}\b`),
	secretType("twilio_api_key", "Twilio API key", "SK", `\bSK[0-9a-f]{32}\b`),
	secretType("mailgun_api_key", "Mailgun API key", "key-", `\bkey-[0-9a-f]{32}\b`),
	secretType("digitalocean_personal_access_token", "DigitalOcean token", "do", `\bdo[opr]_v1_[0-9a-f]{64}\b`),
	secretType("telegram_bot_token", "Telegram bot token", ":AA", `\b\d{8,10}:AA[A-Za-z0-9_-]{33}\b`),
	secretType("discord_bot_token", "Discord bot token", ".", `\b[MNO][A-Za-z\d_-]{23,25}\.[A-Za-z\d_-]{6}\.[A-Za-z\d_-]{38}\b`),
	secretType("shopify_access_token", "Shopify access token", "shp", `\bshp(?:at|ca|pa|ss)_[0-9a-fA-F]{32}\b`),
	secretType("hashicorp_vault_service_token", "Vault token", "hvs.", `\bhvs\.[A-Za-z0-9_-]{90,}`),
	secretType("doppler_personal_token", "Doppler token", "dp.pt.", `\bdp\.pt\.[A-Za-z0-9]{40,44}\b`),
	secretType("huggingface_user_access_token", "Hugging Face token", "hf_", `\bhf_[A-Za-z]{34}\b`),
	secretType("private_key", "Private key", "PRIVATE KEY", `-----BEGIN (?:RSA |EC |DSA |OPENSSH |ENCRYPTED )?PRIVATE KEY-----`),
}

// Secret is a credential found in a change.
type Secret struct {
	Type   *SecretType
	Value  string
	Body   string // what follows the first line of a private key
	Path   string
	Line   int64
	Commit string
	ID     string // lets it in later, see LetSecret
}

// FindSecrets looks for credentials in a line.
func FindSecrets(line string) []Secret {
	var out []Secret
	for i := range SecretTypes {
		t := &SecretTypes[i]
		if !strings.Contains(line, t.hint) {
			continue
		}
		for _, m := range t.re.FindAllString(line, 4) {
			if len(m) > 20 && strings.Count(m, m[len(m)-1:]) > len(m)*2/3 {
				continue // xxxxxxxx placeholders
			}
			out = append(out, Secret{Type: t, Value: m})
		}
	}
	return out
}

// ScanningOn reports whether pushed changes are checked for credentials.
func (a *Service) ScanningOn(r *Repo) bool {
	s := r.Settings.V.SecretScanning
	return a.Cfg.Components.SecretScanning && (s == nil || *s)
}

// ProtectionOn reports whether such pushes are refused.
func (a *Service) ProtectionOn(r *Repo) bool {
	s := r.Settings.V.PushProtection
	return a.ScanningOn(r) && (s == nil || *s)
}

// scanChanges reads the lines that commits add, the oldest commit first. A
// credential counts once for each file.
func scanChanges(ctx context.Context, g *git.Repo, ids []string, found func(Secret) bool) error {
	// A merge shows only what its author changed in it, since all the rest is
	// in the commits that it brings together.
	args := append([]string{"log", "-p", "-U0", "--reverse", "--no-color", "--no-ext-diff", "--no-textconv", "--no-renames", "--diff-filter=AM", "--remerge-diff", "--format=\x01%H", "--max-count=5000"}, ids...)
	args = append(args, "--not", "--all")
	cmd := g.Cmd(ctx, args...)
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	defer cmd.Wait()
	defer cmd.Process.Kill()
	rd := bufio.NewReaderSize(io.LimitReader(pipe, 512<<20), 64<<10)
	commit, path := "", ""
	var line, left int64 // where the next added line goes, and how many of them follow
	var key *Secret      // a private key whose lines are still being read
	var body strings.Builder
	seen := map[[3]string]bool{}
	tell := func(s Secret) bool {
		k := [3]string{s.Path, s.Value, s.Body}
		if seen[k] {
			return true
		}
		seen[k] = true
		return found(s)
	}
	end := func() bool {
		k := key
		key = nil
		if k == nil || !reKeyBody.MatchString(body.String()) {
			return true // only the words, as a program or a text about keys has them
		}
		k.Body = body.String()
		return tell(*k)
	}
	for {
		b, err := rd.ReadSlice('\n')
		long := err == bufio.ErrBufferFull
		if len(b) > 0 {
			switch {
			case left > 0 && b[0] == '+':
				text := string(bytes.TrimRight(b[1:], "\r\n"))
				if key != nil {
					body.WriteString("\n" + text)
					if strings.Contains(text, "-----END") || body.Len() > 32<<10 {
						if !end() {
							return nil
						}
					}
				}
				for _, s := range FindSecrets(text) {
					s.Path, s.Line, s.Commit = path, line, commit
					if s.Type.ID != "private_key" {
						if !tell(s) {
							return nil
						}
						continue
					}
					if !end() {
						return nil
					}
					_, rest, _ := strings.Cut(text, s.Value)
					key = &s
					body.Reset()
					body.WriteString(rest)
					if strings.Contains(rest, "-----END") && !end() {
						return nil
					}
				}
				line++
				if left--; left == 0 && !end() {
					return nil
				}
			case left > 0:
			case b[0] == 1:
				commit = string(bytes.TrimSpace(b[1:]))
			case bytes.HasPrefix(b, []byte("+++ ")):
				path = string(bytes.TrimRight(b[4:], "\t\r\n"))
				if strings.HasPrefix(path, `"`) {
					if p, err := strconv.Unquote(path); err == nil {
						path = p
					}
				}
				path = strings.TrimPrefix(path, "b/")
			case bytes.HasPrefix(b, []byte("@@ ")):
				if _, s, ok := strings.Cut(string(b), " +"); ok {
					s, _, _ = strings.Cut(s, " ")
					from, n, many := strings.Cut(s, ",")
					line, _ = strconv.ParseInt(from, 10, 64)
					if left = 1; many {
						left, _ = strconv.ParseInt(n, 10, 64)
					}
				}
			}
		}
		for long {
			// The rest of a very long line is minified code or data.
			_, err = rd.ReadSlice('\n')
			long = err == bufio.ErrBufferFull
		}
		if err != nil {
			return nil
		}
	}
}

// reKeyBody is what a real private key has between its first and last line.
var reKeyBody = regexp.MustCompile(`[A-Za-z0-9+/=]{32}`)

// SecretPass lets credentials into a repository that refuses them. The reason
// says why, in the words that GitHub's API has for it, and may be empty.
type SecretPass struct {
	Reason string
	copied bool // the commits come from another repository here, so that nobody brings them in
}

type passKey struct{}

// PassSecrets lets the credentials in that a change on the web comes with.
func PassSecrets(ctx context.Context, reason string) (context.Context, error) {
	p, err := passFrom([]string{"allow-secret=" + reason})
	if err != nil {
		return ctx, err
	}
	return context.WithValue(ctx, passKey{}, p), nil
}

// copying is for commits that a repository on this server has already.
func copying(ctx context.Context) context.Context {
	return context.WithValue(ctx, passKey{}, &SecretPass{copied: true})
}

// passReasons are the reasons that a credential can come in for. All but the
// last close the alert at once.
var passReasons = []string{"used_in_tests", "false_positive", "will_fix_later"}

// passFrom reads the push option that lets credentials through: allow-secret,
// or allow-secret=used_in_tests.
func passFrom(options []string) (*SecretPass, error) {
	var out *SecretPass
	for _, o := range options {
		name, why, given := strings.Cut(strings.TrimSpace(o), "=")
		if name != "allow-secret" && name != "allow-secrets" {
			continue
		}
		why = strings.ReplaceAll(lower(why), "-", "_")
		if given && !slices.Contains(passReasons, why) {
			return nil, Bad(422, "allow-secret takes one of these reasons: %s.", strings.Join(passReasons, ", "))
		}
		if out == nil || why != "" {
			out = &SecretPass{Reason: why}
		}
	}
	return out, nil
}

// leak is what a push that goes through has in it.
type leak []foundSecret

// pushProtection refuses a push that carries credentials, unless somebody lets
// them through. What it finds in a push that goes on is for recordLeak.
func (a *Service) pushProtection(ctx context.Context, r *Repo, g *git.Repo, us []RefUpdate, pass *SecretPass) (leak, error) {
	if !a.ScanningOn(r) {
		return nil, nil
	}
	ids := newIDs(us)
	if len(ids) == 0 {
		return nil, nil
	}
	guard := a.ProtectionOn(r) && !(pass != nil && pass.copied)
	var in leak
	var held []Secret
	scanChanges(ctx, g, ids, func(s Secret) bool {
		if a.knownSecret(ctx, r, s) {
			return true
		}
		f := foundSecret{Type: s.Type.ID, Value: a.Seal(s.Value), Key: a.secretKey(s), Path: s.Path, Commit: s.Commit, Line: s.Line}
		if guard {
			f.Bypass = true
			if pass != nil {
				f.Reason = pass.Reason
			} else if f.Reason = a.Get(ctx, a.letKey(ctx, r, f.Key)); f.Reason == "" {
				held = append(held, s)
			}
		}
		in = append(in, f)
		return len(in) < 200
	})
	if len(held) == 0 {
		return in, nil
	}
	return nil, &Err{Status: 409, Message: heldList("This", held, false), Secrets: held}
}

// heldList says what was refused, and in which commit if there are several.
func heldList(what string, l []Secret, commits bool) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s contains what looks like credentials:\n", what)
	for i, s := range l {
		if i == 10 {
			fmt.Fprintf(&b, "  and %d more\n", len(l)-10)
			break
		}
		fmt.Fprintf(&b, "  %s in %s:%d", s.Type.Name, s.Path, s.Line)
		if commits {
			fmt.Fprintf(&b, " (commit %s)", s.Commit[:10])
		}
		b.WriteString("\n")
	}
	b.WriteString("Remove them" + map[bool]string{true: " from the commits"}[commits] + ".")
	return b.String()
}

func (a *Service) letKey(ctx context.Context, r *Repo, key string) string {
	return fmt.Sprintf("let-secret:%d:%d:%s", r.ID, a.actor(ctx).ID, key)
}

// passTime is how long somebody has for the change that was refused, once they
// said that its credentials may go in.
const passTime = 3 * time.Hour

// heldSecret is a credential that was refused, for the person who sent it.
type heldSecret struct {
	Repo, User int64
	Type, Key  string
}

// holdSecrets gives refused credentials an ID each, for programs. They have no
// page where they could say that something may go in.
func (a *Service) holdSecrets(ctx context.Context, r *Repo, e *Err) error {
	for i := range e.Secrets {
		s := &e.Secrets[i]
		b, err := json.Marshal(heldSecret{r.ID, a.actor(ctx).ID, s.Type.ID, a.secretKey(*s)})
		if err != nil {
			return err
		}
		id := RandToken(27)
		if err := a.Set(ctx, "held-secret:"+id, string(b), passTime); err != nil {
			return err
		}
		s.ID = id
	}
	e.More = " If they are harmless, let each placeholder_id in with POST /repos/" + r.Full() + "/secret-scanning/push-protection-bypasses, and send this again."
	return nil
}

// LetSecret lets a refused credential in, for the person it was refused to,
// and says what kind it is and until when.
func (a *Service) LetSecret(ctx context.Context, r *Repo, id, reason string) (string, int64, error) {
	if !slices.Contains(passReasons, reason) {
		return "", 0, Invalid("PushProtectionBypass", "reason", "invalid", "reason must be one of %s", strings.Join(passReasons, ", "))
	}
	var h heldSecret
	if json.Unmarshal([]byte(a.Get(ctx, "held-secret:"+id)), &h) != nil || h.Repo != r.ID || h.User != a.actor(ctx).ID {
		return "", 0, Bad(404, "No refused credential of yours has this placeholder_id. It works for three hours.")
	}
	return h.Type, time.Now().Add(passTime).Unix(), a.Set(ctx, a.letKey(ctx, r, h.Key), reason, passTime)
}

// recordLeak makes alerts out of the credentials that came in.
func (a *Service) recordLeak(ctx context.Context, r *Repo, l leak) {
	if len(l) == 0 {
		return
	}
	if err := a.Later(ctx, "secret-alerts", "", map[string]any{"Repo": r.ID, "Found": l, "User": a.actor(ctx).ID}, 0); err != nil {
		a.Log.Error("recording credentials", "repo", r.Full(), "error", err)
	}
	if l[0].Bypass {
		a.Audit(ctx, 0, r.ID, "secret_scanning_push_protection.bypass", map[string]any{"number": len(l), "reason": l[0].Reason})
	}
}

func (a *Service) secretKey(s Secret) string {
	return a.mac("secret-alert", s.Type.ID+"\x00"+s.Value+s.Body)
}

func (a *Service) knownSecret(ctx context.Context, r *Repo, s Secret) bool {
	return a.DB.Has(ctx, "SELECT 1 FROM alerts WHERE kind='secret' AND repo_id=? AND key=?", r.ID, a.secretKey(s))
}

type foundSecret struct {
	Type, Value, Key, Path, Commit string
	Line                           int64
	Bypass                         bool   // it would have been refused
	Reason                         string // that it was let in for
}
