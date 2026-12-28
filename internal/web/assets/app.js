// Makes the pages quicker to use. Everything here has a plain way as well, so
// a page without this script still works.
"use strict";
(() => {
const $ = (s, e = document) => e.querySelector(s), $$ = (s, e = document) => [...e.querySelectorAll(s)];
const on = (type, sel, f, opt) => document.addEventListener(type, e => { const t = e.target.closest?.(sel); if (t) f(e, t); }, opt);
document.documentElement.classList.add("js");
const body = () => document.body, repo = () => body().dataset.repo || "";
const el = (tag, props = {}, ...kids) => { const x = Object.assign(document.createElement(tag), props); x.append(...kids); return x; };

// Asking the server.
async function ask(url, data, opt = {}) {
  const o = { headers: { "X-Requested-With": "fetch" }, ...opt };
  if (data !== undefined) { o.method = "POST"; o.body = data; }
  let r;
  try { r = await fetch(url, o); } catch { throw new Error("The server can't be reached. Check your connection and try again."); }
  const json = (r.headers.get("Content-Type") || "").includes("json");
  const v = json ? await r.json() : await r.text();
  if (!r.ok) {
    if (json && v.sure && await sure()) return ask(url, data, opt);
    if (json && v.secrets) {
      const why = await letIn(v.secrets);
      if (why) return ask(url, data, { ...opt, headers: { ...o.headers, "X-Allow-Secret": why } });
    }
    throw Object.assign(new Error((json && v.error) || "That didn't work (" + r.status + ")."), { quiet: json && (v.sure || v.secrets) });
  }
  return v;
}
// Some things need a fresh sign of who sits here. This asks for it, and says
// whether it came.
let asking = null;
function sure() {
  return asking ||= (async () => {
    const d = el("dialog", { className: "card ask sure" });
    const box = el("div", { className: "pad stack" }, el("h2", { textContent: "Confirm access" }));
    box.append(document.createRange().createContextualFragment(await ask("/login/confirm?" + new URLSearchParams({ return_to: location.pathname + location.search }))));
    $("form", box).append(el("button", { type: "button", className: "btn", textContent: "Cancel", onclick: () => d.close("") }));
    d.append(box);
    body().append(d);
    d.showModal();
    return new Promise(done => d.addEventListener("close", () => { d.remove(); done(d.returnValue === "yes"); }));
  })().finally(() => asking = null);
}
function go(to) {
  const u = new URL(to, location.href);
  if (u.pathname + u.search === location.pathname + location.search) {
    if (u.hash) history.replaceState(null, "", u.hash);
    location.reload();
  } else location.href = u.href;
}
function say(text, bad = true) {
  $$(".flash").forEach(x => x.remove());
  const x = el("div", { className: "flash js" + (bad ? " bad" : ""), role: "alert" }, el("span", { textContent: text })), d = $("dialog[open] .pad");
  if (d) d.prepend(x); else ($("#main") || body().firstChild).before(x);
  x.scrollIntoView({ block: "nearest" });
  if (!bad) setTimeout(() => x.remove(), 4000);
}
// What looks like a credential goes in only when somebody says why it may.
function letIn(l) {
  return new Promise(done => {
    const one = l.length === 1, it = one ? "it" : "them";
    const why = (value, name, help) => el("label", { className: "check" }, el("input", { type: "radio", name: "why", value, required: true }), el("span", {}, el("b", { textContent: name }), el("small", { textContent: help })));
    const no = el("button", { type: "button", className: "btn", textContent: "Go back and take " + it + " out", onclick: () => d.close("") });
    const f = el("form", { method: "dialog", className: "pad stack" },
      el("h2", { textContent: one ? "This looks like a credential" : "These look like credentials" }),
      el("ul", { className: "bullets" }, ...l.slice(0, 10).map(s => el("li", {}, s.name + " in ", el("code", { textContent: s.path }), ", line " + s.line)), ...(l.length > 10 ? [el("li", { textContent: "and " + (l.length - 10) + " more" })] : [])),
      el("p", { textContent: "Whoever can read this repository could use " + it + ", also after a later commit takes " + it + " out. Nothing is saved yet." }),
      why("used_in_tests", "It's used in tests", "It opens nothing that matters."),
      why("false_positive", "It's a false positive", "It isn't a credential."),
      why("will_fix_later", "I'll fix it later", "It's real. An alert stays open under Security, and the administrators hear of it."),
      el("div", { className: "row end" }, no, el("button", { className: "btn danger", textContent: "Allow " + it })));
    const d = el("dialog", { className: "card ask" }, f);
    f.addEventListener("submit", () => { d.returnValue = ""; d.why = new FormData(f).get("why"); });
    d.addEventListener("close", () => { d.remove(); done(d.why); });
    body().append(d);
    d.showModal();
    no.focus();
  });
}
function question(text) {
  return new Promise(done => {
    const yes = el("button", { className: "btn danger", textContent: "Yes", value: "yes" }), no = el("button", { className: "btn", textContent: "No", value: "" });
    const d = el("dialog", { className: "card ask" }, el("form", { method: "dialog", className: "pad stack" }, el("p", { textContent: text }), el("div", { className: "row end" }, no, yes)));
    d.addEventListener("close", () => { d.remove(); done(d.returnValue === "yes"); });
    body().append(d);
    d.showModal();
    no.focus();
  });
}

// Forms are sent in the background, so what was typed isn't lost when
// something is wrong with it.
let leaving = false;
document.addEventListener("submit", async e => {
  const f = e.target, by = e.submitter;
  const method = (by?.formMethod && by.hasAttribute("formmethod") ? by.formMethod : f.getAttribute("method") || "get").toLowerCase() /* a field called "method" hides the form's own */;
  if (method !== "post" || f.closest("[data-plain]")) return;
  e.preventDefault();
  if (f.dataset.busy) return;
  const why = by?.dataset.ask || f.dataset.ask || !by && $("select[data-submit] option:checked[data-ask]", f)?.dataset.ask;
  if (why && !(await question(why))) { if (!by) f.reset(); return; }
  $$(".err.js, .flash").forEach(x => x.remove()); // about something earlier
  const d = new FormData(f, by);
  const files = [...d.values()].some(v => v instanceof File && v.name);
  f.dataset.busy = "1";
  by?.setAttribute("aria-busy", "true");
  try {
    const v = await ask(by?.getAttribute("formaction") || f.getAttribute("action") || location.href, files || f.enctype === "multipart/form-data" ? d : new URLSearchParams([...d].filter(([, x]) => typeof x === "string")));
    if (f.matches("dialog [data-sure]")) { f.closest("dialog").close("yes"); return; }
    if (f.matches("[data-react]")) { reacted(f, v); return; }
    leaving = true;
    $$("textarea", f).forEach(t => sessionStorage.removeItem(draftKey(t)));
    if (f.matches("[data-stay]")) { if (f.dataset.stay !== "quiet") say("Saved.", false); leaving = false; return; }
    if (v && v.to) go(v.to); else location.reload();
  } catch (x) {
    if (x.quiet) return;
    const m = el("p", { className: "err js note bad", role: "alert", textContent: x.message });
    const row = by?.closest(".row, footer") || by;
    if (row && f.contains(row) && f.offsetParent) row.before(m); else say(x.message);
  } finally {
    delete f.dataset.busy;
    by?.removeAttribute("aria-busy");
  }
});
on("change", "[data-submit]", (e, t) => t.form.requestSubmit());
on("keydown", ".sheet input", (e, t) => { if (e.key === "Enter") { e.preventDefault(); t.blur(); } });
on("change", "[data-go]", (e, t) => { if (t.value) location.href = t.dataset.go + (t.dataset.go.includes("?") ? "&" : "?") + (t.name || "ignore") + "=" + encodeURIComponent(t.value); });

// Menus.
document.addEventListener("click", e => { for (const d of $$("details.menu[open]")) if (!d.contains(e.target)) d.open = false; });
document.addEventListener("keydown", e => {
  const at = document.activeElement, d = at?.closest("details.menu[open]") || $("details.menu[open]");
  if (!d) return;
  if (e.key === "Escape") { d.open = false; $("summary", d).focus(); }
  if ((e.key !== "ArrowDown" && e.key !== "ArrowUp") || !d.contains(at) || at.matches("textarea, select, input[type=radio], input[type=number], input[type=date]")) return;
  const l = $$(".pop :is(a[href], button, input:not([type=hidden]), select, summary)", d).filter(x => !x.disabled && x.checkVisibility()), i = l.indexOf(at), n = l.length;
  if (n) { e.preventDefault(); l[e.key === "ArrowDown" ? (i + 1) % n : (i < 0 ? n : i + n - 1) % n].focus(); }
});
// What scrolls cuts off whatever is in it, menus too, so those float above it.
const place = d => {
  const m = $(".pop", d), r = d.getBoundingClientRect(), w = m.offsetWidth, h = m.offsetHeight;
  Object.assign(m.style, { position: "fixed", right: "auto", bottom: "auto", left: Math.max(8, Math.min(m.classList.contains("right") ? r.right - w : r.left, innerWidth - w - 8)) + "px", top: (r.bottom + h + 14 > innerHeight && r.top > h + 14 ? r.top - h - 6 : r.bottom + 6) + "px" });
};
document.addEventListener("toggle", e => {
  const d = e.target, m = d.matches?.("details.menu") && $(".pop", d);
  if (!m) return;
  if (!d.open) for (const k of ["position", "left", "right", "top", "bottom", "translate"]) m.style[k] = "";
  else if (d.closest(".scroll-x, .board, .code-box, .prose table")) place(d);
  else { // it stays on the screen, however narrow that is
    const r = m.getBoundingClientRect(), x = Math.max(8 - r.left, Math.min(0, innerWidth - 8 - r.right));
    if (x) m.style.translate = x + "px";
  }
}, true);
addEventListener("scroll", () => $$("details.menu[open]").forEach(d => $(".pop[style*=fixed]", d) && place(d)), { capture: true, passive: true });
document.addEventListener("toggle", e => { if (e.target.matches?.("details.menu[open]")) $("[data-filter-input], input[type=text]", e.target)?.focus(); }, true);
on("input", "[data-filter-input]", (e, t) => {
  const q = t.value.toLowerCase(), box = t.closest("[data-filter]");
  for (const x of $$("a, label.check, li, tr", box)) {
    if (x.contains(t) || x.parentElement.closest("li, tr") && box.contains(x.parentElement.closest("li, tr"))) continue;
    x.hidden = !!q && !x.textContent.toLowerCase().includes(q);
  }
  $(".no-match", box)?.remove();
  const pad = t.closest(".pop-pad"), near = pad && box.contains(pad) ? pad : t, l = $$("a, label.check, li, tr", box).filter(x => !x.contains(t));
  if (q && l.length && l.every(x => x.hidden)) near.after(el("p", { className: "pop-pad muted no-match", textContent: "Nothing matches." }));
  // A name that no branch has is most likely meant for a new one.
  const fresh = $("form input[name=name]", box);
  if (fresh && t.closest(".menu")) fresh.value = [...box.querySelectorAll("a[href]")].some(a => a.firstElementChild?.textContent === t.value.trim()) ? "" : t.value.trim();
});
on("click", "[data-close]", (e, t) => t.closest(t.dataset.close).remove());

// Copying.
async function copy(text, by) {
  try { await navigator.clipboard.writeText(text); } catch {
    const t = el("textarea", { value: text }); body().append(t); t.select(); document.execCommand("copy"); t.remove();
  }
  by.classList.add("good"); const was = by.title; by.title = "Copied";
  setTimeout(() => { by.classList.remove("good"); by.title = was; }, 1500);
}
on("click", "[data-copy]", (e, t) => { e.preventDefault(); copy(t.dataset.copy, t); });
on("click", "[data-copy-url]", async (e, t) => { try { copy(await ask(t.dataset.copyUrl), t); } catch (x) { say(x.message); } });

// Times, in the zone and words of the reader.
const units = [["year", 31536000], ["month", 2592000], ["week", 604800], ["day", 86400], ["hour", 3600], ["minute", 60]];
const rel = new Intl.RelativeTimeFormat("en", { numeric: "auto" }), full = new Intl.DateTimeFormat(undefined, { dateStyle: "medium", timeStyle: "short" }), short = new Intl.DateTimeFormat("en-GB", { day: "numeric", month: "short", year: "numeric" });
function times(root = document) {
  for (const t of $$("time[datetime]", root)) {
    const at = new Date(t.dateTime), s = (at - Date.now()) / 1000;
    t.title = full.format(at);
    if (t.hasAttribute("data-date")) { t.textContent = short.format(at); continue; }
    const u = units.find(u => Math.abs(s) >= u[1]);
    t.textContent = !u ? "just now" : Math.abs(s) > 2592000 * 11 ? "on " + short.format(at) : rel.format(Math.trunc(s / u[1]), u[0]);
  }
}
setInterval(times, 60000);

// Keys.
const typing = () => { const a = document.activeElement; return a && (a.matches("input:not([type=checkbox]):not([type=radio]), textarea, select") || a.isContentEditable); };
document.addEventListener("keydown", e => {
  if ((e.ctrlKey || e.metaKey) && e.key === "Enter" && e.target.matches("textarea")) { const f = e.target.form, b = $("button.main:not([name])", f) || $("button.main", f); e.preventDefault(); f.requestSubmit(b || undefined); return; }
  if (e.ctrlKey || e.metaKey || e.altKey || typing()) return;
  const t = $(`[data-hotkey="${CSS.escape(e.key)}"]`);
  if (!t) return;
  e.preventDefault();
  if (t.matches("input")) { t.focus(); t.select(); } else t.click();
});

// Writing.
const draftKey = t => "draft:" + location.pathname + ":" + (t.closest("form")?.getAttribute("action") || "") + ":" + t.name + ($("[name=line]", t.form || document)?.value || "");
function put(t, text, from = t.selectionStart, to = t.selectionEnd, sel) {
  t.focus();
  t.setSelectionRange(from, to);
  if (!document.execCommand("insertText", false, text)) t.setRangeText(text, from, to, "end");
  if (sel) t.setSelectionRange(from + sel[0], from + sel[1]);
  t.dispatchEvent(new Event("input", { bubbles: true }));
}
const lineStart = (t, i) => t.value.lastIndexOf("\n", i - 1) + 1;
const marks = {
  bold: ["**", "**", "bold"], italic: ["_", "_", "italic"], code: ["`", "`", "code"], link: ["[", "](https://)", "words"],
};
function format(t, how) {
  const a = t.selectionStart, b = t.selectionEnd, s = t.value.slice(a, b);
  if (marks[how]) {
    let [l, r, d] = marks[how];
    if (how === "code" && s.includes("\n")) { l = "```\n"; r = "\n```"; }
    put(t, l + (s || d) + r, a, b, s && how === "link" ? [l.length + s.length + 2, l.length + s.length + 10] : [l.length, l.length + (s || d).length]);
    return;
  }
  if (how === "suggestion") {
    const row = t.closest("tr.inline")?.previousElementSibling, side = $("[name=side]", t.form)?.value;
    let old = "";
    if (row) { const c = $$("td.lc", row); old = (side === "LEFT" ? c[0] : c[c.length - 1])?.cloneNode(true); $(".plus", old)?.remove(); old = old.textContent.replace(/\n$/, ""); }
    put(t, "```suggestion\n" + old + "\n```\n", a, b, [14, 14 + old.length]);
    return;
  }
  const from = lineStart(t, a), text = t.value.slice(from, b);
  const lines = text.split("\n").map((x, i) => ({ heading: "### ", quote: "> ", list: "- ", ordered: i + 1 + ". ", task: "- [ ] " })[how] + x);
  put(t, lines.join("\n"), from, b);
}
on("click", "[data-md]", (e, t) => format($("textarea", t.closest("[data-composer]")), t.dataset.md));
on("click", "[data-mode]", async (e, t) => {
  const c = t.closest("[data-composer]"), a = $("textarea", c), v = $(".preview", c), show = t.dataset.mode === "preview";
  $$("[data-mode]", c).forEach(x => x.setAttribute("aria-selected", x === t));
  a.hidden = show; v.hidden = !show; $(".tools", c).style.visibility = show ? "hidden" : "";
  if (show) await render(v, a.value); else a.focus();
});
// A field that has to be filled can't say so while it is hidden.
document.addEventListener("invalid", e => {
  const t = e.target;
  for (let d = t.closest("details:not([open])"); d; d = d.parentElement.closest("details:not([open])")) d.open = true;
  if (t.hidden) $("[data-mode=write]", t.closest("[data-composer]"))?.click();
}, true);
on("click", "[data-notes]", async (e, t) => {
  const f = t.form, b = $("[data-composer] textarea", f), tag = f.elements.tag;
  if (!tag.reportValidity()) return;
  t.disabled = true;
  try {
    const v = await ask(location.pathname + "?" + new URLSearchParams({ notes: 1, tag: tag.value, target: f.elements.target.value }));
    if (!f.elements.name.value) f.elements.name.value = v.name;
    $("[data-mode=write]", f).click();
    put(b, (b.value.trim() ? "\n\n" : "") + v.body, b.value.length, b.value.length);
  } catch (x) { say(x.message); } finally { t.disabled = false; }
});
async function render(box, text, mode = "") {
  box.innerHTML = '<p class="muted">One moment…</p>';
  try { box.innerHTML = await ask("/preview", new URLSearchParams({ text, mode, repo: repo() })); fancy(box); } catch (x) { box.textContent = x.message; }
}
document.addEventListener("keydown", e => {
  const t = e.target;
  if (!t.matches?.("[data-composer] textarea")) return;
  if (e.ctrlKey || e.metaKey) { const k = { b: "bold", i: "italic", e: "code", k: "link" }[e.key]; if (k) { e.preventDefault(); format(t, k); } return; }
  // Lists go on by themselves.
  if (e.key === "Enter" && !e.shiftKey && !menu && t.selectionStart === t.selectionEnd) {
    const from = lineStart(t, t.selectionStart), line = t.value.slice(from, t.selectionStart), m = line.match(/^(\s*)([-*+]|(\d+)[.)])( \[[ xX]\])? (.*)$/);
    if (!m) return;
    e.preventDefault();
    if (!m[5]) put(t, "", from, t.selectionStart);
    else put(t, "\n" + m[1] + (m[3] ? +m[3] + 1 + m[2].slice(-1) : m[2]) + (m[4] ? " [ ]" : "") + " ");
  }
});
async function attach(c, files) {
  const t = $("textarea", c);
  for (const f of files) {
    const wait = `![Uploading ${f.name}…]()`;
    put(t, wait + "\n");
    const d = new FormData(); d.append("file", f); d.append("repo", repo());
    let text = "";
    try { text = (await ask("/upload", d)).markdown; } catch (x) { say(x.message); }
    const i = t.value.indexOf(wait);
    if (i >= 0) put(t, text, i, i + wait.length);
  }
}
on("change", "[data-attach]", (e, t) => { attach(t.closest("[data-composer]"), [...t.files]); t.value = ""; });
on("paste", "[data-composer] textarea", (e, t) => { const f = [...e.clipboardData.files]; if (f.length) { e.preventDefault(); attach(t.closest("[data-composer]"), f); return; }
  const s = e.clipboardData.getData("text"); if (/^https?:\/\/\S+$/.test(s) && t.selectionStart !== t.selectionEnd) { e.preventDefault(); put(t, "[" + t.value.slice(t.selectionStart, t.selectionEnd) + "](" + s + ")"); } });
on("dragover", "[data-composer]", (e, t) => { if (e.dataTransfer.types.includes("Files")) { e.preventDefault(); t.classList.add("drag"); } });
on("dragleave", "[data-composer]", (e, t) => t.classList.remove("drag"));
on("drop", "[data-composer]", (e, t) => { t.classList.remove("drag"); if (e.dataTransfer.files.length) { e.preventDefault(); attach(t, [...e.dataTransfer.files]); } });
on("input", "textarea", (e, t) => { if (t.closest("[data-composer]")) { if (t.value) sessionStorage.setItem(draftKey(t), t.value); else sessionStorage.removeItem(draftKey(t)); } if (t.hasAttribute("data-grow")) grow(t); });
const grow = t => { t.style.height = "auto"; t.style.height = t.scrollHeight + 2 + "px"; };
on("click", "[data-insert]", (e, t) => { const a = $("textarea", t.closest("form")); put(a, t.dataset.insert); t.closest("details").open = false; });

// Completing people, issues and emoji.
let menu = null, asked = 0;
const shut = () => { menu?.box.remove(); menu = null; };
function caret(t) {
  const m = el("div"), s = getComputedStyle(t);
  for (const k of ["font", "letterSpacing", "padding", "border", "lineHeight", "width", "boxSizing", "whiteSpace", "overflowWrap"]) m.style[k] = s[k];
  Object.assign(m.style, { position: "absolute", visibility: "hidden", whiteSpace: "pre-wrap", top: 0, left: 0 });
  const mark = el("span", { textContent: "." });
  m.append(t.value.slice(0, t.selectionStart), mark); body().append(m);
  const r = t.getBoundingClientRect(), p = { x: r.left + scrollX + mark.offsetLeft, y: r.top + scrollY + mark.offsetTop - t.scrollTop + mark.offsetHeight };
  m.remove(); return p;
}
on("input", "[data-composer] textarea, input[data-people]", async (e, t) => {
  const people = t.matches("input"), upto = t.value.slice(0, t.selectionStart), m = people ? ["", "", "@", upto.split(/[\s,]+/).pop()] : upto.match(/(^|[\s(])([@#:])([\w./+-]*)$/);
  if (!m || (m[2] === ":" && m[3].length < 2) || (people && !m[3])) { shut(); return; }
  const n = ++asked;
  let l;
  try { l = await ask("/complete?" + new URLSearchParams({ kind: m[2], q: m[3], repo: repo() })); } catch { return; }
  if (n !== asked) return;
  shut();
  if (!l.length) return;
  const at = people ? (r => ({ x: r.left + scrollX, y: r.bottom + scrollY + 2 }))(t.getBoundingClientRect()) : caret(t);
  const box = el("div", { className: "complete" });
  box.style.left = Math.min(at.x, innerWidth - 260) + "px"; box.style.top = at.y + 4 + "px";
  menu = { box, t, len: m[3].length + (people ? 0 : 1), pre: people ? "" : m[2] === ":" ? "" : m[2], i: 0, l };
  l.forEach((x, i) => {
    const b = el("button", { type: "button" }); if (x.i) b.append(el("img", { src: x.i, width: 20, height: 20, className: "avatar", alt: "" })); if (x.e) b.append(x.e);
    b.append(el("b", { textContent: x.t }), el("span", { className: "muted", textContent: x.s || "" }));
    b.addEventListener("mousedown", ev => { ev.preventDefault(); menu.i = i; pick(); }); box.append(b);
  });
  body().append(box); light();
});
const light = () => [...menu.box.children].forEach((b, i) => b.setAttribute("aria-selected", i === menu.i));
function pick() { const { t, len, pre, l, i } = menu, a = t.selectionStart; shut(); put(t, (l[i].v || pre + l[i].t) + (t.matches("input") ? "" : " "), a - len, a); shut(); }
document.addEventListener("keydown", e => {
  if (!menu) return;
  const k = e.key;
  if (k === "ArrowDown" || k === "ArrowUp") { menu.i = (menu.i + (k === "ArrowDown" ? 1 : menu.l.length - 1)) % menu.l.length; light(); }
  else if (k === "Enter" || k === "Tab") pick(); else if (k === "Escape") shut(); else return;
  e.preventDefault(); e.stopImmediatePropagation();
}, true);
document.addEventListener("focusout", () => setTimeout(() => { if (menu && document.activeElement !== menu.t) shut(); }, 100));

// Comments.
function reacted(f, h) {
  const k = $("[name=kind]", f).value + "-" + $("[name=id]", f).value;
  for (const x of $$(`[data-reacts="${k}"]`)) x.outerHTML = h;
  f.closest("details.menu")?.removeAttribute("open");
}
function editing(id, yes) {
  const f = $(`[data-edit-form="${id}"]`); if (!f) return;
  f.hidden = !yes; const b = f.parentElement.querySelector(".body.prose"); if (b) b.hidden = yes;
  if (yes) { const t = $("textarea", f); t.focus(); t.setSelectionRange(t.value.length, t.value.length); }
}
on("click", "[data-edit]", (e, t) => { e.preventDefault(); t.closest("details").open = false; editing(t.dataset.edit, true); });
on("click", "[data-cancel-edit]", (e, t) => { const f = t.closest("form"); f.reset(); editing(f.dataset.editForm, false); });
on("click", "[data-quote]", (e, t) => {
  const from = document.getElementById(t.dataset.quote), sel = getSelection(), to = $("#reply textarea") || $(".thread textarea", from.closest(".thread") || document);
  t.closest("details").open = false;
  if (!to) return;
  const src = sel.rangeCount && from.contains(sel.anchorNode) && sel.toString() || ($("[data-source]", from)?.content.textContent ?? $("[data-edit-form] textarea", from)?.defaultValue ?? "").replace(/<!--[\s\S]*?-->/g, "") || $(".prose", from)?.innerText || "";
  put(to, src.trim().split("\n").map(x => "> " + x).join("\n") + "\n\n", to.value.length, to.value.length);
  to.scrollIntoView({ block: "center" });
});
on("change", "[data-tasks] input[type=checkbox]", async (e, t) => {
  const box = t.closest("[data-tasks]"), n = $$("input[type=checkbox]", box).filter(x => !x.closest("pre")).indexOf(t);
  try { await ask(box.dataset.tasks, new URLSearchParams({ task: n, on: t.checked ? 1 : 0 })); } catch (x) { t.checked = !t.checked; say(x.message); }
});
on("click", "[data-seen]", (e, t) => navigator.sendBeacon("/notifications", new URLSearchParams({ id: t.dataset.seen, do: "read" })));

// Picking several issues.
function bulk() {
  const f = $("[data-bulk]"); if (!f) return;
  const n = $$(`input[form=${f.id}]:checked`).length;
  f.hidden = !n; $("[data-bulk-count]", f).textContent = n + " picked";
}
on("change", "[data-all]", (e, t) => { $$(`input[name=${t.dataset.all}]`).forEach(x => x.checked = t.checked); bulk(); });
on("change", "input[form=bulk]", bulk);
on("click", "[data-apply-part]", (e, t) => {
  const i = $("[data-filter-part]", t.closest("form")), q = $(".filter-bar input[name=q]");
  if (!i.value.trim()) return;
  q.value = q.value.replace(new RegExp("\\b" + i.dataset.filterPart + ":\\S+\\s*"), "") + " " + i.dataset.filterPart + ":" + i.value.trim(); q.form.submit();
});
on("keydown", "[data-filter-part]", (e, t) => { if (e.key === "Enter") { e.preventDefault(); $("[data-apply-part]", t.closest("form")).click(); } });

// Merging.
on("change", "[data-merge] [name=method]", (e, t) => $$("[data-for]", t.form).forEach(x => x.hidden = x.dataset.for !== t.value));
function optional(f) { const c = $("[data-optional]", f); if (c) $$("button.danger", f).forEach(b => b.disabled = !c.checked); }
on("change", "[data-optional]", (e, t) => optional(t.form));

// Fields that only some choices need: data-when="type=a,b".
function when(at) { $$("[data-when]", at).forEach(x => { const [n, l] = x.dataset.when.split("="); x.hidden = !l.split(",").includes(new FormData(x.closest("form")).get(n)); }); }
on("change", "form select, form input[type=radio], form input[type=checkbox]", (e, t) => { if (t.form) when(t.form); });
when(document);

// Diffs.
on("click", "[data-toggle-tree]", () => { const g = $("[data-diff]"); g.classList.toggle("no-tree"); });
on("input", "[data-filter-files]", (e, t) => { const q = t.value.toLowerCase(); $$("a", t.parentElement).forEach(a => { const f = document.getElementById(a.hash.slice(1)); const no = !!q && !(f?.dataset.path || a.textContent).toLowerCase().includes(q); a.hidden = no; if (f) f.hidden = no; }); $$(".d", t.parentElement).forEach(d => d.hidden = !!q); });
on("click", ".diff-tree a", (e, a) => { const f = document.getElementById(a.hash.slice(1)); if (f?.matches("details")) f.open = true; });
on("click", "[data-gap]", async (e, t) => {
  const [from, to, shift] = t.dataset.gap.split(" "), tb = t.closest("table");
  try { t.closest("tr").outerHTML = await ask(tb.dataset.src + "?" + new URLSearchParams({ from, to, shift, split: tb.dataset.split || "" })); } catch (x) { say(x.message); }
});
let spot = null;
on("click", "[data-spot]", (e, t) => {
  const tpl = $("#line-form"); if (!tpl) return;
  e.preventDefault();
  const [side, line] = t.dataset.spot.split(" "), file = t.closest(".diff-file"), row = t.closest("tr"), tb = t.closest("table");
  let start = "";
  if (e.shiftKey && spot && spot.file === file && spot.side === side && +line > +spot.line) start = spot.line;
  const open = $("tr.inline.js", tb), kept = open ? $("textarea", open).value : "";
  open?.remove();
  const r = el("tr", { className: "inline js" }), c = el("td", { colSpan: [...row.cells].reduce((n, x) => n + x.colSpan, 0) }); r.append(c); c.append(tpl.content.cloneNode(true));
  for (const [k, v] of Object.entries({ path: file.dataset.path, side, line, start })) $(`[name=${k}]`, c).value = v;
  let after = row; while (after.nextElementSibling?.matches(".inline")) after = after.nextElementSibling;
  after.after(r);
  const a = $("textarea", r); a.value = kept || sessionStorage.getItem(draftKey(a)) || ""; a.focus();
  if (start) a.placeholder = `Lines ${start} to ${line}`;
  spot = { file, side, line: start || line };
});
on("click", "[data-line-form] [data-cancel]", (e, t) => { const r = t.closest("tr.inline"); if (r?.matches(".js")) { sessionStorage.removeItem(draftKey($("textarea", r))); r.remove(); spot = null; } else history.back(); });
on("click", ".diff-file summary label, .diff-file summary button, .diff-file summary a", e => e.stopPropagation());
on("change", "[data-viewed] input", async (e, t) => {
  const f = t.closest("details");
  try { await ask(t.parentElement.dataset.viewed + "/viewed", new URLSearchParams({ path: t.value, on: t.checked ? 1 : 0 })); f.open = !t.checked; } catch (x) { t.checked = !t.checked; say(x.message); }
});

// Files.
function lines(jump) {
  const t = $("[data-lines]"); if (!t) return;
  $$("tr.on", t).forEach(x => x.classList.remove("on"));
  const m = location.hash.match(/^#L(\d+)(?:-L?(\d+))?$/); if (!m) return;
  const a = +m[1], b = +(m[2] || a), first = document.getElementById("L" + Math.min(a, b));
  for (let i = Math.min(a, b); i <= Math.max(a, b); i++) document.getElementById("L" + i)?.classList.add("on");
  if (jump) first?.scrollIntoView({ block: "center" });
}
on("click", "[data-lines] .ln a", (e, a) => {
  e.preventDefault();
  const n = a.dataset.n, m = location.hash.match(/^#L(\d+)/);
  history.replaceState(null, "", e.shiftKey && m ? `#L${Math.min(m[1], n)}-L${Math.max(m[1], n)}` : "#L" + n); lines();
});
addEventListener("hashchange", () => lines(true));
on("click", "[data-hotkey=y]", (e, t) => { if (location.hash) t.href = t.pathname + location.hash; });
on("click", "[data-sort] th", (e, th) => {
  const tb = th.closest("table").tBodies[0], i = th.cellIndex, up = th.getAttribute("aria-sort") !== "ascending";
  $$("th", th.parentElement).forEach(x => x.removeAttribute("aria-sort")); th.setAttribute("aria-sort", up ? "ascending" : "descending");
  const key = r => r.cells[i]?.textContent.trim() ?? "", c = new Intl.Collator(undefined, { numeric: true });
  tb.append(...[...tb.rows].sort((a, b) => (up ? 1 : -1) * c.compare(key(a), key(b))));
});
async function finder(t) {
  const all = await ask(t.dataset.finder), out = $("[data-found]");
  const score = (f, q) => { let i = 0, s = 0, last = -2; const l = f.toLowerCase(); for (const c of q) { const j = l.indexOf(c, i); if (j < 0) return -1; s += j === last + 1 ? 5 : "/._-".includes(l[j - 1] || "/") ? 3 : 0; last = j; i = j + 1; } if (l.slice(l.lastIndexOf("/") + 1).includes(q)) s += 20; return s - f.length / 100; };
  let at = 0;
  const show = () => {
    const q = t.value.toLowerCase().replace(/\s+/g, "");
    const l = (q ? all.map(f => [score(f, q), f]).filter(x => x[0] >= 0).sort((a, b) => b[0] - a[0]).map(x => x[1]) : all).slice(0, 60);
    at = 0;
    out.replaceChildren(...(l.length ? l.map((f, i) => { const li = el("li", {}, el("a", { href: t.dataset.blob.replace(/\/$/, "") + "/" + f.split("/").map(encodeURIComponent).join("/"), textContent: f })); li.style.padding = ".4rem 1rem"; if (!i) li.classList.add("on"); return li; }) : [el("li", { className: "muted", textContent: "Nothing matches." })]));
  };
  t.addEventListener("input", show); show();
  t.addEventListener("keydown", e => {
    if (e.key === "Enter") { e.preventDefault(); $("a", out.children[at])?.click(); }
    if (e.key === "ArrowDown" || e.key === "ArrowUp") { e.preventDefault(); out.children[at]?.classList.remove("on"); at = Math.max(0, Math.min(out.children.length - 1, at + (e.key === "ArrowDown" ? 1 : -1))); out.children[at].classList.add("on"); out.children[at].scrollIntoView({ block: "nearest" }); }
  });
}

// The editor.
on("keydown", "[data-code]", (e, t) => {
  if (e.key === "Tab" && !e.altKey) {
    if (t.dataset.out) return;
    e.preventDefault();
    const tab = /^\t/m.test(t.value) || /(Makefile|\.go)$/.test($("[name=path]", t.form)?.value || "") ? "\t" : "  ", a = lineStart(t, t.selectionStart), b = t.selectionEnd;
    if (t.selectionStart === b && !e.shiftKey) { put(t, tab); return; }
    const s = t.value.slice(a, b).split("\n").map(x => e.shiftKey ? x.replace(/^(\t| {1,2})/, "") : tab + x).join("\n");
    put(t, s, a, b, [0, s.length]);
  } else if (e.key === "Enter") {
    const m = t.value.slice(lineStart(t, t.selectionStart), t.selectionStart).match(/^[ \t]+/);
    if (m) { e.preventDefault(); put(t, "\n" + m[0]); }
  }
  // Escape, then Tab, leaves the field with the keyboard.
  if (e.key === "Escape") t.dataset.out = "1"; else delete t.dataset.out;
});
on("click", "[data-edit-tab]", (e, t) => {
  const f = t.closest("form"), a = $("[data-code]", f), v = $("[data-edit-preview]", f), show = t.dataset.editTab === "preview", name = $("[name=path]", f).value;
  $$("[data-edit-tab]", f).forEach(x => x.setAttribute("aria-selected", x === t));
  a.hidden = show; v.hidden = !show;
  if (show) render(v, /\.(md|markdown)$/i.test(name) ? a.value : "```" + (name.split(".").pop() || "") + "\n" + a.value + "\n```", "document");
});
const showFiles = b => $("[data-files]", b).replaceChildren(...[...$("input[type=file]", b).files].map(f => el("li", { textContent: f.name })));
on("change", "[data-drop] input", (e, t) => showFiles(t.closest("[data-drop]")));
on("dragover", "[data-drop]", e => e.preventDefault());
on("drop", "[data-drop]", (e, b) => { e.preventDefault(); $("input[type=file]", b).files = e.dataTransfer.files; showFiles(b); });
addEventListener("beforeunload", e => { const f = $("[data-leave]"); if (!leaving && f && $$("textarea[name=text]", f).some(t => t.value !== t.defaultValue)) e.preventDefault(); });

// Scopes that include others. Those are ticked with them, and can't be taken
// out one by one; without the bigger one they are free again.
function scopes(box, off) {
  const all = $$("[name=scope]", box), of = x => (x.dataset.with || "").split(" ");
  if (off) all.filter(x => of(off).includes(x.value)).forEach(x => x.checked = false);
  const held = new Set(all.filter(x => x.checked).flatMap(of));
  for (const x of all) { x.disabled = held.has(x.value); if (x.disabled) x.checked = true; }
}
on("change", "[data-scopes] [name=scope]", (e, t) => scopes(t.closest("[data-scopes]"), t.checked ? null : t));
addEventListener("pageshow", () => $$("[data-scopes]").forEach(x => scopes(x)));

// Lists of fields that can grow.
on("click", "[data-peek]", (e, t) => { const i = $("input", t.parentNode), hid = i.type === "password"; i.type = hid ? "text" : "password"; t.setAttribute("aria-pressed", hid); t.title = hid ? "Hide it" : "Show it"; i.focus(); });
on("click", "[data-list-drop]", (e, t) => { const x = t.closest(t.dataset.listDrop), n = x.nextElementSibling || x.previousElementSibling, old = $("[name=old]", x); if (old) t.form.append(old) /* says what to delete */; x.remove(); $("input, textarea", n)?.focus(); });
on("click", "[data-list-add]", (e, t) => { const f = t.closest("form"), n = $("[data-list-item]", f).content.cloneNode(true); $("[data-list]", f).append(n); $("input, textarea", $("[data-list]", f).lastElementChild)?.focus(); });

// Boards.
let held = null, home = null;
on("dragstart", "[data-card]", (e, c) => { held = c; home = [c.parentElement, c.nextElementSibling]; e.dataTransfer.effectAllowed = "move"; e.dataTransfer.setData("text/plain", c.dataset.card); c.style.opacity = .5; });
on("dragend", "[data-card]", (e, c) => { c.style.opacity = ""; $$(".lane.over").forEach(l => l.classList.remove("over")); if (home) home[0].insertBefore(c, home[1]) /* let go somewhere else */; held = home = null; });
on("dragover", "[data-lane]", (e, l) => {
  if (!held) return;
  e.preventDefault(); $$(".lane.over").forEach(x => x !== l && x.classList.remove("over")); l.classList.add("over");
  const box = $(".cards", l), next = $$("[data-card]", box).find(c => c !== held && e.clientY < c.getBoundingClientRect().top + c.offsetHeight / 2);
  if (next) next.before(held); else box.append(held);
});
on("drop", "[data-lane]", async (e, l) => {
  if (!held) return;
  e.preventDefault();
  const c = held, prev = c.previousElementSibling; home = null;
  $$("[data-lane]").forEach(x => { const n = $(".n", $("header", x)); if (n) n.textContent = $$("[data-card]", x).length; });
  try { await ask(l.closest("[data-board]").dataset.board, new URLSearchParams({ item: c.dataset.card, lane: l.dataset.lane, after: prev?.dataset.card || "", first: prev ? "" : 1 })); } catch (x) { say(x.message); setTimeout(() => location.reload(), 1500); }
});

// Passkeys.
const bin = s => Uint8Array.from(atob(s.replace(/-/g, "+").replace(/_/g, "/")), c => c.charCodeAt(0)), text = b => btoa(String.fromCharCode(...new Uint8Array(b))).replace(/\+/g, "-").replace(/\//g, "_").replace(/=+$/, "");
// Password managers that know how are told which passkeys are good, so that
// they don't offer the others.
const tell = (what, x) => window.PublicKeyCredential?.[what]?.(x)?.catch(() => {});
on("click", "[data-passkey], [data-new-passkey]", async (e, t) => {
  if (!window.PublicKeyCredential || !navigator.credentials) { say("This browser doesn't offer passkeys here. They need a current browser, and an address with HTTPS."); return; }
  if (t.getAttribute("aria-busy")) return;
  const fresh = "newPasskey" in t.dataset, base = t.dataset.at || (fresh ? "/settings/passkeys" : "/login/passkey"), d = t.closest("dialog.sure");
  let made = null;
  t.setAttribute("aria-busy", "true");
  try {
    const { id, options } = await ask(base + "/ask", ""), k = options.publicKey;
    k.challenge = bin(k.challenge); if (k.user) k.user.id = bin(k.user.id);
    for (const l of [k.excludeCredentials, k.allowCredentials]) l?.forEach(c => c.id = bin(c.id));
    const c = await navigator.credentials[fresh ? "create" : "get"]({ publicKey: k }), r = c.response, out = { id: c.id, rawId: text(c.rawId), type: c.type, clientExtensionResults: {}, response: { clientDataJSON: text(r.clientDataJSON) } };
    if (fresh) { out.response.attestationObject = text(r.attestationObject); out.response.transports = r.getTransports?.() || []; }
    else Object.assign(out.response, { authenticatorData: text(r.authenticatorData), signature: text(r.signature), userHandle: r.userHandle && text(r.userHandle) });
    made = { rpId: k.rp?.id || k.rpId, credentialId: c.id };
    const v = await ask(base + "/check?" + new URLSearchParams({ id, return_to: t.dataset.passkey || "" }), JSON.stringify(out), { headers: { "X-Requested-With": "fetch", "Content-Type": "application/json" } });
    made = null;
    if (d) d.close("yes"); else go(v.to);
  } catch (x) {
    if (made && fresh) tell("signalUnknownCredential", made); // the server didn't take it, so it is of no use
    if (x.quiet) return;
    if (x.name === "NotAllowedError") say(fresh ? "No passkey was added. It was cancelled, or took too long." : "It was cancelled, or took too long.", false);
    else if (x.name === "InvalidStateError") say("This device has a passkey for your account already.");
    else if (x.name === "SecurityError") say("Passkeys only work at the address that this instance is set up with.");
    else say(x.message);
  } finally { t.removeAttribute("aria-busy"); }
});

// Parts of a page that change while one looks at them.
function live(x) {
  const step = async () => {
    if (!document.contains(x)) return;
    if (!document.hidden && !$("details.menu[open]", x) && !(typing() && x.contains(document.activeElement))) try {
      const end = x.matches(".log") && x.scrollTop + x.clientHeight > x.scrollHeight - 40, open = new Set($$("details[open][id]", x).map(d => d.id)), closed = new Set($$("details:not([open])[id]", x).map(d => d.id));
      const h = await ask(x.dataset.live), n = el("template"); n.innerHTML = h;
      const y = n.content.firstElementChild;
      if (y.innerHTML !== x.dataset.last) { const kept = $$("input:not([type=hidden]),textarea", x).filter(f => /^(radio|checkbox)$/.test(f.type) ? f.checked !== f.defaultChecked && (f.checked || f.type === "checkbox") : f.value !== f.defaultValue); x.dataset.last = y.innerHTML; x.innerHTML = y.innerHTML; for (const k of kept) { const f = $$("input,textarea", x).find(f => f.name === k.name && (k.type === "radio" || k.type === "checkbox" ? f.value === k.value : true)); if (f) { f.checked = k.checked; if (k.type !== "radio" && k.type !== "checkbox") f.value = k.value; f.dispatchEvent(new Event("change", { bubbles: true })); } } $$("[data-merge]", x).forEach(optional); for (const d of $$("details[id]", x)) if (open.has(d.id)) d.open = true; else if (closed.has(d.id)) d.open = false; fancy(x); if (end) x.scrollTop = x.scrollHeight; }
      if (!y.dataset.live) { if (y.dataset.done) location.reload(); return; }
    } catch { /* tries again */ }
    setTimeout(step, 1000 * (x.dataset.every || 3));
  };
  setTimeout(step, 1000 * (x.dataset.every || 3));
}

// Formulas and diagrams load only where there are some.
const load = (tag, props) => new Promise((ok, no) => document.head.append(el(tag, { ...props, onload: ok, onerror: no })));
let katex, mermaid;
// Lines between the jobs of a run, from each to those that wait for it.
function wires(root = document) {
  $$(".waves", root).forEach(w => {
    $("svg.wires", w)?.remove();
    const o = w.getBoundingClientRect(), box = x => $("a", x).getBoundingClientRect(), s = document.createElementNS("http://www.w3.org/2000/svg", "svg"), p = document.createElementNS(s.namespaceURI, "path");
    p.setAttribute("d", $$("[data-after]", w).flatMap(x => x.dataset.after.split(" ").filter(Boolean).map(id => {
      const y = $(`[data-wire="${id}"]`, w); if (!y) return "";
      const a = box(y), b = box(x), x1 = a.right - o.left + w.scrollLeft, x2 = b.left - o.left + w.scrollLeft, y1 = a.top + a.height / 2 - o.top, y2 = b.top + b.height / 2 - o.top, m = Math.min(16, (x2 - x1) / 2);
      return x2 > x1 ? `M${x1} ${y1}H${x2 - 2 * m}C${x2 - m} ${y1} ${x2 - m} ${y2} ${x2} ${y2}` : "";
    })).join(""));
    s.setAttribute("class", "wires"); s.setAttribute("aria-hidden", "true"); s.setAttribute("width", w.scrollWidth); s.setAttribute("height", w.scrollHeight); s.append(p); w.prepend(s);
  });
}
addEventListener("resize", () => wires()); addEventListener("load", () => wires());
async function fancy(root = document) {
  times(root); wires(root);
  $$(".prose pre", root).forEach(p => { if (p.closest(".mermaid") || $(".copy", p.parentElement) || !p.textContent.trim()) return; const box = p.closest(".hl") || p; if (box === p) return; box.style.position = "relative"; const b = el("button", { type: "button", className: "bare copy corner", title: "Copy", ariaLabel: "Copy" }); b.append(icon("copy")); b.addEventListener("click", () => copy(p.innerText.replace(/\n$/, ""), b)); box.append(b); });
  const m = $$(".math:not([data-done])", root), d = $$("pre.mermaid:not([data-done])", root), s = body().dataset;
  if (m.length) try {
    katex ??= Promise.all([load("link", { rel: "stylesheet", href: s.katexCss }), load("script", { src: s.katex })]); await katex;
    for (const x of m) { x.dataset.done = 1; const t = x.textContent; try { window.katex.render(t, x, { displayMode: x.matches(".math-block"), throwOnError: false, maxExpand: 200, trust: false }); } catch { x.textContent = t; } }
  } catch { /* stays as text */ }
  if (d.length) try {
    mermaid ??= load("script", { src: s.mermaid }); await mermaid;
    const dark = matchMedia("(prefers-color-scheme: dark)").matches && document.documentElement.dataset.theme !== "light" || document.documentElement.dataset.theme === "dark";
    window.mermaid.initialize({ startOnLoad: false, securityLevel: "strict", theme: dark ? "dark" : "neutral", fontFamily: "inherit" });
    for (const x of d) { x.dataset.done = 1; const t = x.textContent; try { x.innerHTML = (await window.mermaid.render("m" + Math.random().toString(36).slice(2), t)).svg; } catch (e) { x.textContent = t; $$("body > [id^=dm]").forEach(y => y.remove()); } }
  } catch { /* stays as text */ }
}
function icon(name) { const s = document.createElementNS("http://www.w3.org/2000/svg", "svg"), u = document.createElementNS("http://www.w3.org/2000/svg", "use"), from = $("svg.i use")?.getAttribute("href").split("#")[0]; s.setAttribute("class", "i"); u.setAttribute("href", from + "#" + name); s.append(u); return s; }

// The log of a job: steps load when they are opened, and grow while they run.
function jobLog(box) {
  const at = box.dataset.job, mine = new Set(), pad = n => String(n).padStart(2, "0");
  const took = s => s < 1 ? "" : s < 60 ? s + "s" : s < 3600 ? Math.floor(s / 60) + "m " + pad(s % 60) + "s" : Math.floor(s / 3600) + "h " + pad(Math.floor(s % 3600 / 60)) + "m";
  async function load(d, more) {
    if (d.busy) return;
    d.busy = true;
    const l = $(".lines", d);
    try {
      const r = await fetch(at + "/steps/" + d.dataset.step + (more ? "?from=" + d.dataset.from + "&line=" + d.dataset.line : ""), { headers: { "X-Requested-With": "fetch" } });
      if (!r.ok) throw new Error();
      const h = await r.text();
      if (more) l.insertAdjacentHTML("beforeend", h); else l.innerHTML = h.trim() ? h : '<p class="ask">It said nothing.</p>';
      d.dataset.from = r.headers.get("X-From"); d.dataset.line = r.headers.get("X-Line");
    } catch { if (!more) l.innerHTML = '<p class="ask">This log can\'t be read.</p>'; }
    d.busy = false;
  }
  box.addEventListener("toggle", e => { const d = e.target; if (d.matches(".step") && d.open && !d.dataset.from) load(d); }, true);
  box.addEventListener("click", e => { const s = e.target.closest(".step>summary"); if (s) mine.add(s.parentElement.dataset.step); });
  const icons = { success: ["circle-check", "good"], failure: ["circle-x", "bad"], cancelled: ["circle-stop", "dull"], skipped: ["circle-slash", "dull"], in_progress: ["loader", "wait spin"] };
  function sign(state) { const [n, c] = icons[state] || ["circle-dashed", "wait"], i = icon(n); i.setAttribute("class", "i " + c); return i; }
  function row(n) {
    const old = $('[data-step="' + n + '"]', box);
    if (old) return old;
    const d = el("details", { className: "step", id: "step-" + n }, el("summary", {}, el("span", { className: "grow" }), el("small")), el("div", { className: "lines" }));
    d.dataset.step = n;
    $(":scope>.ask", box)?.remove();
    box.append(d);
    return d;
  }
  async function step() {
    if (!document.contains(box)) return;
    if (!document.hidden) try {
      const x = await ask(at + "/state"), low = innerHeight + scrollY > document.documentElement.scrollHeight - 120;
      if (x.done) { location.reload(); return; }
      for (const s of x.steps) {
        const d = row(s.n), y = $("summary", d), was = d.dataset.state;
        if (was !== s.state) { d.dataset.state = s.state; $("svg", y)?.remove(); y.prepend(sign(s.state)); }
        $(".grow", y).textContent = s.name; $("small", y).textContent = took(s.took);
        if (s.state === "in_progress" && !mine.has(d.dataset.step) && !d.open) d.open = true;
        else if (was === "in_progress" && s.state !== was) { if (d.open) await load(d); if (s.state === "success" && !mine.has(d.dataset.step)) d.open = false; }
        else if (s.state === "in_progress" && d.open && d.dataset.from) await load(d, true);
      }
      if (low) scrollTo({ top: document.documentElement.scrollHeight });
    } catch { /* tries again */ }
    setTimeout(step, 1500);
  }
  if ("running" in box.dataset) setTimeout(step, 1000);
}

document.addEventListener("DOMContentLoaded", () => {
  $$("[data-job]").forEach(jobLog);
  fancy(); lines(true);
  $$("[data-merge]").forEach(optional);
  $$("[data-tasks]").forEach(x => { if (!$(`[data-edit-form]`, x.parentElement)) return; $$("input[type=checkbox]", x).forEach(c => c.disabled = false); });
  $$("[data-composer] textarea").forEach(t => { if (t.form && !t.value) t.value = sessionStorage.getItem(draftKey(t)) || ""; });
  $$("[data-live]").forEach(live);
  $$("[data-passkeys]").forEach(x => tell("signalAllAcceptedCredentials", JSON.parse(x.dataset.passkeys)));
  // Where a row is too long for the screen, the tab one is on shows, and so does this month.
  $$(".tabs, .side-menu, .year").forEach(x => { const c = $("[aria-current]", x), over = x.scrollWidth - x.clientWidth; if (over > 0) x.scrollLeft = c ? c.getBoundingClientRect().right - x.getBoundingClientRect().right + 48 : x.matches(".year") ? over : 0; });
  const f = $("[data-finder]"); if (f) finder(f).catch(x => say(x.message));
  const h = location.hash.slice(1), at = h && document.getElementById(h); if (at) { at.closest("details:not([open])")?.setAttribute("open", ""); at.scrollIntoView({ block: "start" }); }
});
})();
