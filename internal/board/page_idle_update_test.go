package board

import (
	"bytes"
	"encoding/json"
	"testing"
	"time"
)

// agent-message-queue-8ocy: New team filled in its configured values by script,
// the draft check took them for the owner's edits, and an idle page stayed on
// old data. The first applied update then left New team without its handlers.
// PR #2846 review: a started team held later updates or lost its confirmation,
// and each update read folders for a hidden form.
func TestPageScriptIdleNewTeamTakesAutomaticUpdates(t *testing.T) {
	alpha := newTeamTestRepositories()[0]
	alpha.Name, alpha.Models["opus"] = "alpha", newTeamClaudeModelID
	alpha.HarnessModels = map[string]map[string]string{"agy": {"pro": "gemini-3-pro"}}
	alpha.DefaultCoders = []string{"sonnet", "haiku"}
	alpha.LauncherPreference = []string{"tmux", "commands"}
	beta := TeamRepository{Name: "beta", ProjectRoot: "/srv/beta", Harness: "codex",
		Models: map[string]string{"gpt": "gpt-5.5"}, DefaultCoders: []string{"gpt"}, LauncherPreference: []string{"tmux", "commands"}}
	model := Model{Config: DefaultConfig(), GeneratedAt: time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)}
	for _, repository := range []TeamRepository{alpha, beta} {
		validated, err := ValidateSchema2TeamRepository(repository)
		if err != nil {
			t.Fatal(err)
		}
		model.Config.TeamRoots = append(model.Config.TeamRoots, validated)
	}
	var page bytes.Buffer
	if err := writeLiveHTML(&page, model, "fixture-writer", ""); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(page.String())
	if err != nil {
		t.Fatal(err)
	}
	runPageScript(t, "const html = "+string(raw)+";\n"+idlePageHarness, basePageJS)
}

// The harness keeps the browser's separation of current and default form state,
// which is the state the draft check reads.
const idlePageHarness = `const vm = require("vm"), assert = require("assert");
const voids = ["area","base","br","col","embed","hr","img","input","link","meta","source","track","wbr"];
const decode = s => s.replace(/&#(\d+);/g, (_, n) => String.fromCharCode(n)).replace(/&#x([0-9a-f]+);/gi, (_, n) => String.fromCharCode(parseInt(n, 16))).replace(/&quot;/g, '"').replace(/&lt;/g, "<").replace(/&gt;/g, ">").replace(/&amp;/g, "&");
const kebab = s => s.replace(/[A-Z]/g, c => "-" + c.toLowerCase());
class Node {
  constructor(tag) {
    this.tagName = tag.toUpperCase(); this.attrs = {}; this.nodes = []; this.parentNode = null; this.listeners = {}; this.style = {setProperty(){}};
    this.dataset = new Proxy(this, {get: (n, k) => n.attrs["data-" + kebab(String(k))], set: (n, k, v) => { n.attrs["data-" + kebab(k)] = String(v); return true; }, deleteProperty: (n, k) => delete n.attrs["data-" + kebab(k)]});
    const node = this, names = () => (node.attrs.class || "").split(/\s+/).filter(Boolean);
    this.classList = {contains: c => names().includes(c), add(...c) { node.attrs.class = names().concat(c).join(" "); }, remove(...c) { node.attrs.class = names().filter(x => !c.includes(x)).join(" "); }, toggle(c, on) { if (on === undefined) on = !this.contains(c); this.remove(c); if (on) this.add(c); return on; }};
  }
  get children() { return this.nodes.filter(n => n instanceof Node); }
  get textContent() { return this.nodes.map(n => n instanceof Node ? n.textContent : n).join(""); }
  set textContent(v) { this.nodes = v ? [String(v)] : []; }
  getAttribute(k) { return k in this.attrs ? this.attrs[k] : null; }
  setAttribute(k, v) { this.attrs[k] = String(v); }
  removeAttribute(k) { delete this.attrs[k]; }
  hasAttribute(k) { return k in this.attrs; }
  insert(index, child) { child.remove(); child.parentNode = this; this.nodes.splice(index, 0, child); return child; }
  appendChild(child) { return this.insert(this.nodes.length, child); }
  after(node) { this.parentNode.insert(this.parentNode.nodes.indexOf(this) + 1, node); }
  replaceWith(node) { const parent = this.parentNode, index = parent.nodes.indexOf(this); this.remove(); parent.insert(index, node); }
  remove() { if (this.parentNode) { this.parentNode.nodes = this.parentNode.nodes.filter(n => n !== this); this.parentNode = null; } }
  replaceChildren() { this.nodes = []; }
  get nextElementSibling() { const all = this.parentNode.children; return all[all.indexOf(this) + 1] || null; }
  cloneNode() { const copy = new Node(this.tagName); copy.source = this; return copy; }
  isEqualNode() { return false; }
  contains(node) { for (; node; node = node.parentNode) if (node === this) return true; return false; }
  all() { return this.children.flatMap(n => [n, ...n.all()]); }
  matches(selector) { return selector.split(",").some(part => matchPath(this, part.trim().replace(/\s*>\s*/g, " > ").split(/\s+/))); }
  closest(s) { let n = this; while (n && !n.matches(s)) n = n.parentNode; return n; }
  querySelectorAll(s) { return this.all().filter(n => n.matches(s)); }
  querySelector(s) { return this.querySelectorAll(s)[0] || null; }
  addEventListener(name, fn) { (this.listeners[name] = this.listeners[name] || []).push(fn); }
  focus() { document.activeElement = this; }
  getClientRects() { return []; }
  getBoundingClientRect() { return {top: 0}; }
  get checked() { return this.isChecked === undefined ? this.defaultChecked : this.isChecked; }
  set checked(on) {
    if (on && this.type === "radio") { let top = this; while (top.parentNode) top = top.parentNode; top.all().filter(n => n.type === "radio" && n.name === this.name).forEach(n => { n.isChecked = false; }); }
    this.isChecked = !!on;
  }
  get options() { return this.all().filter(n => n.tagName === "OPTION"); }
  get selected() { const select = this.closest("select"); return select ? select.options[select.selectedIndex] === this : !!this.isSelected; }
  set selected(on) { this.isSelected = !!on; }
  get selectedIndex() {
    if (this.noSelection) return -1;
    const options = this.options, last = test => options.reduce((found, o, i) => test(o) ? i : found, -1);
    const chosen = last(o => o.isSelected === true), initial = last(o => o.isSelected === undefined && o.defaultSelected);
    return chosen >= 0 ? chosen : initial >= 0 ? initial : options.length ? 0 : -1;
  }
  set selectedIndex(index) { this.noSelection = index < 0; this.options.forEach((o, i) => { o.isSelected = i === index; }); }
  get defaultValue() { return this.tagName === "TEXTAREA" ? this.textContent : this.attrs.value || ""; }
  set defaultValue(v) { if (this.tagName === "TEXTAREA") this.textContent = v; else this.attrs.value = String(v); }
  get value() {
    if (this.tagName === "SELECT") { const o = this.options[this.selectedIndex]; return o ? o.value : ""; }
    if (this.tagName === "OPTION") return "value" in this.attrs ? this.attrs.value : this.textContent;
    return this.current === undefined ? this.defaultValue : this.current;
  }
  set value(v) {
    if (this.tagName === "SELECT") this.selectedIndex = this.options.findIndex(o => o.value === v);
    else if (this.tagName === "OPTION" || this.type === "radio") this.attrs.value = String(v);
    else this.current = String(v);
  }
}
for (const [property, attribute] of Object.entries({id: "id", className: "class", name: "name", title: "title", dateTime: "datetime", type: "type"}))
  Object.defineProperty(Node.prototype, property, {get() { return this.attrs[attribute] || ""; }, set(v) { this.attrs[attribute] = String(v); }});
for (const [property, attribute] of Object.entries({hidden: "hidden", disabled: "disabled", readOnly: "readonly", open: "open", defaultChecked: "checked", defaultSelected: "selected"}))
  Object.defineProperty(Node.prototype, property, {get() { return attribute in this.attrs; }, set(on) { if (on) this.attrs[attribute] = ""; else delete this.attrs[attribute]; }});
function matchPath(node, path) {
  if (!matchOne(node, path[path.length - 1])) return false;
  if (path.length === 1) return true;
  if (path[path.length - 2] === ">") return !!node.parentNode && matchPath(node.parentNode, path.slice(0, -2));
  for (let up = node.parentNode; up; up = up.parentNode) if (matchPath(up, path.slice(0, -1))) return true;
  return false;
}
function matchOne(node, selector) {
  const parts = selector.match(/:not\([^)]*\)|:[\w-]+|\[[^\]]*\]|[#.]?[\w-]+/g) || [];
  return parts.length > 0 && parts.every(part => {
    if (part.startsWith(":not(")) return !matchOne(node, part.slice(5, -1));
    if (part[0] === ":") return false;
    if (part[0] === "#") return node.id === part.slice(1);
    if (part[0] === ".") return node.classList.contains(part.slice(1));
    if (part[0] === "[") { const [, key, , value] = part.match(/^\[([\w-]+)(="([^"]*)")?\]$/) || []; return !!key && key in node.attrs && (value === undefined || node.attrs[key] === value); }
    return node.tagName === part.toUpperCase();
  });
}
function parse(source) {
  const top = new Node("document"), token = /<!--[^]*?-->|<!doctype[^>]*>|<\/([\w-]+)\s*>|<([\w-]+)((?:\s+[^\s=>\/]+(?:\s*=\s*(?:"[^"]*"|'[^']*'|[^\s>]+))?)*)\s*(\/?)>|([^<]+|<)/gi;
  let at = top, m;
  while ((m = token.exec(source))) {
    if (m[1]) { let n = at; while (n !== top && n.tagName !== m[1].toUpperCase()) n = n.parentNode; if (n !== top) at = n.parentNode; }
    else if (m[2]) {
      const node = new Node(m[2]);
      for (const a of m[3].matchAll(/([^\s=]+)(?:\s*=\s*(?:"([^"]*)"|'([^']*)'|(\S+)))?/g)) node.attrs[a[1].toLowerCase()] = decode(a[2] || a[3] || a[4] || "");
      at.appendChild(node);
      if (/^(script|style)$/i.test(m[2])) { const end = source.indexOf("</" + m[2], token.lastIndex); node.nodes = [source.slice(token.lastIndex, end)]; token.lastIndex = end; }
      if (!m[4] && !voids.includes(m[2].toLowerCase())) at = node;
    } else if (m[5]) at.nodes.push(decode(m[5]));
  }
  top.documentElement = top.children.find(n => n.tagName === "HTML");
  top.body = top.querySelector("body"); top.title = top.querySelector("title").textContent;
  top.getElementById = id => top.all().find(n => n.id === id) || null;
  top.createElement = tag => new Node(tag);
  return top;
}
const document = parse(html), store = {};
document.activeElement = document.body; document.hidden = false;
let generation = 1, now = Date.parse("2026-12-22T12:00:00Z"), poll;
function published() {
  const page = parse(html), node = page.getElementById("model");
  node.textContent = JSON.stringify(Object.assign(JSON.parse(node.textContent), {generation}));
  return page;
}
class Clock extends Date { constructor(...a) { super(...(a.length ? a : [now])); } static now() { return now; } }
const storage = {getItem: k => k in store ? store[k] : null, setItem(k, v) { store[k] = v; }, removeItem(k) { delete store[k]; }};
const navigate = [];
const window = {location: {hash: "#inbox"}, sessionStorage: storage, localStorage: storage, scrollX: 0, scrollY: 0, scrollTo(){}, clearTimeout(){},
  addEventListener(name, fn) { if (name === "hashchange") navigate.push(fn); },
  setTimeout(){ return 0; }, setInterval(fn, ms) { if (ms === 15000) poll = fn; return 0; }, matchMedia: () => ({matches: true, addEventListener(){}})};
const errors = [];
let folderReads = 0, decision = "";
// A saved form of an older release holds its defaults; it is not a draft.
const formKey = "amq-board-ui:" + (JSON.parse(document.getElementById("model").textContent).dir || "") + ":newteam:v2";
const olderForm = (name, mission) => JSON.stringify({working: {name, repository: "beta", mission, launcher: "tmux", seats: []}, attempts: []});
store[formKey] = olderForm("", "");
function answer(url, options) {
  if (url === "pane.json") return Object.assign(JSON.parse(published().getElementById("model").textContent), {stale: false, published_age_seconds: 0});
  if (url !== "actions") { folderReads++; return {path: "~", parent: "", folders: [], repositories}; }
  const body = JSON.parse(options.body), id = "A-01234567-fedcba098765";
  if (body.action === "team.create.preview") return {action_id: id, payload: {action_id: id, request: body.payload, confirmation_digest: "d".repeat(64), previewed_at: "2026-12-22T12:00:00Z", seats: []}};
  decision = body.option || "";
  return decision ? {action_id: id, id: "R-1", recipient: "payments-lead"}
    : {action_id: id, choices: [{action_id: "choice", kind: "trust_confirmation", reason_code: "trust_confirmation_required", allowed_decisions: ["trust_exact_subject", "abort"]}]};
}
const repositories = [{name: "alpha", path: "~/alpha"}, {name: "beta", path: "~/beta"}];
const context = {document, window, history: {replaceState(){}, pushState(){}}, location: window.location, navigator: {}, console: {error(...a) { errors.push(a.map(String).join(" ")); }, log(){}}, Date: Clock, crypto: {}, TextEncoder,
  DOMParser: class { parseFromString() { return published(); } },
  fetch: async (url, options) => ({ok: true, status: 200, text: async () => "", json: async () => answer(url, options)})};
vm.runInNewContext(SOURCE, context);
const settle = () => new Promise(resolve => setTimeout(resolve, 0));
const team = () => document.getElementById("new-team"), get = s => team().querySelector(s), byId = id => document.getElementById(id);
function fire(name, target) { let stopped = false; for (let n = target; n; n = n.parentNode) (n.listeners[name] || []).forEach(fn => fn.call(n, {type: name, target, preventDefault(){}, stopPropagation(){}})); }
function pick(target, value) { if (value === undefined) target.checked = true; else target.value = value; fire(target.tagName === "SELECT" || target.type === "radio" ? "change" : "input", target); }
const coders = () => team().querySelectorAll(".newteam-coder-select").map(n => n.value).join();
async function publish() {
  const before = team();
  generation++; now += 5000; document.activeElement = document.body;
  await poll(); await settle(); await settle();
  return team() !== before;
}
async function edited(what, edit, undo) {
  edit();
  assert.strictEqual(await publish(), false, what + ": the update discarded the owner's edit");
  undo();
  assert.strictEqual(await publish(), true, what + ": the update still waits after the edit was undone");
}
(async function () {
  await settle(); await settle();
  assert.strictEqual(await publish(), true, "an idle page did not take the update: " + byId("live-text").textContent);
  assert.strictEqual(await publish(), true, "an idle page did not take the second update");
  assert.strictEqual(folderReads, 0, "updates of a hidden New team read folders");
  window.location.hash = "#new-team"; navigate.forEach(fn => fn()); await settle(); await settle();
  assert.strictEqual(folderReads, 1, "opening New team did not read its folders");
  assert.strictEqual(coders(), "claude-sonnet-example,claude-haiku-example");
  for (const [name, mission] of [["payments", ""], ["", "Fix the cart."]]) {
    store[formKey] = olderForm(name, mission);
    assert.strictEqual(await publish(), true);
    assert.deepStrictEqual([byId("newteam-name").value, byId("newteam-mission").value], [name, mission], "the owner's text in an older saved form was lost");
    pick(byId("newteam-name"), ""); pick(byId("newteam-mission"), ""); pick(get('[data-new-team-repository="alpha"]'));
  }
  await edited("name", () => pick(byId("newteam-name"), "payments"), () => pick(byId("newteam-name"), ""));
  await edited("folder", () => pick(get('[data-new-team-repository="beta"]')), () => pick(get('[data-new-team-repository="alpha"]')));
  await edited("provider", () => pick(byId("newteam-lead-harness"), "agy"),
    () => { pick(byId("newteam-lead-harness"), "claude"); pick(byId("newteam-lead-model"), "claude-opus-5-5"); });
  await edited("removed coder", () => fire("click", team().querySelectorAll(".newteam-remove")[1]),
    () => { fire("click", get(".newteam-add")); pick(team().querySelectorAll(".newteam-coder-select")[1], "claude-haiku-example"); });
  await edited("added coder", () => fire("click", get(".newteam-add")), () => fire("click", team().querySelectorAll(".newteam-remove")[2]));
  await edited("open folder browser", () => fire("click", get("[data-folder-browse]")), () => fire("click", get("[data-folder-cancel]")));

  pick(get('[data-new-team-repository="beta"]')); pick(byId("newteam-name"), "payments"); pick(byId("newteam-mission"), "Fix the cart.");
  fire("click", get("[data-new-team-start]")); await settle(); await settle();
  fire("click", get("[data-new-team-confirm-start]")); await settle(); await settle();
  assert.strictEqual(get(".newteam-decisions").hidden, false, "the launch did not ask for a decision: " + get(".newteam-result").textContent);
  const inbox = byId("inbox");
  assert.strictEqual(await publish(), false, "an update discarded the open launch decision");
  assert.notStrictEqual(byId("inbox"), inbox, "the open launch decision held the update of the other views");
  fire("click", get("[data-new-team-choices]").querySelector("button")); await settle(); await settle();
  assert.strictEqual(decision, "trust_exact_subject");
  for (const update of ["first", "second"]) {
    assert.strictEqual(await publish(), true, "a started team held the " + update + " update");
    assert.match(get(".newteam-result").textContent, /^R-1: the lead has your ask/, "the " + update + " update removed the confirmation");
  }
  await edited("next draft", () => pick(byId("newteam-name"), "search"), () => pick(byId("newteam-name"), ""));
  assert.strictEqual(get(".newteam-result").textContent, "", "an update restored the confirmation after a new draft");
  assert.deepStrictEqual(errors, []);
})().catch(function (error) { console.error(error.stack); process.exitCode = 1; });
`
