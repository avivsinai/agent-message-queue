package board

import (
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
	if notice.Title != "Pick a store" || notice.ID != "inbox-drGMQImzTZ_wQWj9" || notice.Link != "#inbox-drGMQImzTZ_wQWj9" {
		t.Fatalf("notice = %+v", notice)
	}
	var page strings.Builder
	if err := WriteHTML(&page, m, ""); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(page.String(), "<title>(2) demo · AMQ</title>") {
		t.Fatal("title does not include the visible Inbox count")
	}
	if !strings.Contains(page.String(), `id="inbox-drGMQImzTZ_wQWj9"`) {
		t.Fatal("notice link does not name a rendered card")
	}
	m.Inbox.Items = nil
	page.Reset()
	if err := WriteHTML(&page, m, ""); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(page.String(), "<title>demo · AMQ</title>") {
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
function Notification(title, options) {
  this.title = title; this.options = options; this.closed = false;
  this.close = function () { this.closed = true; };
  this.addEventListener = function (name, fn) { this.listener = fn; };
  notices.push(this);
}
Notification.permission = "granted";
const storage = {value:"", getItem(){return this.value || null;}, setItem(k,v){this.value=v;}};
const context = {
  Notification, storageKey:"test",
  snapshot:{inbox:{notices:[{id:"item-demo", title:"Pick a store", link:"#item-demo"}]}},
  window:{sessionStorage:storage, location:{hash:""}, focused:false, focus(){this.focused=true;}},
  document:{getElementById(id){return id === "item-demo" ? {} : null;}},
  selectView(){throw new Error("a new fragment must use hash routing");}
};
const source = SOURCE;
vm.createContext(context); vm.runInContext(source, context);
context.notifyOwnerItems(); context.notifyOwnerItems();
if (notices.length !== 1) throw new Error("notice count = " + notices.length);
if (notices[0].title !== "Pick a store" || notices[0].options.tag !== "item-demo" || "body" in notices[0].options) {
  throw new Error("notice leaked content or lost its dedupe tag");
}
notices[0].listener();
if (context.window.location.hash !== "#item-demo" || !context.window.focused || !notices[0].closed) {
  throw new Error("notice click did not focus its card");
}
const reloaded = {
  Notification, storageKey:"test", snapshot:context.snapshot,
  window:{sessionStorage:{getItem(){return storage.value;}, setItem(){}}, location:{hash:""}},
  document:context.document, selectView:context.selectView
};
vm.createContext(reloaded); vm.runInContext(source, reloaded); reloaded.notifyOwnerItems();
if (notices.length !== 1) throw new Error("reload repeated a stored notice");
context.snapshot.inbox.notices = [{id:"item-denied", title:"Denied", link:"#item-demo"}];
Notification.permission = "denied"; context.notifyOwnerItems();
if (notices.length !== 1) throw new Error("denied permission still notified");
`
	runPageScript(t, harness, block)
}
