package board

import (
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
)

func TestTeamOrgCanvasInputAndPublication(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Fatal("Node.js is required to exercise the chart canvas")
	}
	js, err := os.ReadFile("web/team_org.js")
	if err != nil {
		t.Fatal(err)
	}
	css, err := os.ReadFile("web/team_org.css")
	if err != nil {
		t.Fatal(err)
	}
	for _, rule := range []string{".team-org.is-canvas .team-org-leads { grid-column: 1; }", ".team-org.is-canvas .team-org-consultants { grid-column: 2; }", "grid-template-columns: 1fr; gap: 10px;", "@media screen and (min-width: 601px)", "height: clamp(420px,65vh,760px)", "overflow: clip", "touch-action: none", "background: var(--surface)", "@media screen and (max-width: 600px)", "@media print", "transform: none !important"} {
		if !strings.Contains(string(css), rule) {
			t.Fatalf("chart canvas CSS lacks %q", rule)
		}
	}
	template, err := os.ReadFile("web/views/team.html")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(template), "style=") || !strings.Contains(string(template), `id="team-org-canvas"`) {
		t.Fatal("chart canvas mount lost its stable id or gained inline style")
	}
	if !strings.Contains(string(template), `<div class="team-org-controls" role="group" aria-label="Team chart controls">`) {
		t.Fatal("chart controls lost their named group role")
	}
	harness := `
const vm = require("vm");
function style() {
  const values = {};
  return {values, transform:"", willChange:"", width:"", height:"",
    setProperty(name, value) { values[name] = String(value); },
    removeProperty(name) { delete values[name]; if (name === "transform") this.transform = ""; if (name === "will-change") this.willChange = ""; }};
}
function classes(node) { return node.className.split(/\s+/).filter(Boolean); }
class FakeElement {
  constructor(tag) { this.tag = tag; this.className = ""; this.attrs = {}; this.children = []; this._text = ""; this.style = style(); this.listeners = {}; this.parentElement = null; this.offsetParent = null; this.id = ""; }
  get classList() { const node = this; return {contains(name) { return classes(node).includes(name); }, add(name) { if (!classes(node).includes(name)) node.className += " " + name; }, remove(name) { node.className = classes(node).filter(x => x !== name).join(" "); }, toggle(name, on) { on ? this.add(name) : this.remove(name); }}; }
  set textContent(value) { this._text = String(value); this.children = []; }
  get textContent() { return this._text + this.children.map(text).join(""); }
  setAttribute(name, value) { this.attrs[name] = String(value); if (name === "id") this.id = String(value); }
  getAttribute(name) { return this.attrs[name]; }
  hasAttribute(name) { return this.attrs[name] !== undefined; }
  removeAttribute(name) { delete this.attrs[name]; }
  append(...nodes) { nodes.forEach(node => { if (node.tag) { node.parentElement = this; node.offsetParent = this; } this.children.push(node); }); }
  appendChild(node) { if (node.parentElement) node.parentElement.children = node.parentElement.children.filter(child => child !== node); node.parentElement = this; node.offsetParent = this; this.children.push(node); return node; }
  insertBefore(node, before) { if (node.parentElement) node.parentElement.children = node.parentElement.children.filter(child => child !== node); node.parentElement = this; node.offsetParent = this; const index = before ? this.children.indexOf(before) : -1; if (index < 0) this.children.push(node); else this.children.splice(index, 0, node); return node; }
  get nextSibling() { if (!this.parentElement) return null; const siblings = this.parentElement.children, index = siblings.indexOf(this); return siblings[index + 1] || null; }
  contains(node) { for (let p = node; p; p = p.parentElement) if (p === this) return true; return false; }
  matches(selector) {
    if (selector.includes(",")) return selector.split(",").some(part => this.matches(part.trim()));
    if (selector.startsWith(".")) return this.classList.contains(selector.slice(1));
    const match = selector.match(/^\[([^=\]]+)(?:="([^"]*)")?\]$/);
    if (match) return this.attrs[match[1]] !== undefined && (match[2] === undefined || this.attrs[match[1]] === match[2]);
    return this.tag === selector;
  }
  closest(selector) { for (let node = this; node; node = node.parentElement) if (node.matches(selector)) return node; return null; }
  querySelectorAll(selector) {
    if (selector.includes(" > ")) {
      const parts = selector.split(" > ");
      let nodes = this.querySelectorAll(parts[0]);
      for (let i = 1; i < parts.length; i++) nodes = nodes.flatMap(parent => parent.children.filter(child => child.tag && child.matches(parts[i])));
      return nodes;
    }
    const result = [];
    this.children.forEach(child => { if (!child.tag) return; if (child.matches(selector)) result.push(child); result.push(...child.querySelectorAll(selector)); });
    return result;
  }
  querySelector(selector) { return this.querySelectorAll(selector)[0] || null; }
  addEventListener(type, listener) { (this.listeners[type] ||= []).push(listener); }
  dispatchEvent(event) {
    event.target ||= this;
    for (let node = this; node && !event.stopped; node = node.parentElement) (node.listeners[event.type] || []).forEach(listener => listener(event));
    return !event.defaultPrevented;
  }
  setPointerCapture(id) { this.captured = id; }
  getBoundingClientRect() { return {left:0, top:0, width:this.clientWidth || 0, height:this.clientHeight || 0}; }
  focus() { document.activeElement = this; this.dispatchEvent({type:"focusin", target:this}); }
  get clientWidth() { if (hiddenView) return 0; if (this.attrs["data-team-org-frame"] !== undefined) { const width = this._clientWidth || (panelWidthProbe && current.workspace.classList.contains("is-panel-open") ? 600 : 1000); if (panelWidthProbe) frameWidths.push(width); return width; } return this.offsetWidth; }
  set clientWidth(value) { this._clientWidth = value; }
  get clientHeight() { if (hiddenView) return 0; return this.attrs["data-team-org-frame"] !== undefined ? 600 : this.offsetHeight; }
  get offsetWidth() {
    if (hiddenView) return 0;
    if (this.classList.contains("team-org-root")) return 260;
    const team = this.closest(".team-org-team");
    if (this.classList.contains("team-org-team")) return Number((this.style.values["--team-width"] || "260px").slice(0, -2));
    if (this.classList.contains("team-org-node")) {
      if (!team) return 260;
      const columns = Number(team.style.values["--columns"] || 1), width = Number(team.style.values["--team-width"].slice(0, -2));
      return (width - (columns - 1) * 10) / columns;
    }
    return team ? Number(team.style.values["--team-width"].slice(0, -2)) : 260;
  }
  get offsetHeight() {
    if (hiddenView) return 0;
    if (this.classList.contains("team-org-node")) return 42 + Math.floor(this.textContent.length / 55) * 12;
    if (this.classList.contains("team-org-role")) return 0;
    if (this.classList.contains("team-org-name")) return 24;
    if (this.classList.contains("read-error")) return 36;
    const children = this.children.filter(child => child.tag);
    if (!children.length) return this._text ? 24 : 0;
    if (this.tag === "ul" && this.parentElement && (this.parentElement.classList.contains("team-org-coders") || this.parentElement.classList.contains("team-org-others"))) {
      const columns = 1;
      let height = 0;
      for (let i = 0; i < children.length; i += columns) height += Math.max(...children.slice(i, i + columns).map(child => child.offsetHeight)) + 10;
      return Math.max(0, height - 10);
    }
    return children.reduce((sum, child) => sum + child.offsetHeight, 0) + Math.max(0, children.length - 1) * 12;
  }
  get offsetLeft() {
    if (hiddenView) return 0;
    if (this.classList.contains("team-org-root") || this.classList.contains("team-org-team")) return 0;
    if (this.tag !== "li" || !this.parentElement || this.parentElement.tag !== "ul") return 0;
    const group = this.parentElement.parentElement;
    if (group && group.classList.contains("team-org-consultants")) return 260;
    if (!group || (!group.classList.contains("team-org-coders") && !group.classList.contains("team-org-others"))) return 0;
    const columns = 1, index = this.parentElement.children.indexOf(this);
    return (index % columns) * (this.children[0].offsetWidth + 10);
  }
  get offsetTop() {
    if (hiddenView) return 0;
    if (this.classList.contains("team-org-root") || this.classList.contains("team-org-team")) return 0;
    if (this.classList.contains("team-org-node")) return 0;
    if (this.tag === "ul") {
      if (this.parentElement.classList.contains("team-org-team")) return 24;
      if (this.parentElement.classList.contains("team-org-root")) return 0;
      return 0;
    }
    if (this.tag === "li" && this.parentElement && this.parentElement.tag === "ul") {
      const group = this.parentElement.parentElement, index = this.parentElement.children.indexOf(this);
      if (group && group.classList.contains("team-org-consultants")) return 0;
      let top = 0;
      if (group && (group.classList.contains("team-org-coders") || group.classList.contains("team-org-others"))) {
        const team = this.closest(".team-org-team"), columns = Number(team.style.values["--columns"] || 1);
        for (let i = 0; i < index; i += columns) top += Math.max(...this.parentElement.children.slice(i, i + columns).map(child => child.offsetHeight)) + 10;
        return top;
      }
      for (let i = 0; i < index; i++) top += this.parentElement.children[i].offsetHeight + 12;
      return top;
    }
    return 0;
  }
}
function text(node) { return node.nodeType === 3 ? node.value : node.textContent; }
function element(tag) { return new FakeElement(tag); }
function attr(name, value) { const node = element("div"); node.setAttribute(name, value); return node; }
function makeView() {
  const view = element("div"), container = element("section"); view.className = "view"; container.className = "team-org";
  const summary = element("p"); summary.setAttribute("data-team-org-summary", ""); container.append(summary);
  ["canvas", "list"].forEach(mode => { const button = element("button"); button.setAttribute("data-team-org-mode", mode); container.append(button); });
  ["out", "in"].forEach(zoom => { const button = element("button"); button.setAttribute("data-team-org-zoom", zoom); container.append(button); });
  container.append(attr("data-team-org-fit", ""));
  const percent = element("span"); percent.setAttribute("data-team-org-percent", ""); container.append(percent);
  const frame = attr("data-team-org-frame", ""); frame.id = "team-org-canvas"; const stage = attr("data-team-org-stage", ""), edges = attr("data-team-org-edges", ""), tree = element("ul");
  tree.setAttribute("data-team-org-tree", ""); stage.append(edges, tree); frame.append(stage); container.append(frame);
  const list = attr("data-team-list", ""); list.hidden = true;
  const listFilters = ["all", "look"].map(kind => { const button = element("button"); button.setAttribute("data-team-list-filter", kind); list.append(button); return button; });
  const listEmpty = attr("data-team-list-empty", ""); listEmpty.hidden = true; list.append(listEmpty);
  const listTable = attr("data-team-list-table", ""); list.append(listTable);
  const listRows = [["working", "lead-a"], ["look you", "coder-0"]].map(entry => {
    const row = element("tr"); row.setAttribute("data-team-list-row", ""); row.setAttribute("data-team-list-groups", entry[0]); row.setAttribute("data-team-org-open", ""); row.setAttribute("data-team-session", "session-0"); row.setAttribute("data-team-handle", entry[1]);
    const button = element("button"); button.setAttribute("data-team-list-open", ""); button.setAttribute("data-team-org-open", ""); button.setAttribute("data-team-session", "session-0"); button.setAttribute("data-team-handle", entry[1]); button.setAttribute("aria-expanded", "false"); row.append(button); listTable.append(row); return row;
  });
  container.append(list);
  const legend = attr("data-team-org-legend", ""); container.append(legend);
  const workspace = attr("data-team-workspace", ""); workspace.append(container);
  const panel = attr("data-team-detail", ""); panel.hidden = true;
  const panelBar = element("div"); panelBar.className = "team-detail-bar"; panel.append(panelBar);
  const panelBody = attr("data-team-detail-body", ""); panel.append(panelBody);
  const home = attr("data-team-article-home", ""), article = element("article"); article.className = "team-session"; article.id = "team/session-0"; article.dataset = {}; article.dataset.teamSession = "session-0"; article.dataset.teamName = "session-0"; article.hidden = false;
  const agent = element("div"); agent.className = "team-agent"; agent.setAttribute("data-team-agent", "lead-a"); article.append(agent);
  const coderAgent = element("div"); coderAgent.className = "team-agent"; coderAgent.setAttribute("data-team-agent", "coder-0"); article.append(coderAgent);
  const composer = element("textarea"); composer.setAttribute("data-owner-send-text", ""); composer.value = ""; article.append(composer);
  const coordinator = element("section"); coordinator.id = "team-coordinator"; coordinator.className = "team-coordinator-detail"; coordinator.setAttribute("data-team-coordinator", ""); coordinator.hidden = false;
  const otherArticle = element("article"); otherArticle.className = "team-session"; otherArticle.id = "team/session-5"; otherArticle.dataset = {teamSession:"session-5", teamName:"session-5"}; otherArticle.hidden = true;
  const otherLeadAgent = element("div"); otherLeadAgent.className = "team-agent"; otherLeadAgent.setAttribute("data-team-agent", "lead-e"); otherArticle.append(otherLeadAgent);
  const index = element("nav"), indexLink = element("a"), otherIndexLink = element("a"); index.className = "team-index"; indexLink.setAttribute("href", "#team%2fsession-0"); otherIndexLink.setAttribute("href", "#team%2fsession-5"); index.append(indexLink, otherIndexLink);
  home.append(article, otherArticle); view.append(index, workspace, panel, coordinator, home);
  return {view, container, frame, stage, edges, tree, percent, workspace, panel, panelBody, get close() { return panel.querySelector("[data-team-detail-close]"); }, home, article, otherArticle, otherLeadAgent, indexLink, otherIndexLink, agent, coderAgent, composer, coordinator, list, listFilters, listRows, listEmpty, listTable};
}
function seat(session, handle, waiting = 0) { return {session, handle, model:"fake-model", state:waiting ? "waits" : "working", state_word:waiting ? "waits for you" : "running", waiting_count:waiting}; }
function makeModel() {
  const teams = [];
  for (let t = 0; t < 6; t++) {
    const session = "session-" + t;
    teams.push({session, name:session, lead_note:t === 0 ? "" : t === 1 || t === 2 ? "2 leads: ambiguous" : "No guide declared", leads:t === 0 ? [seat(session, "lead-a")] : t === 1 ? [seat(session, "lead-b"), seat(session, "lead-c")] : t === 2 ? [seat(session, "lead-d")] : [], consultants:t === 0 ? [seat(session, "helper-a", 2)] : [], coders:Array.from({length:20}, (_,i) => seat(session, "coder-" + i))});
  }
  return {dir:"fake-directory", team_org:{root:seat("root", "owner-agent"), teams}};
}
let hiddenView = false, phone = false, listDesktop = false, panelWidthProbe = false, frameWidths = [];
const encoded = {textContent:""};
const storage = {}, frames = [], windowListeners = {};
const document = {activeElement:null, createElement:element, createTextNode(value) { return {nodeType:3,value:String(value)}; }, getElementById(id) { if (id === "model") return encoded; if (current && current.coordinator && current.coordinator.id === id) return current.coordinator; if (current && current.article && current.article.id === id) return current.article; if (current && current.otherArticle && current.otherArticle.id === id) return current.otherArticle; return current ? current.view.querySelectorAll("[data-team-org-node]").find(node => node.id === id) || null : null; }};
const window = {location:{hash:""}, sessionStorage:{getItem(key) { return storage[key] || null; }, setItem(key, value) { storage[key] = String(value); }},
  getComputedStyle(node) { return {overflow:!phone && node === current.frame && current.container.classList.contains("is-canvas") ? "clip" : "visible", display:listDesktop && node === current.list ? "block" : "none"}; },
  requestAnimationFrame(callback) { frames.push(callback); return frames.length; }, cancelAnimationFrame(id) { frames[id - 1] = null; },
  addEventListener(type, listener) { (windowListeners[type] ||= []).push(listener); }};
const context = {window, document, console};
vm.createContext(context);
vm.runInContext(SCRIPT, context);
let model = makeModel(), current = makeView();
encoded.textContent = JSON.stringify(model);
function render() { context.window.amqRenderTeamOrg(current.view, "session-0"); }
function flushFrames() { const pending = frames.splice(0); pending.forEach(callback => callback && callback()); }
function event(type, properties = {}) { return Object.assign({type, defaultPrevented:false, stopped:false, preventDefault() { this.defaultPrevented = true; }, stopPropagation() { this.stopped = true; }}, properties); }
function transform() { const match = current.stage.style.transform.match(/translate\(([-\d.]+)px,([-\d.]+)px\) scale\(([\d.]+)\)/); if (!match) throw new Error("missing transform: " + current.stage.style.transform); return {dx:Number(match[1]), dy:Number(match[2]), k:Number(match[3])}; }
function click(target, properties = {}) { const e = event("click", properties); target.dispatchEvent(e); return e; }
function wheel(properties = {}) { const e = event("wheel", Object.assign({deltaY:0, deltaMode:0, clientX:300, clientY:200}, properties)); current.frame.dispatchEvent(e); return e; }
function point(node) {
  let x = 0, y = 0, top = null;
  for (let part = node; part && part !== current.tree; part = part.offsetParent) { x += part.offsetLeft || 0; y += part.offsetTop || 0; if (part.classList.contains("team-org-root") || part.classList.contains("team-org-team")) top = part; }
  if (top) { x += Number(top.style.values["--x"].slice(0, -2)); y += Number(top.style.values["--y"].slice(0, -2)); }
  const view = transform(); return {x:(x + node.offsetWidth / 2) * view.k + view.dx, y:(y + node.offsetHeight / 2) * view.k + view.dy};
}
function worldPoint(node) { const p = point(node), v = transform(); return {x:(p.x - v.dx) / v.k, y:(p.y - v.dy) / v.k}; }
function assert(ok, message) { if (!ok) throw new Error(message); }
function clamp2(k) { return Math.max(0.5, Math.min(2, k)); }
hiddenView = true; render(); hiddenView = false; render();
{ const v = transform(); assert(v.dx === 24 && v.dy === 24 && v.k === 0.75, "T2 a hidden first render moved the first visible view: " + JSON.stringify(v)); }
render();
assert(current.container.classList.contains("is-canvas") && current.coordinator.hidden, "default Canvas did not hide the server-visible coordinator section");
// #2682 part 3 review: the base session is a team, not the coordinator.
{ const savedModel = model, savedHash = window.location.hash;
  model = makeModel(); const base = model.team_org.teams[0]; base.session = ""; base.name = "base";
  base.leads.concat(base.consultants, base.coders).forEach(face => { face.session = ""; });
  current = makeView(); current.article.id = "team/base"; current.article.dataset.teamSession = ""; window.location.hash = "#team/base"; encoded.textContent = JSON.stringify(model); render();
  const baseLead = current.tree.querySelector(".team-org-leads").querySelector("[data-team-org-open]"); click(baseLead);
  assert(window.location.hash === "#team/base" && current.panelBody.children.includes(current.article) && !current.panelBody.children.includes(current.coordinator), "base lead opened the coordinator or an invalid #team/ route");
  const baseCoder = current.tree.querySelector(".team-org-coders").querySelector("[data-team-org-open]"); click(baseCoder); (windowListeners.resize || []).forEach(listener => listener());
  assert(current.panelBody.children.includes(current.article) && baseCoder.getAttribute("aria-expanded") === "true", "base coder lost selection on resize");
  model = savedModel; current = makeView(); window.location.hash = savedHash; encoded.textContent = JSON.stringify(model); render(); }
assert(document.activeElement !== current.article, "initial render moved focus without a click");
assert(current.tree.querySelectorAll("[data-team-org-node]").length === 126, "one DOM lost seats or notes");
assert(current.tree.querySelector(".team-org-root").querySelector("[data-team-org-node]").id === "team-org-root-owner-agent", "stable card id missing");
assert(current.tree.textContent.includes("No guide declared"), "lead note left the single tree");
assert(!current.tree.querySelectorAll("[data-team-org-session]")[0].querySelector(".team-org-name") && current.tree.querySelectorAll("[data-team-org-session]")[1].querySelector(".team-org-name"), "single-lead team kept a duplicate name header");
const leadCard = current.tree.querySelector(".team-org-leads").querySelector("[data-team-org-node]");
// #2682 part 3 review: selection moves the original server-rendered article, never a clone.
const leadOpen = leadCard.querySelector("[data-team-org-open]");
assert(leadOpen && leadOpen.tag === "button" && leadOpen.textContent === "" && leadCard.querySelector(".team-org-card-text").textContent.includes("lead-a"), "JavaScript did not separate the lead panel button from its text");
(windowListeners.resize || []).forEach(listener => listener());
assert(leadOpen.getAttribute("aria-expanded") === "true", "route-open panel lost its lead card on the next sync");
click(current.close); assert(document.activeElement === leadOpen, "route-open Close did not return focus to the lead card");
click(leadOpen);
assert(current.panelBody.children.includes(current.article) && !current.home.children.includes(current.article) && current.article.id === "team/session-0", "lead selection did not move the original article");
click(current.close);
assert(current.home.children.includes(current.article) && current.panel.hidden && document.activeElement === leadOpen, "Close did not restore the article and focus");
click(leadOpen);
const listMode = current.container.querySelector('[data-team-org-mode="list"]'), canvasMode = current.container.querySelector('[data-team-org-mode="canvas"]');
listMode.focus(); click(listMode);
assert(leadOpen.hidden && leadOpen.getAttribute("aria-expanded") == null && !leadOpen.disabled && current.home.children.includes(current.article), "List still exposed a card button: " + JSON.stringify({attrs:leadOpen.attrs, hidden:leadOpen.hidden}));
click(leadOpen); assert(current.home.children.includes(current.article) && current.panel.hidden, "List card click moved the article into the panel");
click(current.indexLink); assert(current.home.children.includes(current.article) && current.panel.hidden, "List index click moved the article into the panel");
canvasMode.focus(); click(canvasMode);
assert(document.activeElement === canvasMode && document.activeElement !== current.article && !leadOpen.hidden && leadOpen.getAttribute("aria-expanded") === "true", "List to Canvas did not restore native card semantics and focus");
click(current.close);
const coderOpen = current.tree.querySelector(".team-org-coders").querySelector("[data-team-org-open]"), beforeCoderHash = window.location.hash;
click(coderOpen);
assert(window.location.hash === beforeCoderHash && current.coderAgent.classList.contains("is-selected") && !current.agent.classList.contains("is-selected"), "coder selection changed the URL or missed its Agents row");
// #2682 part 3 review: Escape must not destroy a non-empty composer draft.
current.composer.value = "draft"; current.composer.focus(); current.composer.dispatchEvent(event("keydown", {key:"Escape"}));
assert(current.panelBody.children.includes(current.article) && current.composer.value === "draft", "Escape discarded a non-empty composer");
current.close.focus(); current.close.dispatchEvent(event("keydown", {key:"Escape"}));
assert(current.home.children.includes(current.article) && current.composer.value === "draft" && document.activeElement === coderOpen, "Escape outside the composer was blocked or discarded its draft");
click(coderOpen); current.composer.value = ""; current.composer.focus(); current.composer.dispatchEvent(event("keydown", {key:"Escape"}));
assert(current.home.children.includes(current.article) && document.activeElement === coderOpen, "empty-composer Escape did not close and restore focus");
// #2682 part 3 review: another team's seat must not replace the URL's selected team.
const otherCoder = current.tree.querySelectorAll("[data-team-org-open]").find(node => node.getAttribute("data-team-session") === "session-5" && node.getAttribute("data-team-handle") === "coder-0");
click(otherCoder); (windowListeners.resize || []).forEach(listener => listener());
assert(window.location.hash === "#team/session-0" && current.panelBody.children.includes(current.otherArticle) && otherCoder.getAttribute("aria-expanded") === "true", "resize dropped another team's coder selection");
click(current.close);
assert(!current.article.hidden && current.otherArticle.hidden, "Close left another team visible instead of the URL's team");
click(current.indexLink);
assert(current.panelBody.children.includes(current.article), "the current team index link did not reopen after Close");
click(current.close);
window.location.hash = "#view-team"; current.view.dataset = {teamSelected:"team/session-0"};
click(otherCoder); (windowListeners.resize || []).forEach(listener => listener());
assert(current.panelBody.children.includes(current.otherArticle) && otherCoder.getAttribute("aria-expanded") === "true", "#view-team resize replaced the selected coder with the route lead");
click(current.close); window.location.hash = "#team/session-0";
model.team_org.teams[5].leads = [seat("session-5", "lead-e")]; model.team_org.teams[5].lead_note = ""; encoded.textContent = JSON.stringify(model); render();
click(current.otherIndexLink); window.location.hash = "#team/session-5"; current.view.dataset = {teamSelected:"team/session-5"}; current.article.hidden = true; current.otherArticle.hidden = false; render();
assert(current.otherLeadAgent.classList.contains("is-selected") && current.otherLeadAgent.getAttribute("aria-current") === "true" && !current.agent.classList.contains("is-selected") && current.agent.getAttribute("aria-current") == null, "index route did not move Agents selection to the new lead");
click(current.close); window.location.hash = "#team/session-0"; current.view.dataset = {teamSelected:"team/session-0"}; current.article.hidden = false; current.otherArticle.hidden = true; render();
const coordinatorOpen = current.tree.querySelector(".team-org-root").querySelector("[data-team-org-open]"); click(coordinatorOpen);
assert(current.panelBody.children.includes(current.coordinator) && current.article.hidden, "coordinator selection did not use its server-rendered section");
(windowListeners.resize || []).forEach(listener => listener());
assert(current.panelBody.children.includes(current.coordinator), "resize replaced the coordinator with the team lead");
click(current.container.querySelector('[data-team-org-mode="list"]')); assert(!current.coordinator.hidden && current.coordinator.parentElement !== current.panelBody, "List cannot reach the coordinator section"); click(current.container.querySelector('[data-team-org-mode="canvas"]'));
assert(current.panelBody.children.includes(current.coordinator), "List and Canvas lost the coordinator selection");
click(current.close);
assert(current.coordinator.hidden && !current.panelBody.children.includes(current.coordinator) && !current.article.hidden, "coordinator Close did not restore its section and the selected team article");
click(coordinatorOpen); click(current.indexLink);
assert(current.panelBody.children.includes(current.article) && current.tree.querySelector(".team-org-leads").querySelector("[data-team-org-open]").getAttribute("aria-expanded") === "true" && current.coordinator.hidden, "same-team index did not replace the coordinator with the lead panel");
click(current.close);
assert(leadCard.textContent.includes("session-0") && leadCard.textContent.includes("lead-a"), "lead card lost its team name or handle");
assert(leadCard.querySelector(".team-org-prompt") && leadCard.textContent.includes("prompt state not reported"), "card prompt fallback is missing");
const consultantCard = current.tree.querySelector(".team-org-consultants").querySelector("[data-team-org-node]"), leadCenter = worldPoint(leadCard), consultantCenter = worldPoint(consultantCard), waitY = (leadCenter.y + consultantCenter.y) / 2;
assert(current.edges.children.some(edge => edge.classList.contains("team-org-edge-h") && edge.getAttribute("data-team-org-waits") === "true" && Math.abs(parseFloat(edge.style.values["--y"]) - waitY) < 0.001 && parseFloat(edge.style.values["--w"]) > 0), "lead-to-consultant wait connector collapsed: " + JSON.stringify({waitY, edges:current.edges.children.map(edge => edge.style.values)}));
// #2682 cards review: a single unambiguous lead is the coordinator's target; ambiguous teams use the team top.
assert(current.edges.children.some(edge => edge.classList.contains("team-org-edge-v") && parseFloat(edge.style.values["--x"]) === leadCenter.x && Math.abs(parseFloat(edge.style.values["--y"]) + parseFloat(edge.style.values["--h"]) - leadCenter.y) < 0.001), "coordinator edge missed the single lead's centre");
const ambiguousTeam = current.tree.querySelectorAll("[data-team-org-session]")[1], teamX = Number(ambiguousTeam.style.values["--x"].slice(0, -2)), teamY = Number(ambiguousTeam.style.values["--y"].slice(0, -2)), hubX = teamX + Number(ambiguousTeam.style.values["--team-width"].slice(0, -2)) / 2;
assert(current.edges.children.some(edge => edge.classList.contains("team-org-edge-v") && parseFloat(edge.style.values["--x"]) === hubX && Math.abs(parseFloat(edge.style.values["--y"]) + parseFloat(edge.style.values["--h"]) - teamY) < 0.001), "an ambiguous team used its first lead as the command hub");
const notedTeam = current.tree.querySelectorAll("[data-team-org-session]")[2], notedLead = notedTeam.querySelector(".team-org-leads").querySelector("[data-team-org-node]");
assert(notedTeam.querySelector(".team-org-name") && !notedLead.querySelector(".team-org-lead-team"), "an ambiguous lead note lost the separate team name or named the lead card");
const notedX = Number(notedTeam.style.values["--x"].slice(0, -2)), notedY = Number(notedTeam.style.values["--y"].slice(0, -2)), notedHubX = notedX + Number(notedTeam.style.values["--team-width"].slice(0, -2)) / 2;
assert(current.edges.children.some(edge => edge.classList.contains("team-org-edge-v") && parseFloat(edge.style.values["--x"]) === notedHubX && Math.abs(parseFloat(edge.style.values["--y"]) + parseFloat(edge.style.values["--h"]) - notedY) < 0.001), "a lead-note team used its only lead as the command hub");
assert(transform().k >= 0.75, "initial fit is unreadable");
const layoutBefore = JSON.stringify(current.tree.querySelectorAll("[data-team-org-session]").map(node => node.style.values));
const edgeCount = current.edges.children.length;
render();
assert(JSON.stringify(current.tree.querySelectorAll("[data-team-org-session]").map(node => node.style.values)) === layoutBefore && current.edges.children.length === edgeCount, "layout changed on identical render");
assert((current.frame.listeners.wheel || []).length === 1 && (current.container.listeners.click || []).length === 1, "render duplicated listeners");
const longHandle = "long-" + "x".repeat(160), oldHeight = current.stage.style.height;
model.team_org.teams.forEach(team => { team.coders[0].handle = longHandle; });
encoded.textContent = JSON.stringify(model); render();
assert(Number(current.stage.style.height.slice(0, -2)) > Number(oldHeight.slice(0, -2)), "wrapped card did not change measured layout: " + oldHeight + " -> " + current.stage.style.height);
const beforePlain = current.stage.style.transform, plain = wheel({deltaY:100});
assert(!plain.defaultPrevented && current.stage.style.transform === beforePlain && frames.length === 0, "plain wheel did not scroll the page");
const beforeZoom = transform(), modified = wheel({deltaY:-10, ctrlKey:true});
assert(modified.defaultPrevented, "modified wheel was not captured"); flushFrames();
const afterZoom = transform(), worldX = (300 - beforeZoom.dx) / beforeZoom.k, worldY = (200 - beforeZoom.dy) / beforeZoom.k;
assert(Math.abs(worldX * afterZoom.k + afterZoom.dx - 300) < 0.001 && Math.abs(worldY * afterZoom.k + afterZoom.dy - 200) < 0.001, "zoom moved the pointer anchor");
wheel({deltaY:-10000, metaKey:true}); flushFrames(); assert(transform().k === 2, "zoom maximum is not 2");
wheel({deltaY:10000, ctrlKey:true}); flushFrames(); assert(transform().k === 0.5, "zoom minimum is not 0.5");
click(current.container.querySelector("[data-team-org-fit]")); assert(transform().k >= 0.5 && current.percent.textContent !== "", "Fit did not update the view");
const card = current.tree.querySelector('[data-session="session-5"]');
const beforeKeys = transform();
const leftKey = event("keydown", {key:"ArrowLeft"}); current.frame.dispatchEvent(leftKey);
assert(leftKey.defaultPrevented && transform().dx === beforeKeys.dx + 48, "focused-frame ArrowLeft did not pan");
const rightKey = event("keydown", {key:"ArrowRight"}); current.frame.dispatchEvent(rightKey);
assert(rightKey.defaultPrevented && transform().dx === beforeKeys.dx, "focused-frame ArrowRight did not pan back");
const upKey = event("keydown", {key:"ArrowUp"}); current.frame.dispatchEvent(upKey);
assert(upKey.defaultPrevented && transform().dy === beforeKeys.dy + 48, "focused-frame ArrowUp did not pan");
const downKey = event("keydown", {key:"ArrowDown"}); current.frame.dispatchEvent(downKey);
assert(downKey.defaultPrevented && transform().dy === beforeKeys.dy, "focused-frame ArrowDown did not pan back");
const plusKey = event("keydown", {key:"+"}); current.frame.dispatchEvent(plusKey);
assert(plusKey.defaultPrevented && transform().k === beforeKeys.k * 1.25, "focused-frame + did not zoom");
const minusKey = event("keydown", {key:"-"}); current.frame.dispatchEvent(minusKey);
assert(minusKey.defaultPrevented && transform().k === beforeKeys.k, "focused-frame - did not zoom back");
const zeroKey = event("keydown", {key:"0"}); current.frame.dispatchEvent(zeroKey);
assert(zeroKey.defaultPrevented && transform().k === 0.5, "focused-frame 0 did not fit");
["0", "=", "-", "ArrowLeft"].forEach(key => ["ctrlKey", "metaKey", "altKey"].forEach(modifier => {
  const before = current.stage.style.transform, e = event("keydown", {key, [modifier]:true}); current.frame.dispatchEvent(e);
  assert(!e.defaultPrevented && current.stage.style.transform === before, "focused frame took the browser shortcut " + modifier + "+" + key); }));
{ const fitTransform = current.stage.style.transform, fitK = transform().k; current.frame.dispatchEvent(event("keydown", {key:"="}));
  assert(transform().k === fitK * 1.25, "= did not zoom"); current.frame.dispatchEvent(event("keydown", {key:"ArrowLeft"})); current.frame.dispatchEvent(event("keydown", {key:"0"}));
  assert(current.stage.style.transform === fitTransform, "0 did not return to Fit"); }
const beforeCardKey = current.stage.style.transform, cardKey = event("keydown", {key:"ArrowLeft"}); card.dispatchEvent(cardKey);
assert(!cardKey.defaultPrevented && current.stage.style.transform === beforeCardKey, "a card arrow key was captured by the frame");
card.dispatchEvent(event("pointerdown", {button:0, pointerId:1, clientX:300, clientY:200}));
card.dispatchEvent(event("pointermove", {pointerId:1, buttons:1, clientX:303, clientY:200}));
card.dispatchEvent(event("pointerup", {pointerId:1, clientX:303, clientY:200}));
const click3 = click(card); assert(!click3.defaultPrevented, "3 px click was swallowed: " + JSON.stringify(click3.target.attrs));
assert(current.frame.captured === undefined, "T1 a click captured the pointer, so the browser sends its click to the frame, not the link");
card.dispatchEvent(event("pointerdown", {button:0, pointerId:2, clientX:300, clientY:200}));
card.dispatchEvent(event("pointermove", {pointerId:2, buttons:1, clientX:305, clientY:200}));
card.dispatchEvent(event("pointerup", {pointerId:2, clientX:305, clientY:200}));
assert(click(card).defaultPrevented, "5 px drag-end click was not swallowed");
assert(current.frame.captured === 2, "T1 a drag did not capture the pointer");
// #2682 part 3 review: the card button itself remains a drag and pinch surface.
const gestureButton = card.querySelector("[data-team-org-open]"), beforeButtonDrag = transform().dx;
gestureButton.dispatchEvent(event("pointerdown", {button:0, pointerId:20, clientX:300, clientY:200}));
gestureButton.dispatchEvent(event("pointermove", {pointerId:20, buttons:1, clientX:320, clientY:200}));
gestureButton.dispatchEvent(event("pointerup", {pointerId:20, clientX:320, clientY:200}));
assert(transform().dx !== beforeButtonDrag && click(gestureButton).defaultPrevented, "a drag from the card button did not pan");
card.dispatchEvent(event("pointerdown", {button:0, pointerId:3, clientX:300, clientY:200}));
card.dispatchEvent(event("pointermove", {pointerId:3, buttons:1, clientX:306, clientY:200}));
card.dispatchEvent(event("pointercancel", {pointerId:3, clientX:306, clientY:200}));
assert(!current.frame.classList.contains("is-dragging") && !current.stage.style.willChange, "pointer cancellation left gesture state");
assert(!click(card).defaultPrevented, "pointer cancellation armed click suppression");
current.frame.captured = undefined;
const beforeOutsideRelease = current.stage.style.transform;
card.dispatchEvent(event("pointerdown", {button:0, pointerId:5, clientX:300, clientY:200}));
(windowListeners.pointerup || []).forEach(listener => listener(event("pointerup", {pointerId:5, clientX:500, clientY:300})));
card.dispatchEvent(event("pointermove", {pointerId:5, buttons:1, clientX:320, clientY:200}));
assert(current.stage.style.transform === beforeOutsideRelease && current.frame.captured === undefined, "a release outside the frame left the next hover panning");
const pinchStart = transform(), pinchWorldX = (450 - pinchStart.dx) / pinchStart.k, pinchWorldY = (300 - pinchStart.dy) / pinchStart.k;
card.dispatchEvent(event("pointerdown", {button:0, pointerId:11, pointerType:"touch", clientX:400, clientY:300}));
card.dispatchEvent(event("pointerdown", {button:0, pointerId:12, pointerType:"touch", clientX:500, clientY:300}));
const pinchMove = event("pointermove", {pointerId:12, pointerType:"touch", buttons:1, clientX:540, clientY:300}); card.dispatchEvent(pinchMove);
const pinched = transform();
assert(pinchMove.defaultPrevented && Math.abs(pinched.k - Math.min(2, pinchStart.k * 1.4)) < 0.001, "two-touch pinch did not zoom");
assert(Math.abs(pinchWorldX * pinched.k + pinched.dx - 470) < 0.001 && Math.abs(pinchWorldY * pinched.k + pinched.dy - 300) < 0.001, "pinch moved its midpoint anchor: " + JSON.stringify({pinched, pinchWorldX, pinchWorldY}));
card.dispatchEvent(event("pointerup", {pointerId:11, pointerType:"touch", clientX:400, clientY:300}));
card.dispatchEvent(event("pointerup", {pointerId:12, pointerType:"touch", clientX:540, clientY:300}));
current.frame.captured = undefined;
card.dispatchEvent(event("pointerdown", {button:0, pointerId:4, clientX:300, clientY:200}));
card.dispatchEvent(event("pointermove", {pointerId:4, buttons:1, clientX:9000, clientY:9000}));
card.dispatchEvent(event("pointerup", {pointerId:4, clientX:9000, clientY:9000}));
{ const v = transform(); assert(v.dx === 24 && v.dy === 24, "a positive drag did not stop at the upper frame bounds: " + JSON.stringify(v)); }
{ const pinchStart = transform();
card.dispatchEvent(event("pointerdown", {button:0, pointerId:15, pointerType:"touch", clientX:400, clientY:300}));
card.dispatchEvent(event("pointerdown", {button:0, pointerId:16, pointerType:"touch", clientX:500, clientY:300}));
card.dispatchEvent(event("pointermove", {pointerId:16, pointerType:"touch", buttons:1, clientX:540, clientY:300}));
card.dispatchEvent(event("lostpointercapture", {pointerId:15, pointerType:"touch"}));
card.dispatchEvent(event("pointermove", {pointerId:16, pointerType:"touch", buttons:1, clientX:600, clientY:300}));
assert(Math.abs(transform().k - clamp2(pinchStart.k * 2)) < 0.001, "pinch did not stay relative to its start, or a card's implicit capture loss ended it");
card.dispatchEvent(event("pointermove", {pointerId:16, pointerType:"touch", buttons:1, clientX:5000, clientY:300})); assert(transform().k === 2, "pinch maximum is not 2");
card.dispatchEvent(event("pointermove", {pointerId:16, pointerType:"touch", buttons:1, clientX:400.5, clientY:300})); assert(transform().k === 0.5, "pinch minimum is not 0.5");
card.dispatchEvent(event("pointerup", {pointerId:15, pointerType:"touch"}));
card.dispatchEvent(event("pointerup", {pointerId:16, pointerType:"touch"}));
assert(click(card).defaultPrevented, "a click after a pinch opened a card");
card.dispatchEvent(event("pointerdown", {button:0, pointerId:13, pointerType:"touch", clientX:400, clientY:300}));
card.dispatchEvent(event("pointerdown", {button:0, pointerId:14, pointerType:"touch", clientX:500, clientY:300}));
card.dispatchEvent(event("pointerup", {pointerId:13, pointerType:"touch"})); card.dispatchEvent(event("pointerup", {pointerId:14, pointerType:"touch"}));
card.dispatchEvent(event("keydown", {key:"Enter"})); assert(!click(card, {detail:0}).defaultPrevented, "a pinch swallowed the next keyboard activation");
{ const g0 = transform(), gx = (400 - g0.dx) / g0.k, gs = event("gesturestart", {scale:1, clientX:400, clientY:300}); current.frame.dispatchEvent(gs);
  const gc = event("gesturechange", {scale:1.2, clientX:400, clientY:300}); current.frame.dispatchEvent(gc); const g1 = transform();
  assert(gs.defaultPrevented && gc.defaultPrevented && Math.abs(g1.k - clamp2(g0.k * 1.2)) < 0.001 && Math.abs(gx * g1.k + g1.dx - 400) < 0.001, "Safari gesture did not zoom at its point");
  current.frame.dispatchEvent(event("gesturechange", {scale:100, clientX:400, clientY:300})); assert(transform().k === 2, "Safari gesture maximum is not 2");
  current.frame.dispatchEvent(event("gestureend", {scale:100})); } }
click(current.container.querySelector('[data-team-org-mode="list"]'));
assert(!current.container.classList.contains("is-canvas") && storage["amq-board-ui:fake-directory:team-chart"] === "list" && !current.stage.style.transform, "List did not restore the nested list or persist only mode");
{ const listKey = event("keydown", {key:"ArrowLeft"}); current.frame.dispatchEvent(listKey); assert(!listKey.defaultPrevented, "List mode captured a frame key"); }
click(current.container.querySelector('[data-team-org-mode="canvas"]'));
assert(current.container.classList.contains("is-canvas") && storage["amq-board-ui:fake-directory:team-chart"] === "canvas", "Canvas did not resume");
click(current.container.querySelector("[data-team-org-fit]"));
const focusCard = current.tree.querySelectorAll('[data-session="session-5"]')[19], beforeFocusK = transform().k;
focusCard.focus();
assert(transform().k >= Math.max(0.75, beforeFocusK), "focus reveal did not restore readable zoom");
const focusedPoint = point(focusCard);
assert(focusedPoint.x >= 0 && focusedPoint.x <= 1000 && focusedPoint.y >= 0 && focusedPoint.y <= 600, "focused card stayed off screen");
model.team_org.teams.unshift({session:"session-new", name:"session-new", coders:[seat("session-new", "coder-new")]});
encoded.textContent = JSON.stringify(model);
const replacement = makeView(); current = replacement; render();
const restored = current.tree.querySelectorAll('[data-session="session-5"]')[19], restoredPoint = point(restored);
assert(Math.abs(restoredPoint.x - focusedPoint.x) < 0.001 && Math.abs(restoredPoint.y - focusedPoint.y) < 0.001, "publication moved the focused anchor");
assert((current.frame.listeners.wheel || []).length === 1, "replacement frame bound duplicate input");
const beforeResize = transform().k; current.frame.clientWidth = 700;
(windowListeners.resize || []).forEach(listener => listener()); assert(transform().k === beforeResize, "resize unexpectedly refit the canvas");
click(current.container.querySelector("[data-team-org-fit]"));
{ const fitView = current.stage.style.transform; const again = makeView(); current = again; render();
  assert(current.stage.style.transform === fitView, "T5 a publication undid Fit: " + fitView + " -> " + current.stage.style.transform); }
model.team_org.root = null; encoded.textContent = JSON.stringify(model); render();
const withoutRoot = current.tree.querySelectorAll("[data-team-org-session]");
{ phone = true; const narrow = makeView(); current = narrow; render(); phone = false;
  (windowListeners.resize || []).forEach(listener => listener());
  const teams = current.tree.querySelectorAll("[data-team-org-session]");
  assert(teams[1].style.values["--x"] !== undefined && teams[0].style.values["--x"] !== teams[1].style.values["--x"] && current.stage.style.transform, "T3 widening from phone width left the chart without a layout"); }
assert(withoutRoot[0].style.values["--x"] !== withoutRoot[1].style.values["--x"], "teams overlap without a coordinator");
model.team_org.teams[1].leads = [{session:"session-0",handle:"team",team_name:"session-0",model:"pi",state:"working",state_word:"running",waiting_count:0},{session:"session-0",handle:"lead-b",model:"pi",state:"working",state_word:"running",waiting_count:0}];
encoded.textContent = JSON.stringify(model); render();
const ambiguousName = current.tree.querySelectorAll(".team-org-name-toggle").find(node => node.getAttribute("data-team-session") === "session-0"), ambiguousHash = window.location.hash;
assert(ambiguousName && ambiguousName.getAttribute("aria-label") === "Open session-0 team details" && ambiguousName.parentElement.textContent === "session-0", "two leads did not expose the team-name panel button beside its text");
const openIDs = current.tree.querySelectorAll("[data-team-org-open]").map(node => node.id);
assert(new Set(openIDs).size === openIDs.length, "a seat named team collides with the team-name button id");
click(ambiguousName);
assert(window.location.hash === ambiguousHash && current.panelBody.children.includes(current.article) && !current.agent.classList.contains("is-selected") && !current.coderAgent.classList.contains("is-selected"), "two-lead name did not open a neutral team panel without changing the URL");
click(current.close);
model.team_org.teams[1].leads = model.team_org.teams[1].leads.slice(0,1); encoded.textContent = JSON.stringify(model); render();
// #2682 review: a lead hash change replaces its clicked card synchronously.
window.location.hash = "#team/session-0"; current.view.dataset = {teamSelected:"team/session-0"}; current.article.hidden = false; current.otherArticle.hidden = true; render();
const detachedLead = current.tree.querySelectorAll("[data-team-org-open]").find(node => node.getAttribute("data-team-session") === "session-5" && node.hasAttribute("data-team-org-lead"));
window.amqRestoreTeamChat = function () { current.view.dataset = {teamSelected:"team/session-5"}; current.article.hidden = true; current.otherArticle.hidden = false; render(); };
click(detachedLead);
const freshLeadAfterHash = current.tree.querySelectorAll("[data-team-org-open]").find(node => node.getAttribute("data-team-session") === "session-5" && node.hasAttribute("data-team-org-lead"));
assert(freshLeadAfterHash !== detachedLead && freshLeadAfterHash.getAttribute("aria-expanded") === "true" && detachedLead.getAttribute("aria-expanded") === "false", "lead click retained the detached card after publication");
current.close.focus(); current.close.dispatchEvent(event("keydown", {key:"Escape"}));
assert(document.activeElement === freshLeadAfterHash, "Escape returned focus to the detached lead card");
delete window.amqRestoreTeamChat; window.location.hash = "#team/session-0"; current.view.dataset = {teamSelected:"team/session-0"}; current.article.hidden = false; current.otherArticle.hidden = true; render();
// #2682 part 3 review and #2652: an applied update reselects the fresh article and card.
const updateLead = current.tree.querySelector(".team-org-leads").querySelector("[data-team-org-open]"); click(updateLead);
const oldPanelArticle = current.article, panelReplacement = makeView(); current = panelReplacement; render();
const freshLead = current.tree.querySelector(".team-org-leads").querySelector("[data-team-org-open]");
assert(current.article !== oldPanelArticle && current.panelBody.children.includes(current.article) && freshLead.id === updateLead.id && freshLead.getAttribute("aria-expanded") === "true", "update did not reselect the fresh panel article");
click(current.close);
// #2698 review coverage: a short chart retains its dynamic upper pan bound.
model = makeModel(); model.team_org.teams = model.team_org.teams.slice(0, 1); model.team_org.teams[0].coders = model.team_org.teams[0].coders.slice(0, 3);
encoded.textContent = JSON.stringify(model); current = makeView(); render(); click(current.container.querySelector("[data-team-org-fit]"));
wheel({deltaY:10000, ctrlKey:true}); flushFrames();
const shortCard = current.tree.querySelector(".team-org-coders").querySelector("[data-team-org-node]");
shortCard.dispatchEvent(event("pointerdown", {button:0, pointerId:21, clientX:300, clientY:200}));
shortCard.dispatchEvent(event("pointermove", {pointerId:21, buttons:1, clientX:9000, clientY:9000}));
shortCard.dispatchEvent(event("pointerup", {pointerId:21, clientX:9000, clientY:9000}));
{ const v = transform(), h = Number(current.stage.style.height.slice(0, -2)); assert(Math.abs(v.dy - (600 - 24 - h * v.k)) < 0.001, "a short chart missed its upper pan bound: " + JSON.stringify(v) + " height=" + h); }
// #2682 review: measure the actual frame used by the first panel-aware fit.
current = makeView(); current.view.dataset = {teamSelected:"team/session-5"}; current.article.hidden = true; current.otherArticle.hidden = false; window.location.hash = "#view-team"; model = makeModel(); encoded.textContent = JSON.stringify(model);
frameWidths = []; panelWidthProbe = true; render(); panelWidthProbe = false;
assert(frameWidths.at(-1) === 600, "first fit did not measure the narrowed 600px frame: " + JSON.stringify(frameWidths));
// Teams List review: rows open the original server panel and filters hide only nonmatching rows.
listDesktop = true; current = makeView(); current.view.dataset = {teamSelected:"team/session-0"}; current.article.hidden = false; current.otherArticle.hidden = true; window.location.hash = "#team/session-0"; render();
click(current.container.querySelector('[data-team-org-mode="list"]'));
assert(current.container.classList.contains("is-list") && !current.list.hidden, "List mode did not reveal its server table");
click(current.listRows[0]);
assert(current.panelBody.children.includes(current.article) && !current.home.children.includes(current.article), "List row did not move the original article into the panel");
current.panel.scrollTop = 100;
click(current.listFilters[1]);
assert(current.listRows[0].hidden && !current.listRows[1].hidden && current.listFilters[1].getAttribute("aria-pressed") === "true", "Needs a look filter did not select its rows");
click(current.listRows[1]);
assert(current.panelBody.children.includes(current.article) && current.coderAgent.getAttribute("aria-current") === "true", "filtered coder row did not select the original coder in the same panel");
assert(current.panel.scrollTop === 100, "selecting another seat in the same panel reset scrollTop");
// Review finding: List opener state and Close focus stay on the visible List button.
const listCoderButton = current.listRows[1].querySelector("[data-team-list-open]");
assert(listCoderButton.getAttribute("aria-expanded") === "true", "List row left its visible button collapsed");
click(current.close);
assert(document.activeElement === listCoderButton, "Close returned focus to the hidden Canvas button");
click(current.container.querySelector('[data-team-org-mode="canvas"]'));
assert(current.list.hidden, "Canvas mode left the flat List visible");
click(current.tree.querySelector(".team-org-leads").querySelector("[data-team-org-open]"));
current.panel.scrollTop = 100;
click(current.tree.querySelector(".team-org-root").querySelector("[data-team-org-open]"));
assert(current.panelBody.children.includes(current.coordinator) && current.panel.scrollTop === 0, "opening a different panel kept the old scrollTop: " + current.panel.scrollTop);
`
	harness = strings.Replace(harness, "SCRIPT", strconv.Quote(string(js)), 1)
	cmd := exec.Command(node, "-")
	cmd.Stdin = strings.NewReader(harness)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("chart canvas DOM: %v\n%s", err, out)
	}
}
