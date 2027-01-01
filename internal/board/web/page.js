(function () {
  "use strict";
  // The page decides its own scroll: a view opens at the top, a record
  // fragment scrolls to its record. The browser's own restoration would
  // scroll a record fragment with the bar off screen.
  if ("scrollRestoration" in history) { history.scrollRestoration = "manual"; }
  var root = document.documentElement;
  var live = root.hasAttribute("data-live");
  var announce = document.getElementById("announce");
  var views = Array.prototype.slice.call(document.querySelectorAll(".view"));
  // Every view sits in the one page column; a live update swaps these.
  var pageViews = "main#content > .page > section.view";
  var serverViews = {};
  views.forEach(function (view) { serverViews[view.dataset.view] = view.cloneNode(true); });
  var links = Array.prototype.slice.call(document.querySelectorAll("[data-view-link]"));
  var snapshot = {};
  try { snapshot = JSON.parse(document.getElementById("model").textContent); } catch (e) { /* the server still renders every record */ }
  var storageKey = "amq-board-ui:" + (snapshot.dir || "");
  var saved = {};
  try { saved = JSON.parse(window.sessionStorage.getItem(storageKey) || "{}"); } catch (e) { /* storage is optional */ }
  var current;
  var keyboardNav = false;
  document.addEventListener("keydown", function (event) {
    if ((event.key === "Enter" || event.key === " ") && event.target && event.target.closest && event.target.closest("a")) {
      keyboardNav = true;
    }
  }, true);
  document.addEventListener("pointerdown", function () { keyboardNav = false; }, true);

  function say(text) { if (announce) { announce.textContent = text; } }
  var signoff = null;
  if (typeof amqSignoffFlow === "function") { signoff = amqSignoffFlow({fetch: fetch.bind(window), credentials: window.PublicKeyCredential ? navigator.credentials : null}); }
  // The page scripts after this one share this board's storage key and
  // whether the published board is fresh enough for a write, on static and
  // live pages.
  window.amqPage = {storageKey: storageKey, fresh: fresh};
  function dispatchKey(form) {
    return [form.dataset.dispatchForm, form.dataset.item, form.dataset.expect || ""].join("\u0000");
  }
  var ownerNoticeStorageKey = storageKey + ":blocking-notices";
  var ownerNoticeConsentKey = storageKey + ":blocking-notices-consent";
  var ownerNotified = {};
  var ownerNoticeConsent = false;
  try { ownerNotified = JSON.parse(window.sessionStorage.getItem(ownerNoticeStorageKey) || "{}"); } catch (e) { /* storage is optional */ }
  try { ownerNoticeConsent = window.localStorage.getItem(ownerNoticeConsentKey) === "1"; } catch (e) { /* consent is required again if storage is unavailable */ }
  function ownerNoticeEligible() {
    return live && !!document.getElementById("enable-owner-notices");
  }
  function safeOwnerNoticeLink(link) {
    if (typeof link !== "string" || link.length < 2 || link[0] !== "#" || link.indexOf("//") >= 0 || link.indexOf(":") >= 0 || /[\s\u0000-\u001f]/.test(link)) { return ""; }
    return link;
  }
  function syncOwnerNoticeButton() {
    var button = document.getElementById("enable-owner-notices");
    if (button) { button.hidden = !live || typeof Notification === "undefined" || Notification.permission === "denied" || ownerNoticeConsent; }
  }
  function notifyOwnerItems() {
    if (!ownerNoticeConsent || !ownerNoticeEligible() || typeof Notification === "undefined" || Notification.permission !== "granted") { return; }
    var items = snapshot.inbox && snapshot.inbox.notices || [];
    items.forEach(function (item) {
      var link = item && safeOwnerNoticeLink(item.link);
      if (!link || ownerNotified[item.id]) { return; }
      var notice;
      try { notice = new Notification("AMQ: blocking item needs you", {tag:item.id}); } catch (e) { return; }
      ownerNotified[item.id] = true;
      try { window.sessionStorage.setItem(ownerNoticeStorageKey, JSON.stringify(ownerNotified)); } catch (e) {}
      notice.addEventListener("click", function () {
        var target = safeOwnerNoticeLink(link);
        if (!target || !document.getElementById(target.slice(1))) { return; }
        if (window.focus) { window.focus(); }
        if (window.location.hash === target) { selectView(false); }
        else { window.location.hash = target; }
        notice.close();
      });
    });
  }
  syncOwnerNoticeButton();
  notifyOwnerItems();
  document.addEventListener("click", function (event) {
    if (!event.target.closest || !event.target.closest("#enable-owner-notices") || !ownerNoticeEligible() || typeof Notification === "undefined") { return; }
    var enable = function () {
      if (Notification.permission !== "granted" || !ownerNoticeEligible()) { syncOwnerNoticeButton(); return; }
      try { window.localStorage.setItem(ownerNoticeConsentKey, "1"); } catch (e) {}
      ownerNoticeConsent = true;
      syncOwnerNoticeButton();
      notifyOwnerItems();
    };
    if (Notification.permission === "granted") { enable(); return; }
    Notification.requestPermission().then(enable);
  });

  function save() {
    var queries = {};
    views.forEach(function (view) {
      var input = view.querySelector(".view-search");
      if (input) { queries[view.dataset.view] = input.value; }
    });
    var focused = document.activeElement;
    var focusedSummary = focused && focused.closest && focused.closest("summary");
    var focusedView = focused && focused.closest && focused.closest(".view");
    var focus = focused ? focused.id : "";
    var focusDetails = -1;
    if (focusedSummary && focusedSummary.parentElement.matches(".item-details")) {
      focus = focusedSummary.parentElement.id;
      if (!focus && focusedView) {
        focusDetails = Array.prototype.slice.call(focusedView.querySelectorAll(".item-details")).indexOf(focusedSummary.parentElement);
      }
    }
    var open = [];
    Array.prototype.slice.call(document.querySelectorAll(".item-details[open]")).forEach(function (node) {
      if (node.id) { open.push(node.id); }
    });
    var focusView = focused && focused.matches(".view-search") ? focused.closest(".view").dataset.view : "";
    var scroll = {x:window.scrollX || window.pageXOffset || 0, y:window.scrollY || window.pageYOffset || 0};
    saved = {view:current, queries:queries, open:open, focus:focus, focusDetails:focusDetails, focusView:focusView, scroll:scroll};
    try { window.sessionStorage.setItem(storageKey, JSON.stringify(saved)); } catch (e) { /* navigation and copy work without storage */ }
  }
  // The page scripts own the view filters: inbox.js filters the Inbox,
  // rules.js filters Rules, and no other view has a search box. The owner is
  // read at call time, since the page scripts after this one load later;
  // until it loads, this file leaves that view alone.
  function filter(view) {
    var owners = {inbox: "amqInbox", rules: "amqRules"};
    if (owners[view.dataset.view]) {
      var owner = window[owners[view.dataset.view]];
      if (owner) { owner.filter(view); }
    }
  }

  // A fragment names a view (#inbox) or a record inside one, such as
  // an Inbox item the Needs-you attention line links to; a record opens its view.
  function hashTarget() {
    var id = "";
    try { id = decodeURIComponent(window.location.hash.slice(1)); } catch (e) { return null; }
    var node = id ? document.getElementById(id) : null;
    return node && !node.matches(".view") && node.closest(".view") ? node : null;
  }
  // The address of the tab panel that selectView opened at the top of the
  // page, "" when the address names a view or a record.
  var panelAddress = "";
  function selectView(focus, preserveScroll) {
    var requested = "";
    try { requested = decodeURIComponent(window.location.hash.slice(1)); } catch (e) { /* use the default view */ }
    var target = hashTarget();
    var teamRequested = false;
    try { teamRequested = decodeURIComponent(window.location.hash).indexOf("#team/") === 0; } catch (e) {}
    var chosen = target ? target.closest(".view") : views.find(function (view) { return view.dataset.view === requested || (teamRequested && view.dataset.view === "teams"); });
    // A route the page does not have, such as an old #home or #new-team link,
    // lands on the default view; only an empty route returns to the last view read.
    if (!chosen && !requested) { chosen = views.find(function (view) { return view.dataset.view === saved.view; }); }
    if (!chosen) { chosen = views.find(function (view) { return view.dataset.view === document.body.dataset.defaultView; }) || views[0]; }
    if (!chosen) { return; }
    current = chosen.dataset.view;
    root.setAttribute("data-view", current);
    views.forEach(function (view) { view.hidden = view !== chosen; });
    // A view can hold tab panels. The panel that the address names, or that
    // holds the named record, shows; with neither, the first one shows. A
    // panel address opens at the top of the page, as a view address does.
    panelAddress = "";
    if (chosen.querySelector("[data-tab-panel]")) {
      var panels = Array.prototype.slice.call(chosen.querySelectorAll("[data-tab-panel]"));
      var panel = panels.find(function (one) { return target && one.contains(target); }) || panels[0];
      panels.forEach(function (one) { one.hidden = one !== panel; });
      Array.prototype.forEach.call(chosen.querySelectorAll("[data-tab]"), function (tab) {
        if (tab.dataset.tab === panel.id) { tab.setAttribute("aria-current", "page"); }
        else { tab.removeAttribute("aria-current"); }
      });
      if (target === panel) { target = null; panelAddress = "#" + panel.id; }
    }
    if (current === "inbox" && window.amqInbox) { window.amqInbox.route(chosen); }
    if (current === "teams" && typeof window.amqRestoreTeamChat === "function") { window.amqRestoreTeamChat(chosen); }
    // A link is current when it names the requested route, else when it
    // names the shown view. The Team index marks its own links.
    function linkRoute(link) {
      var href = (link.getAttribute("href") || link.dataset.viewHref || "").slice(1);
      try { return decodeURIComponent(href); } catch (e) { return href; }
    }
    var marked = links.filter(function (link) { return !link.closest(".team-index"); });
    var route = requested && marked.some(function (link) { return linkRoute(link) === requested; }) ? requested : current;
    marked.forEach(function (link) {
      var here = linkRoute(link) === route;
      if (here) { link.setAttribute("aria-current", "page"); }
      else { link.removeAttribute("aria-current"); }
      link.classList.toggle("current", here && link.classList.contains("nav-item"));
    });
    filter(chosen);
    var detail = document.activeElement && document.activeElement.closest ? document.activeElement.closest("[data-team-detail]") : null;
    var keepTeamPanelFocus = current === "teams" && detail && !detail.hidden;
    if (keepTeamPanelFocus) { preserveScroll = true; target = null; }
    // The page decides its own scroll for every entry: a view address opens
    // at the top of the page, a record fragment scrolls to its record. The browser
    // scrolls to a fragment's element before hashchange fires, and a young
    // document keeps retrying that jump, so the scroll is set here after
    // the view is shown and again on the next turn for the retries.
    if (!preserveScroll) { window.scrollTo(0, 0); }
    if (target && !preserveScroll) {
      keyboardNav = false;
      // A selected Team article starts below its shared title. Scroll the
      // view so a Teams link never cuts off that title.
      if (target.matches(".team-session")) { target = target.closest(".view"); }
      var disclosure = target.closest("details");
      if (disclosure) { disclosure.open = true; }
      var title = target.querySelector("h2") || target;
      var titleDisclosure = title.closest && title.closest("details");
      if (titleDisclosure) { titleDisclosure.open = true; }
      target.scrollIntoView({block:"start"});
      title.tabIndex = -1; title.focus({preventScroll:true});
    } else if (focus && !preserveScroll) {
      var fromKeyboard = keyboardNav;
      keyboardNav = false;
      // Teams holds one heading a part (the chart, each team); the shown part has the heading.
      var heading = chosen.querySelector(":scope > :not([hidden]) h1") || chosen.querySelector("h1");
      if (heading) {
        heading.tabIndex = -1;
        if (fromKeyboard) {
          heading.removeAttribute("data-programmatic-focus");
        } else {
          heading.setAttribute("data-programmatic-focus", "");
          heading.addEventListener("blur", function () { heading.removeAttribute("data-programmatic-focus"); }, {once:true});
        }
        heading.focus({preventScroll:true});
      }
    } else {
      keyboardNav = false;
    }
    // The browser's deferred fragment scroll can land after the call above
    // (it retries while the document is young); one more turn puts the
    // page back where this function decided it belongs.
    window.setTimeout(function () {
      if (keepTeamPanelFocus) { return; }
      if (preserveScroll && saved.scroll) { window.scrollTo(saved.scroll.x || 0, saved.scroll.y || 0); }
      else if (target) { target.scrollIntoView({block:"start"}); } else { window.scrollTo(0, 0); }
    }, 0);
    save();
  }
  function restoreFocus() {
    if (saved.focus || saved.focusDetails >= 0) {
      var previous = saved.focus ? document.getElementById(saved.focus) : null;
      if (!previous && saved.focusDetails >= 0) {
        var focusedView = document.querySelector(".view:not([hidden])");
        if (focusedView) { previous = focusedView.querySelectorAll(".item-details")[saved.focusDetails]; }
      }
      if (previous && previous.matches("details.item-details")) { previous = previous.querySelector("summary"); }
      if (previous && previous.getClientRects().length) { previous.focus({preventScroll:true}); }
    } else if (saved.focusView === current) {
      var search = document.querySelector(".view:not([hidden]) .view-search");
      if (search) { search.focus({preventScroll:true}); }
    }
  }
  function restoreContentState(preserveScroll) {
    views = Array.prototype.slice.call(document.querySelectorAll(".view"));
    links = Array.prototype.slice.call(document.querySelectorAll("[data-view-link]"));
    views.forEach(function (view) {
      var input = view.querySelector(".view-search");
      if (input) { input.value = saved.queries && saved.queries[view.dataset.view] || ""; }
    });
    (saved.open || []).forEach(function (id) { var detail = document.getElementById(id); if (detail && detail.matches("details")) { detail.open = true; } });
    root.classList.add("enhanced");
    if (preserveScroll) {
      var before = saved;
      selectView(false, true);
      saved = before;
    } else { selectView(false); }
    restoreFocus();
    if (preserveScroll && saved.scroll) { window.scrollTo(saved.scroll.x || 0, saved.scroll.y || 0); }
  }
  restoreContentState(false);
  // page.js runs as soon as it loads, before the files after it. A step that
  // needs one of them (inbox.js) waits until they have run: DOMContentLoaded.
  function afterPageScripts(run) {
    if (document.readyState === "loading") { document.addEventListener("DOMContentLoaded", run, {once: true}); } else { run(); }
  }
  // The first selectView ran before inbox.js loaded: route and filter a
  // shown Inbox once it has.
  afterPageScripts(function () {
    var inbox = document.getElementById("inbox");
    if (inbox && !inbox.hidden) { window.amqInbox.route(inbox); filter(inbox); }
  });
  document.addEventListener("input", function (event) {
    if (!event.target.matches(".view-search")) { return; }
    var view = event.target.closest(".view");
    if (view) { filter(view); save(); }
  });
  document.addEventListener("click", function (event) {
    var clear = event.target.closest(".clear-search");
    if (!clear) { return; }
    var view = clear.closest(".view"), input = view && view.querySelector(".view-search");
    if (input) { input.value = ""; filter(view); input.focus(); save(); }
  });
  // A click on a view link opens the view itself and keeps the page at the
  // top. pushState records the address without a fragment navigation: a
  // young document keeps retrying the jump for a fragment set through
  // location.hash, which lands after this scroll and moves the bar off
  // screen.
  document.addEventListener("click", function (event) {
    var link = event.target.closest("[data-view-link]");
    if (!link) { return; }
    event.preventDefault();
    setMenu(false);
    var id = (link.getAttribute("href") || link.dataset.viewHref).slice(1);
    if (window.location.hash !== "#" + id) { history.pushState(null, "", "#" + id); }
    if (event.detail === 0) { keyboardNav = true; }
    selectView(true);
  });
  // On a narrow screen the links fold under the Menu button. Escape from the
  // menu folds them and puts focus back on the button.
  var menuToggle = document.querySelector(".menu-toggle");
  function setMenu(open) { if (menuToggle) { menuToggle.setAttribute("aria-expanded", String(open)); } }
  if (menuToggle) {
    menuToggle.addEventListener("click", function () { setMenu(menuToggle.getAttribute("aria-expanded") !== "true"); });
  }
  document.addEventListener("keydown", function (event) {
    if (event.key !== "Escape" || !menuToggle || menuToggle.getAttribute("aria-expanded") !== "true" || !menuToggle.getClientRects().length) { return; }
    var active = document.activeElement;
    if (active && active !== document.body && !active.closest("#sidebar")) { return; }
    setMenu(false);
    menuToggle.focus();
  });
  window.addEventListener("popstate", function () { selectView(true); });
  window.addEventListener("hashchange", function () { selectView(true); });
  // The browser scrolls to the fragment after load, so a view or a tab
  // panel opens from the top once that scroll has happened.
  window.addEventListener("load", function () { window.setTimeout(function () { if (window.location.hash === "#" + current || panelAddress && window.location.hash === panelAddress) { window.scrollTo(0, 0); document.body.setAttribute("tabindex", "-1"); document.body.focus({preventScroll: true}); document.body.removeAttribute("tabindex"); } }, 0); });
  document.addEventListener("toggle", function (event) { if (event.target.matches(".item-details")) { save(); } }, true);

  // A command that runs from the project folder says so only once it is
  // copied, or when copying fails.
  function folderNote(button) { return button.hasAttribute("data-project-folder") ? " Run it from the project folder." : ""; }
  // A Copy button holds a command, unless it says that it holds other text.
  function copyNoun(button) { return button.hasAttribute("data-copy-text") ? "text" : "command"; }
  // Copying fails where the page has no clipboard (a LAN address is not a
  // secure context). Only then the command appears, selected in a field
  // under its button, with one sentence that says why; a second failure
  // reuses it.
  function manualCopy(button, command) {
    button.classList.add("is-failed");
    var fallback = button.nextElementSibling;
    if (!fallback || !fallback.classList.contains("copy-fallback")) {
      // The shared command field: .cmd, its .cmd-label, and a textarea.
      fallback = document.createElement("span");
      fallback.className = "cmd copy-fallback";
      var label = document.createElement("label");
      label.className = "cmd-label";
      var text = document.createElement("textarea");
      text.readOnly = true;
      text.rows = 3;
      text.spellcheck = false;
      text.setAttribute("aria-label", copyNoun(button) === "text" ? "Text to copy" : "Command to copy");
      label.append("This browser cannot copy here. Select the " + copyNoun(button) + " and copy it yourself." + folderNote(button), text);
      fallback.append(label);
      button.after(fallback);
    }
    var field = fallback.querySelector("textarea");
    field.value = command;
    field.focus();
    field.select();
    say("Copy did not work in this browser. The " + copyNoun(button) + " is selected.");
  }
  document.addEventListener("click", function (event) {
    var button = event.target.closest("button.copy");
    if (!button) { return; }
    var command = button.getAttribute("data-command");
    if (command === null) { return; }
    var label = button.textContent;
    if (!navigator.clipboard || !window.isSecureContext) { manualCopy(button, command); return; }
    navigator.clipboard.writeText(command).then(function () {
      var where = folderNote(button);
      button.classList.remove("is-failed"); button.textContent = where ? "Copied." + where : "Copied";
      say(copyNoun(button) === "text" ? "Copied." : "Command copied. Paste it in your terminal." + where);
      window.setTimeout(function () { button.textContent = label; }, 1500);
    }, function () { manualCopy(button, command); });
  });

  var timeNode = document.getElementById("live-time");
  var publishedAt = timeNode ? Date.parse(timeNode.dateTime) : NaN;
  var confirmedAt = timeNode && timeNode.dataset.confirmed ? Date.parse(timeNode.dataset.confirmed) : publishedAt;
  var staleNode = document.querySelector(".snapshot-stale");
  var freshnessNode = document.getElementById("freshness-window");
  // No bound from the server means no client timer: the page must not guess one.
  var freshnessWindow = freshnessNode ? Number(freshnessNode.textContent) : Infinity;
  // fresh says whether the shown snapshot is still current. An unknown or
  // invalid confirmation time counts as out of date. The automatic update
  // waits while the owner works, so an out-of-date Inbox answer card offers
  // the manual update, which keeps the choice and the typed words. Other
  // cards ask for a reload; session storage keeps a draft or a chosen model
  // across it.
  function fresh() {
    var elapsed = Date.now() - confirmedAt;
    return Number.isFinite(elapsed) && elapsed <= freshnessWindow * 1000;
  }
  function ageText(milliseconds) {
    var seconds = Math.floor(milliseconds / 1000);
    if (seconds < 60) { return seconds + " s"; }
    var minutes = Math.floor(seconds / 60);
    if (minutes < 60) { return minutes + " min"; }
    var hours = Math.floor(minutes / 60);
    if (hours < 48) { return hours + " h"; }
    return Math.floor(hours / 24) + " d";
  }
  function tick() {
    if (!timeNode || isNaN(publishedAt)) { return; }
    var publishedSeconds = Math.max(0, Date.now() - publishedAt) / 1000;
    var seconds = Math.max(0, Date.now() - confirmedAt) / 1000;
    var old = seconds > freshnessWindow;
    if (staleNode) {
      staleNode.hidden = !old;
      staleNode.querySelector("[data-stale-text]").textContent = old ? "This board is out of date: it was last updated " + ageText(publishedSeconds * 1000) + " ago. Every number below is from then. It updates when the board service runs." : "";
    }
    syncLiveStatus();
  }
  tick(); window.setInterval(tick, 30000);

  if (!live) { return; }
  var restoreReplacedControls = function () {};
  var restoreReplacedInbox = function () {};
  var captureInbox = function () { return null; };
  var sendForms = new Map();
  var writeAuthority = document.querySelector("[data-write-token]");
  var writeToken = writeAuthority && writeAuthority.dataset ? writeAuthority.dataset.writeToken : "";
  // Reservation IDs are shared by sends, dispatch, and tool denials.
  function validActionId(id) { return typeof id === "string" && /^A-[0-9a-f]{8}-[0-9a-f]{12}$/.test(id); }
  function newActionId() {
    return "A-" + Math.floor(Date.now() / 60000).toString(16).padStart(8, "0") + "-" + Array.from(crypto.getRandomValues(new Uint8Array(6))).map(function (b) { return b.toString(16).padStart(2, "0"); }).join("");
  }
  if (writeAuthority) {
    // Drafts survive an in-place snapshot replacement. An id stays paired with its exact text and kind,
    // even while the visible draft changes, so edit-back is the same attempt.
    function modelToggleFor(form) { return document.getElementById(form.dataset.panel + "--toggle"); }
    function setModelToggle(open, visible) {
      var panel = document.getElementById(open.getAttribute("aria-controls"));
      if (!panel) { return; }
      var form = panel.querySelector("form[data-model-change]");
      panel.hidden = !visible;
      open.setAttribute("aria-expanded", String(visible));
      if (!form) { return; }
      form.hidden = !visible;
      showModelTrust(form);
      if (visible) { form.querySelector("[data-model-target]").focus({preventScroll:true}); }
    }
    document.querySelectorAll("[data-model-change-open]").forEach(function (open) {
      if (open.id) { open.hidden = false; }
    });
    document.addEventListener("click", function (event) {
      var open = event.target.closest("[data-model-change-open]");
      if (!open || open.disabled) { return; }
      var panel = document.getElementById(open.getAttribute("aria-controls"));
      if (panel) { setModelToggle(open, panel.hidden); }
    });
    function sendKey(form) { return storageKey + ":send:" + form.dataset.session + "/" + form.dataset.handle; }
    function signature(form) { return form.querySelector("[data-owner-send-kind]").value + "\n" + form.querySelector("[data-owner-send-text]").value; }
    function readSend(form) {
      try { return JSON.parse(window.sessionStorage.getItem(sendKey(form)) || "{}"); } catch (e) { return {}; }
    }
    function persistSend(form, reserve) {
      var previous = readSend(form), draft = signature(form);
      if (!reserve && validActionId(previous.id) && previous.draft && previous.draft !== draft) {
        // Only the visible fields changed. Keep the original reservation; a
        // different text or kind cannot reuse it, but edit-back must restore it.
        previous.working_kind = form.querySelector("[data-owner-send-kind]").value;
        previous.working_text = form.querySelector("[data-owner-send-text]").value;
      } else {
        previous = {kind: form.querySelector("[data-owner-send-kind]").value, text: form.querySelector("[data-owner-send-text]").value, id: form.dataset.actionId || "", draft: draft};
      }
      try { window.sessionStorage.setItem(sendKey(form), JSON.stringify(previous)); } catch (e) { /* the form still works for this page load */ }
    }
    function clearSend(form) {
      try { window.sessionStorage.removeItem(sendKey(form)); } catch (e) { /* storage is optional */ }
    }
    function syncSendIdentity(form) {
      var stored = readSend(form);
      if (form.dataset.draft !== undefined && signature(form) !== form.dataset.draft) { delete form.dataset.actionId; }
      if (stored.draft === signature(form) && validActionId(stored.id)) { form.dataset.actionId = stored.id; }
      persistSend(form, false);
    }
    document.querySelectorAll("[data-owner-send-form]").forEach(function (form) {
      var stored = readSend(form);
      var text = typeof stored.working_text === "string" ? stored.working_text : stored.text;
      var kind = stored.working_kind || stored.kind;
      if (typeof text === "string") { form.querySelector("[data-owner-send-text]").value = text; }
      if (kind === "todo" || kind === "question") { form.querySelector("[data-owner-send-kind]").value = kind; }
      if (typeof stored.draft === "string") { form.dataset.draft = stored.draft; }
      if (validActionId(stored.id) && (stored.draft === undefined || stored.draft === signature(form))) { form.dataset.actionId = stored.id; }
      syncSendIdentity(form);
    });
    document.addEventListener("input", function (event) {
      var form = event.target.closest && event.target.closest("[data-owner-send-form]");
      if (form) { syncSendIdentity(form); }
    });
    document.addEventListener("change", function (event) {
      var form = event.target.closest && event.target.closest("[data-owner-send-form]");
      if (form) { syncSendIdentity(form); }
    });
    function modelKey(form) { return storageKey + ":model:" + form.dataset.session + "/" + form.dataset.handle; }
    function modelSignature(form) {
      return JSON.stringify([form.dataset.session || "", form.dataset.handle || "", form.dataset.currentModel || "", form.dataset.generation || "", form.querySelector("[data-model-target]").value]);
    }
    function readModel(form) {
      try { return JSON.parse(window.sessionStorage.getItem(modelKey(form)) || "{}"); } catch (e) { return {}; }
    }
    function persistModel(form, reserve) {
      var previous = readModel(form), draft = modelSignature(form);
      if (!reserve && validActionId(previous.id) && previous.draft && previous.draft !== draft) {
        previous.working_target = form.querySelector("[data-model-target]").value;
      } else {
        previous = {session: form.dataset.session || "", handle: form.dataset.handle || "", current_model: form.dataset.currentModel || "", target: form.querySelector("[data-model-target]").value,
          id: form.dataset.actionId || "", trust: form.dataset.trustDigest || "", draft: draft};
      }
      try { window.sessionStorage.setItem(modelKey(form), JSON.stringify(previous)); } catch (e) { /* the form still works for this page load */ }
    }
    function clearModel(form) {
      try { window.sessionStorage.removeItem(modelKey(form)); } catch (e) { /* storage is optional */ }
    }
    function restoreModelTarget(form, target) {
      if (typeof target !== "string") { return; }
      var select = form.querySelector("[data-model-target]");
      select.value = target;
      if (target && select.value !== target && target === form.dataset.savedTarget && validActionId(form.dataset.actionId)) {
        var option = document.createElement("option");
        option.value = target;
        option.textContent = target;
        option.selected = true;
        select.appendChild(option);
      }
    }
    function syncModelIdentity(form) {
      var stored = readModel(form);
      if (form.dataset.draft !== undefined && modelSignature(form) !== form.dataset.draft) {
        delete form.dataset.actionId;
        delete form.dataset.savedTarget;
        form.dataset.currentModel = form.dataset.viewCurrentModel || "";
      }
      if (stored.draft === modelSignature(form) && validActionId(stored.id)) {
        form.dataset.actionId = stored.id;
        form.dataset.trustDigest = stored.trust || "";
        form.dataset.savedTarget = stored.target;
      }
      persistModel(form, false);
      showModelTrust(form);
    }
    // The text to confirm can hold prompts, so it stays in this page's memory
    // and never enters browser storage. It belongs to one exact choice: another
    // model, seat or launch hides it. A page update keeps it on the screen.
    var modelTrust = new Map();
    function showModelTrust(form) {
      var area = form.closest("[data-model-change-area]");
      var box = area.querySelector("[data-model-trust]");
      var asked = modelTrust.get(modelKey(form));
      var current = Boolean(asked && asked.draft === modelSignature(form));
      if (asked && !current) { modelTrust.delete(modelKey(form)); }
      box.hidden = !current;
      box.querySelector("[data-model-trust-model]").textContent = current ? form.querySelector("[data-model-target]").value : "";
      // Each line is its own numbered block, so the wrapped tail of a long
      // line cannot look like a new line of the text.
      var text = box.querySelector("[data-model-trust-text]");
      text.textContent = "";
      (current ? asked.text.replace(/\n$/, "").split("\n") : []).forEach(function (line) {
        var row = document.createElement("span");
        row.className = "coders-trust-line";
        row.textContent = line + "\n";
        text.appendChild(row);
      });
      form.querySelector("[type=submit]").hidden = current || form.hidden;
      // The saved refusal asks for a step that the open question replaces.
      var saved = area.querySelector("[data-model-saved-request]");
      if (saved) { saved.hidden = current; }
      return current;
    }
    document.querySelectorAll("form[data-model-change]").forEach(function (form) {
      if (!form.querySelector("[data-model-target]")) { return; }
      var stored = readModel(form);
      if (stored.session !== undefined && (stored.session !== (form.dataset.session || "") || stored.handle !== form.dataset.handle)) { stored = {}; }
      if (typeof stored.current_model === "string") { form.dataset.currentModel = stored.current_model; }
      if (validActionId(stored.id) && typeof stored.target === "string") {
        form.dataset.actionId = stored.id;
        form.dataset.trustDigest = stored.trust || "";
        form.dataset.savedTarget = stored.target;
      }
      restoreModelTarget(form, typeof stored.working_target === "string" ? stored.working_target : stored.target);
      if (typeof stored.draft === "string") { form.dataset.draft = stored.draft; }
      if (!stored.draft || stored.draft !== modelSignature(form)) { delete form.dataset.actionId; }
      syncModelIdentity(form);
    });
    document.addEventListener("input", function (event) {
      var form = event.target.closest && event.target.closest("form[data-model-change]");
      if (form) { syncModelIdentity(form); }
    });
    document.addEventListener("change", function (event) {
      var form = event.target.closest && event.target.closest("form[data-model-change]");
      if (form) { syncModelIdentity(form); }
    });
    document.addEventListener("submit", async function (event) {
      var form = event.target.closest("form[data-model-change]");
      if (!form) { return; }
      event.preventDefault();
      await requestModelChange(form, "");
    });
    document.addEventListener("click", async function (event) {
      var confirm = event.target.closest("[data-model-trust-confirm]");
      if (!confirm) { return; }
      var form = confirm.closest("[data-model-change-area]").querySelector("form[data-model-change]");
      if (showModelTrust(form)) { await requestModelChange(form, modelTrust.get(modelKey(form)).digest); }
    });
    // A saved action id is always sent again with the digest it was made for.
    async function requestModelChange(form, trustDigest) {
      if (form.dataset.busy) { return; }
      var target = form.querySelector("[data-model-target]");
      var cell = form.closest('[data-model-change-area]');
      var output = cell.querySelector("[data-model-change-result]");
      var retry = cell.querySelector("[data-model-change-retry]");
      function report(message, error, retryable) { output.hidden = !message; output.textContent = message; output.classList.toggle("is-error", error); retry.hidden = !retryable; say(message); }
      if (!target.value) { report("Choose a model alias declared by this team.", true); return; }
      if (form.dataset.draft !== undefined && modelSignature(form) !== form.dataset.draft) {
        delete form.dataset.actionId;
        form.dataset.currentModel = form.dataset.viewCurrentModel || "";
      }
      persistModel(form, false);
      if (!validActionId(form.dataset.actionId) && !fresh()) { report("Reload the page first. The page keeps your chosen model.", true); return; }
      if (!validActionId(form.dataset.actionId)) {
        form.dataset.actionId = newActionId();
        form.dataset.trustDigest = trustDigest;
      }
      form.dataset.draft = modelSignature(form);
      persistModel(form, true);
      form.dataset.busy = "true";
      var button = trustDigest ? cell.querySelector("[data-model-trust-confirm]") : form.querySelector("[type=submit]");
      button.setAttribute("aria-busy", "true");
      cell.querySelectorAll("button, select, textarea").forEach(function (node) { node.disabled = true; });
      var choice = target.options && target.options[target.selectedIndex];
      var requested = choice ? choice.text.split(" \u00b7 ")[0] : "the chosen model";
      var payload = {action: "model.change.execute", action_id: form.dataset.actionId, handle: form.dataset.handle, kind: "execute", model: target.value, generation: form.dataset.generation || ""};
      if (form.dataset.session) { payload.session = form.dataset.session; }
      if (form.dataset.currentModel) { payload.current_model = form.dataset.currentModel; }
      if (form.dataset.trustDigest) { payload.payload = JSON.stringify({version: 1, trust_digest: form.dataset.trustDigest}); }
      report("Sending request…", false);
      try {
        var response = await fetch("actions", {method: "POST", headers: {"Content-Type": "application/json", "X-AMQ-Write-Token": writeToken}, body: JSON.stringify(payload)});
        var reply = await response.json().catch(function () { return null; });
        if (response.ok && reply && reply.id) {
          form.dataset.delivery = "sent";
          if (reply.outcome === "already_applied") {
            report("Already using " + requested + " for " + reply.recipient + ". The team record is up to date.", false);
          } else {
            report("Replaced with " + requested + " for " + reply.recipient + (reply.replayed ? " (saved result)" : "") + ". The saved conversation resumed; reported model IDs confirm the running model.", false);
          }
          delete form.dataset.actionId;
          delete form.dataset.draft;
          clearModel(form);
          modelTrust.delete(modelKey(form));
          showModelTrust(form);
          setModelToggle(modelToggleFor(form), false);
        } else if (reply && reply.indeterminate) {
          report("Result unknown. " + (reply.reason || "Inspect the seat and replacement journal before retrying."), true, true);
        } else if (reply && reply.reason) {
          var asked = reply.payload;
          delete form.dataset.actionId;
          clearModel(form);
          if (asked && asked.trust_plan && asked.trust_digest) {
            modelTrust.set(modelKey(form), {draft: modelSignature(form), digest: asked.trust_digest, text: asked.trust_plan});
            persistModel(form, false); // A page update keeps the chosen model.
            report(trustDigest ? "The launch settings changed after you read them. Nothing was stopped. Read the new text." : "", Boolean(trustDigest));
            if (showModelTrust(form)) { cell.querySelector("[data-model-trust-text]").focus(); }
          } else { report(reply.reason, true); }
        } else { report("No response. Retry the same id or try again; the board prevents a duplicate action.", true, true); }
      } catch (_) { report("No response. Retry the same id or try again; the board prevents a duplicate action.", true, true); }
      finally {
        delete form.dataset.busy;
        button.removeAttribute("aria-busy");
        cell.querySelectorAll("button, select, textarea").forEach(function (node) { node.disabled = false; });
      }
    }
    document.addEventListener("click", function (event) {
      var retry = event.target.closest("[data-model-change-retry]");
      if (!retry) { return; }
      event.preventDefault();
      var form = retry.closest("[data-model-change-area]").querySelector("form[data-model-change]");
      delete form.dataset.actionId;
      persistModel(form, false);
      retry.hidden = true;
    });
    function removeCoderKey(button) { return storageKey + ":remove-coder:" + (button.dataset.session || "") + "/" + button.dataset.handle; }
    document.querySelectorAll("[data-coder-remove]").forEach(function (button) {
      try {
        var saved = window.sessionStorage.getItem(removeCoderKey(button)) || "";
        if (validActionId(saved)) { button.dataset.actionId = saved; }
      } catch (_) { /* storage is optional */ }
    });
    document.addEventListener("click", async function (event) {
      var retry = event.target.closest("[data-coder-remove-retry]");
      if (retry) {
        event.preventDefault();
        var retryRow = retry.closest(".team-agent");
        var retryButton = retryRow.querySelector("[data-coder-remove]");
        delete retryButton.dataset.actionId;
        try { window.sessionStorage.removeItem(removeCoderKey(retryButton)); } catch (_) { /* storage is optional */ }
        var retryOutput = retryRow.querySelector("[data-coder-remove-result]");
        retryOutput.hidden = true;
        retryOutput.textContent = "";
        retry.hidden = true;
        say("Saved request cleared. Ask again when ready.");
        retryButton.focus();
        return;
      }
      var button = event.target.closest("[data-coder-remove]");
      if (!button || button.dataset.busy) { return; }
      event.preventDefault();
      var area = button.closest(".team-agent").querySelector("[data-coder-remove-area]");
      var output = area.querySelector("[data-coder-remove-result]");
      var threadButton = area.querySelector("[data-coder-remove-thread]");
      var retryButton = area.querySelector("[data-coder-remove-retry]");
      function report(message, error) {
        output.hidden = !message;
        output.textContent = message;
        output.classList.toggle("is-error", error);
        say(message);
      }
      function showThread(thread) {
        threadButton.hidden = !thread;
        if (!thread) { return; }
        var command = "amq thread --id " + thread;
        if (button.dataset.session) { command += " --session " + button.dataset.session; }
        threadButton.dataset.command = command;
      }
      var savedAttempt = validActionId(button.dataset.actionId);
      if (!savedAttempt && !fresh()) {
        report("Reload the page before asking the team lead.", true);
        return;
      }
      button.dataset.actionId = button.dataset.actionId || newActionId();
      try { window.sessionStorage.setItem(removeCoderKey(button), button.dataset.actionId); } catch (_) { /* storage is optional */ }
      button.dataset.busy = "true";
      button.disabled = true;
      button.setAttribute("aria-busy", "true");
      var payload = {action: "team.coder.remove.request", action_id: button.dataset.actionId, handle: button.dataset.handle, kind: "question"};
      if (button.dataset.session) { payload.session = button.dataset.session; }
      report("Asking the team lead…", false);
      showThread("");
      retryButton.hidden = true;
      try {
        var response = await fetch("actions", {method: "POST", headers: {"Content-Type": "application/json", "X-AMQ-Write-Token": writeToken}, body: JSON.stringify(payload)});
        var reply = await response.json().catch(function () { return null; });
        if (response.ok && reply && reply.id && reply.recipient) {
          report("Asked " + reply.recipient + " to remove " + button.dataset.handle + ": " + reply.id + (reply.replayed ? " (saved result)" : "") + ".", false);
          showThread(reply.thread);
          delete button.dataset.actionId;
          try { window.sessionStorage.removeItem(removeCoderKey(button)); } catch (_) { /* storage is optional */ }
        } else if (reply && reply.indeterminate) {
          report("Result unknown. Inspect the thread, retry the same request, or ask again with a new id.", true);
          showThread(reply.thread);
          retryButton.hidden = false;
        } else {
          report((reply && reply.reason) || "No response. Retry the same request; the board prevents a duplicate send.", true);
          if (reply) { showThread(reply.thread); }
        }
      } catch (_) {
        report("No response. Retry the same id or ask again; the board prevents a duplicate send.", true);
        retryButton.hidden = false;
      } finally {
        delete button.dataset.busy;
        button.disabled = false;
        button.removeAttribute("aria-busy");
      }
    });
    document.addEventListener("submit", async function (event) {
      var form = event.target.closest("[data-owner-send-form]");
      if (!form) { return; }
      event.preventDefault();
      if (form.dataset.busy) { return; }
      var kind = form.querySelector("[data-owner-send-kind]"), text = form.querySelector("[data-owner-send-text]");
      var button = form.querySelector("button[type=submit]"), output = form.querySelector(".owner-send-result");
      var check = form.querySelector(".check-thread");
      function report(message, error) { output.textContent = message; output.classList.toggle("is-error", error); say(message); }
      function uncertain(command) {
        report("Result unknown. Check the thread:", true);
        if (command) { check.querySelector("input").value = command; check.querySelector("button").dataset.command = command; check.hidden = false; }
      }
      if (form.dataset.draft !== undefined && signature(form) !== form.dataset.draft) { delete form.dataset.actionId; }
      if (!text.value.trim()) { report("Enter a message.", true); return; }
      if (new TextEncoder().encode(text.value).length > Number(form.dataset.ownerSendMaxBytes)) { report("The message exceeds " + form.dataset.ownerSendLimit + ".", true); return; }
      var savedAttempt = validActionId(form.dataset.actionId) && form.dataset.draft !== undefined && form.dataset.draft === signature(form);
      // An unchanged saved attempt may look up its result after staleness.
      // The server still enforces freshness before a new delivery.
      if (!savedAttempt && !fresh()) { report("Reload the page before sending. The page keeps your draft.", true); return; }
      form.dataset.busy = "true";
      form.dataset.actionId = form.dataset.actionId || newActionId();
      form.dataset.draft = signature(form);
      persistSend(form, true);
      check.hidden = true;
      form.querySelectorAll("button, select, textarea").forEach(function (node) { node.disabled = true; });
      button.setAttribute("aria-busy", "true");
      var payload = {action: "send.handle", action_id: form.dataset.actionId, handle: form.dataset.handle, kind: kind.value, text: text.value};
      if (form.dataset.session) { payload.session = form.dataset.session; }
      report("Sending…", false);
      try {
        var response = await fetch("actions", {method: "POST", headers: {"Content-Type": "application/json", "X-AMQ-Write-Token": writeToken}, body: JSON.stringify(payload)});
        var reply = await response.json().catch(function () { return null; });
        if (response.ok && reply && reply.id) {
          report((reply.replayed ? "Already sent; saved result replayed: " : "Sent to " + reply.recipient + ": ") + reply.id, false);
          delete form.dataset.actionId; delete form.dataset.draft; text.value = ""; clearSend(form);
        } else if (reply && reply.indeterminate && reply.check_thread) { uncertain(reply.check_thread); }
        else if (reply) { report(reply.reason || "Delivery is unconfirmed. Your action id is preserved.", true); }
        else { report("The board restarted. Open its new URL; this draft stays only in this tab.", true); }
      } catch (_) { report("No response. Retry with the same action id; the board prevents a duplicate send.", true); }
      finally {
        delete form.dataset.busy; button.removeAttribute("aria-busy");
        form.querySelectorAll("button, select, textarea").forEach(function (node) { node.disabled = false; });
      }
    });
    function bindSessionLaunch(row) {
      var output = row.querySelector(".session-launch-result");
      if (!output) { return; }
      var key = storageKey + ":close-ask:" + row.dataset.session;
      function report(message, error) { output.textContent = message; output.classList.toggle("is-error", error); say(message); }
      // The Copy button of an unconfirmed close stays usable while the row is blocked.
      function buttons() { return Array.from(row.querySelectorAll("button:not(.copy)")); }
      function busy(value) { buttons().forEach(function (button) { button.disabled = value; }); }
      async function dispatch(button, payload) {
        if (row.dataset.busy) { return; }
        row.dataset.busy = "true"; busy(true); button.setAttribute("aria-busy", "true");
        try {
          var response = await fetch("actions", {method: "POST", headers: {"Content-Type": "application/json", "X-AMQ-Write-Token": writeToken}, body: JSON.stringify(payload)});
          var reply = await response.json().catch(function () { return null; });
          if (response.ok && reply && reply.id) {
            if (payload.action === "close.session" || payload.action === "resume.session") {
              // The previous close-request wait ended even when this view has no Ask button.
              try { window.sessionStorage.removeItem(key); } catch (_) { /* storage is optional */ }
            }
            if (payload.action === "send.handle") {
              try { window.sessionStorage.setItem(key, payload.action_id); } catch (_) { /* storage is optional */ }
              row.dataset.waiting = "true";
              report("Waiting for the team to exit. Close becomes available when every seat is vacant.", false);
              return;
            }
            report((payload.action === "resume.session" ? "Resume" : "Close") + " confirmed by AMQ. Updating the board…", false);
            await check(false);
            report("AMQ confirmed the action. The board will show the new state when its publication arrives.", false);
            return;
          }
          if (reply && reply.indeterminate) {
            row.dataset.blocked = "true";
            report("State is unconfirmed. Check the team in your terminal before you try again.", true);
            var copy = row.querySelector("[data-launch-check]");
            if (copy) { copy.dataset.command = reply.check_thread || "amq session list --json"; copy.hidden = false; }
            return;
          }
          report("Not changed: " + ((reply && reply.reason) || "the board did not answer"), true);
        } catch (_) {
          report("No response. Retry with the same action id; the board prevents a duplicate action.", true);
        } finally {
          delete row.dataset.busy; button.removeAttribute("aria-busy");
          if (!row.dataset.blocked && !row.dataset.waiting) { busy(false); }
        }
      }
      row.querySelectorAll("[data-launch-start]").forEach(function (button) {
        button.addEventListener("click", function (event) {
          if (button.disabled || row.dataset.busy) { return; }
          if (!fresh()) { report("Reload the page before you close or resume this team.", true); return; }
          if (!button.dataset.confirmed) {
            button.dataset.confirmed = "true";
            button.textContent = "Confirm " + button.textContent.toLowerCase();
            report("This changes only launch state. Mail and conversations stay. Confirm to continue.", false);
            return;
          }
          button.dataset.actionId = validActionId(button.dataset.actionId) ? button.dataset.actionId : newActionId();
          var payload = {action: button.dataset.launchStart, action_id: button.dataset.actionId, session: button.dataset.session};
          if (button.dataset.generation) { payload.generation = button.dataset.generation; }
          return dispatch(button, payload);
        });
      });
      // Only a live or unverified team can still represent the close handoff wait.
      if (row.dataset.closeOutcome !== "action_required") {
        try { window.sessionStorage.removeItem(key); } catch (_) { /* storage is optional */ }
      }
      var ask = row.querySelector("[data-ask-close]");
      if (ask) {
        try {
          var saved = window.sessionStorage.getItem(key);
          if (saved && validActionId(saved)) {
            ask.dataset.actionId = saved;
            row.dataset.waiting = "true";
            ask.disabled = true;
            report("Waiting for the team to exit. Close becomes available when every seat is vacant.", false);
          }
        } catch (_) { /* storage is optional */ }
        ask.addEventListener("click", function (event) {
          if (ask.disabled || row.dataset.busy) { return; }
          if (!fresh()) { report("Reload the page before asking the team lead.", true); return; }
          if (ask.dataset.stopWarning && !ask.dataset.confirmed) {
            ask.dataset.confirmed = "true";
            ask.textContent = "Confirm request to the team lead";
            report("Save drafts before the lead uses --stop. " + ask.dataset.stopWarning, false);
            return;
          }
          ask.dataset.actionId = validActionId(ask.dataset.actionId) ? ask.dataset.actionId : newActionId();
          var session = ask.dataset.session;
          var text = "Close this team safely, in this order:\n1. Tell every coder to exit gracefully.\n2. Confirm every coder has exited.\n3. Exit the lead seat yourself.\n4. Tell user that every seat is vacant and the owner can close the session from the board.\nDo not kill a live or uncertain seat.";
          return dispatch(ask, {action: "send.handle", action_id: ask.dataset.actionId, session: session, handle: ask.dataset.lead, kind: "todo", text: text});
        });
      }
    }
    document.querySelectorAll(".session-launch").forEach(bindSessionLaunch);
    // The Rules instruction forms are the only forms: each names its item and the current version.
    function dispatchPayload(form) {
      var action = form.dataset.dispatchForm;
      if (!/^instruction\.(accept|done|drop|again)$/.test(action)) { return {error: "Unsupported action."}; }
      var payload = {action: action, item: form.dataset.item, expect: form.dataset.expect};
      // The board renders these buttons only with the instruction's current
      // ID, so a reload brings it back.
      if (!payload.expect) { return {error: "Reload the page before you change this instruction."}; }
      return {payload: payload};
    }
    function dispatchSignature(payload) {
      return JSON.stringify([payload.action, payload.item, payload.expect]);
    }
  restoreReplacedControls = function () {
    document.querySelectorAll("[data-owner-send-form]").forEach(function (form) {
      var stored = readSend(form), current = sendForms.get(form.dataset.session + "/" + form.dataset.handle);
      var text = current ? current.text : (typeof stored.working_text === "string" ? stored.working_text : stored.text);
      var kind = current ? current.kind : (stored.working_kind || stored.kind);
      if (typeof text === "string") { form.querySelector("[data-owner-send-text]").value = text; }
      if (kind === "todo" || kind === "question") { form.querySelector("[data-owner-send-kind]").value = kind; }
      if (current && current.id) { form.dataset.actionId = current.id; }
      var draft = current ? current.draft : stored.draft;
      if (typeof draft === "string") { form.dataset.draft = draft; }
      syncSendIdentity(form);
    });
    document.querySelectorAll("form[data-model-change]").forEach(function (form) {
      var stored = readModel(form);
      if (typeof stored.current_model === "string") { form.dataset.currentModel = stored.current_model; }
      if (validActionId(stored.id) && typeof stored.target === "string") { form.dataset.actionId = stored.id; form.dataset.trustDigest = stored.trust || ""; form.dataset.savedTarget = stored.target; }
      restoreModelTarget(form, typeof stored.working_target === "string" ? stored.working_target : stored.target);
      if (typeof stored.draft === "string") { form.dataset.draft = stored.draft; }
      syncModelIdentity(form);
    });
    document.querySelectorAll("[data-model-change-open]").forEach(function (open) { if (open.id) { open.hidden = false; } });
    document.querySelectorAll("[data-coder-remove]").forEach(function (button) {
      try { var id = window.sessionStorage.getItem(removeCoderKey(button)) || ""; if (validActionId(id)) { button.dataset.actionId = id; } } catch (_) { /* storage is optional */ }
    });
    document.querySelectorAll(".session-launch").forEach(bindSessionLaunch);
  };
    document.addEventListener("submit", async function (event) {
      var form = event.target.closest("[data-dispatch-form]");
      if (!form) { return; }
      event.preventDefault();
      if (form.dataset.busy) { return; }
      var button = form.querySelector("button[type=submit]"), output = form.querySelector(".dispatch-result");
      var checkBox = form.querySelector(".check-thread");
      function report(message, error) { output.textContent = message; output.classList.toggle("is-error", error); say(message); }
      var built = dispatchPayload(form);
      if (built.error) { report(built.error, true); return; }
      var sig = dispatchSignature(built.payload);
      if (form.dataset.draft !== undefined && form.dataset.draft !== sig) { delete form.dataset.actionId; }
      var savedAttempt = validActionId(form.dataset.actionId) && form.dataset.draft !== undefined && form.dataset.draft === sig;
      if (!savedAttempt && !fresh()) {
        report("Reload the page before you change this instruction.", true);
        return;
      }
      form.dataset.busy = "true";
      form.dataset.actionId = form.dataset.actionId || newActionId();
      form.dataset.draft = sig;
      built.payload.action_id = form.dataset.actionId;
      checkBox.hidden = true;
      form.querySelectorAll("button, select, textarea, input").forEach(function (node) { node.disabled = true; });
      button.setAttribute("aria-busy", "true");
      report("Dispatching…", false);
      try {
        var response = await fetch("actions", {method: "POST", headers: {"Content-Type": "application/json", "X-AMQ-Write-Token": writeToken}, body: JSON.stringify(built.payload)});
        var reply = await response.json().catch(function () { return null; });
        if (response.ok && reply && reply.ok) {
          var summary = "Done: " + (reply.item || built.payload.item);
          if (built.payload.action === "instruction.accept") { summary = (reply.replayed ? "Already accepted " : "Accepted ") + reply.item + (reply.id ? " (" + reply.id + ")" : "") + "."; }
          else if (built.payload.action === "instruction.done") { summary = (reply.replayed ? "Already done " : "Done ") + reply.item + "."; }
          else if (built.payload.action === "instruction.drop") { summary = (reply.replayed ? "Already dropped " : "Dropped ") + reply.item + "."; }
          else if (built.payload.action === "instruction.again") { summary = (reply.replayed ? "Already asked again " : "Asked again ") + reply.item + "."; }
          report(summary, false);
          delete form.dataset.actionId; delete form.dataset.draft;
          check();
        } else if (reply && reply.indeterminate) {
          report(reply.reason || "Dispatch state is unconfirmed. Inspect the thread before retrying.", true);
          if (reply.check_thread) { checkBox.querySelector("input").value = reply.check_thread; checkBox.querySelector("button").dataset.command = reply.check_thread; checkBox.querySelector("button").textContent = "Copy thread command (Run from the project folder)"; checkBox.hidden = false; }
        } else if (reply && reply.reason) {
          report(reply.reason, true);
          delete form.dataset.actionId; delete form.dataset.draft;
        } else {
          report("The board restarted. Open its new URL before retrying.", true);
        }
      } catch (_) {
        report("No response. Retry with the same action id; the board prevents duplicate dispatch.", true);
      } finally {
        delete form.dataset.busy; button.removeAttribute("aria-busy");
        form.querySelectorAll("button, select, textarea, input").forEach(function (node) { node.disabled = false; });
      }
    });
  }
  // The Inbox answer controls start once inbox.js has loaded.
  afterPageScripts(function () {
    var inbox = document.getElementById("inbox");
    if (!inbox || !inbox.dataset.writeToken) { return; }
    var answers = window.amqInbox.start({say: say, token: function () { return writeToken; }, signoff: signoff,
      newActionId: newActionId, validActionId: validActionId, fresh: fresh, storageKey: storageKey,
      // update runs one manual live update; passkey is the published passkey state.
      update: function () { return check(false); }, passkey: function () { return snapshot.passkey || null; }});
    restoreReplacedInbox = answers.restore;
    captureInbox = answers.capture;
  });
  var liveNode = document.getElementById("live");
  var liveText = document.getElementById("live-text");
  var liveFail = document.getElementById("live-fail");
  var liveFailText = document.getElementById("live-fail-text");
  var liveFailAge = document.getElementById("live-fail-age");
  // The bar of a narrow screen says the same state in one word.
  var barLive = document.getElementById("bar-live");
  var barLiveText = document.getElementById("bar-live-text");
  var liveMessage = "", liveError = false, liveWaiting = false;
  function collectorReason(model) {
    if (model && typeof model.collector === "string") { return model.collector; }
    var source = ((model && model.sources) || []).find(function (source) { return source.name === "board-collector" && source.status === "degraded"; });
    return source ? source.detail : "";
  }
  var collectorFailReason = collectorReason(typeof snapshot === "undefined" ? null : snapshot);
  // A failed update says what kind of failure it was, in plain words. The
  // kind comes from what the page can tell apart; a raw error message never
  // reaches the page. A failed publication gives the board's own public
  // reason instead: the open page keeps its old snapshot, so its Health page
  // does not hold that reason.
  var liveFailReasons = {
    network: "The board could not be reached. Check that it is still running.",
    refused: "The board refused this page. Reload the page.",
    gone: "The board no longer serves this page. Reload the page.",
    server: "The board service had an error.",
    unreadable: "The board sent data this page cannot read. Reload the page.",
    publication: "The board could not publish new data.",
    moved: "New data arrived while loading.",
    changed: "The board's pages changed. Reload the page."
  };
  var liveFailReason = "";
  function liveFailure(kind) { var error = new Error(kind); error.liveKind = kind; return error; }
  function responseFailure(response) {
    var status = response.status;
    return liveFailure(status === 401 || status === 403 ? "refused" : status === 404 || status === 410 ? "gone" : status >= 500 ? "server" : "other");
  }
  function networkFailure() { throw liveFailure("network"); }
  function liveAge() {
    if (isNaN(publishedAt)) { return "the existing snapshot"; }
    var seconds = Math.max(0, Math.round((Date.now() - (isNaN(confirmedAt) ? publishedAt : confirmedAt)) / 1000));
    if (seconds < 60) { return seconds + " s ago"; }
    return ageText(seconds * 1000) + " ago";
  }
  function syncLiveStatus() {
    if (!liveNode || !liveFail) { return; }
    var failed = liveError || collectorFailReason !== "";
    liveNode.hidden = failed;
    liveFail.hidden = !failed;
    liveFailAge.textContent = "Showing data from " + liveAge() + ".";
    // The light is green only beside the word Live. An out-of-date board
    // never reads as live: the footer agrees with the stale notice at the
    // top of the page. A held update is newer data the page already has, so
    // its line stays. While an update by hand runs the light is grey: the
    // page does not know yet what the board will send.
    var current = fresh();
    var paused = !failed && (liveWaiting || !current || !!liveMessage);
    if (barLive && barLiveText) {
      barLive.hidden = false;
      barLive.classList.toggle("is-failed", failed);
      barLive.classList.toggle("is-paused", paused);
      barLiveText.textContent = failed ? "Not updating" : liveMessage ? "Updating" : liveWaiting ? "Paused" : !current ? "Out of date" : "Live";
    }
    if (failed) {
      liveFailText.textContent = (liveError ? "Could not load new data." + (liveFailReason ? " " + liveFailReason : "") + (collectorFailReason ? " " : "") : "") + collectorFailReason;
      return;
    }
    liveNode.classList.toggle("is-paused", paused);
    liveText.textContent = liveMessage || (liveWaiting ? "Paused · the next update waits while you work" : !current ? "Out of date · waiting for new data" : "Live · updated " + liveAge());
  }
  function stateText(value) { liveMessage = value; syncLiveStatus(); }
  function stateError(value, kind, detail) {
    liveError = value;
    liveFailReason = !value ? "" : detail || (Object.prototype.hasOwnProperty.call(liveFailReasons, kind) ? liveFailReasons[kind] : "");
    syncLiveStatus();
  }
  syncLiveStatus();
  window.setInterval(syncLiveStatus, 1000);
  function freshPage(expected) {
    return fetch("", {cache:"no-store", credentials:"same-origin"}).then(function (response) {
      if (!response.ok) { throw responseFailure(response); }
      return response.text();
    }, networkFailure).then(function (html) {
      var next = new DOMParser().parseFromString(html, "text/html");
      if (!next || !next.documentElement || next.querySelector("parsererror")) { throw liveFailure("unreadable"); }
      var nextModelElement = next.getElementById("model");
      var nextModel = null;
      try { nextModel = nextModelElement && JSON.parse(nextModelElement.textContent); } catch (e) { throw liveFailure("unreadable"); }
      if (!nextModel) { throw liveFailure("unreadable"); }
      if (nextModel.generation !== expected.generation ||
          (nextModel.published_at || nextModel.generated_at) !== (expected.published_at || expected.generated_at) ||
          (nextModel.confirmed_at || null) !== (expected.confirmed_at || null) ||
          (nextModel.overlay_revision || null) !== (expected.overlay_revision || null)) {
        throw liveFailure("moved");
      }
      var currentViews = Array.prototype.slice.call(document.querySelectorAll(pageViews));
      var nextViews = Array.prototype.slice.call(next.querySelectorAll(pageViews));
      if (!nextViews.length || currentViews.length !== nextViews.length ||
          currentViews.some(function (view, i) { return view.id !== nextViews[i].id || view.dataset.view !== nextViews[i].dataset.view; })) {
        throw liveFailure("changed");
      }
      return {document:next, model:nextModel, views:nextViews};
    });
  }
  function applyFreshPage(page) {
    var scrollAnchor = captureSnapshotScrollAnchor();
    page.views.forEach(function (view) { serverViews[view.dataset.view] = view.cloneNode(true); });
    var currentViews = Array.prototype.slice.call(document.querySelectorAll(pageViews));
    var inboxSnapshot = captureInbox();
    save();
    var dispatchForms = new Map();
    sendForms = new Map();
    document.querySelectorAll("[data-owner-send-form]").forEach(function (form) {
      sendForms.set(form.dataset.session + "/" + form.dataset.handle, {text:form.querySelector("[data-owner-send-text]").value, kind:form.querySelector("[data-owner-send-kind]").value, id:form.dataset.actionId || "", draft:form.dataset.draft || ""});
    });
    document.querySelectorAll("[data-dispatch-form]").forEach(function (form) {
      dispatchForms.set(dispatchKey(form), form);
    });
    currentViews.forEach(function (view, i) {
      var nextView = page.views[i];
      nextView.querySelectorAll("[data-dispatch-form]").forEach(function (nextForm) {
        var key = dispatchKey(nextForm);
        var currentForm = dispatchForms.get(key);
        if (currentForm) { nextForm.replaceWith(currentForm); }
      });
      if (typeof amqSignoffPreserveRows === "function") { amqSignoffPreserveRows(view, nextView); }
      view.replaceWith(nextView);
    });
    views = Array.prototype.slice.call(document.querySelectorAll(pageViews));
    writeAuthority = document.querySelector("[data-write-token]");
    writeToken = writeAuthority ? writeAuthority.dataset.writeToken : "";
    var currentContent = document.getElementById("content");
    var nextContent = page.document.getElementById("content");
    var notice = currentContent.querySelector("[data-answer-notice]");
    var nextNotice = nextContent.querySelector("[data-answer-notice]");
    if (nextNotice) {
      if (notice) { notice.replaceWith(nextNotice); }
      else { document.getElementById("page").prepend(nextNotice); }
    } else if (notice) { notice.remove(); }
    // The sidebar's page list, with the teams in it, and the Menu button
    // carry counts and teams; the live status in the bar and the footer
    // stays, since the script holds its nodes.
    ["#sidebar .nav-items", "#sidebar .menu-count"].forEach(function (selector) {
      var before = document.querySelector(selector), after = page.document.querySelector(selector);
      if (before && after) { before.replaceWith(after); }
    });
    var beforeTime = document.getElementById("live-time"), afterTime = page.document.getElementById("live-time");
    if (beforeTime && afterTime) { beforeTime.replaceWith(afterTime); }
    var currentStale = document.querySelector(".snapshot-stale"), nextStale = page.document.querySelector(".snapshot-stale");
    if (currentStale && nextStale) { currentStale.replaceWith(nextStale); }
    ["freshness-window", "model"].forEach(function (id) {
      var before = document.getElementById(id), after = page.document.getElementById(id);
      if (before && after) { before.replaceWith(after); }
    });
    document.body.dataset.defaultView = page.document.body.dataset.defaultView;
    document.body.dataset.answerHoldMs = page.document.body.dataset.answerHoldMs;
    snapshot = page.model;
    ownerOverlayCleared = false;
    document.title = page.document.title;
    timeNode = document.getElementById("live-time");
    publishedAt = timeNode ? Date.parse(timeNode.dateTime) : NaN;
    confirmedAt = timeNode && timeNode.dataset.confirmed ? Date.parse(timeNode.dataset.confirmed) : publishedAt;
    staleNode = document.querySelector(".snapshot-stale");
    freshnessNode = document.getElementById("freshness-window");
    freshnessWindow = freshnessNode ? Number(freshnessNode.textContent) : Infinity;
    if (window.amqRules) { window.amqRules.restore(); }
    restoreReplacedControls();
    restoreReplacedInbox(inboxSnapshot, saved.focus);
    restoreContentState(true);
    restoreSnapshotScrollAnchor(scrollAnchor);
    // selectView also restores the saved viewport on the next turn.
    window.setTimeout(function () { restoreSnapshotScrollAnchor(scrollAnchor); }, 0);
    syncOwnerNoticeButton();
    notifyOwnerItems();
    tick();
    stateError(false);
    stateText("");
  }
  function captureSnapshotScrollAnchor() {
    var anchor = {x:window.scrollX || window.pageXOffset || 0, y:window.scrollY || window.pageYOffset || 0, id:"", top:0};
    var best = null;
    document.querySelectorAll(".view:not([hidden]) [id]").forEach(function (node) {
      if (!node.id || typeof node.getBoundingClientRect !== "function" || node.closest("[data-team-org-stage]") || node.closest("[data-team-detail]")) { return; }
      if (typeof node.getClientRects === "function" && !node.getClientRects().length) { return; }
      var top = node.getBoundingClientRect().top;
      if (top <= 0 && (!best || top > best.top)) { best = {node:node, top:top}; }
    });
    if (best) { anchor.id = best.node.id; anchor.top = best.top; }
    return anchor;
  }
  function restoreSnapshotScrollAnchor(anchor) {
    if (!anchor || !anchor.id) { return; }
    var visible = document.querySelector(".view:not([hidden])");
    var node = visible && Array.prototype.find.call(visible.querySelectorAll("[id]"), function (candidate) { return candidate.id === anchor.id; });
    if (!node || typeof node.getBoundingClientRect !== "function") { return; }
    if (typeof node.getClientRects === "function" && !node.getClientRects().length) { return; }
    var y = window.scrollY || window.pageYOffset || 0;
    window.scrollTo(anchor.x, y + node.getBoundingClientRect().top - anchor.top);
  }
  function snapshotVisibleContentChanged(page) {
    if (document.title !== page.document.title) { return true; }
    var visible = document.querySelector(".view:not([hidden])");
    if (!visible) { return false; }
    var next = page.views.find(function (view) { return view.dataset.view === visible.dataset.view; });
    var before = serverViews[visible.dataset.view];
    return !!next && (!before || !before.isEqualNode(next));
  }
  var ownerOverlayCleared = false;
  var appliedCollectorReason = collectorFailReason || "";
  function clearOwnerOverlay() {
    ownerOverlayCleared = true;
    var section = document.querySelector("[data-owner-instructions]");
    if (section) { section.textContent = "Owner instructions not read."; }
  }
  var deferredSnapshot = null;
  var lastSnapshotInteraction = 0, snapshotPointerActive = false;
  var snapshotResumeTimer = null, snapshotRecheck = false, snapshotRecheckAutomatic = true;
  var lastSnapshotAnnouncement = -60000;
  function setSnapshotUpdateWaiting(waiting) {
    liveWaiting = waiting;
    syncLiveStatus();
  }
  function deferSnapshot(model) {
    deferredSnapshot = model;
    setSnapshotUpdateWaiting(true);
    stateText("");
  }
  function snapshotOwnerActionPending() {
    if (window.amqInbox.pending()) { return true; }
    var rows = document.querySelectorAll("#inbox [data-question], #inbox [data-overrule], #inbox [data-tool-approval], #inbox [data-dialog-item]");
    if (Array.prototype.some.call(rows, function (row) {
      return row.dataset.dialogConfirm || row.dataset.gateConfirm || row.dataset.delivery === "holding" || row.dataset.delivery === "sending" ||
        (!row.dataset.delivery && !!row.querySelector('[data-audit-disposition][aria-pressed="true"]'));
    })) { return true; }
    return !!document.querySelector('[aria-busy="true"]');
  }
  function snapshotFormDirty() {
    return Array.prototype.some.call(document.querySelectorAll("input, textarea, select"), function (field) {
      // View state (a search box, a route select) and generated copy
      // commands are not drafts.
      if (field.readOnly || field.disabled || field.hasAttribute("data-view-state")) { return false; }
      if (field.type === "checkbox" || field.type === "radio") { return field.checked !== field.defaultChecked; }
      if (field.tagName === "SELECT") {
        var options = Array.prototype.slice.call(field.options || []);
        if (!options.some(function (option) { return option.defaultSelected; })) { return field.selectedIndex > 0; }
        return options.some(function (option) { return option.selected !== option.defaultSelected; });
      }
      return field.value !== field.defaultValue;
    });
  }
  function snapshotUpdateBlocked(automatic) {
    automatic = automatic !== false;
    if (!automatic) { return window.amqInbox.pending(); }
    if (document.hidden || snapshotOwnerActionPending()) { return true; }
    if (document.querySelector("dialog[open]") || snapshotFormDirty()) { return true; }
    var selection = window.getSelection && window.getSelection();
    if (selection && selection.isCollapsed === false) { return true; }
    var focused = document.activeElement;
    if (focused && focused !== document.body && focused.closest &&
        focused.closest('main#content, #sidebar')) { return true; }
    return snapshotPointerActive || Date.now() - lastSnapshotInteraction < 1000;
  }
  function noteSnapshotInteraction(event) {
    if (event.type === "pointermove" && !snapshotPointerActive && !event.buttons) { return; }
    if (event.type === "pointerdown") { snapshotPointerActive = true; }
    if (event.type === "pointerup" || event.type === "pointercancel") { snapshotPointerActive = false; }
    lastSnapshotInteraction = Date.now();
  }
  function scheduleSnapshotResume() {
    if (!deferredSnapshot || snapshotResumeTimer) { return; }
    snapshotResumeTimer = window.setTimeout(function () {
      snapshotResumeTimer = null;
      resumeSnapshotUpdate();
    }, 1000);
  }
  function resumeSnapshotUpdate() {
    if (!deferredSnapshot) { return Promise.resolve(); }
    if (checking) { snapshotRecheck = true; return Promise.resolve(); }
    if (snapshotUpdateBlocked()) {
      if (snapshotPointerActive || Date.now() - lastSnapshotInteraction < 1000) { scheduleSnapshotResume(); }
      return Promise.resolve();
    }
    return check(true);
  }
  function updateSnapshot(model, automatic) {
    automatic = automatic !== false;
    stateError(false);
    if (!automatic) { stateText("Updating snapshot…"); }
    return freshPage(model).then(function (page) {
      if (snapshotUpdateBlocked(automatic) || snapshotRecheck) {
        if (!automatic) { snapshotRecheckAutomatic = false; }
        deferSnapshot(model); return false;
      }
      var changed = snapshotVisibleContentChanged(page);
      applyFreshPage(page);
      appliedCollectorReason = collectorReason(model);
      deferredSnapshot = null;
      setSnapshotUpdateWaiting(false);
      var now = Date.now();
      if (automatic && changed && now - lastSnapshotAnnouncement >= 60000) {
        say("Board updated");
        lastSnapshotAnnouncement = now;
      }
      return true;
    });
  }
  var checking = false;
  function check(automatic) {
    automatic = automatic !== false;
    if (checking) {
      snapshotRecheck = true;
      snapshotRecheckAutomatic = snapshotRecheckAutomatic && automatic;
      return Promise.resolve();
    }
    checking = true;
    return fetch("pane.json", {cache:"no-store"}).then(function (response) {
      if (!response.ok) { throw responseFailure(response); }
      return response.json().catch(function () { throw liveFailure("unreadable"); });
    }, networkFailure).then(function (model) {
      if (!model || typeof model.generated_at !== "string") { throw liveFailure("unreadable"); }
      if (typeof model.generation === "number" && typeof snapshot.generation === "number" && model.generation < snapshot.generation) { return; }
      var publicationError = (model.sources || []).find(function (source) { return source.name === "board-state" && source.status === "degraded"; });
      var collectorError = (model.sources || []).find(function (source) { return source.name === "board-collector" && source.status === "degraded"; });
      var nextCollectorReason = collectorError ? collectorError.detail : "";
      var collectorChanged = nextCollectorReason !== appliedCollectorReason;
      collectorFailReason = nextCollectorReason;
      var overlayChanged = ownerOverlayCleared || (model.overlay_revision || null) !== (snapshot.overlay_revision || null);
      if (overlayChanged) { clearOwnerOverlay(); }
      if (typeof model.stale !== "boolean" || !Number.isFinite(model.published_age_seconds)) { throw liveFailure("unreadable"); }
      var previousPublication = snapshot.published_at || snapshot.generated_at;
      var holdChanged = typeof model.answer_hold_ms === "number" && model.answer_hold_ms !== Number(document.body.dataset.answerHoldMs);
      var newer = collectorChanged || overlayChanged || holdChanged || model.generation !== snapshot.generation || (model.published_at || model.generated_at) !== previousPublication || (model.confirmed_at || null) !== (snapshot.confirmed_at || null);
      if (newer && snapshotUpdateBlocked(automatic)) {
        deferSnapshot(model);
        if (publicationError) { stateError(true, "publication", publicationError.detail); }
        return;
      }
      if (publicationError) {
        if (!overlayChanged) { deferredSnapshot = null; setSnapshotUpdateWaiting(false); }
        if (overlayChanged) {
          return updateSnapshot(model, automatic).then(function () { stateError(true, "publication", publicationError.detail); });
        }
        stateError(true, "publication", publicationError.detail); return;
      }
      if (newer) { return updateSnapshot(model, automatic); }
      stateError(false); stateText("");
    }).catch(function (error) {
      stateError(true, error && error.liveKind);
    }).finally(function () {
      checking = false;
      var recheck = snapshotRecheck;
      var recheckAutomatic = snapshotRecheckAutomatic;
      snapshotRecheck = false; snapshotRecheckAutomatic = true;
      if (recheck && deferredSnapshot && !snapshotUpdateBlocked(recheckAutomatic)) { check(recheckAutomatic); }
    });
  }
  document.addEventListener("click", function (event) {
    if (!event.target.closest("[data-retry]")) { return; }
    stateError(false);
    stateText("");
    return check(false);
  });
  ["pointerdown", "pointermove", "pointerup", "pointercancel", "wheel", "keydown", "keyup", "input", "change", "selectionchange", "toggle", "close"].forEach(function (name) {
    document.addEventListener(name, function (event) { noteSnapshotInteraction(event); scheduleSnapshotResume(); }, true);
  });
  document.addEventListener("focusout", scheduleSnapshotResume, true);
  document.addEventListener("visibilitychange", function () { if (!document.hidden) { resumeSnapshotUpdate(); } });
  window.setInterval(function () { return check(true); }, 15000);
  window.addEventListener("amq-hold-end", function () { return check(true); });
})();
