package main

import (
	"archive/zip"
	"bufio"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"gopkg.in/yaml.v3"
)

var runFields = map[string]string{"attempt": "run_attempt", "conclusion": "conclusion", "createdAt": "created_at", "databaseId": "id", "displayTitle": "display_title", "event": "event", "headBranch": "head_branch", "headSha": "head_sha", "name": "name", "number": "run_number", "startedAt": "run_started_at", "status": "status", "updatedAt": "updated_at", "url": "html_url", "workflowDatabaseId": "workflow_id", "workflowName": "name"}

func runJSON(m M, want []string) M {
	x := M{}
	for _, f := range want {
		if f == "jobs" {
			var js []any
			for _, j := range objs(m, "jobs") {
				var st []any
				for _, s := range objs(j, "steps") {
					st = append(st, M{"name": s["name"], "status": s["status"], "conclusion": str(s, "conclusion"), "number": s["number"], "startedAt": s["started_at"], "completedAt": s["completed_at"]})
				}
				js = append(js, M{"databaseId": j["id"], "name": j["name"], "status": j["status"], "conclusion": str(j, "conclusion"), "startedAt": j["started_at"], "completedAt": j["completed_at"], "url": j["html_url"], "steps": st})
			}
			x[f] = js
			continue
		}
		x[f] = m[runFields[f]]
		if f == "conclusion" {
			x[f] = str(m, "conclusion")
		}
	}
	return x
}

// mark is the sign for how a run, a job or a step ended.
func (a *app) mark(m M) cell {
	switch s := str(m, "status"); {
	case s != "completed":
		return paintCell("33", "*")
	default:
		switch str(m, "conclusion") {
		case "success":
			return paintCell("32", "✓")
		case "skipped", "neutral", "cancelled", "stale":
			return paintCell("90", "-")
		}
		return paintCell("31", "X")
	}
}

func (a *app) sign(m M) string { c := a.mark(m); return a.paint(c.color, c.text) }

func took(m M, from, to string) string {
	f, t := when(m, from), when(m, to)
	if f.IsZero() {
		return ""
	}
	if t.IsZero() || t.Before(f) || str(m, "status") != "completed" && str(m, "status") != "" {
		t = time.Now()
	}
	return t.Sub(f).Round(time.Second).String()
}

// theRun finds a run by its number, or lets the person pick one.
func (a *app) theRun(repo, id, q string) (M, error) {
	var m M
	if id == "" {
		l, err := a.list("repos/"+repo+"/actions/runs"+q, "workflow_runs", 10)
		if err != nil {
			return nil, err
		}
		if len(l) == 0 {
			return nil, errors.New("there are no runs")
		}
		if !a.ask {
			return nil, bad("name a run; merg run list shows them")
		}
		for i, r := range l {
			fmt.Fprintf(a.err, "%2d. %s %s, %s [%s] %s\n", i+1, a.sign(r), str(r, "display_title"), str(r, "name"), str(r, "head_branch"), a.dim(ago(when(r, "created_at"))))
		}
		s, err := a.question("Which one?", "1")
		if err != nil {
			return nil, err
		}
		n, _ := strconv.Atoi(s)
		if n < 1 || n > len(l) {
			return nil, bad("there is no %s", s)
		}
		return l[n-1], nil
	}
	if i := strings.LastIndex(id, "/runs/"); i >= 0 {
		id, _, _ = strings.Cut(id[i+6:], "/")
	}
	return m, a.get("repos/"+repo+"/actions/runs/"+esc(id), &m)
}

func (a *app) jobs(repo string, m M, attempt int) ([]M, error) {
	p := "repos/" + repo + "/actions/runs/" + str(m, "id")
	if attempt > 0 {
		p += fmt.Sprintf("/attempts/%d", attempt)
	}
	return a.list(p+"/jobs", "jobs", 1000)
}

func (a *app) runs() *cobra.Command {
	return group("run <command>", "Look at runs of workflows", a.runList(), a.runView(), a.runWatch(), a.runRerun(), a.runCancel(), a.runDelete(), a.runDownload(), a.runLocal())
}

func (a *app) runList() *cobra.Command {
	var o output
	var limit int
	var all bool
	var branch, commit, created, event, status, user, flow string
	return alias(cmd("list", "List runs", func(*cobra.Command, []string) error {
		want, err := o.want()
		if err != nil {
			return err
		}
		repo, err := a.base()
		if err != nil {
			return err
		}
		q := url.Values{}
		for k, v := range map[string]string{"branch": branch, "head_sha": commit, "created": created, "event": event, "status": status, "actor": user} {
			if v != "" {
				q.Set(k, v)
			}
		}
		p := "repos/" + repo + "/actions/runs"
		if flow != "" {
			w, err := a.workflow(repo, flow)
			if err != nil {
				return err
			}
			p = "repos/" + repo + "/actions/workflows/" + str(w, "id") + "/runs"
		}
		if len(q) > 0 {
			p += "?" + q.Encode()
		}
		l, err := a.list(p, "workflow_runs", limit)
		if err != nil {
			return err
		}
		if want != nil {
			out := []M{}
			for _, m := range l {
				out = append(out, runJSON(m, want))
			}
			return o.print(a, out)
		}
		if len(l) == 0 {
			return a.nothing("There are no runs")
		}
		t := a.table("", "title", "workflow", "branch", "event", "id", "elapsed", "age")
		for _, m := range l {
			if a.tty {
				t.row(a.mark(m), str(m, "display_title"), str(m, "name"), cell{text: str(m, "head_branch"), color: "36"}, str(m, "event"), paintCell("36", str(m, "id")), took(m, "run_started_at", "updated_at"), a.time(m, "created_at"))
			} else {
				t.row(str(m, "status"), str(m, "conclusion"), str(m, "display_title"), str(m, "name"), str(m, "head_branch"), str(m, "event"), str(m, "id"), took(m, "run_started_at", "updated_at"), str(m, "created_at"))
			}
		}
		t.print()
		return nil
	}, o.flags(names(runFields)...), func(c *cobra.Command) {
		f := c.Flags()
		f.IntVarP(&limit, "limit", "L", 20, "how many at most")
		f.StringVarP(&flow, "workflow", "w", "", "of this `workflow`")
		f.StringVarP(&branch, "branch", "b", "", "on this `branch`")
		f.StringVarP(&commit, "commit", "c", "", "for this `commit`")
		f.StringVarP(&event, "event", "e", "", "started by this `event`")
		f.StringVarP(&status, "status", "s", "", "with this `state`, such as in_progress or failure")
		f.StringVarP(&user, "user", "u", "", "started by this `person`")
		f.StringVar(&created, "created", "", "made at this `date`, such as >2026-01-01")
		f.BoolVarP(&all, "all", "a", false, "runs of workflows that are switched off too")
	}), "ls")
}

func (a *app) runView() *cobra.Command {
	var o output
	var log, failed, verbose, exit, web bool
	var job string
	var attempt int
	return cmd("view [<run-id>]", "Show a run", func(_ *cobra.Command, args []string) error {
		want, err := o.want()
		if err != nil {
			return err
		}
		repo, err := a.base()
		if err != nil {
			return err
		}
		var m M
		if job != "" {
			var j M
			if err := a.get("repos/"+repo+"/actions/jobs/"+esc(job), &j); err != nil {
				return err
			}
			if web {
				return a.open(str(j, "html_url"))
			}
			if log || failed {
				a.page()
				return a.logs(repo, []M{j}, failed)
			}
			if m, err = a.theRun(repo, str(j, "run_id"), ""); err != nil {
				return err
			}
		} else if m, err = a.theRun(repo, first(args), ""); err != nil {
			return err
		}
		if web {
			return a.open(str(m, "html_url"))
		}
		js, err := a.jobs(repo, m, attempt)
		if err != nil {
			return err
		}
		if attempt > 0 {
			if err := a.get(fmt.Sprintf("repos/%s/actions/runs/%s/attempts/%d", repo, str(m, "id"), attempt), &m); err != nil {
				return err
			}
		}
		if want != nil {
			l := []any{}
			for _, j := range js {
				l = append(l, j)
			}
			m["jobs"] = l
			return o.print(a, runJSON(m, want))
		}
		if log || failed {
			a.page()
			return a.logs(repo, js, failed)
		}
		fmt.Fprintf(a.out, "\n%s %s · %s\nStarted by %s, %s\n\n%s\n", a.sign(m), a.bold(str(m, "head_branch")+" "+str(m, "name")), str(m, "id"), str(m, "event"), ago(when(m, "created_at")), a.bold("Jobs"))
		bad := false
		for _, j := range js {
			a.job(repo, j, verbose || job != "")
			bad = bad || str(j, "conclusion") == "failure"
		}
		for _, j := range js {
			id := path.Base(str(j, "check_run_url"))
			l, err := a.list("repos/"+repo+"/check-runs/"+id+"/annotations", "", 50)
			if err != nil || len(l) == 0 {
				continue
			}
			fmt.Fprintf(a.out, "\n%s\n", a.bold("Notes from "+str(j, "name")))
			for _, n := range l {
				c := map[string]string{"failure": a.wrong("X"), "warning": a.wait("!")}[str(n, "annotation_level")]
				fmt.Fprintf(a.out, "%s %s\n%s\n", or(c, "-"), str(n, "message"), a.dim(fmt.Sprintf("  %s#%s", str(n, "path"), str(n, "start_line"))))
			}
		}
		if l, err := a.list("repos/"+repo+"/actions/runs/"+str(m, "id")+"/artifacts", "artifacts", 100); err == nil && len(l) > 0 {
			fmt.Fprintf(a.out, "\n%s\n", a.bold("Artifacts"))
			for _, x := range l {
				s := str(x, "name")
				if yes(x, "expired") {
					s += a.dim(" (gone)")
				}
				fmt.Fprintln(a.out, s)
			}
		}
		fmt.Fprintln(a.out)
		if bad {
			fmt.Fprintf(a.out, "To see what failed: merg run view %s --log-failed\n", str(m, "id"))
		}
		fmt.Fprintln(a.out, a.dim("On the web: "+str(m, "html_url")))
		if exit && str(m, "conclusion") != "success" {
			return quiet(1)
		}
		return nil
	}, o.flags(append(names(runFields), "jobs")...), func(c *cobra.Command) {
		f := c.Flags()
		f.BoolVar(&log, "log", false, "show the whole log")
		f.BoolVar(&failed, "log-failed", false, "show the log of the steps that failed")
		f.BoolVarP(&verbose, "verbose", "v", false, "show the steps of all jobs")
		f.BoolVar(&exit, "exit-status", false, "end with an error if the run failed")
		f.StringVarP(&job, "job", "j", "", "one job, by its `number`")
		f.IntVarP(&attempt, "attempt", "a", 0, "this `try` of the run")
		f.BoolVarP(&web, "web", "w", false, "show it in a browser")
	})
}

func (a *app) job(_ string, j M, steps bool) {
	d := took(j, "started_at", "completed_at")
	if str(j, "conclusion") == "skipped" {
		d = ""
	}
	fmt.Fprintf(a.out, "%s %s%s %s\n", a.sign(j), a.bold(str(j, "name")), map[bool]string{true: " in " + d}[d != ""], a.dim("(ID "+str(j, "id")+")"))
	if steps || str(j, "conclusion") == "failure" {
		for _, s := range objs(j, "steps") {
			fmt.Fprintf(a.out, "  %s %s\n", a.sign(s), str(s, "name"))
		}
	}
}

var reStamp = regexp.MustCompile(`^\d{4}-\d\d-\d\dT[\d:.]+Z `)

// logs prints the logs of jobs: the job, the step and the line.
func (a *app) logs(repo string, js []M, failed bool) error {
	for _, j := range js {
		if failed && str(j, "conclusion") != "failure" {
			continue
		}
		x, err := a.send("GET", "repos/"+repo+"/actions/jobs/"+str(j, "id")+"/logs", nil, nil)
		if err != nil {
			return err
		}
		if x.StatusCode != 200 {
			err := a.fail(x)
			x.Body.Close()
			if notFound(err) {
				a.warn("%s has no log", str(j, "name"))
				continue
			}
			return err
		}
		steps := objs(j, "steps")
		sc := bufio.NewScanner(x.Body)
		sc.Buffer(nil, 4<<20)
		i := 0
		for sc.Scan() {
			l := sc.Text()
			if t, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(reStamp.FindString(l))); err == nil {
				// A line belongs to the last step that had begun by then.
				for i+1 < len(steps) && !when(steps[i+1], "started_at").IsZero() && !t.Before(when(steps[i+1], "started_at")) && t.After(when(steps[i], "completed_at")) {
					i++
				}
			}
			n := "log"
			if i < len(steps) {
				if n = str(steps[i], "name"); failed && str(steps[i], "conclusion") != "failure" {
					continue
				}
			}
			if a.tty {
				l = reStamp.ReplaceAllString(l, "")
			}
			fmt.Fprintf(a.out, "%s\t%s\t%s\n", a.cool(str(j, "name")), a.cool(n), l)
		}
		x.Body.Close()
		if err := sc.Err(); err != nil {
			return err
		}
	}
	return nil
}

func (a *app) runWatch() *cobra.Command {
	var exit, compact bool
	var every int
	return cmd("watch [<run-id>]", "Wait until a run is done", func(_ *cobra.Command, args []string) error {
		repo, err := a.base()
		if err != nil {
			return err
		}
		m, err := a.theRun(repo, first(args), "?status=in_progress")
		if err != nil {
			return err
		}
		id, lines, said := str(m, "id"), 0, map[string]string{}
		for {
			if m, err = a.theRun(repo, id, ""); err != nil {
				return err
			}
			js, err := a.jobs(repo, m, 0)
			if err != nil {
				return err
			}
			if a.tty {
				var b strings.Builder
				o := a.out
				a.out = &b
				fmt.Fprintf(a.out, "%s %s · %s\n", a.sign(m), a.bold(str(m, "name")), id)
				for _, j := range js {
					if compact && str(j, "conclusion") == "success" {
						continue
					}
					a.job(repo, j, str(j, "status") == "in_progress")
				}
				a.out = o
				if lines > 0 {
					fmt.Fprintf(a.out, "\x1b[%dA\x1b[J", lines)
				}
				fmt.Fprint(a.out, b.String())
				lines = strings.Count(b.String(), "\n")
			} else {
				for _, j := range js {
					s := or(str(j, "conclusion"), str(j, "status"))
					if said[str(j, "id")] != s {
						said[str(j, "id")] = s
						fmt.Fprintf(a.out, "%s\t%s\n", str(j, "name"), s)
					}
				}
			}
			if str(m, "status") == "completed" {
				break
			}
			time.Sleep(time.Duration(max(1, every)) * time.Second)
		}
		fmt.Fprintf(a.out, "%s %s ended with %q\n", a.sign(m), str(m, "name"), str(m, "conclusion"))
		if exit && str(m, "conclusion") != "success" {
			return quiet(1)
		}
		return nil
	}, func(c *cobra.Command) {
		c.Flags().BoolVar(&exit, "exit-status", false, "end with an error if the run failed")
		c.Flags().BoolVar(&compact, "compact", false, "leave out jobs that went well")
		c.Flags().IntVarP(&every, "interval", "i", 3, "`seconds` between looks")
	})
}

func (a *app) runRerun() *cobra.Command {
	var failed, debug bool
	var job string
	return cmd("rerun [<run-id>]", "Run it again", func(_ *cobra.Command, args []string) error {
		repo, err := a.base()
		if err != nil {
			return err
		}
		in := M{}
		if debug {
			in["enable_debug_logging"] = true
		}
		if job != "" {
			return a.do("POST", "repos/"+repo+"/actions/jobs/"+esc(job)+"/rerun", in, nil)
		}
		m, err := a.theRun(repo, first(args), "?status=completed")
		if err != nil {
			return err
		}
		p := "repos/" + repo + "/actions/runs/" + str(m, "id") + "/rerun"
		if failed {
			p += "-failed-jobs"
		}
		if err := a.do("POST", p, in, nil); err != nil {
			return err
		}
		a.note("Asked for another run of %s", str(m, "id"))
		return nil
	}, func(c *cobra.Command) {
		c.Flags().BoolVar(&failed, "failed", false, "only the jobs that failed, and what needs them")
		c.Flags().StringVarP(&job, "job", "j", "", "only this job, by its `number`, and what needs it")
		c.Flags().BoolVarP(&debug, "debug", "d", false, "write more into the log")
	})
}

func (a *app) runCancel() *cobra.Command {
	var force bool
	return cmd("cancel [<run-id>]", "Stop a run", func(_ *cobra.Command, args []string) error {
		repo, err := a.base()
		if err != nil {
			return err
		}
		m, err := a.theRun(repo, first(args), "?status=in_progress")
		if err != nil {
			return err
		}
		p := "repos/" + repo + "/actions/runs/" + str(m, "id") + "/"
		if force {
			p += "force-"
		}
		if err := a.do("POST", p+"cancel", nil, nil); err != nil {
			return err
		}
		a.note("Asked to stop the run %s", str(m, "id"))
		return nil
	}, func(c *cobra.Command) {
		c.Flags().BoolVar(&force, "force", false, "even if it doesn't react")
	})
}

func (a *app) runDelete() *cobra.Command {
	return cmd("delete [<run-id>]", "Delete a run", func(_ *cobra.Command, args []string) error {
		repo, err := a.base()
		if err != nil {
			return err
		}
		m, err := a.theRun(repo, first(args), "")
		if err != nil {
			return err
		}
		if err := a.do("DELETE", "repos/"+repo+"/actions/runs/"+str(m, "id"), nil, nil); err != nil {
			return err
		}
		a.note("Deleted the run %s", str(m, "id"))
		return nil
	})
}

func (a *app) runDownload() *cobra.Command {
	var dir string
	var only, patterns []string
	return cmd("download [<run-id>]", "Fetch the files that a run kept", func(_ *cobra.Command, args []string) error {
		repo, err := a.base()
		if err != nil {
			return err
		}
		p := "repos/" + repo + "/actions/artifacts"
		if len(args) > 0 {
			p = "repos/" + repo + "/actions/runs/" + esc(args[0]) + "/artifacts"
		}
		l, err := a.list(p, "artifacts", 1000)
		if err != nil {
			return err
		}
		seen, n := map[string]bool{}, 0
		for _, x := range l {
			name := str(x, "name")
			if yes(x, "expired") || seen[name] {
				continue
			}
			if len(only)+len(patterns) > 0 && !slices.Contains(only, name) && !slices.ContainsFunc(patterns, func(p string) bool { ok, _ := path.Match(p, name); return ok }) {
				continue
			}
			seen[name] = true
			to := dir
			if len(only) != 1 || len(patterns) > 0 {
				to = filepath.Join(dir, filepath.Base(filepath.FromSlash(name)))
			}
			f, err := os.CreateTemp("", "merg-*.zip")
			if err != nil {
				return err
			}
			f.Close()
			defer os.Remove(f.Name())
			if err := a.fetch(str(x, "archive_download_url"), f.Name(), false, true, false); err != nil {
				return err
			}
			if err := unzip(f.Name(), to); err != nil {
				return err
			}
			n++
		}
		if n == 0 {
			return errors.New("no artifact matches")
		}
		a.note("Fetched %s", count(int64(n), "artifact"))
		return nil
	}, func(c *cobra.Command) {
		c.Flags().StringVarP(&dir, "dir", "D", ".", "put them into this `directory`")
		c.Flags().StringSliceVarP(&only, "name", "n", nil, "only the artifact of this `name`")
		c.Flags().StringSliceVarP(&patterns, "pattern", "p", nil, "only artifacts that match this `pattern`")
	})
}

func unzip(file, dir string) error {
	z, err := zip.OpenReader(file)
	if err != nil {
		return err
	}
	defer z.Close()
	for _, f := range z.File {
		if !filepath.IsLocal(filepath.FromSlash(f.Name)) {
			return fmt.Errorf("the archive has a file that would land outside: %s", f.Name)
		}
		to := filepath.Join(dir, filepath.FromSlash(f.Name))
		if strings.HasSuffix(f.Name, "/") {
			if err := os.MkdirAll(to, 0o755); err != nil {
				return err
			}
			continue
		}
		if !f.Mode().IsRegular() {
			continue
		}
		if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
			return err
		}
		r, err := f.Open()
		if err != nil {
			return err
		}
		w, err := os.OpenFile(to, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644|f.Mode().Perm()&0o111)
		if err != nil {
			r.Close()
			return err
		}
		_, err = io.Copy(w, r)
		r.Close()
		if e := w.Close(); err == nil {
			err = e
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// workflow finds a workflow by its number, file or name.
func (a *app) workflow(repo, s string) (M, error) {
	if _, err := strconv.Atoi(s); err == nil || strings.HasSuffix(s, ".yml") || strings.HasSuffix(s, ".yaml") {
		var m M
		return m, a.get("repos/"+repo+"/actions/workflows/"+esc(path.Base(s)), &m)
	}
	l, err := a.list("repos/"+repo+"/actions/workflows", "workflows", 1000)
	if err != nil {
		return nil, err
	}
	if s == "" && len(l) == 1 {
		return l[0], nil
	}
	if s == "" && a.ask && len(l) > 0 {
		for i, w := range l {
			fmt.Fprintf(a.err, "%2d. %s (%s)\n", i+1, str(w, "name"), path.Base(str(w, "path")))
		}
		v, err := a.question("Which one?", "1")
		if err != nil {
			return nil, err
		}
		if n, _ := strconv.Atoi(v); n > 0 && n <= len(l) {
			return l[n-1], nil
		}
	}
	for _, w := range l {
		if s != "" && strings.EqualFold(str(w, "name"), s) {
			return w, nil
		}
	}
	if s == "" {
		return nil, bad("name a workflow; merg workflow list shows them")
	}
	return nil, fmt.Errorf("there is no workflow %q in %s", s, repo)
}

func (a *app) workflows() *cobra.Command {
	var o output
	var limit int
	var all, web, text, asJSON bool
	var ref string
	var raw, fields []string
	f := map[string]string{"id": "id", "name": "name", "path": "path", "state": "state"}
	set := func(on bool) *cobra.Command {
		n := map[bool]string{true: "enable", false: "disable"}[on]
		return cmd(n+" [<workflow>]", map[bool]string{true: "Switch a workflow on", false: "Switch a workflow off"}[on], func(_ *cobra.Command, args []string) error {
			repo, err := a.base()
			if err != nil {
				return err
			}
			w, err := a.workflow(repo, first(args))
			if err != nil {
				return err
			}
			if err := a.do("PUT", "repos/"+repo+"/actions/workflows/"+str(w, "id")+"/"+n, nil, nil); err != nil {
				return err
			}
			a.note("%sd %s", sentence(n), str(w, "name"))
			return nil
		})
	}
	return group("workflow <command>", "Work with workflows",
		alias(cmd("list", "List workflows", func(*cobra.Command, []string) error {
			repo, err := a.base()
			if err != nil {
				return err
			}
			want, err := o.want()
			if err != nil {
				return err
			}
			l, err := a.list("repos/"+repo+"/actions/workflows", "workflows", limit)
			if err != nil {
				return err
			}
			if !all {
				l = slices.DeleteFunc(l, func(m M) bool { return str(m, "state") != "active" })
			}
			if want != nil {
				for i := range l {
					l[i] = pick(l[i], want)
				}
				return o.print(a, l)
			}
			if len(l) == 0 {
				return a.nothing("There are no workflows")
			}
			t := a.table("name", "state", "id")
			for _, m := range l {
				t.row(paintCell("1", str(m, "name")), str(m, "state"), paintCell("36", str(m, "id")))
			}
			t.print()
			return nil
		}, o.flags(names(f)...), func(c *cobra.Command) {
			c.Flags().IntVarP(&limit, "limit", "L", 50, "how many at most")
			c.Flags().BoolVarP(&all, "all", "a", false, "those that are switched off too")
		}), "ls"),
		cmd("view [<workflow>]", "Show a workflow", func(_ *cobra.Command, args []string) error {
			repo, err := a.base()
			if err != nil {
				return err
			}
			w, err := a.workflow(repo, first(args))
			if err != nil {
				return err
			}
			if web {
				return a.open(str(w, "html_url"))
			}
			if text {
				q := ""
				if ref != "" {
					q = "?ref=" + url.QueryEscape(ref)
				}
				var m M
				if err := a.get("repos/"+repo+"/contents/"+escPath(str(w, "path"))+q, &m); err != nil {
					return err
				}
				a.page()
				fmt.Fprint(a.out, unbase64(str(m, "content")))
				return nil
			}
			l, err := a.list("repos/"+repo+"/actions/workflows/"+str(w, "id")+"/runs", "workflow_runs", 5)
			if err != nil {
				return err
			}
			fmt.Fprintf(a.out, "%s · %s\nID: %s\n\n%s\n", a.bold(str(w, "name")), path.Base(str(w, "path")), str(w, "id"), a.bold("Runs lately"))
			for _, m := range l {
				fmt.Fprintf(a.out, "%s\t%s\t%s\t%s\t%s\n", a.sign(m), str(m, "display_title"), str(m, "head_branch"), str(m, "event"), str(m, "id"))
			}
			if len(l) == 0 {
				fmt.Fprintln(a.out, a.dim("None"))
			}
			return nil
		}, func(c *cobra.Command) {
			c.Flags().BoolVarP(&web, "web", "w", false, "show it in a browser")
			c.Flags().BoolVarP(&text, "yaml", "y", false, "show the file")
			c.Flags().StringVarP(&ref, "ref", "r", "", "with --yaml, from this `branch` or tag")
		}),
		cmd("run [<workflow>]", "Start a workflow", func(_ *cobra.Command, args []string) error {
			repo, err := a.base()
			if err != nil {
				return err
			}
			w, err := a.workflow(repo, first(args))
			if err != nil {
				return err
			}
			in := M{}
			if asJSON {
				if err := decode(a.in, &in); err != nil {
					return fmt.Errorf("the inputs aren't JSON: %w", err)
				}
			}
			for _, x := range raw {
				k, v, ok := strings.Cut(x, "=")
				if !ok {
					return bad("an input is written key=value")
				}
				in[k] = v
			}
			for _, x := range fields {
				k, v, ok := strings.Cut(x, "=")
				if !ok {
					return bad("an input is written key=value")
				}
				if f, ok := strings.CutPrefix(v, "@"); ok {
					if v, err = a.file(f); err != nil {
						return err
					}
				}
				in[k] = v
			}
			r := ref
			if r == "" {
				var m M
				if err := a.get("repos/"+repo, &m); err != nil {
					return err
				}
				r = str(m, "default_branch")
			}
			if len(in) == 0 && a.ask {
				if err := a.askInputs(repo, w, r, in); err != nil {
					return err
				}
			}
			var m M
			if err := a.do("POST", "repos/"+repo+"/actions/workflows/"+str(w, "id")+"/dispatches", M{"ref": r, "inputs": in, "return_run_details": true}, &m); err != nil {
				return err
			}
			a.note("Started %s at %s", path.Base(str(w, "path")), r)
			if u := str(m, "html_url"); u != "" {
				fmt.Fprintln(a.out, u)
			}
			return nil
		}, func(c *cobra.Command) {
			c.Flags().StringVarP(&ref, "ref", "r", "", "at this `branch` or tag")
			c.Flags().StringArrayVarP(&raw, "raw-field", "f", nil, "an input as `key=value`")
			c.Flags().StringArrayVarP(&fields, "field", "F", nil, "an input as `key=value`, where @file reads a file")
			c.Flags().BoolVar(&asJSON, "json", false, "read the inputs as JSON from standard input")
		}),
		set(true), set(false))
}

// askInputs reads what a workflow wants to know and asks for it.
func (a *app) askInputs(repo string, w M, ref string, in M) error {
	var m M
	if err := a.get("repos/"+repo+"/contents/"+escPath(str(w, "path"))+"?ref="+url.QueryEscape(ref), &m); err != nil {
		return err
	}
	var f struct {
		On yaml.Node `yaml:"on"`
	}
	if yaml.Unmarshal([]byte(unbase64(str(m, "content"))), &f) != nil || f.On.Kind != yaml.MappingNode {
		return nil
	}
	var on struct {
		Dispatch struct {
			Inputs yaml.Node `yaml:"inputs"`
		} `yaml:"workflow_dispatch"`
	}
	if f.On.Decode(&on) != nil {
		return nil
	}
	n := on.Dispatch.Inputs
	for i := 0; i+1 < len(n.Content); i += 2 {
		var x struct {
			Description, Default, Type string
			Required                   bool
			Options                    []string
		}
		if n.Content[i+1].Decode(&x) != nil {
			continue
		}
		k := n.Content[i].Value
		q := or(x.Description, k)
		if len(x.Options) > 0 {
			q += " [" + strings.Join(x.Options, "/") + "]"
		}
		v, err := a.question(q+":", x.Default)
		if err != nil {
			return err
		}
		if v == "" && x.Required {
			return bad("%s is needed", k)
		}
		if v != "" {
			in[k] = v
		}
	}
	return nil
}

func (a *app) caches() *cobra.Command {
	var o output
	var limit int
	var key, ref, sort, order string
	var all, fine bool
	f := map[string]string{"createdAt": "created_at", "id": "id", "key": "key", "lastAccessedAt": "last_accessed_at", "ref": "ref", "sizeInBytes": "size_in_bytes", "version": "version"}
	return group("cache <command>", "Work with caches of workflows",
		alias(cmd("list", "List caches", func(*cobra.Command, []string) error {
			q := url.Values{"sort": {sort}, "direction": {order}}
			if key != "" {
				q.Set("key", key)
			}
			if ref != "" {
				q.Set("ref", ref)
			}
			return a.show(&o, "", "actions/caches?"+q.Encode()+"#actions_caches", f, limit, []string{"id", "key", "size", "created", "accessed"}, func(m M) []any {
				return []any{paintCell("36", str(m, "id")), str(m, "key"), size(num(m, "size_in_bytes")), a.time(m, "created_at"), a.time(m, "last_accessed_at")}
			})
		}, o.flags(names(f)...), func(c *cobra.Command) {
			f := c.Flags()
			f.IntVarP(&limit, "limit", "L", 30, "how many at most")
			f.StringVarP(&key, "key", "k", "", "whose key starts with this `text`")
			f.StringVarP(&ref, "ref", "r", "", "of this `ref`, such as refs/heads/main")
			f.StringVarP(&sort, "sort", "S", "last_accessed_at", "created_at, last_accessed_at or size_in_bytes")
			f.StringVarP(&order, "order", "O", "desc", "asc or desc")
		}), "ls"),
		cmd("delete [<cache>]", "Delete caches, by number or key", func(_ *cobra.Command, args []string) error {
			repo, err := a.base()
			if err != nil {
				return err
			}
			p := "repos/" + repo + "/actions/caches"
			if all {
				l, err := a.list(p, "actions_caches", 10000)
				if err != nil {
					return err
				}
				if len(l) == 0 && !fine {
					return errors.New("there are no caches")
				}
				for _, m := range l {
					if err := a.do("DELETE", p+"/"+str(m, "id"), nil, nil); err != nil {
						return err
					}
				}
				a.note("Deleted %s", count(int64(len(l)), "cache"))
				return nil
			}
			if len(args) == 0 {
				return bad("name a cache, or use --all")
			}
			if _, e := strconv.Atoi(args[0]); e == nil {
				err = a.do("DELETE", p+"/"+args[0], nil, nil)
			} else {
				q := url.Values{"key": {args[0]}}
				if ref != "" {
					q.Set("ref", ref)
				}
				err = a.do("DELETE", p+"?"+q.Encode(), nil, nil)
			}
			if err == nil {
				a.note("Deleted")
			}
			return err
		}, func(c *cobra.Command) {
			c.Flags().BoolVarP(&all, "all", "a", false, "all of them")
			c.Flags().StringVarP(&ref, "ref", "r", "", "with a key, only for this `ref`")
			c.Flags().BoolVar(&fine, "succeed-on-no-caches", false, "with --all, having none is fine")
		}))
}
