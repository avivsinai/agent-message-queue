package board

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

// The tab count and notice metadata must use the same public Inbox projection.
func TestOwnerFastPathTitleAndNoticeProjection(t *testing.T) {
	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	m := Model{Project: "demo", GeneratedAt: now, Inbox: Inbox{Items: []OwnerItem{
		{ID: "demo/blocking", Kind: "question", Title: "Pick a store", From: "private-handle", Blocking: true},
		{ID: "demo/ordinary", Kind: "question", Title: "A non-blocking question"},
	}}}
	model := buildPageModel(m)
	if model.Inbox.Count != 2 || len(model.Inbox.Notices) != 1 {
		t.Fatalf("owner model = %+v", model.Inbox)
	}
	notice := model.Inbox.Notices[0]
	if notice.ID != "inbox-drGMQImzTZ_wQWj9" || notice.Link != "#inbox-drGMQImzTZ_wQWj9" {
		t.Fatalf("notice = %+v", notice)
	}
	var page strings.Builder
	if err := WriteHTML(&page, m, ""); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(page.String(), "<title>(2) AMQ Board - demo</title>") {
		t.Fatal("title does not include the visible Inbox count and project")
	}
	if !strings.Contains(page.String(), `id="inbox-drGMQImzTZ_wQWj9"`) {
		t.Fatal("notice link does not name a rendered card")
	}
	m.Inbox.Items = nil
	page.Reset()
	if err := WriteHTML(&page, m, ""); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(page.String(), "<title>AMQ Board - demo</title>") {
		t.Fatal("title retains its count after the Inbox becomes empty")
	}
	m.Inbox.Items = make([]OwnerItem, 26)
	for i := range m.Inbox.Items {
		m.Inbox.Items[i] = OwnerItem{ID: fmt.Sprintf("demo/%02d", i), Kind: "question", Title: "Blocking", Blocking: true}
	}
	model = buildPageModel(m)
	if model.Inbox.Count != 26 || len(model.Inbox.Notices) != viewLimit {
		t.Fatalf("notices exceed the rendered cards: count=%d notices=%d", model.Inbox.Count, len(model.Inbox.Notices))
	}
}

func TestOwnerFastPathNoticeControlRequiresEligibleOwnerPage(t *testing.T) {
	m := Model{Project: "demo", GeneratedAt: time.Now(), Inbox: Inbox{Items: []OwnerItem{{ID: "demo/blocking", Kind: "question", Blocking: true}}}}
	var page strings.Builder
	if err := WriteHTML(&page, m, ""); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(page.String(), `id="enable-owner-notices"`) {
		t.Fatal("read-only static page renders the notice control")
	}
	page.Reset()
	if err := WriteLiveHTML(&page, m); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(page.String(), `id="enable-owner-notices"`) {
		t.Fatal("read-only live page renders the notice control")
	}
	page.Reset()
	if err := writeLiveHTML(&page, m, "owner-write-token", ""); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(page.String(), `id="enable-owner-notices"`) {
		t.Fatal("eligible owner page has no notice control")
	}
}

func TestOwnerFastPathNoticesOmitRealDerivedHandles(t *testing.T) {
	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	question := ownerItemForAsk(Snapshot{}, nil, Ask{Key: "question", Kind: "question", From: Participant{Session: "s1", Handle: "private-questioner"}}, nil, nil, "", projectIdentityCache{})
	question.Blocking = true
	prompt := dialogOwnerItem("/q/s1", RosterAgent{RosterEntry: RosterEntry{Session: "s1", Handle: "private-seat", Dialog: &RosterDialog{State: "open", OpenedAt: now.Add(-time.Hour).Format(time.RFC3339)}}}, now, DefaultConfig())
	if prompt == nil || !strings.Contains(question.Title, "private-questioner") || !strings.Contains(prompt.Title, "private-seat") {
		t.Fatalf("derived titles do not exercise handles: question=%q prompt=%+v", question.Title, prompt)
	}
	model := buildPageModel(Model{GeneratedAt: now, Inbox: Inbox{Items: []OwnerItem{question, *prompt}}})
	data, err := json.Marshal(model.Inbox.Notices)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "private-") || strings.Contains(string(data), `"title"`) {
		t.Fatalf("notice descriptors expose rendered title data: %s", data)
	}
}

// A notification click may open only a same-origin fragment from the page.
func TestPageScriptOwnerNoticeLinkIsSameOriginFragment(t *testing.T) {
	block := pageScriptBlock(t, "  function safeOwnerNoticeLink(link) {", "\n  function syncOwnerNoticeButton")
	harness := `
const vm = require("vm");
const context = {};
vm.createContext(context); vm.runInContext(SOURCE, context);
if (context.safeOwnerNoticeLink("#item-demo") !== "#item-demo") throw new Error("valid card refused");
for (const link of ["https://example.invalid", "//example.invalid", "#//example.invalid", "#javascript:alert(1)", "#item demo", "", 7]) {
  if (context.safeOwnerNoticeLink(link) !== "") throw new Error("unsafe link accepted: " + link);
}
`
	runPageScript(t, harness, block)
}

// Blocking notices are title-only, tagged by item and delivered once per tab.
func TestPageScriptOwnerNoticesAreTitleOnlyTaggedAndOnce(t *testing.T) {
	block := pageScriptBlock(t, "  var ownerNoticeStorageKey", "\n  syncOwnerNoticeButton();")
	harness := `
const vm = require("vm");
const notices = [];
let constructionFailures = 1;
function Notification(title, options) {
  if (constructionFailures-- > 0) { throw new Error("construction failed"); }
  this.title = title; this.options = options; this.closed = false;
  this.close = function () { this.closed = true; };
  this.addEventListener = function (name, fn) { this.listener = fn; };
  notices.push(this);
}
Notification.permission = "granted";
const storage = {value:"", getItem(){return this.value || null;}, setItem(k,v){this.value=v;}};
const localStorage = {getItem(){return "1";}, setItem(){}};
const button = {};
const context = {
  Notification, storageKey:"test", live:true,
  snapshot:{inbox:{notices:[{id:"item-demo", title:"private-questioner waits on a prompt", link:"#item-demo"}]}},
  window:{sessionStorage:storage, localStorage, location:{hash:""}, focused:false, focus(){this.focused=true;}},
  document:{getElementById(id){return id === "item-demo" ? {} : id === "enable-owner-notices" ? button : null;}},
  selectView(){throw new Error("a new fragment must use hash routing");}
};
const source = SOURCE;
vm.createContext(context); vm.runInContext(source, context);
context.notifyOwnerItems();
if (notices.length !== 0 || storage.value !== "") throw new Error("failed construction was marked delivered");
context.notifyOwnerItems(); context.notifyOwnerItems();
if (notices.length !== 1) throw new Error("notice count = " + notices.length);
if (notices[0].title !== "AMQ: blocking item needs you" || notices[0].options.tag !== "item-demo" || "body" in notices[0].options) {
  throw new Error("notice leaked content or lost its dedupe tag");
}
notices[0].listener();
if (context.window.location.hash !== "#item-demo" || !context.window.focused || !notices[0].closed) {
  throw new Error("notice click did not focus its card");
}
const reloaded = {
  Notification, storageKey:"test", live:true, snapshot:context.snapshot,
  window:{sessionStorage:{getItem(){return storage.value;}, setItem(){}}, localStorage, location:{hash:""}},
  document:context.document, selectView:context.selectView
};
vm.createContext(reloaded); vm.runInContext(source, reloaded); reloaded.notifyOwnerItems();
if (notices.length !== 1) throw new Error("reload repeated a stored notice");
context.snapshot.inbox.notices = [{id:"item-denied", link:"#item-demo"}];
Notification.permission = "denied"; context.notifyOwnerItems();
if (notices.length !== 1) throw new Error("denied permission still notified");
`
	runPageScript(t, harness, block)
}

func TestPageScriptOwnerNoticeConsentIsBoardScoped(t *testing.T) {
	block := pageScriptBlock(t, "  var ownerNoticeStorageKey", "\n\n  function save()")
	harness := `
const vm = require("vm");
const source = SOURCE;
const notices = [];
function Notification(title, options) { this.title = title; this.options = options; this.addEventListener = function(){}; notices.push(this); }
Notification.permission = "granted";
Notification.requestPermission = function(){throw new Error("pre-granted permission was requested again");};
const localData = {};
const localStorage = {getItem(k){return localData[k] || null;}, setItem(k,v){localData[k]=v;}};
function board(name, eligible) {
  const button = {hidden:true}, listener = {};
  const context = {
    Notification, storageKey:name, live:eligible,
    snapshot:{inbox:{notices:[{id:"item-" + name, link:"#item-demo"}]}},
    window:{sessionStorage:{getItem(){return null;}, setItem(){}}, localStorage, location:{hash:""}},
    document:{
      getElementById(id){if (id === "enable-owner-notices") return eligible ? button : null; return id === "item-demo" ? {} : null;},
      addEventListener(name, fn){if (name === "click") listener.click = fn;}
    },
    selectView(){}
  };
  vm.createContext(context); vm.runInContext(source, context);
  return {context, button, listener};
}
const first = board("board-a", true);
if (notices.length !== 0) throw new Error("pre-granted permission bypassed board consent");
if (first.button.hidden) throw new Error("pre-granted owner cannot opt in");
first.listener.click({target:{closest(){return first.button;}}});
if (notices.length !== 1 || localData["board-a:blocking-notices-consent"] !== "1") {
  throw new Error("owner click did not consent this board");
}
const second = board("board-b", true);
if (notices.length !== 1) throw new Error("one board's consent enabled another board");
if (second.button.hidden) throw new Error("separate board cannot opt in");
board("board-a", false);
if (notices.length !== 1) throw new Error("read-only view emitted a consented notice");
`
	runPageScript(t, harness, block)
}
