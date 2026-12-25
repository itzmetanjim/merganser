package web

import (
	"strings"

	"github.com/itzmetanjim/merganser/internal/core"
)

// register names every page. More precise patterns win over general ones, so
// the order doesn't matter.
func (w *Web) register() {
	// Files that belong to the pages themselves.
	w.get("/assets/{hash}/{name*}", w.asset)
	w.get("/avatars/u/{id}", w.userAvatar)
	w.get("/avatars/e/{name}", w.nameAvatar)
	w.get("/emoji/{name}", w.emojiImage)
	w.get("/logo", w.logo)
	w.get("/favicon.ico", redirect("/logo"))
	w.get("/opensearch.xml", w.opensearch)
	w.get("/robots.txt", w.robots)

	// Coming and going.
	w.get("/login", w.loginForm)
	w.post("/login", w.login)
	w.get("/login/code", w.codeForm)
	w.post("/login/code", w.code)
	w.post("/login/passkey/ask", w.passkeyAsk)
	w.post("/login/passkey/check", w.passkeyCheck)
	w.get("/login/with/{provider}", w.outside)
	w.get("/login/with/{provider}/callback", w.outsideBack)
	w.post("/logout", w.logout)
	w.get("/join", w.joinForm)
	w.post("/join", w.join)
	w.get("/invite/{code}", w.joinForm)
	w.post("/invite/{code}", w.join)
	w.get("/password/reset", w.resetForm)
	w.post("/password/reset", w.reset)
	w.get("/password/reset/{code}", w.resetForm)
	w.post("/password/reset/{code}", w.reset)
	w.get("/account/verify/{code}", w.verify)
	w.get("/login/oauth/authorize", Signed(w.oauthForm))
	w.post("/login/oauth/authorize", Signed(w.oauth))
	w.post("/login/oauth/access_token", w.oauthToken)
	w.post("/login/device/code", w.deviceCode)
	w.get("/login/device", Signed(w.deviceForm))
	w.post("/login/device", Signed(w.device))
	w.get("/login/device/confirm", Signed(w.deviceConfirm))
	w.get("/login/device/done", Signed(w.deviceDone))

	// The instance.
	w.get("/", w.home)
	w.get("/explore", w.explore)
	w.get("/topics/{topic}", w.explore)
	w.get("/search", w.search)
	w.get("/issues", w.myIssues(false))
	w.get("/pulls", w.myIssues(true))
	w.get("/notifications", Signed(w.notifications))
	w.post("/notifications", Signed(w.noteAct))
	w.get("/new", Signed(w.newRepoForm))
	w.post("/new", Signed(w.newRepo))
	w.get("/organizations/new", Signed(w.newOrgForm))
	w.post("/organizations/new", Signed(w.newOrg))
	w.get("/help", w.help)
	w.get("/help/api", w.helpAPI)
	w.get("/about", w.aboutPage)
	w.post("/preview", Signed(w.preview))
	w.post("/upload", Signed(w.upload))
	w.get("/files/{token}/{name}", w.uploaded)

	// Code.
	w.rget("", w.repoHome)
	w.rget("/tree/{rest*}", w.tree)
	w.rget("/blob/{rest*}", w.blob)
	w.rget("/raw/{rest*}", w.raw)
	w.rget("/blame/{rest*}", w.blame)
	w.rget("/commits", w.commits)
	w.rget("/commits/{rest*}", w.commits)
	w.rget("/commit/{id}", w.commit)
	w.rpost("/commit/{id}/comment", w.commitComment)
	w.rget("/branches", w.branches)
	w.rpost("/branches", w.newBranch)
	w.rpost("/branches/{act}", w.branchAct)
	w.rget("/tags", w.tags)
	w.rget("/archive/{rest*}", w.archive)
	w.rget("/find/{rest*}", w.findFile)
	w.rget("/lines/{id}/{rest*}", w.lines)
	w.rget("/activity", w.activity)
	w.rget("/deployments", w.deployments)
	w.rget("/deployments/{env}", w.deployments)
	for _, k := range []string{"edit", "new", "delete", "upload"} {
		w.InRepo("GET", "/"+k+"/{rest*}", core.Read, Signed(w.editForm(k)))
		w.rpost("/"+k+"/{rest*}", w.saveEdit(k))
	}
	w.rpost("/star", w.star)
	w.rpost("/watch", w.watch)
	w.rget("/stargazers", w.people("stargazers"))
	w.rget("/watchers", w.people("watchers"))
	w.rget("/forks", w.forks)
	w.InRepo("GET", "/fork", core.Read, Signed(w.forkForm))
	w.rpost("/fork", w.fork)
	w.rpost("/sync", w.syncFork)

	// Talking.
	w.rpost("/react", w.react)
	w.rpost("/comments/{id}/{act}", w.commentAct)
	w.rget("/edits/{kind}/{id}", w.history)

	// Issues.
	w.rget("/issues", w.issueList(false))
	w.InRepo("GET", "/issues/new", core.Read, Signed(w.issueNew))
	w.InRepo("GET", "/issues/new/choose", core.Read, Signed(w.issueNew))
	w.rpost("/issues", w.issueCreate)
	w.rpost("/issues/bulk", w.bulk)
	w.rget("/issues/{n}", w.issueView)
	w.rpost("/issues/{n}/{act}", w.issueAct)
	w.rget("/labels", w.labels)
	w.rget("/labels/{name}", w.labelView)
	w.rpost("/labels", w.labelSave)
	w.rget("/milestones", w.milestones)
	w.InRepo("GET", "/milestones/new", core.Triage, w.milestoneForm)
	w.rpost("/milestones/new", w.milestoneSave)
	w.InRepo("GET", "/milestones/{n}/edit", core.Triage, w.milestoneForm)
	w.rpost("/milestones/{n}/edit", w.milestoneSave)
	w.rget("/milestone/{n}", w.milestone)

	// Pull requests.
	w.rget("/pulls", w.issueList(true))
	w.rpost("/pulls", w.pullCreate)
	w.rget("/compare", w.compare)
	w.rget("/compare/{rest*}", w.compare)
	w.rget("/pull/{n}", func(p *Page) error {
		if strings.Contains(p.V("n"), ".") {
			return w.pullText(p)
		}
		return w.pullView(p)
	})
	w.rget("/pull/{n}/commits", w.pullCommits)
	w.rget("/pull/{n}/checks", w.pullChecks)
	w.rget("/pull/{n}/files", w.pullFiles)
	w.rget("/pull/{n}/files/{range}", w.pullFiles)
	w.rget("/pull/{n}/commits/{range}", w.pullFiles)
	w.rpost("/pull/{n}/{act}", w.pullAct)
	w.rpost("/pull/{n}/reviews/{id}/{act}", w.reviewAct)
	w.rget("/queue/{rest*}", w.queue)
	w.rget("/runs/{id}", w.checkRun)
}
