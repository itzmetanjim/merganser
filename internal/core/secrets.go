package core

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"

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
	Path   string
	Line   int64
	Commit string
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

// scanChanges reads the lines that commits add.
func scanChanges(ctx context.Context, g *git.Repo, ids []string, found func(Secret) bool) error {
	args := append([]string{"log", "-p", "-U0", "--no-color", "--no-ext-diff", "--no-textconv", "--no-renames", "--diff-filter=AM", "-m", "--first-parent", "--format=\x01%H", "--max-count=5000"}, ids...)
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
	commit, path, line := "", "", int64(0)
	for {
		b, err := rd.ReadSlice('\n')
		long := err == bufio.ErrBufferFull
		if len(b) > 0 {
			switch {
			case b[0] == 1:
				commit = string(bytes.TrimSpace(b[1:]))
			case bytes.HasPrefix(b, []byte("+++ b/")):
				path = string(bytes.TrimRight(b[6:], "\t\r\n"))
			case bytes.HasPrefix(b, []byte("@@ ")):
				if _, s, ok := strings.Cut(string(b), " +"); ok {
					line = 0
					fmt.Sscanf(s, "%d", &line)
				}
			case b[0] == '+':
				if len(b) > 12 {
					for _, s := range FindSecrets(string(b[1:])) {
						s.Path, s.Line, s.Commit = path, line, commit
						if !found(s) {
							return nil
						}
					}
				}
				line++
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

// SecretPass lets credentials into a repository that refuses them. The reason
// says why, in the words that GitHub's API has for it, and may be empty.
type SecretPass struct{ Reason string }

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
type leak struct {
	Found  []foundSecret
	Bypass bool // the push would have been refused
	Reason string
}

// pushProtection refuses a push that carries credentials, unless somebody lets
// them through. What it finds in a push that goes on is for recordLeak.
func (a *Service) pushProtection(ctx context.Context, r *Repo, g *git.Repo, us []RefUpdate, pass *SecretPass) (*leak, error) {
	if !a.ScanningOn(r) {
		return nil, nil
	}
	ids := newIDs(us)
	if len(ids) == 0 {
		return nil, nil
	}
	var l []Secret
	scanChanges(ctx, g, ids, func(s Secret) bool {
		if !a.knownSecret(ctx, r, s) {
			l = append(l, s)
		}
		return len(l) < 200
	})
	if len(l) == 0 {
		return nil, nil
	}
	if !a.ProtectionOn(r) {
		return &leak{Found: alertData(a, l)}, nil
	}
	if pass != nil {
		return &leak{Found: alertData(a, l), Bypass: true, Reason: pass.Reason}, nil
	}
	var b strings.Builder
	b.WriteString("This push contains what looks like credentials:\n")
	for i, s := range l {
		if i == 10 {
			fmt.Fprintf(&b, "  and %d more\n", len(l)-10)
			break
		}
		fmt.Fprintf(&b, "  %s in %s:%d (commit %s)\n", s.Type.Name, s.Path, s.Line, s.Commit[:10])
	}
	b.WriteString("Remove them from the commits. If they are harmless, push again with: git push -o allow-secret\n")
	b.WriteString("That lets them in and lists them under Security, with your name.")
	return nil, &Err{Status: 422, Message: b.String()}
}

// recordLeak makes alerts out of the credentials that came in.
func (a *Service) recordLeak(ctx context.Context, r *Repo, l *leak) {
	if l == nil {
		return
	}
	if err := a.Later(ctx, "secret-alerts", "", map[string]any{"Repo": r.ID, "Found": l.Found, "Bypass": l.Bypass, "Reason": l.Reason, "User": From(ctx).ID()}, 0); err != nil {
		a.Log.Error("recording credentials", "repo", r.Full(), "error", err)
	}
	if l.Bypass {
		a.Audit(ctx, 0, r.ID, "secret_scanning_push_protection.bypass", map[string]any{"number": len(l.Found), "reason": l.Reason})
	}
}

func (a *Service) secretKey(s Secret) string { return a.mac("secret-alert", s.Type.ID+"\x00"+s.Value) }

func (a *Service) knownSecret(ctx context.Context, r *Repo, s Secret) bool {
	return a.DB.Has(ctx, "SELECT 1 FROM alerts WHERE kind='secret' AND repo_id=? AND key=?", r.ID, a.secretKey(s))
}

type foundSecret struct {
	Type, Value, Key, Path, Commit string
	Line                           int64
}

func alertData(a *Service, l []Secret) []foundSecret {
	var out []foundSecret
	for _, s := range l {
		out = append(out, foundSecret{s.Type.ID, a.Seal(s.Value), a.secretKey(s), s.Path, s.Commit, s.Line})
	}
	return out
}
