package main

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/spf13/cobra"
)

// Fields of repositories for --json.
var repoFields = func() map[string]string {
	m := map[string]string{
		"assignableUsers": "assignableUsers(first:100){nodes{id,login,name}}", "codeOfConduct": "codeOfConduct{key,name,url}", "contactLinks": "contactLinks{about,name,url}", "defaultBranchRef": "defaultBranchRef{name}",
		"fundingLinks": "fundingLinks{platform,url}", "issueTemplates": "issueTemplates{name,title,body,about}", "issues": "issues(states:OPEN){totalCount}", "labels": "labels(first:100){nodes{id,color,name,description}}",
		"languages": "languages(first:100){edges{size,node{name}}}", "latestRelease": "latestRelease{name,tagName,url,publishedAt}", "licenseInfo": "licenseInfo{key,name,nickname}", "mentionableUsers": "mentionableUsers(first:100){nodes{id,login,name}}",
		"milestones": "milestones(first:100,states:OPEN){nodes{number,title,description,dueOn}}", "owner": "owner{id,login}", "parent": "parent{id,name,owner{id,login}}", "primaryLanguage": "primaryLanguage{name}",
		"projectsV2": "projectsV2(first:100){nodes{id,title,number,resourcePath,closed,url}}", "pullRequestTemplates": "pullRequestTemplates{body,filename}", "pullRequests": "pullRequests(states:OPEN){totalCount}",
		"repositoryTopics": "repositoryTopics(first:100){nodes{topic{name}}}", "templateRepository": "templateRepository{id,name,owner{id,login}}", "watchers": "watchers{totalCount}",
	}
	for _, k := range strings.Fields("archivedAt createdAt deleteBranchOnMerge description diskUsage forkCount hasDiscussionsEnabled hasIssuesEnabled hasProjectsEnabled hasWikiEnabled homepageUrl id isArchived isBlankIssuesEnabled isEmpty isFork isInOrganization isMirror isPrivate isSecurityPolicyEnabled isTemplate isUserConfigurationRepository mergeCommitAllowed mirrorUrl name nameWithOwner openGraphImageUrl pushedAt rebaseMergeAllowed securityPolicyUrl squashMergeAllowed sshUrl stargazerCount updatedAt url usesCustomOpenGraphImage viewerCanAdminister viewerDefaultCommitEmail viewerDefaultMergeMethod viewerHasStarred viewerPermission viewerPossibleCommitEmails viewerSubscription visibility") {
		m[k] = ""
	}
	return m
}()

func shapeRepo(m M) M {
	shape(m)
	if l, ok := m["repositoryTopics"].([]any); ok {
		for i, x := range l {
			l[i] = M{"name": str(x, "topic", "name")}
		}
	}
	if x, ok := m["languages"].(map[string]any); ok {
		m["languages"] = x["edges"]
	}
	return m
}

// named reads a repository from an argument, or uses the one here.
func (a *app) named(args []string) (string, error) {
	if len(args) == 0 {
		return a.base()
	}
	s := args[0]
	if !strings.Contains(s, "/") {
		me, err := a.me()
		if err != nil {
			return "", err
		}
		s = me + "/" + s
	}
	if n, err := repoName(s); err == nil && (strings.Contains(s, "://") || strings.Count(s, "/") == 2) {
		a.repo, a.at = s, nil
		return n, nil
	}
	return repoName(s)
}

func (a *app) repos() *cobra.Command {
	return group("repo <command>", "Work with repositories", a.repoCreate(), a.repoList(), a.repoView(), a.repoClone(), a.repoFork(), a.repoSync(), a.repoEdit(), a.repoRename(), a.repoArchive(true), a.repoArchive(false),
		a.repoDelete(), a.repoDefault(), a.repoKeys(), a.repoAutolinks(), a.repoLicenses(), a.repoIgnores(), a.repoImport(), a.repoConvert())
}

func (a *app) cloneURL(s *site, repo string) string {
	if s.proto == "ssh" {
		var m M
		if a.get("repos/"+repo, &m) == nil && str(m, "ssh_url") != "" {
			return str(m, "ssh_url")
		}
	}
	return s.url + "/" + repo + ".git"
}

func (a *app) repoCreate() *cobra.Command {
	var pub, priv, inner, readme, clone, push, noIssues, noWiki, all bool
	var desc, home, license, ignore, tpl, source, remote, team, format string
	return alias(cmd("create [<name>]", "Make a repository", func(c *cobra.Command, args []string) error {
		if b2i(pub)+b2i(priv)+b2i(inner) != 1 {
			if !a.ask {
				return bad("use one of --public, --internal and --private")
			}
			v, err := a.question("Who can see it? [public/internal/private]", "private")
			if err != nil {
				return err
			}
			pub, inner, priv = strings.HasPrefix(v, "pu"), strings.HasPrefix(v, "i"), strings.HasPrefix(v, "pr")
		}
		name := first(args)
		if name == "" && source != "" {
			p, err := filepath.Abs(source)
			if err != nil {
				return err
			}
			name = filepath.Base(p)
		}
		if name == "" {
			var err error
			if name, err = a.question("What is it called?", ""); err != nil {
				return err
			}
			if name == "" {
				return bad("name the repository")
			}
		}
		owner, n, ok := strings.Cut(name, "/")
		if !ok {
			owner, n = "", name
		}
		me, err := a.me()
		if err != nil {
			return err
		}
		if owner == "" {
			owner = me
		}
		vis := map[bool]string{true: "public"}[pub] + map[bool]string{true: "private"}[priv] + map[bool]string{true: "internal"}[inner]
		in := M{"name": n, "description": desc, "homepage": home, "private": !pub, "visibility": vis, "has_issues": !noIssues, "has_wiki": !noWiki, "auto_init": readme}
		if license != "" {
			in["license_template"] = license
		}
		if ignore != "" {
			in["gitignore_template"] = ignore
		}
		if format != "" {
			in["object_format"] = format
		}
		p := "user/repos"
		if !strings.EqualFold(owner, me) {
			p = "orgs/" + owner + "/repos"
		}
		if team != "" {
			var t M
			if err := a.get("orgs/"+owner+"/teams/"+team, &t); err != nil {
				return err
			}
			in["team_id"] = t["id"]
		}
		if tpl != "" {
			t, err := a.named([]string{tpl})
			if err != nil {
				return err
			}
			p, in = "repos/"+t+"/generate", M{"owner": owner, "name": n, "description": desc, "private": !pub, "include_all_branches": all}
		}
		var m M
		if err := a.do("POST", p, in, &m); err != nil {
			return err
		}
		fmt.Fprintln(a.out, str(m, "html_url"))
		s, _ := a.site()
		u := a.cloneURL(s, str(m, "full_name"))
		if source != "" {
			remote = or(remote, "origin")
			if _, err := git("-C", source, "rev-parse", "--git-dir"); err != nil {
				return fmt.Errorf("%s isn't a git repository; run git init there first", source)
			}
			if err := a.gitRun("-C", source, "remote", "add", remote, u); err != nil {
				return err
			}
			a.note("Added the remote %s", u)
			if push {
				return a.gitRun("-C", source, "push", "--set-upstream", remote, "HEAD")
			}
		} else if clone {
			return a.gitRun("clone", u)
		}
		return nil
	}, func(c *cobra.Command) {
		f := c.Flags()
		f.BoolVar(&pub, "public", false, "everybody can see it")
		f.BoolVar(&priv, "private", false, "only those you let in")
		f.BoolVar(&inner, "internal", false, "everybody with an account")
		f.StringVarP(&desc, "description", "d", "", "what it is")
		f.StringVar(&home, "homepage", "", "`address` of its website")
		f.BoolVar(&readme, "add-readme", false, "start with a README")
		f.StringVarP(&license, "license", "l", "", "start with this `license`")
		f.StringVarP(&ignore, "gitignore", "g", "", "start with a .gitignore for this `language`")
		f.StringVarP(&tpl, "template", "p", "", "start with the files of this `repository`")
		f.BoolVar(&all, "include-all-branches", false, "with --template, all of its branches")
		f.StringVarP(&team, "team", "t", "", "give this `team` access")
		f.StringVarP(&source, "source", "s", "", "use the repository in this `directory`")
		f.StringVarP(&remote, "remote", "r", "", "with --source, `name` of the remote")
		f.BoolVar(&push, "push", false, "with --source, push what is there")
		f.BoolVarP(&clone, "clone", "c", false, "clone it here")
		f.BoolVar(&noIssues, "disable-issues", false, "without issues")
		f.BoolVar(&noWiki, "disable-wiki", false, "without a wiki")
		f.StringVar(&format, "object-format", "", "name objects with sha1 or sha256")
	}), "new")
}

func (a *app) repoList() *cobra.Command {
	var o output
	var limit int
	var arch, noArch, fork, source bool
	var lang, vis string
	var topics []string
	return alias(cmd("list [<owner>]", "List the repositories of somebody", func(_ *cobra.Command, args []string) error {
		want, err := o.want()
		if err != nil {
			return err
		}
		owner := first(args)
		if owner == "" {
			if owner, err = a.me(); err != nil {
				return err
			}
		}
		sel := want
		if want == nil {
			sel = []string{"nameWithOwner", "description", "visibility", "isFork", "isArchived", "pushedAt", "createdAt"}
		}
		q := "user:" + owner
		if source {
			q += " fork:false"
		} else if fork {
			q += " fork:only"
		} else {
			q += " fork:true"
		}
		if arch {
			q += " archived:true"
		} else if noArch {
			q += " archived:false"
		}
		q += qualify("language", lang) + qualify("is", vis)
		for _, t := range topics {
			q += qualify("topic", t)
		}
		out := []M{}
		after := any(nil)
		for len(out) < limit {
			var r struct {
				Search struct {
					Nodes    []M
					PageInfo struct {
						HasNextPage bool
						EndCursor   string
					}
				}
			}
			if err := a.graphql("query($q:String!,$n:Int!,$a:String){search(type:REPOSITORY,query:$q,first:$n,after:$a){nodes{...on Repository"+ask(repoFields, sel)+"},pageInfo{hasNextPage,endCursor}}}", M{"q": q + " sort:updated", "n": min(100, limit-len(out)), "a": after}, &r); err != nil {
				return err
			}
			for _, m := range r.Search.Nodes {
				out = append(out, shapeRepo(m))
			}
			if !r.Search.PageInfo.HasNextPage {
				break
			}
			after = r.Search.PageInfo.EndCursor
		}
		if want != nil {
			for i := range out {
				out[i] = pick(out[i], want)
			}
			return o.print(a, out)
		}
		if len(out) == 0 {
			return a.nothing("%s has no repositories that match", owner)
		}
		t := a.table("name", "description", "info", "updated")
		for _, m := range out {
			info := []string{strings.ToLower(str(m, "visibility"))}
			if yes(m, "isFork") {
				info = append(info, "fork")
			}
			if yes(m, "isArchived") {
				info = append(info, "archived")
			}
			t.row(paintCell("1", str(m, "nameWithOwner")), str(m, "description"), strings.Join(info, ", "), a.time(M{"t": or(str(m, "pushedAt"), str(m, "createdAt"))}, "t"))
		}
		t.print()
		return nil
	}, o.flags(names(repoFields)...), func(c *cobra.Command) {
		f := c.Flags()
		f.IntVarP(&limit, "limit", "L", 30, "how many at most")
		f.StringVarP(&lang, "language", "l", "", "mostly in this `language`")
		f.StringSliceVar(&topics, "topic", nil, "about this `topic`")
		f.StringVar(&vis, "visibility", "", "public, internal or private")
		f.BoolVar(&arch, "archived", false, "only archived ones")
		f.BoolVar(&noArch, "no-archived", false, "leave out archived ones")
		f.BoolVar(&fork, "fork", false, "only forks")
		f.BoolVar(&source, "source", false, "leave out forks")
	}), "ls")
}

func (a *app) repoView() *cobra.Command {
	var o output
	var web bool
	var branch string
	return cmd("view [<repository>]", "Show a repository", func(_ *cobra.Command, args []string) error {
		want, err := o.want()
		if err != nil {
			return err
		}
		repo, err := a.named(args)
		if err != nil {
			return err
		}
		if web {
			s, _ := a.site()
			u := s.url + "/" + repo
			if branch != "" {
				u += "/tree/" + escPath(branch)
			}
			return a.open(u)
		}
		if want != nil {
			ow, n, _ := strings.Cut(repo, "/")
			var v struct{ Repository M }
			if err := a.graphql("query($o:String!,$n:String!){repository(owner:$o,name:$n)"+ask(repoFields, want)+"}", M{"o": ow, "n": n}, &v); err != nil {
				return err
			}
			return o.print(a, pick(shapeRepo(v.Repository), want))
		}
		var m M
		if err := a.get("repos/"+repo, &m); err != nil {
			return err
		}
		q := ""
		if branch != "" {
			q = "?ref=" + url.QueryEscape(branch)
		}
		var r M
		body := ""
		if err := a.get("repos/"+repo+"/readme"+q, &r); err == nil {
			body = unbase64(str(r, "content"))
		} else if !notFound(err) {
			return err
		}
		a.page()
		if !a.tty {
			fmt.Fprintf(a.out, "name:\t%s\ndescription:\t%s\n--\n%s\n", str(m, "full_name"), str(m, "description"), strings.TrimRight(body, "\n"))
			return nil
		}
		fmt.Fprintln(a.out, a.bold(str(m, "full_name")))
		if d := str(m, "description"); d != "" {
			fmt.Fprintln(a.out, d)
		}
		if body == "" {
			body = "It has no README."
		}
		a.prose(body)
		fmt.Fprintln(a.out, a.dim("On the web: "+str(m, "html_url")))
		return nil
	}, o.flags(names(repoFields)...), func(c *cobra.Command) {
		c.Flags().BoolVarP(&web, "web", "w", false, "show it in a browser")
		c.Flags().StringVarP(&branch, "branch", "b", "", "the README of this `branch`")
	})
}

// afterDash splits what follows "--" off, for git.
func afterDash(c *cobra.Command, args []string) ([]string, []string) {
	if d := c.ArgsLenAtDash(); d >= 0 {
		return args[:d], args[d:]
	}
	return args, nil
}

func (a *app) repoClone() *cobra.Command {
	var up string
	var noUp bool
	return cmd("clone <repository> [<directory>]", "Clone a repository", func(c *cobra.Command, args []string) error {
		args, more := afterDash(c, args)
		var repo, wiki string
		u := args[0]
		if strings.HasSuffix(u, ".wiki") {
			u, wiki = strings.TrimSuffix(u, ".wiki"), ".wiki"
		}
		repo, err := a.named([]string{u})
		if err != nil {
			return err
		}
		var m M
		if err := a.get("repos/"+repo, &m); err != nil {
			return err
		}
		s, _ := a.site()
		src := a.cloneURL(s, str(m, "full_name"))
		if wiki != "" {
			src = strings.TrimSuffix(src, ".git") + ".wiki.git"
		}
		dir := path.Base(str(m, "full_name")) + wiki
		l := append([]string{"clone"}, more...)
		l = append(l, src)
		if len(args) > 1 {
			dir = args[1]
			l = append(l, dir)
		}
		if err := a.gitRun(l...); err != nil {
			return quiet(1)
		}
		if yes(m, "fork") && !noUp && wiki == "" {
			p, _ := m["parent"].(map[string]any)
			n := strings.ReplaceAll(up, "@owner", str(p, "owner", "login"))
			if err := a.gitRun("-C", dir, "remote", "add", "-f", "-t", str(p, "default_branch"), n, a.cloneURL(s, str(p, "full_name"))); err != nil {
				return err
			}
			_, err := git("-C", dir, "config", "remote."+n+".merg-resolved", "base")
			return err
		}
		return nil
	}, func(c *cobra.Command) {
		c.Flags().StringVarP(&up, "upstream-remote-name", "u", "upstream", "for a fork, `name` of the remote of the original")
		c.Flags().BoolVar(&noUp, "no-upstream", false, "for a fork, don't add a remote for the original")
	})
}

func (a *app) repoFork() *cobra.Command {
	var clone, remote, one bool
	var name, org, rname string
	return cmd("fork [<repository>]", "Make a copy of a repository to work on", func(c *cobra.Command, args []string) error {
		args, more := afterDash(c, args)
		here := len(args) == 0
		repo, err := a.named(args)
		if err != nil {
			return err
		}
		in := M{"default_branch_only": one}
		if name != "" {
			in["name"] = name
		}
		if org != "" {
			in["organization"] = org
		}
		var m M
		if err := a.do("POST", "repos/"+repo+"/forks", in, &m); err != nil {
			return err
		}
		if a.tty {
			a.note("Made the fork %s", str(m, "full_name"))
		} else {
			fmt.Fprintln(a.out, str(m, "html_url"))
		}
		s, _ := a.site()
		u := a.cloneURL(s, str(m, "full_name"))
		ch := c.Flags().Changed
		if here {
			if !ch("remote") && a.ask {
				y, _ := a.question("Add a remote for the fork? [Y/n]", "y")
				remote = strings.HasPrefix(strings.ToLower(y), "y")
			}
			if !remote {
				return nil
			}
			for _, r := range remotes() {
				if r.name == rname {
					if rname != "origin" {
						return fmt.Errorf("there is a remote %s already", rname)
					}
					if err := a.gitRun("remote", "rename", "origin", "upstream"); err != nil {
						return err
					}
					git("config", "remote.upstream.merg-resolved", "base")
				}
			}
			return a.gitRun("remote", "add", "-f", rname, u)
		}
		if !ch("clone") && a.ask {
			y, _ := a.question("Clone it? [Y/n]", "y")
			clone = strings.HasPrefix(strings.ToLower(y), "y")
		}
		if !clone {
			return nil
		}
		if err := a.gitRun(append(append([]string{"clone"}, more...), u)...); err != nil {
			return err
		}
		dir := path.Base(str(m, "full_name"))
		if err := a.gitRun("-C", dir, "remote", "add", "-f", "upstream", a.cloneURL(s, repo)); err != nil {
			return err
		}
		_, err = git("-C", dir, "config", "remote.upstream.merg-resolved", "base")
		return err
	}, func(c *cobra.Command) {
		f := c.Flags()
		f.BoolVar(&clone, "clone", false, "clone the fork")
		f.BoolVar(&remote, "remote", false, "add a remote for the fork")
		f.StringVar(&rname, "remote-name", "origin", "`name` of that remote")
		f.StringVar(&name, "fork-name", "", "another `name` for the fork")
		f.StringVar(&org, "org", "", "make it in this `organization`")
		f.BoolVar(&one, "default-branch-only", false, "only the default branch")
	})
}

func (a *app) repoSync() *cobra.Command {
	var branch, source string
	var force bool
	return cmd("sync [<destination-repository>]", "Bring a fork, or the branch here, up to date", func(_ *cobra.Command, args []string) error {
		if len(args) == 0 {
			repo := source
			var err error
			if repo == "" {
				repo, err = a.base()
			} else {
				repo, err = repoName(repo)
			}
			if err != nil {
				return err
			}
			if branch == "" {
				var m M
				if err := a.get("repos/"+repo, &m); err != nil {
					return err
				}
				branch = str(m, "default_branch")
			}
			rem := ""
			for _, r := range remotes() {
				if strings.EqualFold(r.path, repo) {
					rem = r.name
					break
				}
			}
			if rem == "" {
				return fmt.Errorf("no remote here leads to %s", repo)
			}
			if err := a.gitRun("fetch", rem, "refs/heads/"+branch); err != nil {
				return err
			}
			if cur, _ := currentBranch(); cur == branch {
				if force {
					err = a.gitRun("reset", "--keep", "FETCH_HEAD")
				} else {
					err = a.gitRun("merge", "--ff-only", "--quiet", "FETCH_HEAD")
				}
			} else {
				if _, e := git("merge-base", "--is-ancestor", branch, "FETCH_HEAD"); e != nil && !force {
					return fmt.Errorf("%s has commits of its own; use --force to throw them away", branch)
				}
				err = a.gitRun("update-ref", "refs/heads/"+branch, "FETCH_HEAD")
			}
			if err == nil {
				a.note("%s is as new as in %s", branch, repo)
			}
			return err
		}
		repo, err := a.named(args)
		if err != nil {
			return err
		}
		if branch == "" {
			var m M
			if err := a.get("repos/"+repo, &m); err != nil {
				return err
			}
			branch = str(m, "default_branch")
		}
		in := M{"branch": branch}
		if force {
			in["force"] = true
		}
		var m M
		if err := a.do("POST", "repos/"+repo+"/merge-upstream", in, &m); err != nil {
			return err
		}
		a.note("%s", or(str(m, "message"), "It is up to date"))
		return nil
	}, func(c *cobra.Command) {
		c.Flags().StringVarP(&branch, "branch", "b", "", "this `branch` instead of the default one")
		c.Flags().StringVarP(&source, "source", "s", "", "from this `repository`")
		c.Flags().BoolVar(&force, "force", false, "throw away commits that only the copy has")
	})
}

func (a *app) repoEdit() *cobra.Command {
	flags := map[string]string{"allow-forking": "allow_forking", "allow-update-branch": "allow_update_branch", "delete-branch-on-merge": "delete_branch_on_merge", "enable-auto-merge": "allow_auto_merge", "enable-discussions": "has_discussions", "enable-issues": "has_issues", "enable-merge-commit": "allow_merge_commit", "enable-projects": "has_projects", "enable-rebase-merge": "allow_rebase_merge", "enable-squash-merge": "allow_squash_merge", "enable-wiki": "has_wiki", "template": "is_template"}
	vals := map[string]*bool{}
	var desc, home, branch, vis, squash string
	var add, remove []string
	var sure, scan, protect bool
	return cmd("edit [<repository>]", "Change the settings of a repository", func(c *cobra.Command, args []string) error {
		repo, err := a.named(args)
		if err != nil {
			return err
		}
		f := c.Flags()
		in := M{}
		for k, v := range map[string]string{"description": desc, "homepage": home, "default-branch": branch, "visibility": vis} {
			if f.Changed(k) {
				in[strings.ReplaceAll(k, "-", "_")] = v
			}
		}
		if vis != "" && !sure {
			if err := a.sure(false, "--accept-visibility-change-consequences", "Make %s %s? Stars and watchers may be lost.", repo, vis); err != nil {
				return err
			}
		}
		for k, v := range vals {
			if f.Changed(k) {
				in[flags[k]] = *v
			}
		}
		if squash != "" {
			x, ok := map[string][2]string{"default": {"COMMIT_OR_PR_TITLE", "COMMIT_MESSAGES"}, "pr-title": {"PR_TITLE", "BLANK"}, "pr-title-commits": {"PR_TITLE", "COMMIT_MESSAGES"}, "pr-title-description": {"PR_TITLE", "PR_BODY"}}[squash]
			if !ok {
				return bad("--squash-merge-commit-message is default, pr-title, pr-title-commits or pr-title-description")
			}
			in["squash_merge_commit_title"], in["squash_merge_commit_message"] = x[0], x[1]
		}
		s := M{}
		for k, v := range map[string]bool{"enable-secret-scanning": scan, "enable-secret-scanning-push-protection": protect} {
			if f.Changed(k) {
				s[strings.ReplaceAll(strings.TrimPrefix(k, "enable-"), "-", "_")] = M{"status": map[bool]string{true: "enabled", false: "disabled"}[v]}
			}
		}
		if len(s) > 0 {
			in["security_and_analysis"] = s
		}
		if len(in)+len(add)+len(remove) == 0 {
			return bad("say what to change with a flag")
		}
		if len(in) > 0 {
			if err := a.do("PATCH", "repos/"+repo, in, nil); err != nil {
				return err
			}
		}
		if len(add)+len(remove) > 0 {
			var m struct{ Names []string }
			if err := a.get("repos/"+repo+"/topics", &m); err != nil {
				return err
			}
			l := slices.DeleteFunc(append(m.Names, add...), func(s string) bool { return slices.Contains(remove, s) })
			slices.Sort(l)
			if err := a.do("PUT", "repos/"+repo+"/topics", M{"names": slices.Compact(l)}, nil); err != nil {
				return err
			}
		}
		a.note("Changed %s", repo)
		return nil
	}, func(c *cobra.Command) {
		f := c.Flags()
		f.StringVarP(&desc, "description", "d", "", "what it is")
		f.StringVar(&home, "homepage", "", "`address` of its website")
		f.StringVar(&branch, "default-branch", "", "the `branch` that people see first")
		f.StringVar(&vis, "visibility", "", "public, internal or private")
		f.BoolVar(&sure, "accept-visibility-change-consequences", false, "don't ask about --visibility")
		f.StringSliceVar(&add, "add-topic", nil, "add a `topic`")
		f.StringSliceVar(&remove, "remove-topic", nil, "remove a `topic`")
		f.StringVar(&squash, "squash-merge-commit-message", "", "default, pr-title, pr-title-commits or pr-title-description")
		f.BoolVar(&scan, "enable-secret-scanning", false, "look for leaked credentials")
		f.BoolVar(&protect, "enable-secret-scanning-push-protection", false, "stop pushes with credentials")
		for _, k := range sorted(flags) {
			vals[k] = f.Bool(k, false, strings.ReplaceAll(strings.TrimPrefix(k, "enable-"), "-", " "))
		}
	})
}

func (a *app) repoRename() *cobra.Command {
	var yes bool
	return cmd("rename [<new-name>]", "Give a repository another name", func(_ *cobra.Command, args []string) error {
		repo, err := a.base()
		if err != nil {
			return err
		}
		n := first(args)
		if n == "" {
			if n, err = a.question("The new name:", ""); err != nil || n == "" {
				return bad("name it")
			}
		}
		if err := a.sure(yes || a.repo != "" && !a.ask, "--yes", "Rename %s to %s?", repo, n); err != nil {
			return err
		}
		var m M
		if err := a.do("PATCH", "repos/"+repo, M{"name": n}, &m); err != nil {
			return err
		}
		a.note("It is %s now", str(m, "full_name"))
		if a.repo == "" {
			s, _ := a.site()
			for _, r := range remotes() {
				if r.path == repo {
					_, err := git("remote", "set-url", r.name, a.cloneURL(s, str(m, "full_name")))
					return err
				}
			}
		}
		return nil
	}, func(c *cobra.Command) {
		c.Flags().BoolVarP(&yes, "yes", "y", false, "don't ask")
		c.Flags().StringVarP(&a.repo, "repo", "R", "", "another repository, as `[HOST/]OWNER/REPO`")
	})
}

func (a *app) repoArchive(on bool) *cobra.Command {
	var yes bool
	name := map[bool]string{true: "archive", false: "unarchive"}[on]
	return cmd(name+" [<repository>]", map[bool]string{true: "Keep a repository from changing", false: "Let a repository change again"}[on], func(_ *cobra.Command, args []string) error {
		repo, err := a.named(args)
		if err != nil {
			return err
		}
		if err := a.sure(yes, "--yes", "%s %s?", sentence(name), repo); err != nil {
			return err
		}
		if err := a.do("PATCH", "repos/"+repo, M{"archived": on}, nil); err != nil {
			return err
		}
		a.note("%sd %s", sentence(name), repo)
		return nil
	}, func(c *cobra.Command) { c.Flags().BoolVarP(&yes, "yes", "y", false, "don't ask") })
}

func (a *app) repoDelete() *cobra.Command {
	var yes bool
	return cmd("delete [<repository>]", "Delete a repository", func(_ *cobra.Command, args []string) error {
		repo, err := a.named(args)
		if err != nil {
			return err
		}
		if !yes {
			if !a.ask {
				return bad("say --yes to confirm when nobody can be asked")
			}
			s, err := a.question("Type "+repo+" to delete it for good:", "")
			if err != nil {
				return err
			}
			if s != repo {
				return errors.New("that isn't its name, so nothing was deleted")
			}
		}
		if err := a.do("DELETE", "repos/"+repo, nil, nil); err != nil {
			return err
		}
		a.note("Deleted %s", repo)
		return nil
	}, func(c *cobra.Command) { c.Flags().BoolVar(&yes, "yes", false, "don't ask") })
}

func (a *app) repoDefault() *cobra.Command {
	var view, unset bool
	return cmd("set-default [<repository>]", "Say which repository commands here are about", func(_ *cobra.Command, args []string) error {
		l := remotes()
		if len(l) == 0 {
			return errors.New("there is no git repository with remotes here")
		}
		if view {
			r, err := a.base()
			if err == nil {
				fmt.Fprintln(a.out, r)
			}
			return err
		}
		for _, r := range l {
			git("config", "--unset", "remote."+r.name+".merg-resolved")
		}
		if unset {
			return nil
		}
		if len(args) == 0 {
			return bad("name a repository")
		}
		repo, err := repoName(args[0])
		if err != nil {
			return err
		}
		for _, r := range l {
			if strings.EqualFold(r.path, repo) {
				_, err := git("config", "remote."+r.name+".merg-resolved", "base")
				a.note("Commands here are about %s", repo)
				return err
			}
		}
		_, err = git("config", "remote."+l[0].name+".merg-resolved", repo)
		return err
	}, func(c *cobra.Command) {
		c.Flags().BoolVarP(&view, "view", "v", false, "show it")
		c.Flags().BoolVarP(&unset, "unset", "u", false, "forget it")
	})
}

func (a *app) repoFlag(c *cobra.Command) *cobra.Command {
	c.PersistentFlags().StringVarP(&a.repo, "repo", "R", "", "another repository, as `[HOST/]OWNER/REPO`")
	return c
}

func (a *app) repoKeys() *cobra.Command {
	var o output
	var write bool
	var title string
	return a.repoFlag(group("deploy-key <command>", "SSH keys that open one repository",
		alias(cmd("list", "List them", func(*cobra.Command, []string) error {
			return a.show(&o, "", "keys", map[string]string{"createdAt": "created_at", "id": "id", "key": "key", "readOnly": "read_only", "title": "title"}, 1000, []string{"id", "title", "type", "key", "created"}, func(m M) []any {
				return []any{str(m, "id"), str(m, "title"), map[bool]string{true: "read-only", false: "read-write"}[yes(m, "read_only")], str(m, "key"), a.time(m, "created_at")}
			})
		}, o.flags("createdAt", "id", "key", "readOnly", "title")), "ls"),
		cmd("add <key-file>", "Add a key", func(_ *cobra.Command, args []string) error {
			repo, err := a.base()
			if err != nil {
				return err
			}
			k, err := a.file(args[0])
			if err != nil {
				return err
			}
			if err := a.do("POST", "repos/"+repo+"/keys", M{"title": title, "key": strings.TrimSpace(k), "read_only": !write}, nil); err != nil {
				return err
			}
			a.note("Added the key to %s", repo)
			return nil
		}, func(c *cobra.Command) {
			c.Flags().StringVarP(&title, "title", "t", "", "`name` of the key")
			c.Flags().BoolVarP(&write, "allow-write", "w", false, "it may push too")
		}),
		cmd("delete <key-id>", "Remove a key", func(_ *cobra.Command, args []string) error {
			repo, err := a.base()
			if err != nil {
				return err
			}
			if err := a.do("DELETE", "repos/"+repo+"/keys/"+esc(args[0]), nil, nil); err != nil {
				return err
			}
			a.note("Removed the key from %s", repo)
			return nil
		})))
}

// show lists things of a repository, or at a path, as a table or as JSON.
// The map says where each field of --json comes from.
func (a *app) show(o *output, path, sub string, fields map[string]string, limit int, head []string, row func(M) []any) error {
	want, err := o.want()
	if err != nil {
		return err
	}
	if path == "" {
		repo, err := a.base()
		if err != nil {
			return err
		}
		path = "repos/" + repo + "/" + sub
	}
	p, key, _ := strings.Cut(path, "#")
	l, err := a.list(p, key, limit)
	if err != nil {
		return err
	}
	if want != nil {
		out := []M{}
		for _, m := range l {
			x := M{}
			for _, f := range want {
				x[f] = at(m, strings.Split(fields[f], ".")...)
			}
			out = append(out, x)
		}
		return o.print(a, out)
	}
	if len(l) == 0 {
		return a.nothing("There is nothing to show")
	}
	t := a.table(head...)
	for _, m := range l {
		t.row(row(m)...)
	}
	t.print()
	return nil
}

func (a *app) repoAutolinks() *cobra.Command {
	var o, ov output
	var numeric, web, yes bool
	f := map[string]string{"id": "id", "isAlphanumeric": "is_alphanumeric", "keyPrefix": "key_prefix", "urlTemplate": "url_template"}
	row := func(m M) []any {
		return []any{str(m, "id"), str(m, "key_prefix"), str(m, "url_template"), str(m, "is_alphanumeric")}
	}
	return a.repoFlag(group("autolink <command>", "Links to other tools",
		alias(cmd("list", "List them", func(*cobra.Command, []string) error {
			if web {
				return a.webPage("/settings/autolinks")
			}
			return a.show(&o, "", "autolinks", f, 1000, []string{"id", "key prefix", "url template", "alphanumeric"}, row)
		}, o.flags(names(f)...), func(c *cobra.Command) {
			c.Flags().BoolVarP(&web, "web", "w", false, "show them in a browser")
		}), "ls"),
		alias(cmd("create <keyPrefix> <urlTemplate>", "Make one", func(_ *cobra.Command, args []string) error {
			repo, err := a.base()
			if err != nil {
				return err
			}
			var m M
			if err := a.do("POST", "repos/"+repo+"/autolinks", M{"key_prefix": args[0], "url_template": args[1], "is_alphanumeric": !numeric}, &m); err != nil {
				return err
			}
			a.note("Made the autolink %s", str(m, "id"))
			return nil
		}, func(c *cobra.Command) { c.Flags().BoolVarP(&numeric, "numeric", "n", false, "only digits follow") }), "new"),
		cmd("view <id>", "Show one", func(_ *cobra.Command, args []string) error {
			want, err := ov.want()
			if err != nil {
				return err
			}
			repo, err := a.base()
			if err != nil {
				return err
			}
			var m M
			if err := a.get("repos/"+repo+"/autolinks/"+esc(args[0]), &m); err != nil {
				return err
			}
			if want != nil {
				x := M{}
				for _, k := range want {
					x[k] = m[f[k]]
				}
				return ov.print(a, x)
			}
			fmt.Fprintf(a.out, "ID: %s\nKey prefix: %s\nURL template: %s\nAlphanumeric: %s\n", str(m, "id"), str(m, "key_prefix"), str(m, "url_template"), str(m, "is_alphanumeric"))
			return nil
		}, ov.flags(names(f)...)),
		cmd("delete <id>", "Remove one", func(_ *cobra.Command, args []string) error {
			repo, err := a.base()
			if err != nil {
				return err
			}
			if err := a.sure(yes, "--yes", "Remove the autolink %s?", args[0]); err != nil {
				return err
			}
			return a.do("DELETE", "repos/"+repo+"/autolinks/"+esc(args[0]), nil, nil)
		}, func(c *cobra.Command) { c.Flags().BoolVar(&yes, "yes", false, "don't ask") })))
}

// webPage opens a page of the repository.
func (a *app) webPage(p string) error {
	repo, err := a.base()
	if err != nil {
		return err
	}
	s, err := a.site()
	if err != nil {
		return err
	}
	return a.open(s.url + "/" + repo + p)
}

func (a *app) repoLicenses() *cobra.Command {
	var web bool
	return group("license <command>", "Licenses to start with",
		alias(cmd("list", "List them", func(*cobra.Command, []string) error {
			l, err := a.list("licenses", "", 100)
			if err != nil {
				return err
			}
			t := a.table("license key", "spdx id", "license name")
			for _, m := range l {
				t.row(str(m, "key"), str(m, "spdx_id"), str(m, "name"))
			}
			t.print()
			return nil
		}), "ls"),
		cmd("view <license>", "Show one", func(_ *cobra.Command, args []string) error {
			var m M
			if err := a.get("licenses/"+esc(strings.ToLower(args[0])), &m); err != nil {
				return err
			}
			if web {
				return a.open(str(m, "html_url"))
			}
			fmt.Fprintln(a.out, str(m, "body"))
			return nil
		}, func(c *cobra.Command) { c.Flags().BoolVarP(&web, "web", "w", false, "show it in a browser") }))
}

func (a *app) repoIgnores() *cobra.Command {
	return group("gitignore <command>", "Lists of files to ignore",
		alias(cmd("list", "List them", func(*cobra.Command, []string) error {
			var l []string
			if err := a.get("gitignore/templates", &l); err != nil {
				return err
			}
			fmt.Fprintln(a.out, strings.Join(l, "\n"))
			return nil
		}), "ls"),
		cmd("view <template>", "Show one", func(_ *cobra.Command, args []string) error {
			var m M
			if err := a.get("gitignore/templates/"+esc(args[0]), &m); err != nil {
				return err
			}
			fmt.Fprint(a.out, str(m, "source"))
			return nil
		}))
}

// repoConvert writes a repository again with other names for its objects.
func (a *app) repoConvert() *cobra.Command {
	var format string
	var yes bool
	return cmd("convert [<repository>]", "Change between SHA-1 and SHA-256", func(_ *cobra.Command, args []string) error {
		repo, err := a.named(args)
		if err != nil {
			return err
		}
		if err := a.sure(yes, "--yes", "Write all of %s again with %s? Everybody has to clone it again.", repo, format); err != nil {
			return err
		}
		if err := a.do("PATCH", "repos/"+repo, M{"object_format": format}, nil); err != nil {
			return err
		}
		a.note("%s uses %s now", repo, format)
		return nil
	}, func(c *cobra.Command) {
		c.Flags().StringVar(&format, "object-format", "sha256", "sha1 or sha256")
		c.Flags().BoolVarP(&yes, "yes", "y", false, "don't ask")
	})
}

// repoImport brings a repository over from another host.
func (a *app) repoImport() *cobra.Command {
	var name, vis, token string
	var parts []string
	var wait bool
	return cmd("import <url>", "Bring a repository over, with its issues, pull requests and releases", func(_ *cobra.Command, args []string) error {
		if token == "" {
			token = os.Getenv("MERG_IMPORT_TOKEN")
		}
		in := M{"url": args[0], "parts": parts}
		if token != "" {
			in["token"] = token
		}
		if name != "" {
			o, n, ok := strings.Cut(name, "/")
			if !ok {
				o, n = "", name
			}
			in["name"] = n
			if o != "" {
				in["owner"] = o
			}
		}
		if vis != "" {
			in["visibility"] = vis
		}
		var m M
		if err := a.do("POST", "imports", in, &m); err != nil {
			return err
		}
		if !wait {
			fmt.Fprintln(a.out, str(m, "html_url"))
			return nil
		}
		return a.importWait(m)
	}, func(c *cobra.Command) {
		f := c.Flags()
		f.StringVar(&name, "name", "", "`[OWNER/]NAME` for it here")
		f.StringVar(&vis, "visibility", "", "public, internal or private; the same as there if left out")
		f.StringVar(&token, "token", "", "`token` for the other host, or set MERG_IMPORT_TOKEN")
		f.StringSliceVar(&parts, "only", nil, "only these `parts`: issues, pulls, releases, wiki, labels, milestones")
		f.BoolVar(&wait, "wait", true, "wait until it is done")
	})
}
