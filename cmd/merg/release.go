package main

import (
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/spf13/cobra"
)

var releaseFields = []string{"apiUrl", "assets", "author", "body", "createdAt", "databaseId", "id", "isDraft", "isImmutable", "isLatest", "isPrerelease", "name", "publishedAt", "tagName", "tarballUrl", "targetCommitish", "uploadUrl", "url", "zipballUrl"}

func releaseJSON(m M) M {
	var as []any
	for _, x := range objs(m, "assets") {
		as = append(as, M{"apiUrl": x["url"], "contentType": x["content_type"], "createdAt": x["created_at"], "digest": x["digest"], "downloadCount": x["download_count"], "id": x["node_id"], "label": x["label"], "name": x["name"], "size": x["size"], "state": x["state"], "updatedAt": x["updated_at"], "url": x["browser_download_url"]})
	}
	return M{"apiUrl": m["url"], "assets": as, "author": M{"id": str(m, "author", "node_id"), "login": str(m, "author", "login")}, "body": m["body"], "createdAt": m["created_at"], "databaseId": m["id"], "id": m["node_id"], "isDraft": m["draft"], "isImmutable": yes(m, "immutable"), "isLatest": yes(m, "latest"), "isPrerelease": m["prerelease"], "name": m["name"], "publishedAt": m["published_at"], "tagName": m["tag_name"], "tarballUrl": m["tarball_url"], "targetCommitish": m["target_commitish"], "uploadUrl": m["upload_url"], "url": m["html_url"], "zipballUrl": m["zipball_url"]}
}

// release finds a release by its tag, drafts too, or the latest one.
func (a *app) release(repo, tag string) (M, error) {
	var m M
	if tag == "" || tag == "latest" {
		if err := a.get("repos/"+repo+"/releases/latest", &m); err != nil {
			if notFound(err) {
				return nil, fmt.Errorf("%s has no release", repo)
			}
			return nil, err
		}
		return m, nil
	}
	err := a.get("repos/"+repo+"/releases/tags/"+esc(tag), &m)
	if err == nil || !notFound(err) {
		return m, err
	}
	l, err := a.list("repos/"+repo+"/releases", "", 1000)
	if err != nil {
		return nil, err
	}
	for _, x := range l {
		if str(x, "tag_name") == tag {
			return x, nil
		}
	}
	return nil, fmt.Errorf("%s has no release %s", repo, tag)
}

func (a *app) releases() *cobra.Command {
	var o output
	var limit int
	var order string
	var noDraft, noPre, web, yes, cleanup, clobber, skip bool
	var patterns []string
	var archive, dir, out string
	c := group("release <command>", "Work with releases", a.releaseEdit(true), a.releaseEdit(false))
	c.AddCommand(alias(cmd("list", "List the releases", func(*cobra.Command, []string) error {
		want, err := o.want()
		if err != nil {
			return err
		}
		repo, err := a.base()
		if err != nil {
			return err
		}
		l, err := a.list("repos/"+repo+"/releases", "", limit)
		if err != nil {
			return err
		}
		var last M
		a.get("repos/"+repo+"/releases/latest", &last)
		l = slices.DeleteFunc(l, func(m M) bool { return noDraft && yes2(m, "draft") || noPre && yes2(m, "prerelease") })
		if order == "asc" {
			slices.Reverse(l)
		}
		rows := []M{}
		for _, m := range l {
			m["latest"] = last != nil && num(m, "id") == num(last, "id")
			rows = append(rows, pick(releaseJSON(m), want))
		}
		if want != nil {
			return o.print(a, rows)
		}
		if len(l) == 0 {
			return a.nothing("%s has no releases", repo)
		}
		t := a.table("title", "type", "tag name", "published")
		for _, m := range l {
			k, p := "", "32"
			switch {
			case yes2(m, "draft"):
				k, p = "Draft", "31"
			case yes2(m, "latest"):
				k = "Latest"
			case yes2(m, "prerelease"):
				k, p = "Pre-release", "33"
			}
			t.row(or(str(m, "name"), str(m, "tag_name")), paintCell(p, k), str(m, "tag_name"), a.time(M{"t": or(str(m, "published_at"), str(m, "created_at"))}, "t"))
		}
		t.print()
		return nil
	}, o.flags("createdAt", "isDraft", "isImmutable", "isLatest", "isPrerelease", "name", "publishedAt", "tagName"), func(c *cobra.Command) {
		f := c.Flags()
		f.IntVarP(&limit, "limit", "L", 30, "how many at most")
		f.StringVarP(&order, "order", "O", "desc", "asc or desc")
		f.BoolVar(&noDraft, "exclude-drafts", false, "leave out drafts")
		f.BoolVar(&noPre, "exclude-pre-releases", false, "leave out pre-releases")
	}), "ls"))
	var ov output
	c.AddCommand(cmd("view [<tag>]", "Show a release", func(_ *cobra.Command, args []string) error {
		want, err := ov.want()
		if err != nil {
			return err
		}
		repo, err := a.base()
		if err != nil {
			return err
		}
		m, err := a.release(repo, first(args))
		if err != nil {
			return err
		}
		if web {
			return a.open(str(m, "html_url"))
		}
		if want != nil {
			return ov.print(a, pick(releaseJSON(m), want))
		}
		if !a.tty {
			fmt.Fprintf(a.out, "title:\t%s\ntag:\t%s\ndraft:\t%s\nprerelease:\t%s\nauthor:\t%s\ncreated:\t%s\npublished:\t%s\nurl:\t%s\n", str(m, "name"), str(m, "tag_name"), str(m, "draft"), str(m, "prerelease"), str(m, "author", "login"), str(m, "created_at"), str(m, "published_at"), str(m, "html_url"))
			for _, x := range objs(m, "assets") {
				fmt.Fprintf(a.out, "asset:\t%s\n", str(x, "name"))
			}
			fmt.Fprintf(a.out, "--\n%s\n", str(m, "body"))
			return nil
		}
		a.page()
		k := ""
		if yes2(m, "draft") {
			k = a.wrong("Draft") + ", "
		} else if yes2(m, "prerelease") {
			k = a.wait("Pre-release") + ", "
		}
		fmt.Fprintf(a.out, "%s\n%s%s released this %s\n", a.bold(or(str(m, "name"), str(m, "tag_name"))), k, str(m, "author", "login"), ago(when(M{"t": or(str(m, "published_at"), str(m, "created_at"))}, "t")))
		a.prose(str(m, "body"))
		if as := objs(m, "assets"); len(as) > 0 {
			fmt.Fprintln(a.out, a.bold("Files"))
			t := a.table("name", "size", "digest")
			for _, x := range as {
				t.row(str(x, "name"), size(num(x, "size")), str(x, "digest"))
			}
			t.print()
			fmt.Fprintln(a.out)
		}
		fmt.Fprintln(a.out, a.dim("On the web: "+str(m, "html_url")))
		return nil
	}, ov.flags(releaseFields...), func(c *cobra.Command) { c.Flags().BoolVarP(&web, "web", "w", false, "show it in a browser") }))
	c.AddCommand(cmd("delete <tag>", "Delete a release", func(_ *cobra.Command, args []string) error {
		repo, err := a.base()
		if err != nil {
			return err
		}
		m, err := a.release(repo, args[0])
		if err != nil {
			return err
		}
		if err := a.sure(yes, "--yes", "Delete the release %s from %s?", args[0], repo); err != nil {
			return err
		}
		if err := a.do("DELETE", "repos/"+repo+"/releases/"+str(m, "id"), nil, nil); err != nil {
			return err
		}
		if cleanup {
			if err := a.do("DELETE", "repos/"+repo+"/git/refs/tags/"+escPath(str(m, "tag_name")), nil, nil); err != nil {
				return err
			}
		}
		a.note("Deleted the release %s", args[0])
		return nil
	}, func(c *cobra.Command) {
		c.Flags().BoolVarP(&yes, "yes", "y", false, "don't ask")
		c.Flags().BoolVar(&cleanup, "cleanup-tag", false, "delete its tag too")
	}))
	c.AddCommand(cmd("upload <tag> <files>...", "Add files to a release", func(_ *cobra.Command, args []string) error {
		repo, err := a.base()
		if err != nil {
			return err
		}
		m, err := a.release(repo, args[0])
		if err != nil {
			return err
		}
		return a.attach(m, args[1:], clobber)
	}, func(c *cobra.Command) {
		c.Flags().BoolVar(&clobber, "clobber", false, "replace files of the same name")
	}))
	c.AddCommand(cmd("delete-asset <tag> <asset-name>", "Delete a file of a release", func(_ *cobra.Command, args []string) error {
		repo, err := a.base()
		if err != nil {
			return err
		}
		m, err := a.release(repo, args[0])
		if err != nil {
			return err
		}
		for _, x := range objs(m, "assets") {
			if str(x, "name") == args[1] {
				if err := a.sure(yes, "--yes", "Delete %s?", args[1]); err != nil {
					return err
				}
				return a.do("DELETE", str(x, "url"), nil, nil)
			}
		}
		return fmt.Errorf("the release %s has no file %s", args[0], args[1])
	}, func(c *cobra.Command) { c.Flags().BoolVarP(&yes, "yes", "y", false, "don't ask") }))
	c.AddCommand(cmd("download [<tag>]", "Fetch the files of a release", func(_ *cobra.Command, args []string) error {
		repo, err := a.base()
		if err != nil {
			return err
		}
		if len(args) == 0 && len(patterns) == 0 && archive == "" {
			return bad("name a tag, or --pattern or --archive for the latest release")
		}
		m, err := a.release(repo, first(args))
		if err != nil {
			return err
		}
		type item struct{ name, url string }
		var get []item
		if archive != "" {
			u := str(m, map[string]string{"zip": "zipball_url", "tar.gz": "tarball_url"}[archive])
			if u == "" {
				return bad("--archive is zip or tar.gz")
			}
			get = append(get, item{path.Base(repo) + "-" + strings.TrimPrefix(str(m, "tag_name"), "v") + "." + archive, u})
		} else {
			for _, x := range objs(m, "assets") {
				n := str(x, "name")
				if len(patterns) > 0 && !slices.ContainsFunc(patterns, func(p string) bool { ok, _ := path.Match(p, n); return ok }) {
					continue
				}
				get = append(get, item{n, str(x, "url")})
			}
		}
		if len(get) == 0 {
			return errors.New("no file matches")
		}
		if out != "" && len(get) > 1 {
			return bad("--output is for one file, and %d match", len(get))
		}
		for _, x := range get {
			// A name from the server never leads out of the directory.
			to := filepath.Join(dir, filepath.Base(filepath.FromSlash(x.name)))
			if out != "" {
				to = filepath.Join(dir, out)
			}
			if err := a.fetch(x.url, to, out == "-", clobber, skip); err != nil {
				return err
			}
		}
		return nil
	}, func(c *cobra.Command) {
		f := c.Flags()
		f.StringSliceVarP(&patterns, "pattern", "p", nil, "only files that match this `pattern`")
		f.StringVarP(&archive, "archive", "A", "", "the source code, as zip or tar.gz")
		f.StringVarP(&dir, "dir", "D", ".", "put them into this `directory`")
		f.StringVarP(&out, "output", "O", "", "write to this `file`, or - for standard output")
		f.BoolVar(&clobber, "clobber", false, "replace files that are there")
		f.BoolVar(&skip, "skip-existing", false, "leave files that are there alone")
	}))
	return c
}

func yes2(m M, k string) bool { return yes(m, k) }

func size(n int64) string {
	u := []string{"B", "KiB", "MiB", "GiB", "TiB"}
	f, i := float64(n), 0
	for f >= 1024 && i < len(u)-1 {
		f, i = f/1024, i+1
	}
	if i == 0 {
		return fmt.Sprintf("%d B", n)
	}
	return fmt.Sprintf("%.2f %s", f, u[i])
}

// fetch downloads a file.
func (a *app) fetch(u, to string, std, clobber, skip bool) error {
	flag := os.O_WRONLY | os.O_CREATE | os.O_EXCL
	if clobber {
		flag = os.O_WRONLY | os.O_CREATE | os.O_TRUNC
	}
	if !std {
		if _, err := os.Stat(to); err == nil && !clobber {
			if skip {
				return nil
			}
			return fmt.Errorf("%s is there already; use --clobber to replace it or --skip-existing to leave it", to)
		}
	}
	x, err := a.send("GET", u, nil, http.Header{"Accept": {"application/octet-stream"}})
	if err != nil {
		return err
	}
	defer x.Body.Close()
	if x.StatusCode != 200 {
		return a.fail(x)
	}
	if std {
		_, err = io.Copy(a.out, x.Body)
		return err
	}
	if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(to, flag, 0o644)
	if err != nil {
		return err
	}
	if _, err := io.Copy(f, x.Body); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// attach uploads files to a release. "file#label" gives a label.
func (a *app) attach(m M, files []string, clobber bool) error {
	have := map[string]string{}
	for _, x := range objs(m, "assets") {
		have[str(x, "name")] = str(x, "url")
	}
	var all []string
	for _, f := range files {
		p, label, _ := strings.Cut(f, "#")
		l, _ := filepath.Glob(p)
		if len(l) == 0 {
			return fmt.Errorf("there is no file %s", p)
		}
		for _, x := range l {
			if label != "" {
				x += "#" + label
			}
			all = append(all, x)
		}
	}
	up, _, _ := strings.Cut(str(m, "upload_url"), "{")
	for _, x := range all {
		p, label, _ := strings.Cut(x, "#")
		n := filepath.Base(p)
		if u := have[n]; u != "" {
			if !clobber {
				return fmt.Errorf("the release has a file %s already; use --clobber to replace it", n)
			}
			if err := a.do("DELETE", u, nil, nil); err != nil {
				return err
			}
		}
		f, err := os.Open(p)
		if err != nil {
			return err
		}
		q := url.Values{"name": {n}}
		if label != "" {
			q.Set("label", label)
		}
		r, err := a.send("POST", up+"?"+q.Encode(), f, http.Header{"Content-Type": {or(mime.TypeByExtension(path.Ext(n)), "application/octet-stream")}})
		f.Close()
		if err != nil {
			return err
		}
		if r.StatusCode >= 300 {
			err = a.fail(r)
		}
		r.Body.Close()
		if err != nil {
			return err
		}
		a.note("Uploaded %s", n)
	}
	return nil
}

// releaseEdit makes a release or changes one.
func (a *app) releaseEdit(fresh bool) *cobra.Command {
	var title, notes, file, target, category, start, tag string
	var draft, pre, gen, latest, fromTag, verify, noEmpty bool
	use, short := "create [<tag>] [<files>...]", "Publish a release"
	if !fresh {
		use, short = "edit <tag>", "Change a release"
	}
	c := cmd(use, short, func(c *cobra.Command, args []string) error {
		repo, err := a.base()
		if err != nil {
			return err
		}
		f := c.Flags()
		t := first(args)
		if t == "" {
			if t, err = a.question("Which tag?", ""); err != nil || t == "" {
				return bad("name a tag")
			}
		}
		in := M{}
		if f.Changed("title") {
			in["name"] = title
		}
		if file != "" {
			if in["body"], err = a.file(file); err != nil {
				return err
			}
		} else if f.Changed("notes") {
			in["body"] = notes
		}
		if fromTag {
			if in["body"], err = git("for-each-ref", "--format=%(contents)", "refs/tags/"+t); err != nil {
				return err
			}
		}
		if f.Changed("draft") {
			in["draft"] = draft
		}
		if f.Changed("prerelease") {
			in["prerelease"] = pre
		}
		if f.Changed("latest") {
			in["make_latest"] = fmt.Sprint(latest)
		}
		if target != "" {
			in["target_commitish"] = target
		}
		if category != "" {
			in["discussion_category_name"] = category
		}
		if verify {
			var m M
			if err := a.get("repos/"+repo+"/git/ref/tags/"+escPath(t), &m); err != nil {
				return fmt.Errorf("the tag %s isn't in %s", t, repo)
			}
		}
		if !fresh {
			if tag != "" {
				in["tag_name"] = tag
			}
			m, err := a.release(repo, t)
			if err != nil {
				return err
			}
			var r M
			if err := a.do("PATCH", "repos/"+repo+"/releases/"+str(m, "id"), in, &r); err != nil {
				return err
			}
			fmt.Fprintln(a.out, str(r, "html_url"))
			return nil
		}
		in["tag_name"] = t
		if gen {
			in["generate_release_notes"] = true
			if start != "" {
				in["previous_tag_name"] = start
			}
		}
		if _, ok := in["body"]; !ok && !gen {
			if !a.ask {
				return bad("--generate-notes, --notes or --notes-file is needed when nobody can be asked")
			}
			if y, _ := a.question("Write the notes from the merged pull requests? [Y/n]", "y"); strings.HasPrefix(strings.ToLower(y), "y") {
				in["generate_release_notes"] = true
			} else if in["body"], err = a.edit(""); err != nil {
				return err
			}
		}
		files := []string{}
		if len(args) > 1 {
			files = args[1:]
		}
		if len(files) > 0 {
			in["draft"] = true // published when the files are there
		}
		var m M
		if err := a.do("POST", "repos/"+repo+"/releases", in, &m); err != nil {
			return err
		}
		if len(files) > 0 {
			if err := a.attach(m, files, false); err != nil {
				a.do("DELETE", "repos/"+repo+"/releases/"+str(m, "id"), nil, nil)
				return err
			}
			if !draft {
				in := M{"draft": false}
				if f.Changed("latest") {
					in["make_latest"] = fmt.Sprint(latest)
				}
				if err := a.do("PATCH", "repos/"+repo+"/releases/"+str(m, "id"), in, &m); err != nil {
					return err
				}
			}
		}
		fmt.Fprintln(a.out, str(m, "html_url"))
		return nil
	}, func(c *cobra.Command) {
		f := c.Flags()
		f.StringVarP(&title, "title", "t", "", "`title` of the release")
		f.StringVarP(&notes, "notes", "n", "", "`text` of the notes")
		f.StringVarP(&file, "notes-file", "F", "", "read the notes from a `file`, or - for standard input")
		short := []string{"d", "p"}
		if !fresh {
			short = []string{"", ""}
		}
		f.BoolVarP(&draft, "draft", short[0], false, "keep it a draft")
		f.BoolVarP(&pre, "prerelease", short[1], false, "it isn't ready for everybody")
		f.BoolVar(&latest, "latest", true, "call it the latest, or with =false don't")
		f.StringVar(&target, "target", "", "make the tag at this `branch` or commit")
		f.StringVar(&category, "discussion-category", "", "start a discussion in this `category`")
		f.BoolVar(&verify, "verify-tag", false, "stop if the tag isn't there")
		if fresh {
			f.BoolVar(&gen, "generate-notes", false, "write the notes from the merged pull requests")
			f.StringVar(&start, "notes-start-tag", "", "with --generate-notes, start after this `tag`")
			f.BoolVar(&fromTag, "notes-from-tag", false, "use the message of the tag")
			f.BoolVar(&noEmpty, "fail-on-no-commits", false, "")
			f.MarkHidden("fail-on-no-commits")
		} else {
			f.StringVar(&tag, "tag", "", "the new `name` of the tag")
		}
	})
	if fresh {
		c.Aliases = []string{"new"}
	}
	return c
}
