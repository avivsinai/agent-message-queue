package board

import (
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

// fakeDOMJS parses the server-rendered Teams section into a small DOM, so
// the page scripts run against the real template markup. It supports the
// selectors the scripts use: tag, class, attribute and descendant parts.
const fakeDOMJS = `
const VOID = new Set(["input", "br", "img", "meta", "link", "hr", "path", "source", "col", "area", "wbr"]);
function decode(text) { return text.replace(/&#34;|&quot;/g, '"').replace(/&#39;/g, "'").replace(/&lt;/g, "<").replace(/&gt;/g, ">").replace(/&amp;/g, "&"); }
let documentRef = null;
class El {
  constructor(tag, attrs) { this.tag = tag; this.attrs = attrs; this.children = []; this.parentElement = null; this.style = {}; this.listeners = []; this.scrollTop = 0; this.scrollHeight = 0; this.clientHeight = 0; }
  get id() { return this.attrs.id || ""; }
  get className() { return this.attrs.class || ""; }
  get hidden() { return this.attrs.hidden !== undefined; }
  set hidden(on) { if (on) this.attrs.hidden = ""; else delete this.attrs.hidden; }
  get classList() {
    const el = this, list = () => el.className.split(/\s+/).filter(Boolean);
    return {
      contains(name) { return list().includes(name); },
      add(name) { if (!list().includes(name)) el.attrs.class = list().concat(name).join(" "); },
      remove(name) { el.attrs.class = list().filter(x => x !== name).join(" "); },
      toggle(name, on) { if (on === undefined) on = !list().includes(name); if (on) this.add(name); else this.remove(name); return on; },
    };
  }
  get dataset() {
    const el = this, attr = key => "data-" + key.replace(/[A-Z]/g, c => "-" + c.toLowerCase());
    return new Proxy({}, {
      get(_, key) { return el.attrs[attr(key)]; },
      set(_, key, value) { el.attrs[attr(key)] = String(value); return true; },
    });
  }
  getAttribute(name) { return this.attrs[name] === undefined ? null : this.attrs[name]; }
  setAttribute(name, value) { this.attrs[name] = String(value); }
  removeAttribute(name) { delete this.attrs[name]; }
  hasAttribute(name) { return this.attrs[name] !== undefined; }
  append(node) { node.parentElement = this; this.children.push(node); }
  get textContent() { return this.children.map(c => c.textContent).join(""); }
  set textContent(value) { this.children = []; this.append(new Text(String(value))); }
  get offsetParent() { return this.parentElement; }
  get offsetLeft() { return this.classList.contains("org-node") ? 300 : 0; }
  get offsetTop() { return this.classList.contains("org-node") ? 200 : 0; }
  get offsetWidth() {
    if (this.classList.contains("org-stage")) { const chart = this.querySelector(".org-chart"); return parseFloat(chart.style.width) || 0; }
    return 200;
  }
  get offsetHeight() { return this.classList.contains("org-stage") ? 500 : 80; }
  get clientWidth() { return this.size ? this.size[0] : 0; }
  get clientHeight() { return this.size ? this.size[1] : this.clientHeightValue || 0; }
  set clientHeight(v) { this.clientHeightValue = v; }
  getBoundingClientRect() { return {left: 0, top: 0}; }
  setPointerCapture() {}
  focus() { documentRef.activeElement = this; }
  addEventListener(type, fn, opts) { this.listeners.push({type, fn, capture: opts === true || !!(opts && opts.capture), passive: !!(opts && opts.passive)}); }
  descendants() { const out = []; const walk = n => n.children.forEach(c => { if (c instanceof El) { out.push(c); walk(c); } }); walk(this); return out; }
  querySelectorAll(selector) { return this.descendants().filter(el => matches(el, selector)); }
  querySelector(selector) { return this.querySelectorAll(selector)[0] || null; }
  closest(selector) { for (let el = this; el instanceof El; el = el.parentElement) { if (matches(el, selector)) return el; } return null; }
}
class Text { constructor(text) { this.text = text; this.parentElement = null; } get textContent() { return this.text; } }
function compound(el, part) {
  const tag = /^[a-z0-9]+/.exec(part);
  if (tag && el.tag !== tag[0]) return false;
  for (const m of part.replace(/\[[^\]]*\]/g, "").matchAll(/\.([\w-]+)/g)) if (!el.classList.contains(m[1])) return false;
  for (const m of part.matchAll(/\[([\w-]+)(?:="([^"]*)")?\]/g)) {
    if (el.attrs[m[1]] === undefined) return false;
    if (m[2] !== undefined && el.attrs[m[1]] !== m[2]) return false;
  }
  return true;
}
function matches(el, selector) {
  return selector.split(",").some(one => {
    const parts = one.trim().split(/\s+(?![^\[]*\])/);
    if (!compound(el, parts[parts.length - 1])) return false;
    let at = el.parentElement;
    for (let i = parts.length - 2; i >= 0; i--) {
      while (at instanceof El && !compound(at, parts[i])) at = at.parentElement;
      if (!(at instanceof El)) return false;
      at = at.parentElement;
    }
    return true;
  });
}
function parse(html) {
  const root = new El("#root", {}), stack = [root];
  const re = /<!--[\s\S]*?-->|<\/([a-zA-Z0-9]+)\s*>|<([a-zA-Z0-9]+)((?:\s+[^\s=>\/]+(?:\s*=\s*(?:"[^"]*"|'[^']*'|[^\s>]+))?)*)\s*(\/?)>|([^<]+)/g;
  let m;
  while ((m = re.exec(html))) {
    if (m[1]) {
      const tag = m[1].toLowerCase();
      for (let i = stack.length - 1; i > 0; i--) if (stack[i].tag === tag) { stack.length = i; break; }
    } else if (m[2]) {
      const attrs = {};
      for (const a of m[3].matchAll(/([^\s=]+)(?:\s*=\s*(?:"([^"]*)"|'([^']*)'|([^\s>]+)))?/g)) attrs[a[1]] = decode(a[2] ?? a[3] ?? a[4] ?? "");
      const el = new El(m[2].toLowerCase(), attrs);
      stack[stack.length - 1].append(el);
      if (!VOID.has(el.tag) && !m[4]) stack.push(el);
    } else if (m[5]) {
      stack[stack.length - 1].append(new Text(decode(m[5])));
    }
  }
  return root.children.find(c => c instanceof El);
}
function event(type, props) {
  return Object.assign({type, button: 0, pointerId: 1, clientX: 0, clientY: 0, deltaY: 0, deltaMode: 0, key: "", metaKey: false, ctrlKey: false, altKey: false,
    defaultPrevented: false, stopped: false, preventDefault() { this.defaultPrevented = true; }, stopPropagation() { this.stopped = true; }}, props || {});
}
function dispatch(target, type, props) {
  const e = event(type, props); e.target = target;
  const path = []; for (let el = target; el instanceof El; el = el.parentElement) path.unshift(el);
  for (const el of path) { for (const l of el.listeners) if (l.type === type && l.capture && !e.stopped) l.fn(e); if (e.stopped) return e; }
  for (const el of path.slice().reverse()) { for (const l of el.listeners) if (l.type === type && !l.capture && !e.stopped) l.fn(e); if (e.stopped) return e; }
  for (const l of documentRef.listeners) if (l.type === type && !e.stopped) l.fn(e);
  return e;
}
`

// teamOrgScriptPage renders the Teams view for the script tests and returns
// its section and the embedded model JSON. The teams come from team records,
// the roster, the seat states and an owner question through fillTeam, and the
// chart from buildTeamOrg, as on a served page. Given messages join the
// queue's messages before fillTeam reads the team conversations.
func teamOrgScriptPage(t *testing.T, messages []Message, token string) (string, string) {
	t.Helper()
	root := t.TempDir()
	writeTeamRecordAt(t, root, "alpha", "", "2026-12-01T09:00:00Z")
	writeTeamRecordAt(t, root, "beta", "", "2026-12-01T09:00:00Z")
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	seat := func(session, handle, role string) RosterAgent {
		return RosterAgent{RosterEntry: RosterEntry{Session: session, Handle: handle, Role: role}}
	}
	m := Model{
		Dir: "/fixture/project", BaseRoot: root, GeneratedAt: now, PublishedAt: now, Config: DefaultConfig(), labelKey: testLabelKey,
		Roster: []RosterSession{
			{Session: "base", Agents: []RosterAgent{seat("base", "hub", "coordinator")}},
			{Session: "alpha", Agents: []RosterAgent{seat("alpha", "alpha-lead", "lead"), seat("alpha", "alpha-adviser", "consultant"), seat("alpha", "alpha-1", "coder"), seat("alpha", "alpha-2", "coder")}},
			{Session: "beta", Agents: []RosterAgent{seat("beta", "beta-lead", "lead")}},
		},
		Stations: []Station{
			{Session: "base", Handle: "hub", State: StationWorking},
			{Session: "alpha", Handle: "alpha-lead", State: StationQuiet},
			{Session: "alpha", Handle: "alpha-adviser", State: StationOff},
			{Session: "alpha", Handle: "alpha-1", State: StationWorking},
			{Session: "alpha", Handle: "alpha-2", State: StationWorking},
			{Session: "beta", Handle: "beta-lead", State: StationOff},
		},
		Asks: []Ask{{Key: "q1", Kind: "question", Human: true, Subject: "Pick a path", From: Participant{Session: "alpha", Handle: "alpha-2"}, Opened: now}},
	}
	m.Inbox.Items = []OwnerItem{{ID: "q1", Kind: "question", Title: "Pick a path"}}
	snapshot := Snapshot{BaseRoot: root, Messages: map[string]Message{
		"q1": {Key: "q1", ID: "q1", Session: "alpha", From: "alpha-2", To: []string{"user"}, Kind: "question", Subject: "Pick a path", Created: now.Format(time.RFC3339)},
	}}
	for _, message := range messages {
		snapshot.Messages[message.Key] = message
	}
	snapshot.fillTeam(&m)
	org := m.TeamPage.Org
	if org == nil {
		t.Fatal("fixture built no team chart")
	}
	m.TeamPage.ListRows, m.TeamPage.ListFilters = buildTeamListRows(m, org, m.FlowCards())
	var page strings.Builder
	var err error
	if token == "" {
		err = WriteHTML(&page, m, "")
	} else {
		err = writeLiveHTML(&page, m, token, "")
	}
	if err != nil {
		t.Fatal(err)
	}
	html := page.String()
	start := strings.Index(html, `<section class="view view-team"`)
	if start < 0 {
		t.Fatal("Teams section is missing")
	}
	depth, end := 0, -1
	for at := start; at < len(html) && end < 0; at++ {
		switch {
		case strings.HasPrefix(html[at:], "<section"):
			depth++
		case strings.HasPrefix(html[at:], "</section>"):
			depth--
			if depth == 0 {
				end = at + len("</section>")
			}
		}
	}
	if end < 0 {
		t.Fatal("Teams section does not close")
	}
	model := regexp.MustCompile(`(?s)<script type="application/json" id="model">(.*?)</script>`).FindStringSubmatch(html)
	if len(model) != 2 {
		t.Fatal("embedded model is missing")
	}
	return html[start:end], model[1]
}

func runTeamScript(t *testing.T, harness string, values map[string]string) {
	t.Helper()
	for key, value := range values {
		harness = strings.ReplaceAll(harness, key, strconv.Quote(value))
	}
	runPageScript(t, fakeDOMJS+harness, "")
}

func TestTeamOrgScriptDrivesTheServerChart(t *testing.T) {
	js, err := os.ReadFile("web/team_org.js")
	if err != nil {
		t.Fatal(err)
	}
	section, model := teamOrgScriptPage(t, nil, "")
	harness := `
const vm = require("vm"), assert = require("assert");
function load(html) {
  const view = parse(html);
  view.querySelector("[data-team-org-frame]").size = [800, 600];
  return view;
}
function boot() {
  const store = {};
  const document = {listeners: [], activeElement: null, addEventListener(type, fn) { this.listeners.push({type, fn}); }};
  documentRef = document;
  // page.js shares this board's storage key as window.amqPage.storageKey.
  const window = {amqPage: {storageKey: "amq-board-ui:" + JSON.parse(MODEL).dir}, listeners: [],
    addEventListener(type, fn) { this.listeners.push({type, fn}); },
    localStorage: {getItem(k) { return store[k] === undefined ? null : store[k]; }, setItem(k, v) { store[k] = String(v); }}};
  // Each frame's size observer; resize() reports a new size to all of them.
  const observers = [];
  class ResizeObserver { constructor(fn) { this.fn = fn; } observe() { observers.push(this); } }
  const context = {document, window, ResizeObserver, WeakSet, Math, JSON, Number, Array, String};
  vm.createContext(context);
  vm.runInContext(SCRIPT, context);
  return {render: window.amqRenderTeamOrg, store, document, window, resize() { observers.forEach(o => o.fn([])); }};
}
let app = boot();
let view = load(HTML);
const frame = () => view.querySelector("[data-team-org-frame]");
const stage = () => view.querySelector("[data-team-org-stage]");
const level = () => view.querySelector("[data-team-org-percent]").textContent;
const transform = () => stage().style.transform;
const node = key => view.querySelector('[data-team-org-frame] [data-org-open="' + key + '"]');
const panel = key => view.querySelector('[data-org-detail="' + key + '"]');
const openPanels = () => view.querySelectorAll("[data-org-detail]").filter(p => !p.hidden).map(p => p.getAttribute("data-org-detail"));
const modeKey = "amq-board-ui:" + JSON.parse(MODEL).dir + ":team-chart";
app.store[modeKey] = "canvas"; // the page opens the List; this reader chose the chart
const at = (x, y, k) => "translate(" + x + "px, " + y + "px) scale(" + k + ")";
// The stage is 768 x 500 px in this DOM; a view keeps the chart inside the
// frame with a 24 px margin, or, when it is larger, its edges 24 px inside.
const yLow = k => 600 - 500 * k - 24;

// The server width reaches the layer, and the first render fits the chart.
app.render(view);
assert.strictEqual(view.querySelector(".org-chart").style.width, "768px", "two teams with consultants are 2 x 380 + 8 px wide");
assert.deepStrictEqual(view.querySelectorAll(".org-col").map(c => c.style.flexBasis), ["380px", "380px"], "columns lost the shared width");
const fitK = (800 - 48) / 768;
assert.strictEqual(transform(), "translate(24px, 24px) scale(" + fitK + ")", "the first render did not fit the chart");
assert.strictEqual(level(), "98%");
// The frame is as high as the fitted chart: 500 px at the fit zoom, and 24 px above and below.
assert.strictEqual(frame().style.height, "538px", "the frame is not as high as the fitted chart");

// Buttons zoom around the frame centre and stop at 50% and 200%. A chart
// taller than the frame keeps its bottom edge 24 px inside it.
dispatch(view.querySelector('[data-team-org-zoom="in"]'), "click");
const zoomK = fitK * 1.25;
assert.strictEqual(transform(), at(-70, yLow(zoomK), zoomK), "zoom in did not keep the centre within the chart's bounds");
assert.strictEqual(level(), "122%");
for (let i = 0; i < 9; i++) dispatch(view.querySelector('[data-team-org-zoom="in"]'), "click");
assert.strictEqual(level(), "200%", "zoom went past 200%");
for (let i = 0; i < 20; i++) dispatch(view.querySelector('[data-team-org-zoom="out"]'), "click");
assert.strictEqual(level(), "50%", "zoom went below 50%");
dispatch(view.querySelector("[data-team-org-fit]"), "click");
assert.strictEqual(level(), "98%", "Fit did not fit");

// Keys on the focused frame: arrows pan 60 px, + zooms, 0 fits; a modifier key stays with the browser.
// A chart that fills the frame's width cannot be panned off its 24 px margin.
dispatch(frame(), "keydown", {key: "ArrowLeft"});
assert.strictEqual(transform(), at(24, 24, fitK), "a pan moved a chart that fits past its margin");
let e = dispatch(frame(), "keydown", {key: "+", ctrlKey: true});
assert.ok(!e.defaultPrevented, "Control + took the browser zoom key");
assert.strictEqual(level(), "98%");
e = dispatch(frame(), "keydown", {key: "+"});
assert.ok(e.defaultPrevented);
assert.strictEqual(level(), "122%", "+ did not zoom in");
dispatch(frame(), "keydown", {key: "ArrowLeft"});
assert.strictEqual(transform(), at(-10, yLow(zoomK), zoomK), "ArrowLeft did not pan right by 60 px");
dispatch(frame(), "keydown", {key: "ArrowLeft"});
assert.strictEqual(transform(), at(24, yLow(zoomK), zoomK), "a pan took the chart's left edge past the 24 px margin");
dispatch(frame(), "keydown", {key: "0"});
assert.strictEqual(transform(), at(24, 24, fitK), "0 did not fit");

// A fitted chart refits when its frame narrows to a phone width; a chart
// the reader moved keeps its view through a resize. Fit may show the whole
// chart down to 50%.
frame().size = [390, 600];
app.resize();
assert.strictEqual(transform(), at(3, 24, 0.5), "a narrower window did not refit the fitted chart");
dispatch(frame(), "keydown", {key: "+"});
dispatch(frame(), "keydown", {key: "ArrowLeft"});
const moved = transform();
frame().size = [800, 600];
app.resize();
assert.strictEqual(transform(), moved, "a resize undid the reader's pan");
dispatch(frame(), "keydown", {key: "0"});
assert.strictEqual(transform(), at(24, 24, fitK), "0 did not fit");

// A plain wheel scrolls the page and leaves the chart alone. Control or
// Command with the wheel, which is also how Chrome sends a trackpad pinch,
// zooms around the pointer.
e = dispatch(frame(), "wheel", {deltaY: -20, clientX: 24, clientY: 24});
assert.ok(!e.defaultPrevented, "a plain wheel did not scroll the page");
assert.strictEqual(transform(), at(24, 24, fitK), "a plain wheel zoomed the chart");
e = dispatch(frame(), "wheel", {deltaY: -20, clientX: 24, clientY: 24, ctrlKey: true});
assert.ok(e.defaultPrevented, "Control with the wheel also scrolled the page");
assert.strictEqual(transform(), at(24, 24, fitK * Math.exp(0.2)), "Control with the wheel did not zoom around the pointer");
dispatch(frame(), "keydown", {key: "0"});
e = dispatch(frame(), "wheel", {deltaY: -20, clientX: 24, clientY: 24, metaKey: true});
assert.strictEqual(transform(), at(24, 24, fitK * Math.exp(0.2)), "Command with the wheel did not zoom");
dispatch(frame(), "keydown", {key: "0"});

// Safari sends a trackpad pinch as gesture events: the scale counts from the gesture's start.
e = dispatch(frame(), "gesturestart", {scale: 1, clientX: 24, clientY: 24});
assert.ok(e.defaultPrevented, "a Safari pinch also zoomed the whole page");
dispatch(frame(), "gesturechange", {scale: 1.2, clientX: 24, clientY: 24});
e = dispatch(frame(), "gesturechange", {scale: 1.5, clientX: 24, clientY: 24});
assert.ok(e.defaultPrevented);
assert.strictEqual(transform(), at(24, 24, fitK * 1.5), "a Safari pinch did not zoom by its scale around the fingers");
assert.ok(dispatch(frame(), "gestureend", {scale: 1.5}).defaultPrevented);
dispatch(frame(), "keydown", {key: "0"});

// A drag pans only after 4 px, and its closing click does not open a node.
const coder = node("alpha/alpha-2");
dispatch(coder, "pointerdown", {clientX: 100, clientY: 100});
dispatch(coder, "pointermove", {clientX: 102, clientY: 101});
assert.strictEqual(transform(), at(24, 24, fitK), "a 3 px move panned");
dispatch(coder, "pointermove", {clientX: 150, clientY: 130});
assert.ok(frame().classList.contains("dragging"));
assert.strictEqual(transform(), at(24, 54, fitK), "the drag did not pan with the pointer");
dispatch(coder, "pointerup", {clientX: 150, clientY: 130});
assert.ok(!frame().classList.contains("dragging"));
dispatch(coder, "click");
assert.deepStrictEqual(openPanels(), [], "the click that ended a drag opened a node");
dispatch(frame(), "keydown", {key: "0"});

// A press released outside the frame, before the drag starts, ends it: a
// later pointer move with no button down does not pan the chart.
dispatch(coder, "pointerdown", {clientX: 100, clientY: 100});
app.window.listeners.filter(l => l.type === "pointerup").forEach(l => l.fn(event("pointerup", {pointerId: 1, clientX: 900, clientY: 100})));
dispatch(frame(), "pointermove", {clientX: 100, clientY: 160});
assert.strictEqual(transform(), at(24, 24, fitK), "a press released outside the frame kept dragging the chart");
// A drag whose pointer capture is lost ends too, and lets the next click through.
dispatch(coder, "pointerdown", {clientX: 100, clientY: 100});
dispatch(coder, "pointermove", {clientX: 100, clientY: 130});
assert.ok(frame().classList.contains("dragging"));
dispatch(frame(), "lostpointercapture", {pointerId: 1});
assert.ok(!frame().classList.contains("dragging"), "a lost pointer capture left the chart dragging");
const afterDrag = transform();
dispatch(frame(), "pointermove", {clientX: 100, clientY: 160});
assert.strictEqual(transform(), afterDrag, "a lost pointer capture kept dragging the chart");
dispatch(coder, "click");
assert.deepStrictEqual(openPanels(), ["alpha/alpha-2"], "the click after a lost capture was swallowed");
dispatch(coder, "click");
dispatch(frame(), "keydown", {key: "0"});

// Focus on a seat at a small zoom brings the chart back to 75%, so the seat can be read.
for (let i = 0; i < 5; i++) dispatch(view.querySelector('[data-team-org-zoom="out"]'), "click");
assert.strictEqual(level(), "50%");
dispatch(coder, "focusin");
assert.strictEqual(level(), "75%", "focus on a seat did not zoom back to 75%");
dispatch(frame(), "keydown", {key: "0"});

// A click opens that seat's details beside the chart and moves focus to Close.
dispatch(coder, "pointerdown", {clientX: 10, clientY: 10});
dispatch(coder, "pointerup", {clientX: 10, clientY: 10});
dispatch(coder, "click");
assert.deepStrictEqual(openPanels(), ["alpha/alpha-2"]);
assert.ok(view.querySelector("[data-team-org-body]").classList.contains("with-detail"));
assert.strictEqual(coder.getAttribute("aria-expanded"), "true");
assert.ok(coder.classList.contains("picked"));
assert.strictEqual(app.document.activeElement, panel("alpha/alpha-2").querySelector("[data-org-close]"), "focus did not move to Close");
assert.ok(panel("alpha/alpha-2").textContent.includes("Pick a path"), "the details lost the waiting question");
dispatch(node("beta/beta-lead"), "click");
assert.deepStrictEqual(openPanels(), ["beta/beta-lead"], "a second node left two panels open");
assert.strictEqual(coder.getAttribute("aria-expanded"), "false");
dispatch(node("beta/beta-lead"), "click");
assert.deepStrictEqual(openPanels(), [], "a second click on the open node did not close it");
assert.ok(!view.querySelector("[data-team-org-body]").classList.contains("with-detail"));

// The waits pill opens the first seat that waits; Close returns focus to its node.
dispatch(view.querySelector(".waits-pill"), "click");
assert.deepStrictEqual(openPanels(), ["alpha/alpha-2"], "the waits pill did not open the waiting seat");
dispatch(panel("alpha/alpha-2").querySelector("[data-org-close]"), "click");
assert.deepStrictEqual(openPanels(), []);
assert.strictEqual(app.document.activeElement, coder, "Close did not return focus to the node");

// Escape closes the details and gives focus back to the seat that opened them.
dispatch(coder, "click");
e = dispatch(panel("alpha/alpha-2").querySelector("[data-org-close]"), "keydown", {key: "Escape"});
assert.ok(e.defaultPrevented);
assert.deepStrictEqual(openPanels(), [], "Escape did not close the details");
assert.strictEqual(app.document.activeElement, coder, "Escape did not return focus to the seat");
// A message box with typed words keeps the details open on Escape; an empty one does not.
dispatch(coder, "click");
const draft = new El("textarea", {"data-owner-send-text": ""});
draft.value = "Please rebase first";
panel("alpha/alpha-2").append(draft);
dispatch(draft, "keydown", {key: "Escape"});
assert.deepStrictEqual(openPanels(), ["alpha/alpha-2"], "Escape dropped a typed message");
draft.value = "  ";
dispatch(draft, "keydown", {key: "Escape"});
assert.deepStrictEqual(openPanels(), [], "Escape in an empty message box did not close the details");

// A live update replaces the section: the view, the open details and one set of listeners stay.
dispatch(coder, "click");
dispatch(frame(), "keydown", {key: "+"});
const before = transform();
view = load(HTML);
app.render(view);
app.render(view);
assert.strictEqual(transform(), before, "a live update reset the chart view");
assert.strictEqual(frame().style.height, "538px", "a live update lost the frame height of the moved chart");
assert.deepStrictEqual(openPanels(), ["alpha/alpha-2"], "a live update closed the details");
assert.strictEqual(node("alpha/alpha-2").getAttribute("aria-expanded"), "true");
for (const type of ["wheel", "keydown", "pointerdown", "click", "gesturechange", "lostpointercapture"]) {
  assert.strictEqual(frame().listeners.filter(l => l.type === type).length, 1, "a repeated render bound " + type + " twice");
}
// The focused seat is the view's anchor: when an update moves it in the
// chart, say a team before it was added, the view follows it, so it stays
// at the same place on the screen.
app.document.activeElement = node("alpha/alpha-2");
dispatch(frame(), "keydown", {key: "ArrowUp"});
const anchored = transform();
view = load(HTML);
// The seat's centre was 300 + 100 px from the chart's left; now it is 350 + 100 px.
Object.defineProperty(node("alpha/alpha-2"), "offsetLeft", {value: 350});
app.render(view);
assert.strictEqual(transform(), anchored.replace("translate(-70px", "translate(" + ((-70 + 400 * zoomK) - 450 * zoomK) + "px"), "a live update did not keep the anchor seat in place");
dispatch(frame(), "keydown", {key: "0"});
app.document.activeElement = null;
// A window resize can move the seats in the chart: the resize measures the
// seat centres again and takes the anchor from them, so a later live update
// leaves the view where it is, with no pan or zoom in between.
view = load(HTML);
app.render(view);
app.document.activeElement = node("alpha/alpha-2");
dispatch(frame(), "keydown", {key: "+"});
Object.defineProperty(node("alpha/alpha-2"), "offsetLeft", {value: 350});
app.resize();
const resized = transform();
view = load(HTML);
Object.defineProperty(node("alpha/alpha-2"), "offsetLeft", {value: 350});
app.render(view);
assert.strictEqual(transform(), resized, "a resize kept the seat centres from before the window changed size");
dispatch(frame(), "keydown", {key: "0"});
app.document.activeElement = null;

// List swaps the frame for the table and keeps its mode and filter across updates; Chart returns.
dispatch(view.querySelector('[data-team-org-switch] [data-team-org-mode="list"]'), "click");
assert.ok(frame().hidden && !view.querySelector("[data-team-list]").hidden, "List did not swap the chart for the table");
assert.strictEqual(view.querySelector('[data-team-org-switch] [data-team-org-mode="list"]').getAttribute("aria-pressed"), "true");
assert.strictEqual(app.store[modeKey], "list", "List mode was not saved");
const shown = () => view.querySelectorAll("[data-team-list-row]").filter(r => !r.hidden).map(r => r.querySelector("[data-org-open]").textContent);
assert.deepStrictEqual(shown(), ["hub", "alpha-lead", "alpha-adviser", "alpha-1", "alpha-2", "beta-lead"]);
dispatch(view.querySelector('.chip[data-team-list-filter="you"]'), "click");
assert.deepStrictEqual(shown(), ["alpha-2"], "Waiting on you shows other seats");
assert.strictEqual(view.querySelector('.chip[data-team-list-filter="you"]').getAttribute("aria-pressed"), "true");
dispatch(view.querySelector('[data-team-list] [data-org-open="alpha/alpha-2"]'), "click");
assert.deepStrictEqual(openPanels(), [], "the list row did not toggle the open details");
view = load(HTML);
app.render(view);
assert.ok(frame().hidden, "a live update left List mode");
assert.deepStrictEqual(shown(), ["alpha-2"], "a live update dropped the list filter");
dispatch(view.querySelector('[data-team-org-switch] [data-team-org-mode="canvas"]'), "click");
assert.ok(!frame().hidden && view.querySelector("[data-team-list]").hidden, "Chart did not return");
assert.strictEqual(app.document.activeElement, view.querySelector('[data-team-org-switch] [data-team-org-mode="canvas"]'), "focus did not return to Chart");

// A saved mode comes back on load; a hidden chart is fitted only once it shows.
app = boot();
app.store[modeKey] = "list";
view = load(HTML);
app.render(view);
assert.ok(frame().hidden, "the saved List mode did not come back");
app.store[modeKey] = "canvas";
app = boot();
app.store[modeKey] = "canvas";
view = load(HTML);
view.querySelector("[data-team-org-page]").hidden = true;
app.render(view);
assert.strictEqual(transform(), undefined, "a hidden chart was fitted at size zero");
view.querySelector("[data-team-org-page]").hidden = false;
app.render(view);
assert.strictEqual(level(), "98%", "the chart was not fitted once it showed");

// On a phone the first view fits the chart's width but stays readable at 75%.
app = boot();
app.store[modeKey] = "canvas";
view = parse(HTML);
view.querySelector("[data-team-org-frame]").size = [390, 600];
app.render(view);
assert.strictEqual(transform(), at((390 - 768 * 0.75) / 2, 24, 0.75), "the first view went below 75% on a narrow frame");
`
	runTeamScript(t, harness, map[string]string{"SCRIPT": string(js), "HTML": section, "MODEL": model})
}

func TestTeamViewSwitchServedHTML(t *testing.T) {
	for _, test := range []struct {
		name  string
		chart bool
		want  []string
	}{
		{name: "List is pressed and Chart is not", chart: true, want: []string{
			`id="team-org-mode-chart" type="button" class="chip" aria-pressed="false" data-team-org-mode="canvas"`,
			`id="team-org-mode-list" type="button" class="chip" aria-pressed="true" data-team-org-mode="list"`,
		}},
		{name: "a team with no chart has no switch"},
	} {
		t.Run(test.name, func(t *testing.T) {
			m := Model{TeamPage: TeamViewPage{Sessions: []TeamSessionPage{{Session: "alpha"}}}}
			if test.chart {
				m = quietSeatOnNoTeamModel(t, true)
			}
			html := teamsHTML(t, m)
			if test.want == nil {
				if strings.Contains(html, `data-team-org-switch`) {
					t.Fatal("a team with no chart shows the Chart and List switch")
				}
				return
			}
			for _, want := range test.want {
				if !strings.Contains(html, want) {
					t.Errorf("served Teams HTML lacks %q", want)
				}
			}
		})
	}
}

// Review finding: at 1440 px the separate header children put the switch far
// from the waits pill, and flex-end alignment put their tops 6 px apart.
func TestTeamHeaderActionsShareACenterAlignedGroup(t *testing.T) {
	section, _ := teamOrgScriptPage(t, nil, "")
	root, err := parseBoardHTML(section)
	if err != nil {
		t.Fatal(err)
	}
	var pill, modeSwitch *boardHTMLNode
	for _, node := range boardHTMLDescendants(root) {
		if boardHTMLAttrHas(node, "class", "waits-pill") {
			pill = node
		}
		if _, ok := node.attrs["data-team-org-switch"]; ok {
			modeSwitch = node
		}
	}
	if pill == nil || modeSwitch == nil || pill.parent == nil || pill.parent != modeSwitch.parent || !boardHTMLAttrHas(pill.parent, "class", "org-actions") {
		t.Fatal("the waits pill and Chart/List switch are not in one .org-actions group")
	}
	rules := cssRuleDeclarations(assetText(t, "team_org.css"), ".org-actions")
	if rules["display"] != "flex" || rules["align-items"] != "center" {
		t.Fatalf("action group rules = %v, want display flex and align-items center", rules)
	}
}

// With no script and no waiting seats, every action is hidden. The empty
// flex group must not leave its 12 px gap in the narrow header.
func TestTeamEmptyHeaderActionsTakeNoSpace(t *testing.T) {
	section := teamsHTML(t, quietSeatOnNoTeamModel(t, true))
	root, err := parseBoardHTML(section)
	if err != nil {
		t.Fatal(err)
	}
	var actions *boardHTMLNode
	for _, node := range boardHTMLDescendants(root) {
		if boardHTMLAttrHas(node, "class", "org-actions") {
			actions = node
		}
	}
	if actions == nil || len(actions.children) == 0 {
		t.Fatal("fixture has no rendered action group with its no-script switch")
	}
	for _, child := range actions.children {
		if _, hidden := child.attrs["hidden"]; !hidden {
			t.Fatal("fixture has a visible action, want no script and no waiting seats")
		}
	}
	rules := cssRuleDeclarations(assetText(t, "team_org.css"), ".org-actions:not(:has(> :not([hidden])))")
	if rules["display"] != "none" {
		t.Fatalf("empty action group rules = %v, want display none", rules)
	}
}

// Review finding: the absolute zoom bar covered the You node on a phone and
// at 1024 px with details open. A narrow chart frame puts the tools in flow.
func TestTeamPhoneZoomToolsFollowTheChartFrame(t *testing.T) {
	section, _ := teamOrgScriptPage(t, nil, "")
	root, err := parseBoardHTML(section)
	if err != nil {
		t.Fatal(err)
	}
	var frame, tools *boardHTMLNode
	for _, node := range boardHTMLDescendants(root) {
		if _, ok := node.attrs["data-team-org-frame"]; ok {
			frame = node
		}
		if boardHTMLAttrHas(node, "class", "org-tools") {
			tools = node
		}
	}
	if frame == nil || tools == nil || boardHTMLWithin(tools, frame) || frame.parent != tools.parent {
		t.Fatal("the zoom tools still overlap the chart frame")
	}
	frameAt, toolsAt := -1, -1
	for i, child := range frame.parent.children {
		if child == frame {
			frameAt = i
		}
		if child == tools {
			toolsAt = i
		}
	}
	if frameAt < 0 || toolsAt != frameAt+1 {
		t.Fatalf("frame and tools child positions = %d and %d, want adjacent frame then tools", frameAt, toolsAt)
	}
	mainRules := cssRuleDeclarations(assetText(t, "team_org.css"), ".org-main")
	if mainRules["position"] != "relative" {
		t.Fatalf("chart main rules = %v, want position relative to contain the desktop zoom tools", mainRules)
	}
	if mainRules["container-type"] != "inline-size" {
		t.Fatalf("chart main rules = %v, want an inline-size container for the zoom tools", mainRules)
	}
	css := strings.Join(strings.Fields(assetText(t, "team_org.css")), "")
	narrow := cssAtRuleBlocks(css, "container", "(max-width:480px)")
	if got := cssRuleDeclarations(narrow, ".org-tools"); got["position"] != "static" {
		t.Fatalf("narrow-frame zoom tools rules = %v, want position static below the frame", got)
	}
}

// crj9r: a live update restores focus by id, the header actions share one
// centre line, and phone zoom controls follow the chart in normal flow.
func TestTeamOrgHeaderAndPhoneControlsRegression(t *testing.T) {
	html := teamsHTML(t, noTeamAsksModel(t, time.Minute, nil))
	header := sourceBlock(t, html, `<header class="org-head">`, "</header>")
	actions := sourceBlock(t, header, `<div class="org-actions">`, "</div>")
	for _, want := range []string{`class="waits-pill"`, `data-team-org-switch`, `id="team-org-mode-chart"`, `id="team-org-mode-list"`} {
		if !strings.Contains(actions, want) {
			t.Errorf("header actions lack %q", want)
		}
	}
	chart := sourceBlock(t, html, `<div class="org-frame"`, `<div class="org-legend"`)
	tools := strings.Index(chart, `<div class="org-tools"`)
	list := strings.Index(chart, `<div class="org-list"`)
	if tools < 0 || list < tools {
		t.Fatal("zoom controls are not between the chart frame and legend")
	}
	if !strings.HasSuffix(chart[:tools], "        </div>\n      </div>\n      ") {
		t.Fatal("zoom controls remain inside the chart frame")
	}
	css := assetText(t, "team_org.css")
	for _, want := range []string{
		".org-actions { display: flex; flex-wrap: wrap; align-items: center; justify-content: flex-end; gap: 12px; }",
		".org-main { position: relative; min-width: 0; container-type: inline-size; }",
		"@media (max-width: 600px) {\n  .org-tools { position: static; width: max-content; max-width: 100%; margin: 8px 0 0 auto; }\n}",
	} {
		if !strings.Contains(css, want) {
			t.Errorf("Teams CSS lacks %q", want)
		}
	}
}

// The Teams page opens the List on a phone and on a wide screen. One header
// switch works in both views. A saved choice wins across loads. Bad or missing
// storage shows the List, and no script shows only the List.
func TestTeamOrgScriptOpensTheListFirst(t *testing.T) {
	js, err := os.ReadFile("web/team_org.js")
	if err != nil {
		t.Fatal(err)
	}
	section, model := teamOrgScriptPage(t, nil, "")
	harness := `
const vm = require("vm"), assert = require("assert");
function boot(width, shared, noStorage) {
  const store = shared || {};
  const document = {listeners: [], activeElement: null, addEventListener(type, fn) { this.listeners.push({type, fn}); }};
  documentRef = document;
  const window = {innerWidth: width, amqPage: {storageKey: "amq-board-ui:" + JSON.parse(MODEL).dir}, listeners: [],
    addEventListener(type, fn) { this.listeners.push({type, fn}); }};
  if (!noStorage) {
    window.localStorage = {getItem(k) { return store[k] === undefined ? null : store[k]; }, setItem(k, v) { store[k] = String(v); }};
  }
  class ResizeObserver { observe() {} }
  const context = {document, window, ResizeObserver, WeakSet, Math, JSON, Number, Array, String};
  vm.createContext(context);
  vm.runInContext(SCRIPT, context);
  return {render: window.amqRenderTeamOrg, store};
}
function open(width, saved, shared, noStorage) {
  const app = boot(width, shared, noStorage);
  if (saved) app.store["amq-board-ui:" + JSON.parse(MODEL).dir + ":team-chart"] = saved;
  const view = parse(HTML);
  view.querySelector("[data-team-org-frame]").size = [width, 600];
  app.render(view);
  return view;
}
const listShown = view => view.querySelector("[data-team-org-frame]").hidden && !view.querySelector("[data-team-list]").hidden && view.querySelector(".org-tools").hidden;
const chartShown = view => !view.querySelector("[data-team-org-frame]").hidden && view.querySelector("[data-team-list]").hidden && !view.querySelector(".org-tools").hidden;
const modeButton = (view, mode) => view.querySelector('[data-team-org-switch] [data-team-org-mode="' + mode + '"]');
const switchShown = view => { const group = view.querySelector("[data-team-org-switch]"); return !!group && !group.hidden; };

let view = open(390);
assert.ok(listShown(view), "a 390 px screen opened the Chart");
assert.ok(switchShown(view), "the switch is not visible in List view");
assert.strictEqual(modeButton(view, "canvas").getAttribute("aria-pressed"), "false");
assert.strictEqual(modeButton(view, "list").getAttribute("aria-pressed"), "true");
dispatch(modeButton(view, "canvas"), "click");
assert.ok(chartShown(view), "Chart did not open on a narrow screen");
assert.ok(switchShown(view), "the switch is not visible in Chart view");
assert.strictEqual(modeButton(view, "canvas").getAttribute("aria-pressed"), "true");
assert.strictEqual(modeButton(view, "list").getAttribute("aria-pressed"), "false");
assert.strictEqual(documentRef.activeElement, modeButton(view, "canvas"), "focus did not stay on Chart");
dispatch(modeButton(view, "list"), "click");
assert.ok(listShown(view), "List did not come back");
assert.strictEqual(documentRef.activeElement, modeButton(view, "list"), "focus did not stay on List");

assert.ok(listShown(open(1440)), "a wide screen opened the Chart");
assert.ok(chartShown(open(390, "canvas")), "the saved Chart choice lost to the screen width");
assert.ok(listShown(open(1440, "list")), "the saved List choice lost to the screen width");
const shared = {};
const firstTab = boot(390, shared);
const firstView = parse(HTML);
firstView.querySelector("[data-team-org-frame]").size = [390, 600];
firstTab.render(firstView);
dispatch(modeButton(firstView, "canvas"), "click");
assert.ok(chartShown(open(1440, null, shared)), "a new tab did not use the last choice");
assert.ok(listShown(open(390, "invalid")), "a bad saved value did not show the List");
assert.ok(listShown(open(390, null, null, true)), "missing storage did not show the List");
const noScript = parse(HTML);
assert.ok(listShown(noScript), "the no-script page did not show the List");
const noScriptSwitch = noScript.querySelector("[data-team-org-switch]");
assert.ok(noScriptSwitch && noScriptSwitch.hidden, "the no-script page showed a dead switch");
const noScriptTools = noScript.querySelector(".org-tools");
assert.ok(noScriptTools && noScriptTools.hidden, "the no-script page showed dead zoom tools");
`
	runTeamScript(t, harness, map[string]string{"SCRIPT": string(js), "HTML": section, "MODEL": model})
}

// teamDetailsBootJS runs team_org.js (SCRIPT) on the Teams section (HTML)
// in the fake DOM, for a reader who chose the chart, and leaves the section in view.
const teamDetailsBootJS = `
const vm = require("vm"), assert = require("assert");
const document = {listeners: [], activeElement: null, addEventListener(type, fn) { this.listeners.push({type, fn}); }};
documentRef = document;
const window = {amqPage: {storageKey: "amq-board-ui:fixture"}, listeners: [], addEventListener(type, fn) { this.listeners.push({type, fn}); },
  localStorage: {getItem() { return "canvas"; }, setItem() {}}};
class ResizeObserver { observe() {} }
vm.runInContext(SCRIPT, vm.createContext({document, window, ResizeObserver, WeakSet, Math, JSON, Number, Array, String}));
const view = parse(HTML);
(view.querySelector("[data-team-org-frame]") || {}).size = [1200, 600];
window.amqRenderTeamOrg(view);
`

// Review finding: when the waits pill opened the details of a seat on no
// team, Escape closed them and the keyboard focus was lost, since the chart
// has no node for that seat. Focus now goes back to the pill.
func TestTeamOrgScriptReturnsFocusToThePillForASeatOnNoTeam(t *testing.T) {
	js, err := os.ReadFile("web/team_org.js")
	if err != nil {
		t.Fatal(err)
	}
	section := teamsHTML(t, noTeamAsksModel(t, time.Minute, nil))
	harness := teamDetailsBootJS + `
const pill = view.querySelector(".waits-pill"), key = pill.getAttribute("data-org-open");
const panel = view.querySelector('[data-org-detail="' + key + '"]');
assert.ok(panel && !view.querySelector('[data-team-org-frame] [data-org-open="' + key + '"]'), "fixture: the pill must open a seat that has no node in the chart");
for (const close of [
  () => dispatch(panel.querySelector("[data-org-close]"), "keydown", {key: "Escape"}),
  () => dispatch(panel.querySelector("[data-org-close]"), "click"),
]) {
  dispatch(pill, "click");
  assert.ok(!panel.hidden, "the pill did not open the details");
  document.activeElement = null;
  close();
  assert.ok(panel.hidden, "the details did not close");
  assert.strictEqual(document.activeElement, pill, "focus did not go back to the waits pill");
}
`
	runTeamScript(t, harness, map[string]string{"SCRIPT": string(js), "HTML": section})
}

// Review finding: with no team chart, closing the details that a List row
// opened lost the keyboard focus, since the script looked for the opener in
// the chart only. Focus now goes back to the row.
func TestTeamOrgScriptReturnsFocusToTheListRowWithNoChart(t *testing.T) {
	js, err := os.ReadFile("web/team_org.js")
	if err != nil {
		t.Fatal(err)
	}
	m := quietSeatOnNoTeamModel(t, false)
	harness := teamDetailsBootJS + `
const row = view.querySelector('[data-team-list] [data-org-open="solo/helper"]');
const panel = view.querySelector('[data-org-detail="solo/helper"]');
assert.ok(row && panel && !view.querySelector("[data-team-org-frame]"), "fixture: a List row opens the details, with no chart");
for (const close of [
  () => dispatch(panel.querySelector("[data-org-close]"), "keydown", {key: "Escape"}),
  () => dispatch(panel.querySelector("[data-org-close]"), "click"),
]) {
  dispatch(row, "click");
  assert.ok(!panel.hidden, "the row did not open the details");
  document.activeElement = null;
  close();
  assert.ok(panel.hidden, "the details did not close");
  assert.strictEqual(document.activeElement, row, "focus did not go back to the List row");
}
`
	runTeamScript(t, harness, map[string]string{"SCRIPT": string(js), "HTML": teamsHTML(t, m)})
}

// Review finding: in the List, with a filter that hides the row of the seat
// the waits pill opened, closing the details gave the keyboard focus to that
// hidden row. Focus now goes back to the pill.
func TestTeamOrgScriptReturnsFocusToThePillWhenAFilterHidesTheRow(t *testing.T) {
	js, err := os.ReadFile("web/team_org.js")
	if err != nil {
		t.Fatal(err)
	}
	harness := teamDetailsBootJS + `
const pill = view.querySelector(".waits-pill"), key = pill.getAttribute("data-org-open");
const panel = view.querySelector('[data-org-detail="' + key + '"]');
dispatch(view.querySelector('[data-team-org-switch] [data-team-org-mode="list"]'), "click");
const row = view.querySelector('[data-team-list] [data-org-open="' + key + '"]');
const groups = " " + row.closest("[data-team-list-row]").getAttribute("data-team-list-groups") + " ";
const chip = view.querySelectorAll(".chip[data-team-list-filter]").find(c => c.getAttribute("data-team-list-filter") !== "all" && !groups.includes(" " + c.getAttribute("data-team-list-filter") + " "));
dispatch(chip, "click");
assert.ok(row.closest("[hidden]") && !view.querySelector("[data-team-list]").hidden, "fixture: the List shows and the filter hides the row");
for (const close of [
  () => dispatch(panel.querySelector("[data-org-close]"), "keydown", {key: "Escape"}),
  () => dispatch(panel.querySelector("[data-org-close]"), "click"),
]) {
  dispatch(pill, "click");
  assert.ok(!panel.hidden, "the pill did not open the details");
  document.activeElement = null;
  close();
  assert.ok(panel.hidden, "the details did not close");
  assert.strictEqual(document.activeElement, pill, "focus did not go back to the waits pill");
}
`
	runTeamScript(t, harness, map[string]string{"SCRIPT": string(js), "HTML": teamsHTML(t, noTeamAsksModel(t, time.Minute, nil))})
}

// quietSeatOnNoTeamModel builds Teams with the seat solo/helper on no team
// and no waits pill: nothing waits on the owner. With chart, the team alpha
// and its lead give the page a team chart.
func quietSeatOnNoTeamModel(t *testing.T, chart bool) Model {
	t.Helper()
	root := t.TempDir()
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	roster := []RosterSession{{Session: "solo", Agents: []RosterAgent{
		{RosterEntry: RosterEntry{Session: "solo", Handle: "helper", ValidHandle: true, Counted: true, LastSentAt: now}},
	}}}
	if chart {
		writeTeamRecordAt(t, root, "alpha", "", "2026-12-01T09:00:00Z")
		roster = append(roster, RosterSession{Session: "alpha", Agents: []RosterAgent{
			{RosterEntry: RosterEntry{Session: "alpha", Handle: "alpha-lead", Role: "lead", ValidHandle: true}},
		}})
	}
	m := Model{BaseRoot: root, GeneratedAt: now, PublishedAt: now, Config: DefaultConfig(), Roster: roster}
	buildFloor(&m, now, m.Config, now, "")
	(Snapshot{BaseRoot: root}).fillTeam(&m)
	if (m.TeamPage.Org != nil) != chart {
		t.Fatalf("team chart = %+v, want chart %t", m.TeamPage.Org, chart)
	}
	return m
}

// Regression: with no waits pill and no shown node or row of the seat,
// closing its details lost the keyboard focus, since the pill was the only
// fallback. Focus now goes to the pressed List filter when the List shows,
// else to the Teams heading.
func TestTeamOrgScriptFocusesAShownControlWithNoPillAndNoShownRow(t *testing.T) {
	js, err := os.ReadFile("web/team_org.js")
	if err != nil {
		t.Fatal(err)
	}
	open := `
const row = view.querySelector('[data-team-list] [data-org-open="solo/helper"]');
const panel = view.querySelector('[data-org-detail="solo/helper"]');
assert.ok(row && panel && !view.querySelector(".waits-pill"), "fixture: a List row opens the details, with no waits pill");
`
	closed := `
const close = panel.querySelector("[data-org-close]");
close.focus();
dispatch(close, "keydown", {key: "Escape"});
assert.ok(panel.hidden, "Escape did not close the details");
`
	t.Run("a filter hides the row", func(t *testing.T) {
		harness := teamDetailsBootJS + open + `
dispatch(row, "click");
const groups = " " + row.closest("[data-team-list-row]").getAttribute("data-team-list-groups") + " ";
const chip = view.querySelectorAll(".chip[data-team-list-filter]").find(c => c.getAttribute("data-team-list-filter") !== "all" && !groups.includes(" " + c.getAttribute("data-team-list-filter") + " "));
dispatch(chip, "click");
assert.ok(!panel.hidden && row.closest("[hidden]"), "fixture: the details stay open and the filter hides the row");
` + closed + `
// A DOM node in an assertion diff takes minutes to print: compare identity.
assert.ok(document.activeElement === chip, "focus did not go to the pressed List filter");
`
		runTeamScript(t, harness, map[string]string{"SCRIPT": string(js), "HTML": teamsHTML(t, quietSeatOnNoTeamModel(t, false))})
	})
	t.Run("the chart shows and the List does not", func(t *testing.T) {
		harness := teamDetailsBootJS + open + `
dispatch(view.querySelector('[data-team-org-switch] [data-team-org-mode="list"]'), "click");
dispatch(row, "click");
dispatch(view.querySelector('[data-team-org-switch] [data-team-org-mode="canvas"]'), "click");
assert.ok(!panel.hidden && view.querySelector("[data-team-list]").hidden, "fixture: the details stay open and the chart replaces the List");
` + closed + `
const heading = view.querySelector("[data-team-org-page] h1");
assert.ok(document.activeElement === heading, "focus did not go to the Teams heading");
assert.strictEqual(heading.tabIndex, -1, "the heading cannot take focus");
`
		runTeamScript(t, harness, map[string]string{"SCRIPT": string(js), "HTML": teamsHTML(t, quietSeatOnNoTeamModel(t, true))})
	})
}

func TestTeamScriptRoutesTeamsAndKeepsReadingState(t *testing.T) {
	js, err := os.ReadFile("web/team.js")
	if err != nil {
		t.Fatal(err)
	}
	// A long coder update to its lead: the alpha lead is recorded, so its
	// coders get the Change control on the live page.
	long := Message{Key: "long-1", ID: "long-1", Session: "alpha", From: "alpha-1", To: []string{"alpha-lead"}, Thread: teamDirectThread("alpha-lead", "alpha-1"),
		Kind: "status", Subject: "Coding update", Body: strings.Repeat("coding update\n", 12), Created: "2026-12-03T11:01:00Z"}
	section, _ := teamOrgScriptPage(t, []Message{long}, "fixture-write-authority")
	harness := `
const vm = require("vm"), assert = require("assert");
// Sidebar links lie outside the Teams view: page.js marks them, the team script never does.
const links = ["#teams", "#team%2falpha", "#team/beta"].map(href => new El("a", {href, "data-view-link": "teams"}));
links[0].setAttribute("aria-current", "page");
let view = parse(HTML), renders = [];
const document = {readyState: "complete", listeners: [], activeElement: null, addEventListener(type, fn) { this.listeners.push({type, fn}); },
  getElementById(id) { return view.querySelectorAll("[id]").find(el => el.id === id) || null; },
  querySelector(s) { return s === 'section[data-view="teams"]' ? view : null; },
  querySelectorAll(s) { return s === '[data-view-link="teams"]' ? links : []; }};
documentRef = document;
const window = {location: {hash: "#teams"}, amqRenderTeamOrg(v) { renders.push(v); }};
vm.createContext({document, window});
vm.runInContext(SCRIPT, vm.createContext({document, window}));
const restore = () => window.amqRestoreTeamChat(view);
const article = name => document.getElementById("team/" + name);
const page = () => view.querySelector("[data-team-org-page]");
const missing = () => view.querySelector("[data-team-missing]");
const current = () => links.filter(l => l.getAttribute("aria-current") === "page").map(l => l.getAttribute("href"));

// #teams shows the chart page only.
assert.ok(!page().hidden && article("alpha").hidden && article("beta").hidden && missing().hidden, "#teams did not show only the chart");
assert.deepStrictEqual(current(), ["#teams"]);
assert.strictEqual(renders.at(-1), view, "the chart was not rendered for the view");

// A team address shows that team only, literal or encoded.
window.location.hash = "#team/beta"; restore();
assert.ok(page().hidden && article("alpha").hidden && !article("beta").hidden && missing().hidden, "#team/beta did not show only beta");
assert.deepStrictEqual(current(), ["#teams"], "the team script changed a sidebar link");
window.location.hash = "#team%2falpha"; restore();
assert.ok(!article("alpha").hidden && article("beta").hidden, "the encoded address did not select alpha");
view.hidden = true; restore();
assert.deepStrictEqual(current(), ["#teams"], "the team script changed a sidebar link");
view.hidden = false;

// An unknown or invalid name says so under its own heading.
window.location.hash = "#team/missing"; restore();
assert.ok(page().hidden && article("alpha").hidden && !missing().hidden);
assert.strictEqual(missing().querySelector("h1").textContent, "missing");
// A closed team leaves the sidebar and the chart, so the words say why the name is not found.
assert.strictEqual(missing().querySelector("[data-team-empty]").textContent, "No open team has this name. A closed team leaves the sidebar and the team chart.");
window.location.hash = "#team/Bad!"; restore();
assert.strictEqual(missing().querySelector("h1").textContent, "Team");
assert.strictEqual(missing().querySelector("[data-team-empty]").textContent, "This is not a team name.");

// The chat opens at its newest message, and a reader above the end stays there after an update.
window.location.hash = "#team/alpha";
let pane = view.querySelector('[data-team-chat="team/alpha"]');
Object.assign(pane, {scrollHeight: 1000, clientHeight: 100});
restore();
assert.strictEqual(pane.scrollTop, 1000, "the chat did not open at its newest message");
pane.scrollTop = 300;
pane.listeners.find(l => l.type === "scroll").fn();

// Show all and Change open in place and stay open after a live update.
const more = () => view.querySelector("[data-team-more]");
const text = () => document.getElementById(more().getAttribute("aria-controls"));
assert.ok(text().classList.contains("clamped"));
dispatch(more(), "click");
assert.ok(!text().classList.contains("clamped") && more().getAttribute("aria-expanded") === "true" && more().textContent === "Show less", "Show all did not open the message");
const change = () => view.querySelector("[data-team-change]");
const changePanel = () => document.getElementById(change().getAttribute("aria-controls"));
assert.ok(changePanel().hidden, "Change controls start open");
dispatch(change(), "click");
assert.ok(!changePanel().hidden && change().getAttribute("aria-expanded") === "true", "Change did not open the seat controls");
assert.ok(changePanel().querySelector("[data-model-change-open]"), "Change does not hold the model change control");

view = parse(HTML);
pane = view.querySelector('[data-team-chat="team/alpha"]');
Object.assign(pane, {scrollHeight: 1200, clientHeight: 100});
restore();
assert.strictEqual(pane.scrollTop, 300, "an update moved a reader who was above the end");
assert.ok(!text().classList.contains("clamped") && more().textContent === "Show less", "an update closed Show all");
assert.ok(!changePanel().hidden && change().getAttribute("aria-expanded") === "true", "an update closed Change");
dispatch(more(), "click");
assert.ok(text().classList.contains("clamped") && more().textContent === "Show all", "Show less did not clamp the message");
`
	runTeamScript(t, harness, map[string]string{"SCRIPT": string(js), "HTML": section})
}

// Review finding: in List view the legend under the list still said "Drag
// to move the chart" and showed the path to who waits for you, though the
// List shows no chart. The legend explains the chart's dots and lines, so
// List mode hides it with the chart frame (the script test above checks that
// the frame is hidden). The old controls inside the chart and List are gone.
func TestTeamListHidesTheChartLegendAndHasNoOldModeControls(t *testing.T) {
	section, _ := teamOrgScriptPage(t, nil, "")
	main := sourceBlock(t, section, `<div class="org-main">`, `<aside`)
	frame, legend := strings.Index(main, `<div class="org-frame"`), strings.Index(main, `<div class="org-legend"`)
	if frame < 0 || legend < frame {
		t.Fatalf("the legend does not follow the chart frame: frame at %d, legend at %d", frame, legend)
	}
	for _, line := range []string{
		`<span class="legend-item legend-chart"><span class="legend-path" aria-hidden="true"></span>path to who waits for you</span>`,
		`<span class="legend-item legend-chart"><span class="legend-edge" aria-hidden="true"></span>consultant: works beside its team lead</span>`,
		`<span class="org-hint" id="org-hint">Drag to move the chart.`,
	} {
		if !strings.Contains(main[legend:], line) {
			t.Errorf("the legend lacks the chart line %q", line)
		}
	}
	if strings.Contains(main, `data-team-org-mode=`) {
		t.Error("an old Chart or List control remains outside the Teams header")
	}
	for _, selector := range []string{".org-frame[hidden] ~ .org-tools", ".org-frame[hidden] ~ .org-legend", ":root:not(.enhanced) .org-list .chips"} {
		if got := cssRuleDeclarations(assetText(t, "team_org.css"), selector); got["display"] != "none" {
			t.Errorf("%s sets %v, want display none", selector, got)
		}
	}
}

func TestTeamOrgCSSKeepsReferenceRulesAndReadableWaits(t *testing.T) {
	for name, css := range map[string]string{"team_org.css": assetText(t, "team_org.css"), "team.css": assetText(t, "team.css")} {
		// A cut-off @media block would swallow every later page rule.
		if strings.Count(css, "{") != strings.Count(css, "}") {
			t.Errorf("web/%s has unbalanced braces: %d open, %d close", name, strings.Count(css, "{"), strings.Count(css, "}"))
		}
	}
	for _, rule := range []string{
		".org-frame { position: relative; height: clamp(380px, calc(100vh - 260px), 880px); overflow: hidden; overflow: clip;",
		"touch-action: none; user-select: none;",
		".org-body.with-detail { grid-template-columns: minmax(0, 1fr) 340px; }",
		"@media (max-width: 860px) {\n  .org-body.with-detail { grid-template-columns: minmax(0, 1fr); }",
		"@media (prefers-reduced-motion: no-preference) {\n  .org-node .org-chip.s-waits, .lead-card .org-chip.s-waits { animation: org-ping 1.8s ease-out infinite; }\n  .org-stage.glide { transition: transform 180ms ease-out; }",
		".org-chip.s-waits { background: var(--wait); color: #FFFFFF; }",
		// The shared print rule hides every button, and every seat is one: print shows the seats and the whole stage.
		"@media print {\n  .org-frame { height: auto; overflow: visible; border: 0; }\n  .org-stage { position: static; transform: none !important; }",
		".org-stage .org-node, .org-stage .lead-card { display: flex !important; }",
		".org-list .linkish { display: inline !important; }",
	} {
		if !strings.Contains(assetText(t, "team_org.css"), rule) {
			t.Errorf("web/team_org.css lacks the reference rule %q", rule)
		}
	}
	// The waits pill and chip copy the reference white-on-wait colours; they stay readable (WCAG AA) if the wait token changes.
	waitToken := regexp.MustCompile(`--wait:\s*(#[0-9A-Fa-f]{6})`).FindStringSubmatch(pageCSS)
	if len(waitToken) != 2 || !strings.Contains(assetText(t, "team_org.css"), "background: var(--wait); color: #FFFFFF; font-size: 14px; font-weight: 600; }") {
		t.Fatal("the white-on-wait pill or the wait token is missing")
	}
	if got := boardTestContrast(t, "#FFFFFF", waitToken[1]); got < 4.5 {
		t.Fatalf("waits pill contrast = %.2f, want at least 4.5", got)
	}
	for _, script := range []string{"web/team_org.js", "web/team.js"} {
		raw, err := os.ReadFile(script)
		if err != nil {
			t.Fatal(err)
		}
		for _, forbidden := range []string{"innerHTML", "outerHTML", "insertAdjacentHTML", "setAttribute(\"style\"", "createElementNS", "matchMedia", "fetch(", "setInterval", "setTimeout"} {
			if strings.Contains(string(raw), forbidden) {
				t.Errorf("%s contains forbidden %q", script, forbidden)
			}
		}
	}
	template, err := os.ReadFile("web/views/team.html")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(template), "style=") {
		t.Error("the Teams template gained an inline style, which the page CSP refuses")
	}
}

func TestTeamOrgChartMarksThePathToEverySeatThatWaits(t *testing.T) {
	org := &TeamOrgPage{Root: &TeamOrgNode{Handle: "hub", State: "working"}, Teams: []TeamOrgTeam{
		{Session: "a", Name: "a", Leads: []TeamOrgNode{{Session: "a", Handle: "a-lead", State: "quiet"}}},
		{Session: "b", Name: "b", Leads: []TeamOrgNode{{Session: "b", Handle: "b-lead", State: "off"}}},
		{Session: "c", Name: "c", Leads: []TeamOrgNode{{Session: "c", Handle: "c-lead", State: "stalled"}}, Coders: []TeamOrgNode{
			{Session: "c", Handle: "c-1", State: "working"}, {Session: "c", Handle: "c-2", State: "waits"}, {Session: "c", Handle: "c-3", State: "unknown"},
		}},
	}}
	chart := buildTeamOrgChart(org)
	if chart.Summary != "7 agents in 3 teams. 1 waits for you, 2 running, 1 idle, 1 needs a look, 1 off, 1 no signal." {
		t.Fatalf("summary = %q", chart.Summary)
	}
	if !chart.RootHot || len(chart.Waiting) != 1 || chart.Waiting[0].Key() != "c/c-2" || chart.Width != 3*220+8 || chart.Column != 220 {
		t.Fatalf("chart = %+v", chart)
	}
	// Three columns: the coordinator's stub lands on the middle column, and the path runs right to column c.
	want := [][3]string{
		{"bar-half none", "bar-mid", "bar-half"},
		{"bar-half", "bar-mid hot-top", "bar-half hot"},
		{"bar-half hot", "bar-mid hot-top hot", "bar-half none"},
	}
	for i, col := range chart.Columns {
		if got := [3]string{col.LeftBar, col.MidBar, col.RightBar}; got != want[i] {
			t.Errorf("column %d bar = %v, want %v", i, got, want[i])
		}
	}
	wantRows := [][2]string{{"wire-up hot-up", "wire-down hot"}, {"wire-up hot-up hot-tick", "wire-down"}, {"wire-up", "wire-down none"}}
	for i, row := range chart.Columns[2].Rows {
		if got := [2]string{row.Up, row.Down}; got != wantRows[i] {
			t.Errorf("coder %d wire = %v, want %v", i, got, wantRows[i])
		}
	}
	if head := chart.Columns[2].Head; head == nil || head.Chip() != "look" || chart.Columns[2].Rows[0].Label != "coder" {
		t.Errorf("column c head or coder label = %+v", chart.Columns[2])
	}
	if len(chart.Details) != 7 || chart.Details[0].Kicker != "Head of the fleet" || chart.Details[6].Kicker != "Coder in c" {
		t.Errorf("details = %d, first %q, last %q", len(chart.Details), chart.Details[0].Kicker, chart.Details[len(chart.Details)-1].Kicker)
	}
}
