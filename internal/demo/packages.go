package demo

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"strings"
	"time"

	"github.com/itzmetanjim/merganser/internal/core"
)

// packages publishes two that work: a library for npm and a file with data.
func (d *Demo) packages() {
	if !d.S.Cfg.Components.Packages {
		return
	}
	m := d.as("mira")
	readme := "# tide-chart\n\nDraws the tide as an SVG path, in a browser or on a server.\n\n```js\nimport { path } from \"@harbor/tide-chart\";\nsvg.innerHTML = `<path d=\"${path(heights, { width: 600, height: 180 })}\"/>`;\n```\n"
	code := "export function path(l, { width, height }) {\n  const top = Math.max(...l), all = top - Math.min(...l) || 1;\n  return \"M\" + l.map((h, i) => `${(i / (l.length - 1) * width).toFixed(1)} ${((top - h) / all * height).toFixed(1)}`).join(\"L\");\n}\n"
	p := got[*core.Package](d)(d.S.PublishTo(m, d.Org, "npm", "tide-chart", d.Tidepool))
	if d.err != nil {
		return
	}
	for i, v := range []string{"0.1.0", "0.2.0"} {
		ago(float64(30 - 20*i))
		js := map[string]any{"name": "@harbor/tide-chart", "version": v, "description": "Draws the tide as an SVG path", "type": "module", "main": "index.js", "license": "MIT", "repository": map[string]any{"type": "git", "url": "git+" + d.S.Cfg.CloneHTTP(d.Tidepool.Full())}}
		b, _ := json.MarshalIndent(js, "", "  ")
		var z bytes.Buffer
		g := gzip.NewWriter(&z)
		t := tar.NewWriter(g)
		for _, f := range [][2]string{{"package.json", string(b)}, {"index.js", code}, {"README.md", readme}} {
			t.WriteHeader(&tar.Header{Name: "package/" + f[0], Mode: 0o644, Size: int64(len(f[1])), ModTime: time.Unix(0, 0)})
			t.Write([]byte(f[1]))
		}
		t.Close()
		g.Close()
		f := got[*core.PackageFile](d)(d.S.StoreFile(m, "tide-chart-"+v+".tgz", &z, false))
		x := &core.PackageVersion{Version: v}
		x.Meta.V.Desc, x.Meta.V.License, x.Meta.V.Readme = "Draws the tide as an SVG path", "MIT", readme
		x.Meta.V.Data, _ = json.Marshal(js)
		d.check(d.S.AddVersion(m, p, x, f))
		d.check(d.S.EditPackage(m, p, func(pm *core.PackageMeta) { pm.Tags["latest"] = v }))
		if d.err != nil {
			return
		}
	}
	ago(9)
	o := d.as("oyelaran")
	q := got[*core.Package](d)(d.S.PublishTo(o, d.Org, "generic", "gauge-readings", d.Kelp))
	if d.err != nil {
		return
	}
	csv := "time,station,metres\n" + strings.Join([]string{"2026-01-01T00:00Z,greywater,3.41", "2026-01-01T01:00Z,greywater,2.87", "2026-01-01T02:00Z,greywater,2.12", "2026-01-01T03:00Z,greywater,1.44"}, "\n") + "\n"
	f := got[*core.PackageFile](d)(d.S.StoreFile(o, "greywater-2026.csv", strings.NewReader(csv), false))
	x := &core.PackageVersion{Version: "2026.1"}
	x.Meta.V.Desc = "Hourly readings of the gauges, for fitting"
	d.check(d.S.AddVersion(o, q, x, f))
}

// weak warns of a made-up package.
func (d *Demo) weak() {
	if !d.S.Cfg.Components.Dependencies {
		return
	}
	ago(4)
	head, _ := d.S.Git(d.Kelp).Branch("main")
	a := &core.Alert{Kind: "dependency", Key: "uv.lock\x00gaugefile\x00demo", Title: "gaugefile runs code that a reading hides", Severity: "high", Path: "uv.lock", CommitID: head, Ref: "refs/heads/main"}
	a.Data.V = map[string]any{"ecosystem": "pip", "package": "gaugefile", "version": "0.4.1", "range": "< 0.4.3", "patched": "0.4.3", "scope": "runtime", "ids": []any{"GHSA-demo-demo-demo"}, "ghsa": "GHSA-demo-demo-demo", "description": "A station name that starts with `=` is passed to `eval`. Whoever can edit a file with readings can run anything as the person who opens it.\n\nThis weakness and the package are made up, like everything else in the sample."}
	got[*core.Alert](d)(d.S.FoundAlert(d.as("oyelaran"), d.Kelp, a))
}
