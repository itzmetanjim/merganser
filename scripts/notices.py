#!/usr/bin/env python3
"""Writes THIRD_PARTY.md: whose work is in the programs, and under which terms.

Run it from the top of the repository after a change of go.mod or of the files
in internal/web/assets/vendor."""
import json, os, re, subprocess

def kind(t):
    """The kinds of terms that a file names. Some hold those of several parts."""
    low, l = re.sub(r"\s+", " ", t.lower()), []
    for name, sign in [("MIT", "permission is hereby granted, free of charge"), ("Apache-2.0", "apache license"), ("BSD", "redistribution and use in source and binary forms"),
                       ("ISC", "permission to use, copy, modify, and"), ("MPL-2.0", "mozilla public license"), ("OFL-1.1", "sil open font license")]:
        if sign in low:
            l.append(name)
    if not l:
        raise SystemExit("unknown terms:\n" + t[:400])
    return ", ".join(l)

dec = json.JSONDecoder()
out = subprocess.run(["go", "list", "-deps", "-json=Module", "./cmd/..."], check=True, capture_output=True, text=True).stdout
mods, at = {}, 0
while at < len(out):
    o, at = dec.raw_decode(out, at)
    while at < len(out) and out[at].isspace():
        at += 1
    m = o.get("Module")
    if m and not m.get("Main"):
        mods[m["Path"]] = m
rows, texts = [], {}
def add(what, version, where, text):
    text = "\n".join(l.rstrip() for l in text.replace("\r", "").strip().split("\n"))
    rows.append((what, version, kind(text), where))
    texts.setdefault(text, []).append(what)
go = subprocess.run(["go", "env", "GOROOT", "GOVERSION"], check=True, capture_output=True, text=True).stdout.split()
add("Go standard library", go[1].removeprefix("go"), "https://go.dev", open(go[0] + "/LICENSE").read())
for p, m in sorted(mods.items()):
    fs = [f for f in sorted(os.listdir(m["Dir"])) if re.match(r"(?i)^(un)?licen[cs]e|^copying|^notice", f)]
    if not fs:
        raise SystemExit("no terms in " + p)
    t = "\n\n".join(open(os.path.join(m["Dir"], f), errors="replace").read().strip() for f in fs if os.path.isfile(os.path.join(m["Dir"], f)))
    add(p, m["Version"], "https://pkg.go.dev/" + p, t)
v = "internal/web/assets/vendor/"
for what, where, f in [("Hanken Grotesk", "https://github.com/marcologous/hanken-grotesk", "fonts/hanken-grotesk-LICENSE.txt"), ("Commit Mono", "https://github.com/eigilnikolajsen/commit-mono", "fonts/commit-mono-LICENSE.txt"),
                       ("Lucide icons", "https://lucide.dev", "icons-LICENSE.txt"), ("KaTeX", "https://katex.org", "katex/LICENSE"), ("Mermaid", "https://mermaid.js.org", "mermaid-LICENSE.txt")]:
    add(what, "", where, open(v + f).read())
for what, version, where, f in json.load(open("scripts/notices.json")):
    add(what, version, where, open("scripts/" + f).read())
with open("THIRD_PARTY.md", "w") as f:
    f.write("# Whose work is in here\n\nMade by `scripts/notices.py`. The full terms are below the list.\n\n| What | Version | Terms |\n| --- | --- | --- |\n")
    for what, version, k, where in rows:
        f.write(f"| [{what}]({where}) | {version} | {k} |\n")
    for t, l in texts.items():
        f.write("\n## " + ", ".join(l) + "\n\n```text\n" + t + "\n```\n")
