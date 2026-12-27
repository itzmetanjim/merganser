package server

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"strings"
	"testing"

	"github.com/itzmetanjim/merganser/internal/core"
	"github.com/itzmetanjim/merganser/internal/db"
	"github.com/itzmetanjim/merganser/internal/testkit"
)

type answer struct {
	code int
	body string
	h    http.Header
}

// call asks a registry for something.
func (f *forge) call(token, method, path string, body []byte, kv ...string) answer {
	f.Helper()
	if !strings.HasPrefix(path, "http") {
		path = f.url + path
	}
	q, _ := http.NewRequest(method, path, bytes.NewReader(body))
	if token != "" {
		q.SetBasicAuth("x", token)
	}
	for i := 0; i < len(kv); i += 2 {
		q.Header.Set(kv[i], kv[i+1])
	}
	r, err := http.DefaultClient.Do(q)
	if err != nil {
		f.Fatal(err)
	}
	defer r.Body.Close()
	b, _ := io.ReadAll(r.Body)
	return answer{r.StatusCode, string(b), r.Header}
}

func (f *forge) want(what string, a answer, code int, has ...string) {
	f.Helper()
	if a.code != code {
		f.Errorf("%s gave %d, not %d: %.300s", what, a.code, code, a.body)
	}
	for _, s := range has {
		if !strings.Contains(a.body, s) {
			f.Errorf("%s has no %q: %.900s", what, s, a.body)
		}
	}
}

func (f *forge) key(u *core.User, scopes ...string) string {
	f.Helper()
	return testkit.Token(f.T, f.x.S, u, scopes...)
}

func TestContainers(t *testing.T) {
	f := plant(t, nil)
	eve, _ := testkit.User(t, f.x.S, "eve")
	tok, other, read := f.key(f.u, "write:packages", "delete:packages"), f.key(eve, "write:packages"), f.key(f.u, "read:packages")
	dig := func(b []byte) string { s := sha256.Sum256(b); return "sha256:" + hex.EncodeToString(s[:]) }
	f.want("an anonymous ping", f.call("", "GET", "/v2/", nil), 401, "UNAUTHORIZED")
	f.want("a ping", f.call(tok, "GET", "/v2/", nil), 200)
	if h := f.call("", "GET", "/v2/ada/app/tags/list", nil).h.Get("WWW-Authenticate"); h != `Bearer realm="`+f.url+`/v2/token",service="127.0.0.1",scope="repository:ada/app:pull"` {
		t.Error("challenge", h)
	}
	f.want("a token", f.call(tok, "GET", "/v2/token?service=x", nil), 200, tok)
	f.want("a token for nobody", f.call("", "GET", "/v2/token?service=x", nil), 200, `"anonymous"`)
	f.want("someone else's upload", f.call(other, "POST", "/v2/ada/app/blobs/uploads/", nil), 403)
	f.want("an upload with a reading token", f.call(read, "POST", "/v2/ada/app/blobs/uploads/", nil), 403)
	// A layer in pieces.
	layer := bytes.Repeat([]byte("layer "), 5000)
	a := f.call(tok, "POST", "/v2/ada/app/blobs/uploads/", nil)
	f.want("the start", a, 202)
	at := a.h.Get("Location")
	a = f.call(tok, "PATCH", at, layer[:1000], "Content-Range", "0-999")
	f.want("a piece", a, 202)
	if a.h.Get("Range") != "0-999" {
		t.Error("range", a.h.Get("Range"))
	}
	f.want("a piece out of order", f.call(tok, "PATCH", at, layer[5000:6000], "Content-Range", "5000-5999"), 416)
	if a = f.call(tok, "GET", at, nil); a.code != 204 || a.h.Get("Range") != "0-999" {
		t.Error("state", a)
	}
	f.want("a wrong digest", f.call(tok, "PUT", at+"?digest="+dig([]byte("no")), layer[1000:]), 400, "DIGEST_INVALID")
	a = f.call(tok, "POST", "/v2/ada/app/blobs/uploads/", nil)
	at = a.h.Get("Location")
	f.call(tok, "PATCH", at, layer[:1000])
	a = f.call(tok, "PUT", at+"?digest="+dig(layer), layer[1000:])
	f.want("the end", a, 201)
	conf := []byte(`{"os":"linux","architecture":"arm64","config":{"Labels":{"org.opencontainers.image.licenses":"MIT"}}}`)
	f.want("one go", f.call(tok, "POST", "/v2/ada/app/blobs/uploads/?digest="+dig(conf), conf), 201)
	man := func(extra string) []byte {
		return []byte(fmt.Sprintf(`{"schemaVersion":2,"mediaType":"application/vnd.oci.image.manifest.v1+json","config":{"mediaType":"application/vnd.oci.image.config.v1+json","digest":"%s","size":%d},"layers":[{"mediaType":"application/vnd.oci.image.layer.v1.tar","digest":"%s","size":%d}]%s}`, dig(conf), len(conf), dig(layer), len(layer), extra))
	}
	m := man("")
	const oci = "application/vnd.oci.image.manifest.v1+json"
	f.want("a manifest with a missing layer", f.call(tok, "PUT", "/v2/ada/app/manifests/x", bytes.ReplaceAll(m, []byte(dig(layer)), []byte(dig([]byte("gone")))), "Content-Type", oci), 404, "MANIFEST_BLOB_UNKNOWN")
	f.want("a manifest", f.call(tok, "PUT", "/v2/ada/app/manifests/1.0", m, "Content-Type", oci), 201)
	f.want("another tag", f.call(tok, "PUT", "/v2/ada/app/manifests/latest", m, "Content-Type", oci), 201)
	index := []byte(fmt.Sprintf(`{"schemaVersion":2,"mediaType":"application/vnd.oci.image.index.v1+json","manifests":[{"mediaType":"%s","digest":"%s","size":%d,"platform":{"os":"linux","architecture":"arm64"}}]}`, oci, dig(m), len(m)))
	f.want("an index", f.call(tok, "PUT", "/v2/ada/app/manifests/multi", index), 201)
	sig := man(fmt.Sprintf(`,"artifactType":"application/example.sig","subject":{"mediaType":"%s","digest":"%s","size":%d}`, oci, dig(m), len(m)))
	if a = f.call(tok, "PUT", "/v2/ada/app/manifests/"+dig(sig), sig); a.code != 201 || a.h.Get("OCI-Subject") != dig(m) {
		t.Error("a signature", a)
	}
	f.want("referrers", f.call(tok, "GET", "/v2/ada/app/referrers/"+dig(m)+"?artifactType=application/example.sig", nil), 200, dig(sig))
	f.want("tags", f.call(tok, "GET", "/v2/ada/app/tags/list?n=2", nil), 200, `["1.0","latest"]`)
	f.want("more tags", f.call(tok, "GET", "/v2/ada/app/tags/list?n=2&last=latest", nil), 200, `["multi"]`)
	if a = f.call(tok, "GET", "/v2/ada/app/manifests/1.0", nil); a.body != string(m) || a.h.Get("Docker-Content-Digest") != dig(m) || a.h.Get("Content-Type") != oci {
		t.Error("the manifest came back as", a)
	}
	if a = f.call(tok, "GET", "/v2/ada/app/blobs/"+dig(layer), nil, "Range", "bytes=6-10"); a.code != 206 || a.body != "layer" {
		t.Error("a range", a)
	}
	// It is private, and says so only to those who sign in.
	f.want("nobody's look", f.call("", "GET", "/v2/ada/app/manifests/1.0", nil), 401)
	f.want("someone else's look", f.call(other, "GET", "/v2/ada/app/manifests/1.0", nil), 404)
	p, err := db.One[core.Package](f.ctx, f.x.S.DB, "WHERE t.name='app'")
	if err != nil || p.Visibility != "private" || p.Meta.V.License != "MIT" {
		t.Fatal(p, err)
	}
	// Taking a layer from there needs to be able to read it.
	a = f.call(other, "POST", "/v2/eve/copy/blobs/uploads/?from=ada/app&mount="+dig(layer), nil)
	f.want("a mount by someone else", a, 202)
	p.Visibility = "public"
	db.Save(f.ctx, f.x.S.DB, p, "visibility")
	f.want("a mount", f.call(other, "POST", "/v2/eve/copy/blobs/uploads/?from=ada/app&mount="+dig(layer), nil), 201)
	f.want("a public image", f.call("", "GET", "/v2/ada/app/manifests/1.0", nil), 200)
	// The API.
	a = f.call("", "GET", "/api/v3/users/ada/packages/container/app/versions", nil, "Authorization", "token "+tok)
	f.want("versions", a, 200, `"tags":["1.0","latest"]`, `"name":"`+dig(sig))
	var vs []struct {
		ID   int64
		Name string
	}
	json.Unmarshal([]byte(a.body), &vs)
	var id int64
	for _, v := range vs {
		if v.Name == dig(m) {
			id = v.ID
		}
	}
	one := fmt.Sprintf("/api/v3/user/packages/container/app/versions/%d", id)
	f.want("deleting without the scope", f.call("", "DELETE", one, nil, "Authorization", "token "+read), 403)
	f.want("deleting", f.call("", "DELETE", one, nil, "Authorization", "token "+tok), 204)
	f.want("the deleted one", f.call(tok, "GET", "/v2/ada/app/manifests/"+dig(m), nil), 404, "MANIFEST_UNKNOWN")
	f.want("its tag", f.call(tok, "GET", "/v2/ada/app/tags/list", nil), 200, `["multi"]`)
	f.want("restoring", f.call("", "POST", one+"/restore", nil, "Authorization", "token "+tok), 204)
	f.want("the restored one", f.call(tok, "GET", "/v2/ada/app/manifests/"+dig(m), nil), 200)
	f.want("deleting all", f.call("", "DELETE", "/api/v3/user/packages/container/app", nil, "Authorization", "token "+tok), 204)
	f.want("after that", f.call(tok, "GET", "/v2/ada/app/manifests/multi", nil), 404)
	f.want("bringing it back", f.call("", "POST", "/api/v3/user/packages/container/app/restore", nil, "Authorization", "token "+tok), 204)
	f.want("then", f.call(tok, "GET", "/v2/ada/app/manifests/multi", nil), 200)
}

func nupkg(t *testing.T, id, version string) []byte {
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	w, _ := z.Create(id + ".nuspec")
	fmt.Fprintf(w, `<?xml version="1.0"?><package xmlns="http://schemas.microsoft.com/packaging/2013/05/nuspec.xsd"><metadata><id>%s</id><version>%s</version><authors>Ada</authors><description>Tides</description><license type="expression">MIT</license><dependencies><group targetFramework="net8.0"><dependency id="Other" version="[1.0.0, )" /></group></dependencies></metadata></package>`, id, version)
	z.Close()
	return b.Bytes()
}

func TestNuGet(t *testing.T) {
	f := plant(t, nil)
	tok := f.key(f.u, "write:packages", "delete:packages")
	push := func(id, version string) answer {
		var b bytes.Buffer
		m := multipart.NewWriter(&b)
		w, _ := m.CreateFormFile("package", "package.nupkg")
		w.Write(nupkg(t, id, version))
		m.Close()
		return f.call("", "PUT", "/_registry/nuget/ada/", b.Bytes(), "X-NuGet-ApiKey", tok, "Content-Type", m.FormDataContentType())
	}
	f.want("pushing", push("Tide.Kit", "1.0"), 201)
	f.want("pushing 1.0.0.0", push("tide.kit", "1.0.0.0"), 409)
	f.want("pushing a test version", push("Tide.Kit", "1.1.0-Beta"), 201)
	f.want("pushing rubbish", f.call("", "PUT", "/_registry/nuget/ada/", []byte("rubbish"), "X-NuGet-ApiKey", tok), 400)
	a := f.call(tok, "GET", "/_registry/nuget/ada/index.json", nil)
	var idx struct {
		Resources []struct {
			ID   string `json:"@id"`
			Type string `json:"@type"`
		}
	}
	json.Unmarshal([]byte(a.body), &idx)
	at := map[string]string{}
	for _, r := range idx.Resources {
		at[r.Type] = r.ID
	}
	f.want("versions", f.call(tok, "GET", at["PackageBaseAddress/3.0.0"]+"tide.kit/index.json", nil), 200, `["1.0.0","1.1.0-beta"]`)
	f.want("the description", f.call(tok, "GET", at["PackageBaseAddress/3.0.0"]+"tide.kit/1.0.0/tide.kit.nuspec", nil), 200, "<id>Tide.Kit</id>")
	if a := f.call(tok, "GET", at["PackageBaseAddress/3.0.0"]+"tide.kit/1.1.0-beta/tide.kit.1.1.0-beta.nupkg", nil); a.code != 200 || a.body != string(nupkg(t, "Tide.Kit", "1.1.0-Beta")) {
		t.Error("the package came back as something else", a.code)
	}
	f.want("registration", f.call(tok, "GET", at["RegistrationsBaseUrl/3.6.0"]+"tide.kit/index.json", nil), 200, `"targetFramework":"net8.0"`, `"range":"[1.0.0, )"`, `"upper":"1.1.0-Beta"`)
	f.want("search", f.call(tok, "GET", at["SearchQueryService"]+"?q=tide", nil), 200, `"totalHits":1`, `"version":"1.0.0"`)
	f.want("search with test versions", f.call(tok, "GET", at["SearchQueryService"]+"?q=&prerelease=true", nil), 200, `"version":"1.1.0-Beta"`)
	f.want("nobody", f.call("", "GET", at["PackageBaseAddress/3.0.0"]+"tide.kit/index.json", nil), 401)
	f.want("deleting", f.call("", "DELETE", "/_registry/nuget/ada/Tide.Kit/1.1.0-beta", nil, "X-NuGet-ApiKey", tok), 204)
	f.want("after that", f.call(tok, "GET", at["PackageBaseAddress/3.0.0"]+"tide.kit/index.json", nil), 200, `["1.0.0"]`)
}

func TestPackageAccess(t *testing.T) {
	f := plant(t, nil)
	org, err := f.x.S.CreateOrg(f.ctx, "lab", "Lab", "lab@example.com")
	if err != nil {
		t.Fatal(err)
	}
	r, err := f.x.S.CreateRepo(f.ctx, org, core.NewRepo{Name: "tools", Format: "sha256", Visibility: "private"})
	if err != nil {
		t.Fatal(err)
	}
	bob, _ := testkit.User(t, f.x.S, "bob")
	eve, _ := testkit.User(t, f.x.S, "eve")
	if _, err := f.x.S.SetMember(f.ctx, org, bob, "member", true); err != nil {
		t.Fatal(err)
	}
	adaT, bobT, eveT := f.key(f.u, "write:packages", "repo"), f.key(bob, "write:packages", "repo"), f.key(eve, "write:packages", "repo")
	const at = "/_registry/generic/lab/data/1/f.txt"
	f.want("a stranger", f.call(eveT, "PUT", at, []byte("x")), 403)
	f.want("a member", f.call(bobT, "PUT", at+"?repository="+f.url+"/lab/tools", []byte("x")), 201)
	f.want("another file", f.call(bobT, "PUT", strings.Replace(at, "f.txt", "g.txt", 1), []byte("y")), 201)
	f.want("a stranger's look", f.call(eveT, "GET", at, nil), 404)
	f.want("an owner's look", f.call(adaT, "GET", at, nil), 200, "x")
	p, _ := db.One[core.Package](f.ctx, f.x.S.DB, "WHERE t.name='data'")
	if p.RepoID != 0 {
		t.Error("a member who can only read the repository linked it")
	}
	f.want("linked by an owner", f.call(adaT, "PUT", "/_registry/generic/lab/linked/1/f.txt?repository="+f.url+"/lab/tools", []byte("x")), 201)
	p, _ = db.One[core.Package](f.ctx, f.x.S.DB, "WHERE t.name='linked'")
	if p.RepoID != r.ID || p.Visibility != "private" {
		t.Error("the link is missing", p)
	}
	f.want("a member of a linked one", f.call(bobT, "PUT", "/_registry/generic/lab/linked/2/f.txt", []byte("x")), 403)
	if l, _ := f.x.S.Packages(core.As(f.ctx, eve), org.ID, 0, ""); len(l) != 0 {
		t.Error("a stranger sees", len(l))
	}
	f.want("the page", f.call("", "GET", "/orgs/lab/packages/generic/package/linked", nil), 404)
}

func TestGoModules(t *testing.T) {
	f := plant(t, nil)
	r := f.repo("tide", "sha256", "go.mod", "module 127.0.0.1/ada/tide\n", "t.go", "package tide\n", "sub/go.mod", "module 127.0.0.1/ada/tide/sub\n", "sub/s.go", "package sub\n")
	g := f.x.S.Git(r)
	id, _ := g.Branch("main")
	for _, s := range []string{"v1.0.0", "v1.1.0-rc.1", "sub/v0.2.0", "v2.0.0", "nonsense"} {
		if err := g.UpdateRef(f.ctx, "refs/tags/"+s, id, "", "test"); err != nil {
			t.Fatal(err)
		}
	}
	const at = "/_registry/go/127.0.0.1/ada/tide"
	if a := f.call("", "GET", at+"/@v/list", nil); a.code != 200 || a.body != "v1.0.0\nv1.1.0-rc.1\n" {
		t.Error("list", a)
	}
	f.want("latest", f.call("", "GET", at+"/@latest", nil), 200, `"Version":"v1.0.0"`, `"Hash":"`+id)
	f.want("a folder", f.call("", "GET", at+"/sub/@latest", nil), 200, `"Version":"v0.2.0"`)
	f.want("a wrong major version", f.call("", "GET", at+"/v2/@v/v2.0.0.info", nil), 404, "calls itself")
	f.want("a branch", f.call("", "GET", at+"/@v/main.info", nil), 200, `"Version":"v1.1.0-rc.1"`)
	a := f.call("", "GET", at+"/@v/v1.0.0.zip", nil)
	z, err := zip.NewReader(strings.NewReader(a.body), int64(len(a.body)))
	if err != nil {
		t.Fatal(a.code, a.body)
	}
	names := ""
	for _, e := range z.File {
		names += e.Name + "\n"
	}
	if names != "127.0.0.1/ada/tide@v1.0.0/go.mod\n127.0.0.1/ada/tide@v1.0.0/t.go\n" {
		t.Error("the archive has", names)
	}
	f.want("somewhere else", f.call("", "GET", "/_registry/go/example.org/x/@latest", nil), 404)
	f.want("asking the page", f.call("", "GET", "/ada/tide/sub?go-get=1", nil), 200, "/ada/tide git ")
}

// Something is always called latest, and what was deleted can be found again.
func TestDeletedPackages(t *testing.T) {
	f := plant(t, nil)
	tok := f.key(f.u, "write:packages", "delete:packages")
	push := func(v, tag string) {
		t.Helper()
		b := fmt.Sprintf(`{"name":"@ada/duck","dist-tags":{%q:%q},"versions":{%q:{"name":"@ada/duck","version":%q}},"_attachments":{"d.tgz":{"data":"aGVsbG8="}}}`, tag, v, v, v)
		if a := f.call(tok, "PUT", "/_registry/npm/@ada%2fduck", []byte(b), "Content-Type", "application/json"); a.code > 201 {
			t.Fatal("publishing", v, a.code, a.body)
		}
	}
	latest := func(want string) {
		t.Helper()
		f.want("latest", f.call(tok, "GET", "/_registry/npm/@ada%2fduck", nil), 200, `"latest":"`+want+`"`)
	}
	id := func(v string) string {
		t.Helper()
		n, _ := f.x.S.DB.Int(f.ctx, "SELECT id FROM package_versions WHERE version=?", v)
		return fmt.Sprint(n)
	}
	push("1.9.0-rc.1", "next")
	latest("1.9.0-rc.1")
	for _, v := range []string{"1.9.0", "1.10.0", "1.2.7", "2.0.0-beta.1"} {
		push(v, map[bool]string{true: "beta", false: "latest"}[strings.Contains(v, "beta")])
	}
	latest("1.2.7")
	p := f.enter("ada")
	at := "/users/ada/packages/npm/package/duck"
	p.send(at, "do", "delete-version", "id", id("1.2.7"))
	latest("1.10.0")
	p.send(at, "do", "delete-version", "id", id("1.10.0"))
	latest("1.9.0")
	p.send(at, "do", "restore-version", "id", id("1.10.0"))
	latest("1.10.0")
	p.send(at, "do", "restore-version", "id", id("1.2.7"))
	latest("1.10.0")
	if strings.Contains(p.see("/ada?tab=packages", "duck"), "Bring back") {
		t.Error("nothing is deleted")
	}
	p.send(at, "do", "delete", "confirm", "duck")
	f.want("a deleted one", f.call(tok, "GET", "/_registry/npm/@ada%2fduck", nil), 404)
	p.see("/ada?tab=packages", "Bring back", at)
	testkit.User(t, f.x.S, "bo")
	if strings.Contains(f.enter("bo").see("/ada?tab=packages"), "Bring back") {
		t.Error("bo sees what ada deleted")
	}
	p.send(at, "do", "restore")
	latest("1.10.0")
	for _, v := range []string{"1.9.0-rc.1", "1.9.0", "1.10.0", "1.2.7", "2.0.0-beta.1"} {
		p.send(at, "do", "delete-version", "id", id(v))
	}
	p.see("/ada?tab=packages", "all its versions are deleted", at+"/versions")
	if code, to := p.get(at); code != 303 || !strings.HasSuffix(to, at+"/versions") {
		t.Error("the page of a package without versions:", code, to)
	}
	p.send(at, "do", "restore-version", "id", id("1.9.0"))
	latest("1.9.0")
}
