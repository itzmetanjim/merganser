package core

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/itzmetanjim/merganser/internal/db"
)

// Gone takes the place of a deleted account in the records of what it did.
// 0 says that nobody did something, Gone that somebody did who has left.
const Gone = int64(-1)

// The three lists below hold every column that names an account. A test reads
// the schema and fails for one that is missing here.

// ownColumns are in rows that mean nothing without the person: ways in, what
// they follow, what they were asked. The rows go with them.
var ownColumns = strings.Fields(`sessions.user_id tokens.user_id tokens.owner_id emails.user_id ssh_keys.user_id gpg_keys.user_id passkeys.user_id identities.user_id grants.user_id
	org_members.user_id team_members.user_id collaborators.user_id repo_invites.user_id stars.user_id watches.user_id snippet_stars.user_id follows.user_id follows.target_id
	blocks.user_id blocks.target_id notifications.user_id subscriptions.user_id issue_assignees.user_id review_requests.user_id reactions.user_id votes.user_id viewed_files.user_id
	lfs_locks.user_id merge_queue.user_id replies.user_id fed_news.user_id`)

// didColumns say who did something that stays. Gone takes their place.
var didColumns = strings.Fields(`issues.author_id issues.closed_by comments.author_id issue_events.actor_id edits.editor_id milestones.creator_id discussions.author_id discussions.answered_by
	pulls.head_owner_id pulls.merged_by pull_versions.pusher_id reviews.author_id reviews.dismissed_by threads.resolved_by stacks.creator_id
	releases.author_id assets.uploader_id uploads.user_id activity.actor_id events.actor_id statuses.creator_id deployments.creator_id deployment_statuses.creator_id
	runs.actor_id runs.trigger_id workflows.cron_by site_builds.pusher_id package_versions.creator_id projects.creator_id project_items.creator_id alerts.resolved_by advisories.author_id
	org_members.invited_by repo_invites.inviter_id invites.inviter_id invites.used_by installations.suspended_by ssh_keys.added_by agent_runs.user_id imports.user_id
	fed_notes.user_id fed_pulls.user_id audit.actor_id`)

// hasColumns say whose something is. dropOwned takes care of those.
var hasColumns = strings.Fields(`repos.owner_id snippets.owner_id projects.owner_id apps.owner_id installations.owner_id packages.owner_id secrets.owner_id runners.owner_id
	rulesets.owner_id issue_types.owner_id issue_fields.owner_id`)

// Farewell says what goes with an account and what is in the way.
type Farewell struct {
	Repos, Packages, Snippets, Projects, Apps, Runners int64
	Stays                                              int64   // issues, pull requests and comments elsewhere
	Orgs                                               []*User // these would have no owner
	LastAdmin                                          bool    // nobody else runs the instance
}

// Farewell looks at what deleting an account would do.
func (a *Service) Farewell(ctx context.Context, u *User) (*Farewell, error) {
	f := &Farewell{}
	for _, x := range []struct {
		n *int64
		q string
	}{
		{&f.Repos, "SELECT COUNT(*) FROM repos WHERE owner_id=?"},
		{&f.Packages, "SELECT COUNT(*) FROM packages WHERE deleted_at=0 AND owner_id=?"},
		{&f.Snippets, "SELECT COUNT(*) FROM snippets WHERE owner_id=?"},
		{&f.Projects, "SELECT COUNT(*) FROM projects WHERE owner_id=?"},
		{&f.Apps, "SELECT COUNT(*) FROM apps WHERE owner_id=?"},
		{&f.Runners, "SELECT COUNT(*) FROM runners WHERE repo_id=0 AND owner_id=?"},
	} {
		n, err := a.DB.Int(ctx, x.q, u.ID)
		if err != nil {
			return nil, err
		}
		*x.n = n
	}
	for _, q := range []string{
		"SELECT COUNT(*) FROM issues WHERE author_id=? AND repo_id NOT IN (SELECT id FROM repos WHERE owner_id=?)",
		"SELECT COUNT(*) FROM discussions WHERE author_id=? AND repo_id NOT IN (SELECT id FROM repos WHERE owner_id=?)",
		"SELECT COUNT(*) FROM comments WHERE author_id=? AND pending=0 AND NOT (kind='snippet' AND subject_id IN (SELECT id FROM snippets WHERE owner_id=?)) AND repo_id NOT IN (SELECT id FROM repos WHERE owner_id=?)",
	} {
		args := []any{u.ID, u.ID, u.ID}
		n, err := a.DB.Int(ctx, q, args[:strings.Count(q, "?")]...)
		if err != nil {
			return nil, err
		}
		f.Stays += n
	}
	if u.IsOrg() {
		return f, nil
	}
	var err error
	if f.Orgs, err = db.Many[User](ctx, a.DB, `WHERE t.id IN (SELECT org_id FROM org_members m WHERE m.user_id=? AND m.role='admin' AND m.state='active'
		AND NOT EXISTS (SELECT 1 FROM org_members n WHERE n.org_id=m.org_id AND n.user_id<>m.user_id AND n.role='admin' AND n.state='active')) ORDER BY t.lower_login`, u.ID); err != nil {
		return nil, err
	}
	f.LastAdmin = u.Admin && !a.DB.Has(ctx, "SELECT 1 FROM users WHERE admin=1 AND status='active' AND kind='user' AND host='' AND id<>?", u.ID)
	return f, nil
}

// Stop is why an account can't go yet, or nil.
func (f *Farewell) Stop(u *User) error {
	if len(f.Orgs) > 0 {
		var l []string
		for _, o := range f.Orgs {
			l = append(l, o.Login)
		}
		it := "it"
		if len(l) > 1 {
			it = "them"
		}
		return Bad(422, "%s is the only owner of %s. Give %s another owner or delete %s first.", u.Login, strings.Join(l, ", "), it, it)
	}
	if f.LastAdmin {
		return Bad(422, "Nobody else runs this instance. Let somebody else run it before %s goes.", u.Login)
	}
	return nil
}

// DeleteUser removes a person with everything that is theirs. What they wrote
// in places of others stays, under the ghost. The caller has checked who asks.
//
// The account is locked first, so nothing is added while its things go, and so
// that asking again finishes a deletion that broke off.
func (a *Service) DeleteUser(ctx context.Context, u *User) error {
	if u.ID <= 0 || u.IsOrg() || u.Kind == KindBot && !u.Remote() {
		return Bad(422, "%s isn't somebody's account.", u.Login)
	}
	defer a.Lock(fmt.Sprintf("leave:%d", u.ID))()
	if !a.DB.Has(ctx, "SELECT 1 FROM users WHERE id=?", u.ID) {
		return ErrNotFound
	}
	f, err := a.Farewell(ctx, u)
	if err != nil {
		return err
	}
	if err := f.Stop(u); err != nil {
		return err
	}
	ctx = db.Detach(ctx) // it ends properly even when the one who asked hangs up
	locked := *u
	locked.Status = "suspended"
	if err := a.SaveUser(ctx, &locked, "status"); err != nil {
		return err
	}
	for _, t := range []string{"sessions", "tokens"} {
		if _, err := a.DB.Exec(ctx, "DELETE FROM "+t+" WHERE user_id=?", u.ID); err != nil {
			return err
		}
	}
	repos, err := db.Many[Repo](ctx, a.DB, "WHERE t.owner_id=?", u.ID)
	if err != nil {
		return err
	}
	for _, r := range repos {
		a.Owner(ctx, r)
		a.Emit(ctx, &Event{Name: "repository", Action: "deleted", Repo: r, Sender: a.actor(ctx)})
		if err := a.DeleteRepo(ctx, r); err != nil {
			return fmt.Errorf("%s: %w", r.Full(), err)
		}
	}
	return a.forget(ctx, u.ID, u)
}

// forget clears away an account whose repositories are gone. u is nil when
// even the account is, because somebody took it out of the database.
func (a *Service) forget(ctx context.Context, id int64, u *User) error {
	if err := a.dropOwned(ctx, id); err != nil {
		return err
	}
	if err := a.stopWaiting(ctx, id); err != nil {
		return err
	}
	return a.DB.Tx(ctx, func(ctx context.Context) error {
		if u != nil && !u.Remote() {
			if err := a.sayGoodbye(ctx, id); err != nil {
				return err
			}
		}
		do := func(q string, args ...any) error {
			if _, err := a.DB.Exec(ctx, q, args...); err != nil {
				return fmt.Errorf("%s: %w", q, err)
			}
			return nil
		}
		// What they hadn't sent yet was for nobody else's eyes.
		for _, q := range []string{
			"DELETE FROM comments WHERE author_id=? AND pending=1",
			"DELETE FROM threads WHERE issue_id IN (SELECT issue_id FROM reviews WHERE author_id=? AND state='PENDING') AND NOT EXISTS (SELECT 1 FROM comments WHERE thread_id=threads.id)",
			"DELETE FROM reviews WHERE author_id=? AND state='PENDING'",
			"DELETE FROM invites WHERE inviter_id=? AND used_by=0",
			"UPDATE imports SET secret='' WHERE user_id=?",
			"DELETE FROM redirects WHERE kind='user' AND target_id=?",
			"DELETE FROM fed_follows WHERE kind IN ('user','out','star') AND local_id=?",
		} {
			if err := do(q, id); err != nil {
				return err
			}
		}
		if err := do("DELETE FROM redirects WHERE kind='repo' AND name LIKE ?", fmt.Sprintf("%d/%%", id)); err != nil {
			return err
		}
		if err := do("DELETE FROM kv WHERE v=? AND (k LIKE 'reset:%' OR k LIKE 'person:%')", strconv.FormatInt(id, 10)); err != nil {
			return err
		}
		counts := []struct {
			find, count string
			of          []int64
		}{
			{"SELECT repo_id FROM stars WHERE user_id=?", "UPDATE repos SET stars=(SELECT COUNT(*) FROM stars WHERE repo_id=repos.id) WHERE id=?", nil},
			{"SELECT repo_id FROM watches WHERE user_id=?", "UPDATE repos SET watchers=(SELECT COUNT(*) FROM watches WHERE repo_id=repos.id AND mode<>'ignore') WHERE id=?", nil},
			{"SELECT subject_id FROM votes WHERE kind='discussion' AND user_id=?", "UPDATE discussions SET votes=(SELECT COUNT(*) FROM votes WHERE kind='discussion' AND subject_id=discussions.id) WHERE id=?", nil},
		}
		for i := range counts {
			l, err := db.Vals[int64](ctx, a.DB, counts[i].find, id)
			if err != nil {
				return err
			}
			counts[i].of = l
		}
		if u != nil {
			a.Audit(ctx, 0, 0, "user.delete", map[string]any{"login": u.Login})
			if err := do("UPDATE audit SET actor=? WHERE actor_id=?", u.Login, id); err != nil {
				return err
			}
		}
		for _, tc := range ownColumns {
			t, c, _ := strings.Cut(tc, ".")
			if err := do("DELETE FROM "+t+" WHERE "+c+"=?", id); err != nil {
				return err
			}
		}
		for _, tc := range didColumns {
			t, c, _ := strings.Cut(tc, ".")
			if err := do("UPDATE "+t+" SET "+c+"=? WHERE "+c+"=?", Gone, id); err != nil {
				return err
			}
		}
		for _, c := range counts {
			for _, x := range c.of {
				if err := do(c.count, x); err != nil {
					return err
				}
			}
		}
		if err := a.unlist(ctx, id, u); err != nil {
			return err
		}
		if err := do("DELETE FROM users WHERE id=?", id); err != nil {
			return err
		}
		db.After(ctx, func() {
			a.users.Delete(id)
			if u != nil && u.Avatar != "" {
				a.Blobs.Delete(db.Detach(ctx), u.Avatar)
			}
		})
		return nil
	})
}

// dropOwned removes what belongs to a person or an organisation, but for its
// repositories.
func (a *Service) dropOwned(ctx context.Context, id int64) error {
	snippets, err := db.Many[Snippet](ctx, a.DB, "WHERE t.owner_id=?", id)
	if err != nil {
		return err
	}
	for _, x := range snippets {
		if err := a.dropSnippet(ctx, x); err != nil {
			return err
		}
	}
	projects, err := db.Many[Project](ctx, a.DB, "WHERE t.owner_id=?", id)
	if err != nil {
		return err
	}
	for _, x := range projects {
		if err := a.dropProject(ctx, x); err != nil {
			return err
		}
	}
	apps, err := db.Many[App](ctx, a.DB, "WHERE t.owner_id=? AND t.builtin=0", id)
	if err != nil {
		return err
	}
	for _, x := range apps {
		if err := a.dropApp(ctx, x); err != nil {
			return err
		}
	}
	installs, err := db.Many[Installation](ctx, a.DB, "WHERE t.owner_id=?", id)
	if err != nil {
		return err
	}
	for _, x := range installs {
		if err := a.dropInstallation(ctx, x); err != nil {
			return err
		}
	}
	packages, err := db.Many[Package](ctx, a.DB, "WHERE t.owner_id=?", id)
	if err != nil {
		return err
	}
	for _, x := range packages {
		if err := a.purgePackage(ctx, x); err != nil {
			return err
		}
	}
	for _, q := range []string{
		"DELETE FROM secrets WHERE owner_id=? AND repo_id=0", "DELETE FROM runners WHERE owner_id=? AND repo_id=0", "DELETE FROM rulesets WHERE owner_id=? AND repo_id=0",
		"DELETE FROM issue_types WHERE owner_id=?", "DELETE FROM issue_fields WHERE owner_id=?", "DELETE FROM tokens WHERE owner_id=?",
	} {
		if _, err := a.DB.Exec(ctx, q, id); err != nil {
			return err
		}
	}
	return nil
}

// stopWaiting takes back what would still have happened in somebody's name.
func (a *Service) stopWaiting(ctx context.Context, id int64) error {
	queued, err := db.Many[QueueEntry](ctx, a.DB, "WHERE t.user_id=?", id)
	if err != nil {
		return err
	}
	for _, e := range queued {
		r, err := a.RepoByID(ctx, e.RepoID)
		if err != nil {
			continue
		}
		i, err := db.ByID[Issue](ctx, a.DB, e.IssueID)
		if err != nil {
			continue
		}
		p, err := a.PullOf(ctx, i)
		if err != nil {
			continue
		}
		unlock := a.Lock(fmt.Sprintf("merge:%d", r.ID))
		err = a.Dequeue(ctx, r, p, "user_deleted")
		unlock()
		if err != nil && StatusOf(err) != 404 {
			return err
		}
	}
	pulls, err := db.Many[Pull](ctx, a.DB, "WHERE t.auto_merge LIKE ?", fmt.Sprintf(`%%"by":%d,%%`, id))
	if err != nil {
		return err
	}
	for _, p := range pulls {
		if p.AutoMerge.V == nil || p.AutoMerge.V.By != id {
			continue
		}
		p.AutoMerge.V = nil
		if err := db.Save(ctx, a.DB, p, "auto_merge"); err != nil {
			return err
		}
		if i, err := db.ByID[Issue](ctx, a.DB, p.IssueID); err == nil {
			a.addEvent(ctx, i, a.actor(ctx), "auto_merge_disabled", "", nil)
		}
	}
	return nil
}

// unlist takes somebody off the lists that settings keep. The last reviewer of
// an environment stays on its list, as nobody would hold up its jobs otherwise.
func (a *Service) unlist(ctx context.Context, id int64, u *User) error {
	envs, err := db.Many[Environment](ctx, a.DB, "WHERE t.reviewers LIKE ?", fmt.Sprintf(`%%"id":%d}%%`, id))
	if err != nil {
		return err
	}
	for _, e := range envs {
		l := slices.DeleteFunc(slices.Clone(e.Reviewers.V), func(x EnvReviewer) bool { return x.Type == "User" && x.ID == id })
		if len(l) == 0 {
			l = []EnvReviewer{{Type: "User", ID: Gone}}
		}
		e.Reviewers.V = l
		if err := db.Save(ctx, a.DB, e, "reviewers"); err != nil {
			return err
		}
	}
	rules, err := db.Many[Ruleset](ctx, a.DB, "WHERE t.bypass LIKE ?", fmt.Sprintf(`%%"actor_id":%d,%%`, id))
	if err != nil {
		return err
	}
	if u != nil {
		// Rules name people by login, and somebody else may take the name.
		more, err := db.Many[Ruleset](ctx, a.DB, "WHERE LOWER(t.rules) LIKE ?", `%"`+u.Lower+`"%`)
		if err != nil {
			return err
		}
		for _, x := range more {
			if !slices.ContainsFunc(rules, func(y *Ruleset) bool { return y.ID == x.ID }) {
				rules = append(rules, x)
			}
		}
	}
	for _, x := range rules {
		x.Bypass.V = slices.DeleteFunc(x.Bypass.V, func(b Bypass) bool { return b.ActorType == "User" && b.ActorID == id })
		for _, y := range x.Rules.V {
			if l, ok := y.Params["users"].([]any); ok && u != nil {
				y.Params["users"] = slices.DeleteFunc(l, func(v any) bool { s, _ := v.(string); return lower(s) == u.Lower })
			}
		}
		if err := db.Save(ctx, a.DB, x, "bypass", "rules"); err != nil {
			return err
		}
	}
	return nil
}

// Goodbye is what federation needs to tell others that an account is gone.
type Goodbye struct {
	User    int64
	Inboxes []string
}

func (a *Service) sayGoodbye(ctx context.Context, id int64) error {
	if !a.Cfg.Components.Federation {
		return nil
	}
	// Those who follow, those whom they follow or gave a star, and those who
	// have something that they wrote.
	l, err := a.DB.Strs(ctx, "SELECT inbox FROM fed_follows WHERE kind IN ('user','out','star') AND local_id=? UNION SELECT inbox FROM fed_notes WHERE user_id=? UNION SELECT inbox FROM fed_pulls WHERE user_id=?", id, id, id)
	if err != nil || len(l) == 0 {
		return err
	}
	return a.Later(ctx, "fed-goodbye", "", Goodbye{id, l}, 0)
}

// leftOf counts, by table, what forget is about to remove, and what loses the
// number of the account but stays.
func (a *Service) leftOf(ctx context.Context, id int64) (gone, stays string, err error) {
	count := func(l []string) (string, error) {
		n := map[string]int64{}
		for _, tc := range l {
			t, c, _ := strings.Cut(tc, ".")
			x, err := a.DB.Int(ctx, "SELECT COUNT(*) FROM "+t+" WHERE "+c+"=?", id)
			if err != nil {
				return "", err
			}
			if x > 0 && t != "repos" {
				n[t] += x
			}
		}
		var out []string
		for _, t := range slices.Sorted(maps.Keys(n)) {
			out = append(out, fmt.Sprintf("%d in %s", n[t], t))
		}
		return cmp.Or(strings.Join(out, ", "), "nothing"), nil
	}
	if gone, err = count(slices.Concat(ownColumns, hasColumns)); err == nil {
		stays, err = count(didColumns)
	}
	return gone, stays, err
}

// strays finds what older versions left of deleted accounts, and what is left
// of those that somebody took out of the database by hand. It runs once.
// Repositories stay: an administrator sees them in the list of repositories.
func (a *Service) strays(ctx context.Context, _ *Task) error {
	ids := map[int64]bool{}
	for _, tc := range slices.Concat(ownColumns, didColumns, hasColumns) {
		t, c, _ := strings.Cut(tc, ".")
		l, err := db.Vals[int64](ctx, a.DB, "SELECT DISTINCT x."+c+" FROM "+t+" x WHERE x."+c+">0 AND NOT EXISTS (SELECT 1 FROM users u WHERE u.id=x."+c+")")
		if err != nil {
			return err
		}
		for _, id := range l {
			ids[id] = true
		}
	}
	for _, id := range slices.Sorted(maps.Keys(ids)) {
		gone, stays, err := a.leftOf(ctx, id)
		if err != nil {
			return err
		}
		if err := a.forget(ctx, id, nil); err != nil {
			return err
		}
		a.Log.Info("cleared away what was left of a deleted account", "id", id, "removed", gone, "kept under the name ghost", stays)
		if l, _ := a.DB.Strs(ctx, "SELECT name FROM repos WHERE owner_id=?", id); len(l) > 0 {
			a.Log.Warn("repositories without an owner; see Admin, Repositories", "names", strings.Join(l, ", "))
		}
	}
	return a.Set(ctx, "strays", "done", 0)
}
