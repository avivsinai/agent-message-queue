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
  var serverViews = {};
  views.forEach(function (view) { serverViews[view.dataset.view] = view.cloneNode(true); });
  var links = Array.prototype.slice.call(document.querySelectorAll("[data-view-link]"));
  var app = document.getElementById("app");
  var menuButton = document.getElementById("menu-btn");
  var desktop = window.matchMedia("(min-width: 861px)");
  var snapshot = {};
  try { snapshot = JSON.parse(document.getElementById("model").textContent); } catch (e) { /* the server still renders every record */ }
  var storageKey = "amq-board-ui:" + (snapshot.dir || "");
  var saved = {};
  try { saved = JSON.parse(window.sessionStorage.getItem(storageKey) || "{}"); } catch (e) { /* storage is optional */ }
  var current;
  var showNewTeamFolders = function () {};
  var keyboardNav = false;
  document.addEventListener("keydown", function (event) {
    if ((event.key === "Enter" || event.key === " ") && event.target && event.target.closest && event.target.closest("a")) {
      keyboardNav = true;
    }
  }, true);
  document.addEventListener("pointerdown", function () { keyboardNav = false; }, true);

  function say(text) { if (announce) { announce.textContent = text; } }
  function dispatchKey(form) {
    return [form.dataset.dispatchForm, form.dataset.item, form.dataset.session || "", form.dataset.expect || ""].join("\u0000");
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
    var focusDispatch = "";
    if (focusedSummary && focusedSummary.parentElement.matches(".item-details")) {
      focus = focusedSummary.parentElement.id;
      if (!focus && focusedView) {
        focusDetails = Array.prototype.slice.call(focusedView.querySelectorAll(".item-details")).indexOf(focusedSummary.parentElement);
        var focusForm = focusedSummary.parentElement.querySelector("[data-dispatch-form]");
        if (focusForm) { focusDispatch = dispatchKey(focusForm); }
      }
    }
    var open = [];
    var openDispatch = [];
    Array.prototype.slice.call(document.querySelectorAll(".item-details[open]")).forEach(function (node) {
      if (node.id) { open.push(node.id); return; }
      var form = node.querySelector("[data-dispatch-form]");
      if (form) { openDispatch.push(dispatchKey(form)); }
    });
    var focusView = focused && focused.matches(".view-search") ? focused.closest(".view").dataset.view : "";
    var scroll = {x:window.scrollX || window.pageXOffset || 0, y:window.scrollY || window.pageYOffset || 0};
    saved = {view:current, queries:queries, open:open, openDispatch:openDispatch, older:olderToggle ? olderToggle.checked : false, focus:focus, focusDetails:focusDetails, focusDispatch:focusDispatch, focusView:focusView, scroll:scroll};
    try { window.sessionStorage.setItem(storageKey, JSON.stringify(saved)); } catch (e) { /* navigation and copy work without storage */ }
  }
  var olderToggle = document.getElementById("include-older");
  var olderGroup = document.querySelector(".request-older-group");
  function filter(view) {
    var input = view.querySelector(".view-search");
    if (!input) { return; }
    var query = input.value.trim().toLowerCase();
    var rows = Array.prototype.slice.call(view.querySelectorAll(".strip, .flow-card, .station"));
    var matched = 0;
    rows.forEach(function (row) {
      var text = [".title", ".c-ref", ".c-owner"].map(function (selector) {
        var node = row.querySelector(selector); return node ? node.textContent : "";
      }).join(" ").toLowerCase();
      var match = !query || text.indexOf(query) !== -1;
      matched += match ? 1 : 0;
      row.hidden = !match;
    });
    Array.prototype.slice.call(view.querySelectorAll(".request-group")).forEach(function (group) {
      if (group === olderGroup && !query) { group.hidden = !(olderToggle && olderToggle.checked); return; }
      group.hidden = !!query && !group.querySelector(".strip:not([hidden])");
    });
    // A disclosure holds the addressee's next rows in the page, so search
    // reads them like any other row and opens the disclosure that holds a
    // match; with no query each disclosure keeps the state the reader left.
    Array.prototype.slice.call(view.querySelectorAll(".request-more")).forEach(function (disclosure) {
      if (query) { disclosure.open = !!disclosure.querySelector(".strip:not([hidden])"); }
    });
    var note = view.querySelector(".filter-result");
    if (note) { note.hidden = !query || matched !== 0; }
    var list = view.querySelector(".work-list");
    if (list) { list.hidden = !!query && matched === 0; }
  }
  var inboxFilter = "all";
  function applyInboxFilter(view, kind) {
    if (!view) { return; }
    var buttons = Array.prototype.slice.call(view.querySelectorAll("[data-inbox-filter]"));
    var valid = buttons.some(function (button) { return button.dataset.inboxFilter === kind; });
    inboxFilter = valid ? kind : "all";
    var bar = view.querySelector("[data-inbox-filters]");
    if (bar) { bar.hidden = false; }
    buttons.forEach(function (button) { button.setAttribute("aria-pressed", String(button.dataset.inboxFilter === inboxFilter)); });
    var shown = 0;
    var current = view.querySelector("[data-inbox-current]") || view;
    Array.prototype.forEach.call(current.querySelectorAll("[data-inbox-kind]"), function (row) {
      var visible = inboxFilter === "all" ? row.dataset.inboxBeyondLimit !== "true" : row.dataset.inboxKind === inboxFilter;
      row.hidden = !visible;
      if (visible) { shown++; }
    });
    var empty = view.querySelector("[data-inbox-filter-empty]");
    if (empty) { empty.hidden = shown !== 0; }
    var more = view.querySelector("[data-inbox-more]");
    if (more) { more.hidden = inboxFilter !== "all"; }
  }
  function syncInboxTabs(view) {
    if (!view || view.dataset.view !== "inbox") { return; }
    var requested = "";
    try { requested = decodeURIComponent(window.location.hash); } catch (e) { /* Waiting is the safe route. */ }
    var selected = {"#inbox/mail":"mail", "#inbox/answered":"answered", "#inbox/between":"between"}[requested] || "waiting";
    Array.prototype.forEach.call(view.querySelectorAll("[data-inbox-panel]"), function (panel) { panel.hidden = panel.dataset.inboxPanel !== selected; });
    Array.prototype.forEach.call(view.querySelectorAll("[data-inbox-tab]"), function (tab) {
      if (tab.dataset.inboxTab === selected) { tab.setAttribute("aria-current", "page"); }
      else { tab.removeAttribute("aria-current"); }
    });
    applyInboxFilter(view, inboxFilter);
  }
  function syncWorkTabs(view) {
    if (!view || view.dataset.view !== "work") { return; }
    var requested = "";
    try { requested = decodeURIComponent(window.location.hash); } catch (e) { /* Board is the safe route. */ }
    var selected = {"#work/done":"done", "#work/retro":"retro"}[requested] || "board";
    Array.prototype.forEach.call(view.querySelectorAll("[data-work-panel]"), function (panel) { panel.hidden = panel.dataset.workPanel !== selected; });
    Array.prototype.forEach.call(view.querySelectorAll("[data-work-tab]"), function (tab) {
      if (tab.dataset.workTab === selected) { tab.setAttribute("aria-current", "page"); }
      else { tab.removeAttribute("aria-current"); }
    });
  }
  var permissionFilter = "all";
  function applyPermissionFilter(view, kind) {
    if (!view || view.dataset.view !== "rules") { return; }
    var bar = view.querySelector("[data-permission-filters]");
    if (!bar) { return; }
    var buttons = Array.prototype.slice.call(bar.querySelectorAll("[data-permission-filter]"));
    var valid = buttons.some(function (button) { return button.dataset.permissionFilter === kind; });
    permissionFilter = valid ? kind : "all";
    bar.hidden = false;
    buttons.forEach(function (button) { button.setAttribute("aria-pressed", String(button.dataset.permissionFilter === permissionFilter)); });
    var rows = Array.prototype.slice.call(view.querySelectorAll("[data-permission-kind]"));
    var shown = 0;
    rows.forEach(function (row) {
      var visible = permissionFilter === "all" || row.dataset.permissionKind === permissionFilter;
      row.hidden = !visible;
      if (visible) { shown++; }
    });
    var empty = view.querySelector("[data-permission-empty]");
    if (empty) { empty.hidden = rows.length === 0 || shown !== 0; }
  }
  async function runRetro(button) {
    var view = button.closest(".view"), result = view.querySelector("[data-retro-result]");
    button.disabled = true; button.textContent = "Running…";
    if (result) { result.textContent = ""; }
    try {
      var response = await fetch("retro/run", {method:"POST", headers:{"Content-Type":"application/json", "X-AMQ-Write-Token":view.dataset.writeToken}, body:"{}"});
      var body = await response.json();
      if (result) { result.textContent = body.reason || (response.ok ? "Retro run complete." : "Retro run failed."); }
    } catch (error) {
      if (result) { result.textContent = "Retro run could not be reached."; }
    } finally {
      button.disabled = false; button.textContent = "Run now";
      check(false);
    }
  }
  document.addEventListener("click", function (event) {
    var retro = event.target.closest && event.target.closest("[data-retro-run]");
    if (retro) { event.preventDefault(); runRetro(retro); return; }
    var permission = event.target.closest && event.target.closest("[data-permission-filter]");
    if (permission) { event.preventDefault(); applyPermissionFilter(permission.closest(".view"), permission.dataset.permissionFilter); return; }
    var button = event.target.closest && event.target.closest("[data-inbox-filter]");
    if (!button) { return; }
    var view = button.closest(".view-inbox");
    if (view) { event.preventDefault(); applyInboxFilter(view, button.dataset.inboxFilter); }
  });

  // A fragment names a view (#inbox) or a record inside one, such as
  // an Inbox item the Needs-you attention line links to; a record opens its view.
  function hashTarget() {
    var id = "";
    try { id = decodeURIComponent(window.location.hash.slice(1)); } catch (e) { return null; }
    var node = id ? document.getElementById(id) : null;
    return node && !node.matches(".view") && node.closest(".view") ? node : null;
  }
  function selectView(focus, preserveScroll) {
    var requested = "";
    try { requested = decodeURIComponent(window.location.hash.slice(1)); } catch (e) { /* use the default view */ }
    var target = hashTarget();
    var teamRequested = false;
    try { teamRequested = decodeURIComponent(window.location.hash).indexOf("#team/") === 0; } catch (e) {}
    var chosen = target ? target.closest(".view") : views.find(function (view) { return view.dataset.view === requested || (teamRequested && view.dataset.view === "teams"); });
    if (!chosen) { chosen = views.find(function (view) { return view.dataset.view === saved.view; }); }
    if (!chosen) { chosen = views.find(function (view) { return view.dataset.view === document.body.dataset.defaultView; }) || views[0]; }
    if (!chosen) { return; }
    current = chosen.dataset.view;
    root.setAttribute("data-view", current);
    var content = document.getElementById("content");
    if (content) { content.classList.toggle("is-wide", current === "teams" || current === "work"); }
    views.forEach(function (view) { view.hidden = view !== chosen; });
    if (current === "inbox") { syncInboxTabs(chosen); }
    if (current === "work") { syncWorkTabs(chosen); }
    if (current === "rules") { applyPermissionFilter(chosen, permissionFilter); }
    if (current === "new-team") { showNewTeamFolders(); }
    if (current === "teams" && typeof window.amqRestoreTeamChat === "function") { window.amqRestoreTeamChat(chosen); }
    links.forEach(function (link) {
      if (link.closest(".team-index")) { return; }
      if (link.dataset.viewLink === current) { link.setAttribute("aria-current", "page"); }
      else { link.removeAttribute("aria-current"); }
    });
    filter(chosen);
    var detail = document.activeElement && document.activeElement.closest ? document.activeElement.closest("[data-team-detail]") : null;
    var keepTeamPanelFocus = current === "teams" && detail && !detail.hidden;
    if (keepTeamPanelFocus) { preserveScroll = true; target = null; }
    // The page decides its own scroll for every entry: a view address opens
    // at the top, a record fragment scrolls to its record. The browser
    // scrolls to a fragment's element before hashchange fires, and a young
    // document keeps retrying that jump, so the scroll is set here after
    // the view is shown and again on the next turn for the retries.
    if (!preserveScroll) { window.scrollTo(0, 0); }
    if (target && !preserveScroll) {
      keyboardNav = false;
      // A selected Team article starts below its shared title. Scroll the
      // view so a Teams link never cuts off that title.
      if (target.matches(".team-session")) { target = target.closest(".view"); }
      if (target.matches(".card-sheet")) { target.open = true; }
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
      var heading = chosen.querySelector("h1");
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
      if (!previous && saved.focusDispatch) {
        var focusForm = null;
        document.querySelectorAll("[data-dispatch-form]").forEach(function (form) {
          if (dispatchKey(form) === saved.focusDispatch) { focusForm = form; }
        });
        if (focusForm) { previous = focusForm.closest(".item-details"); }
      }
      if (!previous && !saved.focusDispatch && saved.focusDetails >= 0) {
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
    olderToggle = document.getElementById("include-older");
    olderGroup = document.querySelector(".request-older-group");
    views.forEach(function (view) {
      var input = view.querySelector(".view-search");
      if (input) { input.value = saved.queries && saved.queries[view.dataset.view] || ""; }
    });
    (saved.open || []).forEach(function (id) { var detail = document.getElementById(id); if (detail && detail.matches("details")) { detail.open = true; } });
    document.querySelectorAll("[data-dispatch-form]").forEach(function (form) {
      var detail = form.closest(".item-details");
      if (detail && (saved.openDispatch || []).indexOf(dispatchKey(form)) >= 0) { detail.open = true; }
    });
    if (olderToggle && olderGroup && saved.older === true && !olderToggle.checked) { olderToggle.checked = true; olderGroup.hidden = false; }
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
    var id = (link.getAttribute("href") || link.dataset.viewHref).slice(1);
    if (window.location.hash !== "#" + id) { history.pushState(null, "", "#" + id); }
    if (event.detail === 0) { keyboardNav = true; }
    closeMenu(false);
    selectView(true);
  });
  window.addEventListener("popstate", function () { selectView(true); });
  window.addEventListener("hashchange", function () { selectView(true); });
  // The browser scrolls to the fragment after load, so the view opens from
  // the top once that scroll has happened.
  window.addEventListener("load", function () { window.setTimeout(function () { if (window.location.hash === "#" + current) { window.scrollTo(0, 0); document.body.setAttribute("tabindex", "-1"); document.body.focus({preventScroll: true}); document.body.removeAttribute("tabindex"); } }, 0); });
  document.addEventListener("toggle", function (event) { if (event.target.matches(".item-details")) { save(); } }, true);

  // Include older than 14 days folds the old Older-requests view into
  // Requests: one checkbox shows or hides its group.
  document.addEventListener("change", function (event) {
    if (!olderToggle || event.target !== olderToggle || !olderGroup) { return; }
    olderGroup.hidden = !olderToggle.checked;
    filter(olderGroup.closest(".view"));
    save();
  });
  function setMenu(open) {
    if (!app || !menuButton) { return; }
    app.classList.toggle("nav-open", open);
    menuButton.setAttribute("aria-expanded", String(open));
    if (open) {
      var first = document.querySelector("#sidebar .btn-new");
      if (first) { first.focus(); }
    }
  }
  function closeMenu(focus) {
    if (!app || !app.classList.contains("nav-open")) { return false; }
    setMenu(false);
    if (focus && menuButton) { menuButton.focus({preventScroll:true}); }
    return true;
  }
  document.addEventListener("click", function (event) {
    if (event.target.closest("[data-menu-toggle]")) { setMenu(!app.classList.contains("nav-open")); }
    if (event.target.closest("[data-menu-close]")) { closeMenu(true); }
  });
  desktop.addEventListener("change", function () { if (desktop.matches) { closeMenu(false); } });

  function sheets() { return Array.prototype.slice.call(document.querySelectorAll(".card-sheet[open]")); }
  function closeSheet(sheet, focus) {
    sheet.open = false;
    if (focus) { sheet.querySelector("summary").focus({preventScroll:true}); }
  }
  document.addEventListener("toggle", function (event) {
    var sheet = event.target;
    if (!sheet.matches || !sheet.matches(".card-sheet") || !sheet.open) { return; }
    sheets().forEach(function (other) { if (other !== sheet) { closeSheet(other, false); } });
    var close = sheet.querySelector(".sheet-close");
    if (close) { close.focus({preventScroll:true}); }
  }, true);
  document.addEventListener("keydown", function (event) {
    if (event.key !== "Escape") { return; }
    if (closeMenu(document.activeElement && document.activeElement.closest && document.activeElement.closest("#sidebar"))) { return; }
    sheets().forEach(function (sheet) { closeSheet(sheet, true); });
  });
  document.addEventListener("click", function (event) {
    var close = event.target.closest(".sheet-close");
    if (close) { closeSheet(close.closest(".card-sheet"), true); }
    if (!event.target.closest(".card-sheet")) {
      sheets().forEach(function (sheet) { closeSheet(sheet, false); });
    }
  });

  function manualCopy(button, command) {
    var row = button.closest(".strip");
    var details = row && row.querySelector(".item-details");
    if (details) { details.open = true; }
    var scope = row || button.closest(".cmd") || button.closest(".sheet");
    var field = scope && Array.prototype.slice.call(scope.querySelectorAll("textarea")).find(function (node) { return node.value === command; });
    button.classList.add("is-failed");
    if (field) { field.focus(); field.select(); say("Copy unavailable. The command is selected for manual copying."); }
    else { say("Copy unavailable. Open Details and select the command manually."); }
  }
  document.addEventListener("click", function (event) {
    var button = event.target.closest("button.copy");
    if (!button) { return; }
    var command = button.getAttribute("data-command");
    if (command === null) { return; }
    var label = button.textContent;
    if (!navigator.clipboard || !window.isSecureContext) { manualCopy(button, command); return; }
    navigator.clipboard.writeText(command).then(function () {
      button.classList.remove("is-failed"); button.textContent = "Copied";
      say("Command copied. Paste it in your terminal.");
      window.setTimeout(function () { button.textContent = label; }, 1500);
    }, function () { manualCopy(button, command); });
  });

  var attachableTasks = new Map();
  function addTask(task) { if (task && task.id) { attachableTasks.set(task.id, task); } }
  (snapshot.catalogue || []).forEach(addTask);
  (snapshot.columns || []).forEach(function (column) { (column.cards || []).forEach(function (card) { if (!attachableTasks.has(card.id)) { addTask(card); } }); });
  (snapshot.historical || []).forEach(function (card) { if (!attachableTasks.has(card.id)) { addTask(card); } });
  var taskLabels = new Map();
  document.querySelectorAll("#board-tasks option").forEach(function (option) {
    if (attachableTasks.has(option.dataset.taskId)) { taskLabels.set(option.value, option.dataset.taskId); }
  });
  function quoteArg(value) { return "'" + value.replace(/'/g, "'\\''") + "'"; }
  document.addEventListener("input", function (event) {
    if (!event.target.matches(".attach-task")) { return; }
    var control = event.target.closest(".attach-control");
    var button = control.querySelector("button.copy"), field = control.querySelector("textarea");
    var value = event.target.value, taskID = taskLabels.get(value) || value.trim(), key = control.dataset.message;
    taskID = (snapshot.redirects || {})[taskID] || taskID;
    var task = attachableTasks.get(taskID), selection = control.querySelector(".attach-selection");
    if (!task || /[\u0000-\u001f\u007f]/.test(taskID + key)) {
      button.disabled = true; button.removeAttribute("data-command"); field.value = "";
      selection.textContent = "Select a task from the list, or paste a task ID.";
      return;
    }
    var note = "Attach evidence to " + task.title + ".";
    if (task.cancelled) { note += " This task is cancelled; attaching evidence will not reopen it."; }
    else if (task.historical || task.recorded_state === "done") { note += " Its historical state will stay the same."; }
    selection.textContent = note;
    var command = "amq-board attach --task " + quoteArg(taskID) + " --message " + quoteArg(key);
    field.value = command; button.setAttribute("data-command", command); button.disabled = false;
  });

  var timeNode = document.getElementById("live-time");
  var publishedAt = timeNode ? Date.parse(timeNode.dateTime) : NaN;
  var confirmedAt = timeNode && timeNode.dataset.confirmed ? Date.parse(timeNode.dataset.confirmed) : publishedAt;
  var staleNode = document.querySelector(".snapshot-stale");
  var freshnessNode = document.getElementById("freshness-window");
  // No bound from the server means no client timer: the page must not guess one.
  var freshnessWindow = freshnessNode ? Number(freshnessNode.textContent) : Infinity;
  function ageText(milliseconds) {
    var seconds = Math.floor(milliseconds / 1000);
    if (seconds < 60) { return seconds + "s"; }
    var minutes = Math.floor(seconds / 60);
    if (minutes < 60) { return minutes + "m"; }
    var hours = Math.floor(minutes / 60);
    if (hours < 48) { return hours + "h"; }
    return Math.floor(hours / 24) + "d";
  }
  function tick() {
    if (!timeNode || isNaN(publishedAt)) { return; }
    var publishedSeconds = Math.max(0, Date.now() - publishedAt) / 1000;
    var seconds = Math.max(0, Date.now() - confirmedAt) / 1000;
    var old = seconds > freshnessWindow;
    document.documentElement.classList.toggle("is-stale-snapshot", old);
    if (staleNode) {
      staleNode.hidden = !old;
      staleNode.textContent = old ? "STALE: published " + ageText(publishedSeconds * 1000) + " ago (" + timeNode.dateTime + "). Every number below is from then. Run amq-board sync." : "";
    }
    syncLiveStatus();
  }
  tick(); window.setInterval(tick, 30000);
  function initializeNewTeam() {
    var page = document.getElementById("new-team");
    if (!page) { return; }
    var config = snapshot.newteam;
    if (!config || !config.available) { return; }
    var namePattern = new RegExp(config.name_pattern);
    var nameField = document.getElementById("newteam-name");
    var missionField = document.getElementById("newteam-mission");
    var missionCount = page.querySelector("[data-new-team-mission-count]");
    var leadHarness = document.getElementById("newteam-lead-harness");
    var leadModel = document.getElementById("newteam-lead-model");
    var launcherField = document.getElementById("newteam-launcher");
    var repoField = document.getElementById("newteam-repo");
    var rows = page.querySelector("[data-new-team-coders]");
    var add = page.querySelector(".newteam-add");
    // A removed coder leaves no field behind, so the number of coders is a field of its own.
    var coderCount = document.createElement("input");
    coderCount.type = "text"; coderCount.autocomplete = "off"; coderCount.hidden = true; coderCount.setAttribute("aria-hidden", "true");
    rows.after(coderCount);
    var start = page.querySelector("[data-new-team-start]");
    var result = page.querySelector(".newteam-result");
    var key = storageKey + ":newteam:v2";
    var pending = false;
    var pendingChoice = null;
    var prepared = null;

    function repository(name) {
      return (config.repositories || []).find(function (repo) { return repo.name === name; });
    }
    var folderRecent = [], folderRequest = 0, folderCompletion;
    var folderState = {path:"~", parent:"", folders:[], selection:"", truncated:false};
    function folderError(text) {
      var node = page.querySelector("[data-folder-error]");
      node.textContent = text; node.hidden = !text;
    }
    function folderLabel(path) {
      if (path === "~") { return "Home"; }
      var parts = path.split("/"); return parts[parts.length - 1] || path;
    }
    function folderShellPart(value) {
      if (/^[A-Za-z0-9_@%+=:,./-]+$/.test(value)) { return value; }
      return "'" + value.replace(/'/g, "'\\''") + "'";
    }
    function folderShellPath(path) {
      if (path === "~") { return "~"; }
      if (path.indexOf("~/") === 0) { return "~/" + folderShellPart(path.slice(2)); }
      return folderShellPart(path);
    }
    function showFolderGuidance(alias, path) {
      var guidance = page.querySelector("[data-folder-guidance]");
      guidance.hidden = !!alias;
      var example = (config.repositories || []).find(function (repo) {
        var entry = catalog(repo, repo.harness);
        return entry && entry.models.length;
      });
      var models = example ? catalog(example, example.harness).models : [];
      var modelFlags = models.length ? " --model " + folderShellPart(models[0].alias + "=" + models[0].id) + " --default-coder " + folderShellPart(models[0].alias) : "";
      page.querySelector("[data-folder-root-command]").value = alias ? "" : "amq-board team roots add " + folderShellPath(path) + " --name my-repo --harness " + folderShellPart(example ? example.harness : "claude") + " --launcher tmux" + modelFlags;
    }
    function catalog(repo, harness) {
      return repo && (repo.harnesses || []).find(function (entry) { return entry.harness === harness; });
    }
    function fillModels(select, repo, harness, selected) {
      select.replaceChildren();
      var entry = catalog(repo, harness), models = entry && entry.models || [];
      var found = models.some(function (model) { return model.id === selected; });
      var prompt = document.createElement("option");
      prompt.value = ""; prompt.textContent = "Choose a model"; prompt.selected = !found;
      select.appendChild(prompt);
      models.forEach(function (model) {
        var option = document.createElement("option");
        option.value = model.id; option.textContent = model.alias + " · " + model.id;
        option.selected = model.id === selected;
        select.appendChild(option);
      });
    }
    function fillHarnesses(select, repo, selected) {
      select.replaceChildren();
      (repo.harnesses || []).forEach(function (entry) {
        var option = document.createElement("option");
        option.value = entry.harness; option.textContent = entry.harness; option.selected = entry.harness === selected;
        select.appendChild(option);
      });
    }
    function fillLaunchers(repo, selected) {
      launcherField.replaceChildren();
      (repo.launchers || []).forEach(function (launcher) {
        var option = document.createElement("option");
        option.value = launcher; option.textContent = launcher; option.selected = launcher === selected;
        launcherField.appendChild(option);
      });
      launcherField.value = (repo.launchers || []).includes(selected) ? selected : (repo.launchers || [])[0] || "";
    }
    function renderLead() {
      var repo = repository(repoField.value);
      if (!repo) { return; }
      fillHarnesses(leadHarness, repo, repo.harness);
      fillModels(leadModel, repo, leadHarness.value, repo.lead_model);
    }
    function renderRepository(repo) {
      if (!repo) { return; }
      repoField.value = repo.name;
      renderRows(repo, repo.default_coders || []);
      renderLead();
      fillLaunchers(repo, (repo.launchers || [])[0] || "");
    }
    function checkFolder() {
      page.querySelectorAll("[data-new-team-repository]").forEach(function (radio) { radio.checked = radio.value === repoField.value; });
    }
    function filterFolders() {
      var query = page.querySelector("[data-folder-search]").value.trim().toLowerCase(), shown = 0;
      page.querySelectorAll("[data-folder-option]").forEach(function (row) {
        row.hidden = !!query && row.textContent.toLowerCase().indexOf(query) < 0;
        if (!row.hidden) { shown++; }
      });
      page.querySelector("[data-folder-none]").hidden = shown !== 0;
    }
    function renderRecent(entries) {
      folderRecent = entries;
      var list = page.querySelector("[data-folder-recent]");
      list.replaceChildren();
      entries.forEach(function (entry) {
        var alias = repository(entry.name) ? entry.name : "";
        var label = document.createElement("label"); label.className = "folder-opt"; label.dataset.folderOption = "";
        var radio = document.createElement("input");
        radio.type = "radio"; radio.autocomplete = "off"; radio.name = "newteam-folder"; radio.value = alias || entry.path || "";
        radio.disabled = pending || !!pendingChoice || (!alias && !entry.path);
        if (alias) { radio.dataset.newTeamRepository = alias; } else if (entry.path) { radio.dataset.folderCustom = entry.path; }
        radio.defaultChecked = !!alias && alias === config.repositories[0].name;
        radio.checked = !!alias && alias === repoField.value;
        var name = document.createElement("span"); name.className = "folder-name"; name.textContent = entry.name || folderLabel(entry.path || "");
        label.appendChild(radio); label.appendChild(name);
        if (entry.git === true) { var git = document.createElement("span"); git.className = "git"; git.textContent = "Git"; label.appendChild(git); }
        if (entry.path || entry.why) {
          var path = document.createElement("span"); path.className = "folder-path"; path.textContent = entry.path || "";
          if (entry.why) { var why = document.createElement("span"); why.className = "folder-why"; why.textContent = (entry.path ? " · " : "") + entry.why; path.appendChild(why); }
          label.appendChild(path);
        }
        list.appendChild(label);
      });
      filterFolders();
    }
    function renderFolderBrowser(preserveInput) {
      var crumbs = page.querySelector("[data-folder-crumbs]"); crumbs.replaceChildren();
      var parts = folderState.path === "~" ? [] : folderState.path.slice(2).split("/");
      parts.unshift("");
      parts.forEach(function (part, index) {
        var item = document.createElement("li"), label = index === 0 ? "Home" : part;
        var current = index === parts.length - 1;
        if (current) { var text = document.createElement("span"); text.setAttribute("aria-current", "location"); text.textContent = label; item.appendChild(text); }
        else {
          var button = document.createElement("button"); button.type = "button"; button.className = "linkish"; button.textContent = label;
          button.dataset.folderPath = index === 0 ? "~" : "~/" + parts.slice(1, index + 1).join("/");
          item.appendChild(button);
        }
        crumbs.appendChild(item);
      });
      var list = page.querySelector("[data-folder-list]"); list.replaceChildren();
      folderState.folders.forEach(function (entry) {
        var item = document.createElement("li"), label = document.createElement("label"); label.className = "frow";
        var radio = document.createElement("input"); radio.type = "radio"; radio.autocomplete = "off"; radio.name = "newteam-browse-folder"; radio.value = entry.path;
        radio.dataset.folderBrowseSelect = entry.path; radio.checked = entry.path === folderState.selection; radio.disabled = pending || !!pendingChoice;
        var icon = document.createElement("span"); icon.className = "ficon"; icon.setAttribute("aria-hidden", "true");
        var name = document.createElement("span"); name.className = "fname"; name.textContent = entry.name;
        label.appendChild(radio); label.appendChild(icon); label.appendChild(name);
        if (entry.git === true) { var git = document.createElement("span"); git.className = "git"; git.textContent = "Git"; label.appendChild(git); }
        item.appendChild(label); list.appendChild(item);
      });
      if (!folderState.folders.length) { var empty = document.createElement("li"); empty.className = "picker-none"; empty.textContent = "No folders inside this one."; list.appendChild(empty); }
      page.querySelector("[data-folder-up]").disabled = !folderState.parent;
      page.querySelector("[data-folder-open]").disabled = !folderState.selection;
      page.querySelector("[data-folder-use]").textContent = "Use " + folderLabel(folderState.selection || folderState.path);
      page.querySelector("[data-folder-truncated]").hidden = !folderState.truncated;
      var pathInput = page.querySelector("[data-folder-path-input]");
      if (page.querySelector("[data-folder-browser]").hidden) { pathInput.defaultValue = folderState.path; }
      if (!preserveInput) { pathInput.value = folderState.path; }
    }
    async function loadFolders(path, prefix, preserveInput) {
      var request = ++folderRequest;
      folderError("");
      try {
        var response = await fetch("folders?path=" + encodeURIComponent(path) + "&prefix=" + encodeURIComponent(prefix || ""), {headers:{"X-AMQ-Write-Token":page.dataset.writeToken}});
        var reply = await response.json().catch(function () { return null; });
        if (request !== folderRequest) { return; }
        if (!response.ok || !reply || typeof reply.path !== "string" || !Array.isArray(reply.folders)) { throw new Error("folder read failed"); }
        folderState.path = reply.path; folderState.parent = typeof reply.parent === "string" ? reply.parent : "";
        folderState.selection = ""; folderState.truncated = reply.truncated === true;
        folderState.folders = reply.folders.filter(function (entry) { return entry && typeof entry.name === "string" && typeof entry.path === "string"; });
        if (!prefix && Array.isArray(reply.repositories)) { renderRecent(reply.repositories.filter(function (entry) { return entry && typeof entry.name === "string"; })); }
        renderFolderBrowser(preserveInput);
      } catch (_) {
        if (request === folderRequest) { folderError("Folders could not be read. Check the path and try again."); }
      }
    }
    function closeFolderBrowser(focus) {
      ++folderRequest;
      page.querySelector("[data-folder-browser]").hidden = true;
      folderState.selection = ""; renderFolderBrowser(false);
      page.querySelector("[data-folder-browse]").setAttribute("aria-expanded", "false");
      if (focus) { page.querySelector("[data-folder-browse]").focus({preventScroll:true}); }
    }
    function chooseFolder(path) {
      var recent = folderRecent.find(function (entry) { return entry.path === path && repository(entry.name); });
      var alias = recent ? recent.name : "";
      repoField.value = alias;
      showFolderGuidance(alias, path);
      if (alias) { renderRepository(repository(alias)); }
      closeFolderBrowser(false); update(true);
      var selected = Array.prototype.slice.call(page.querySelectorAll("[data-new-team-repository]")).find(function (radio) { return radio.value === alias; });
      if (selected) { selected.checked = true; selected.focus({preventScroll:true}); }
      else { page.querySelector("[data-folder-browse]").focus({preventScroll:true}); }
    }
    function readStore() {
      try {
        var value = JSON.parse(window.sessionStorage.getItem(key) || "{}");
        // An older version also saved its untouched defaults; only the owner's text makes that form a draft.
        var older = value.working && (value.working.name || value.working.mission) ? value.working : null;
        return {working:value.draft || older, attempts:Array.isArray(value.attempts) ? value.attempts : []};
      } catch (e) { return {working:null, attempts:[]}; }
    }
    function writeStore(working, attempts) {
      try { window.sessionStorage.setItem(key, JSON.stringify({draft:working, attempts:attempts.slice(-8)})); } catch (e) { /* tab storage is optional */ }
    }
    function modelSelect(repo, selected, number, harness) {
      var select = document.createElement("select");
      select.className = "newteam-coder-select"; select.autocomplete = "off";
      select.setAttribute("aria-label", "Model of coder " + number);
      fillModels(select, repo, harness, selected);
      return select;
    }
    function numberRows() {
      Array.prototype.slice.call(rows.querySelectorAll(".newteam-coder")).forEach(function (row, index) {
        var number = index + 1;
        row.querySelector(".newteam-coder-name").textContent = "Coder " + number;
        row.querySelector(".newteam-seat-harness").setAttribute("aria-label", "Provider of coder " + number);
        row.querySelector(".newteam-coder-select").setAttribute("aria-label", "Model of coder " + number);
        row.querySelector(".newteam-remove").setAttribute("aria-label", "Remove coder " + number);
      });
    }
    function updateEmpty() {
      var empty = rows.querySelector(".newteam-none");
      var count = rows.querySelectorAll(".newteam-coder").length;
      if (empty) { empty.hidden = count !== 0; }
      if (!empty && count === 0) {
        empty = document.createElement("p");
        empty.className = "newteam-none";
        empty.textContent = "No coders: the team lead works alone.";
        rows.appendChild(empty);
      }
      add.disabled = pending || !!pendingChoice || count >= config.max_coders;
    }
    function appendRow(repo, model, focus, harness) {
      var current = rows.querySelectorAll(".newteam-coder");
      if (current.length >= config.max_coders) { return; }
      var number = current.length + 1;
      harness = harness || repo.harness;
      var row = document.createElement("div");
      row.className = "newteam-coder";
      var label = document.createElement("span");
      label.className = "newteam-coder-name"; label.textContent = "Coder " + number;
      var harnessSelect = document.createElement("select");
      harnessSelect.className = "newteam-seat-harness"; harnessSelect.autocomplete = "off"; harnessSelect.setAttribute("aria-label", "Provider of coder " + number);
      repo.harnesses.forEach(function (entry) {
        var option = document.createElement("option"); option.value = entry.harness; option.textContent = entry.harness; option.selected = entry.harness === harness;
        harnessSelect.appendChild(option);
      });
      var select = modelSelect(repo, model, number, harness);
      var remove = document.createElement("button");
      remove.type = "button"; remove.className = "btn small newteam-remove"; remove.textContent = "×";
      remove.setAttribute("aria-label", "Remove coder " + number);
      row.appendChild(label); row.appendChild(harnessSelect); row.appendChild(select); row.appendChild(remove);
      rows.appendChild(row);
      if (focus) { harnessSelect.focus({preventScroll:true}); }
    }
    function coderModel(repo, alias) {
      var entry = catalog(repo, repo.harness);
      var model = entry && entry.models.find(function (item) { return item.alias === alias; });
      return model ? model.id : repo.lead_model;
    }
    function renderRows(repo, aliases) {
      rows.replaceChildren();
      var empty = document.createElement("p");
      empty.className = "newteam-none"; empty.textContent = "No coders: the team lead works alone.";
      rows.appendChild(empty);
      aliases.slice(0, config.max_coders).forEach(function (alias) { appendRow(repo, coderModel(repo, alias), false, repo.harness); });
      updateEmpty();
    }
    function renderSavedSeats(repo, savedSeats) {
      if (!Array.isArray(savedSeats) || !savedSeats.length || savedSeats[0].type !== "lead" || !catalog(repo, savedSeats[0].harness)) { return false; }
      leadHarness.value = savedSeats[0].harness;
      fillModels(leadModel, repo, leadHarness.value, savedSeats[0].model);
      rows.replaceChildren();
      var empty = document.createElement("p");
      empty.className = "newteam-none"; empty.textContent = "No coders: the team lead works alone.";
      rows.appendChild(empty);
      savedSeats.slice(1, config.max_coders + 1).forEach(function (seat) {
        if (seat.type === "coder" && catalog(repo, seat.harness)) { appendRow(repo, seat.model, false, seat.harness); }
      });
      updateEmpty();
      return true;
    }
    function seats() {
      var result = [{type:"lead", harness:leadHarness.value, model:leadModel.value}];
      Array.prototype.slice.call(rows.querySelectorAll(".newteam-coder")).forEach(function (row) {
        result.push({type:"coder", harness:row.querySelector(".newteam-seat-harness").value, model:row.querySelector(".newteam-coder-select").value});
      });
      return result;
    }
    function draft() {
      return {name:nameField.value.trim(), repository:repoField.value, mission:missionField.value, launcher:launcherField.value, seats:seats()};
    }
    function configuredDraft(repo) {
      var coders = (repo.default_coders || []).slice(0, config.max_coders).map(function (alias) {
        return {type:"coder", harness:repo.harness, model:coderModel(repo, alias)};
      });
      return {name:"", repository:repo.name, mission:"", launcher:(repo.launchers || [])[0] || "",
        seats:[{type:"lead", harness:repo.harness, model:repo.lead_model}].concat(coders)};
    }
    function setSelectDefault(select, value) {
      var index = select.selectedIndex;
      Array.prototype.forEach.call(select.options, function (option) { option.defaultSelected = option.value === value; });
      select.selectedIndex = index;
    }
    // The DOM defaults are the configured team, never the current values, so a
    // user's choice stays a draft when it rebuilds other controls.
    function markDefaults() {
      setSelectDefault(repoField, config.repositories[0].name);
      var repo = repository(repoField.value);
      if (!repo) { return; }
      var configured = configuredDraft(repo), coders = rows.querySelectorAll(".newteam-coder");
      setSelectDefault(launcherField, configured.launcher);
      setSelectDefault(leadHarness, configured.seats[0].harness);
      setSelectDefault(leadModel, configured.seats[0].model);
      Array.prototype.forEach.call(coders, function (row, index) {
        var seat = configured.seats[index + 1] || {harness:"", model:""};
        setSelectDefault(row.querySelector(".newteam-seat-harness"), seat.harness);
        setSelectDefault(row.querySelector(".newteam-coder-select"), seat.model);
      });
      coderCount.defaultValue = String(configured.seats.length - 1); coderCount.value = String(coders.length);
    }
    function syncDraft(value) {
      markDefaults();
      // Only a draft is restored; an untouched form follows the configuration.
      var untouched = signature(value) === signature(configuredDraft(config.repositories[0]));
      writeStore(untouched ? null : value, readStore().attempts);
    }
    function signature(value) {
      return JSON.stringify({schema_version:2, name:value.name, repository:value.repository, mission:value.mission, seats:value.seats, launcher:value.launcher});
    }
    function issue(value, characters) {
      if (!namePattern.test(value.name)) { return "Name must use 1–" + config.name_max_bytes + " lowercase letters, digits, or internal hyphens."; }
      if (Object.prototype.hasOwnProperty.call(config.reserved_names, value.name)) { return config.reserved_names[value.name]; }
      if (!repository(value.repository)) { return "Choose a configured repository."; }
      if (!value.mission.trim()) { return "Mission is required."; }
      if (characters > config.mission_max_characters) { return "Mission exceeds " + config.mission_max_characters + " characters."; }
      if (value.seats.length - 1 > config.max_coders) { return "At most " + config.max_coders + " coders are allowed."; }
      var repo = repository(value.repository);
      if (!Array.isArray(repo.launchers) || repo.launchers.length === 0) { return repo.reason || "No managed launcher is configured for this repository."; }
      if (!repo.launchers.includes(value.launcher)) { return "Choose a configured launcher."; }
      if (value.seats.some(function (seat, index) {
        var wrongType = index === 0 ? seat.type !== "lead" : seat.type === "lead" || !config.seat_types.includes(seat.type);
        return wrongType || !catalog(repo, seat.harness) || !catalog(repo, seat.harness).models.some(function (model) { return model.id === seat.model; });
      })) { return "Choose a configured type, provider, and model for every seat."; }
      return "";
    }
    function attempt(value) {
      var sig = signature(value);
      return readStore().attempts.find(function (record) { return record.signature === sig && /^A-[0-9a-f]{8}-[0-9a-f]{12}$/.test(record.id); });
    }
    function saveAttempt(value, id, uncertain) {
      var store = readStore(), sig = signature(value);
      store.attempts = store.attempts.filter(function (record) { return record.signature !== sig; });
      store.attempts.push({signature:sig, id:id, uncertain:!!uncertain});
      writeStore(draft(), store.attempts);
    }
    function clearAttempt(value) {
      var store = readStore(), sig = signature(value);
      clearPrepared();
      writeStore(value, store.attempts.filter(function (record) { return record.signature !== sig; }));
    }
    function lockForm(locked) {
      page.querySelectorAll("input, select, textarea, button:not([data-new-team-choice-index])").forEach(function (node) { node.disabled = locked; });
    }
    function showResult(text, error) {
      result.textContent = text;
      result.classList.toggle("is-error", !!error);
      say(text);
    }
    function markUncertain(value, id, text) {
      pendingChoice = null; renderChoices();
      saveAttempt(value, id, true);
      showResult(text + " Inspect the saved action before retrying: " + id, true);
    }
    async function requestPreview(value) {
      var response = await fetch("actions", {method:"POST", headers:{"Content-Type":"application/json", "X-AMQ-Write-Token":page.dataset.writeToken},
        body:JSON.stringify({action:"team.create.preview", payload:signature(value)})});
      var reply = await response.json().catch(function () { return null; });
      return {ok:response.ok, status:response.status, reply:reply};
    }
    function startPayload(value) {
      if (!prepared || prepared.request !== signature(value)) { return null; }
      return JSON.stringify({version:1, action_id:prepared.action_id, previewed_at:prepared.previewed_at,
        confirmation_digest:prepared.confirmation_digest, request:prepared.request});
    }
    function renderChoices() {
      var panel = page.querySelector(".newteam-decisions");
      if (!panel) { return; }
      var list = page.querySelector("[data-new-team-choices]");
      var kinds = {trust_confirmation:"Launch trust", stale_conversation_decision:"Previous conversation", rebind_confirmation:"Existing launch", unsupported_capability_ack:"Unsupported capability"};
      var reasons = {provider_capability_missing:"The provider does not support this launch.", trust_confirmation_required:"Confirm this exact launch before it starts.", untrusted_config_digest:"Confirm the exact launch configuration before trusting it.", stale_conversation:"The previous conversation is stale. Start fresh once, or abort.", rebind_confirmation_required:"Confirm the existing launch before rebinding it.", foreign_binding:"The existing launch belongs to another queue or project. Choose an offered action."};
      function kind(choice) { return kinds[choice.kind] || "Launch decision"; }
      function reason(choice) { return reasons[choice.reason_code] || "This launch needs a choice this board does not know. Update AMQ, or abort."; }
      panel.hidden = !pendingChoice;
      list.replaceChildren();
      var notes = page.querySelector("[data-new-team-decision-note]");
      notes.replaceChildren();
      if (pendingChoice) {
        pendingChoice.choices.forEach(function (choice) {
          var item = document.createElement("li");
          item.textContent = kind(choice) + ": " + reason(choice);
          notes.appendChild(item);
          if ((choice.authority || []).length) {
            var header = document.createElement("li");
            header.textContent = "Authority:";
            notes.appendChild(header);
          }
          (choice.authority || []).forEach(function (line) {
            var authority = document.createElement("li");
            authority.textContent = "  " + line;
            notes.appendChild(authority);
          });
        });
      }
      if (!pendingChoice) { return; }
      var labels = {trust_exact_subject:"Trust this exact launch", deny:"Deny this launch", fresh_once:"Start fresh once", abort:"Abort launch", close_old:"Close the old layout", leave_old:"Keep the old layout", accept_degraded:"Continue with reduced capability"};
      var hiddenUnknown = false;
      pendingChoice.choices.forEach(function (choice, index) {
        choice.allowed_decisions.forEach(function (decision) {
          if (!labels[decision] || !kinds[choice.kind] && decision !== "abort") { hiddenUnknown = true; return; }
          var button = document.createElement("button");
          button.type = "button";
          button.dataset.newTeamChoiceIndex = index;
          button.dataset.newTeamDecision = decision;
          button.className = (decision === "abort" || decision === "deny") ? "btn small newteam-cancel-choice" : "btn small";
          button.textContent = kind(choice) + ": " + (labels[decision] || "A launch choice this board does not know. Update AMQ, or abort.");
          list.appendChild(button);
        });
      });
      if (hiddenUnknown) {
        var warning = document.createElement("li");
        warning.textContent = "A newer AMQ offered a choice this board does not know.";
        notes.appendChild(warning);
      }
    }
    function presentChoices(value, id, choices) {
      if (!choices.every(function (choice) {
        return choice && typeof choice.action_id === "string" && choice.action_id !== "" &&
          typeof choice.kind === "string" && choice.kind !== "" && typeof choice.reason_code === "string" && choice.reason_code !== "" &&
          Array.isArray(choice.allowed_decisions) && choice.allowed_decisions.length > 0 &&
          (choice.authority === undefined || Array.isArray(choice.authority) && choice.authority.every(function (line) { return typeof line === "string"; })) &&
          choice.allowed_decisions.every(function (decision) { return typeof decision === "string" && decision !== ""; });
      })) { return false; }
      pendingChoice = {value:value, id:id, choices:choices};
      renderChoices();
      showResult("Choose an offered launch decision to continue this prepared launch.", false);
      return true;
    }
    function startEnvelope(value) {
      var payload = startPayload(value);
      return payload ? {action:"team.create", action_id:prepared.action_id, payload:payload} : null;
    }
    async function requestStart(value, item, option) {
      var body = startEnvelope(value);
      if (!body) { return {ok:false, status:0, reply:null}; }
      if (item && option) { body.item = item; body.option = option; }
      var response = await fetch("actions", {method:"POST", headers:{"Content-Type":"application/json", "X-AMQ-Write-Token":page.dataset.writeToken}, body:JSON.stringify(body)});
      var reply = await response.json().catch(function () { return null; });
      return {ok:response.ok, status:response.status, reply:reply};
    }
    function clearPrepared() {
      prepared = null;
      var panel = page.querySelector("[data-new-team-preview]");
      if (panel) { panel.hidden = true; }
    }
    function previewText(target, text) {
      var node = page.querySelector(target);
      node.textContent = text || "";
      node.hidden = !text;
    }
    function showPrepared(value, reply) {
      if (!reply || !reply.payload || reply.action_id !== reply.payload.action_id || reply.payload.request !== signature(value) ||
        !/^A-[0-9a-f]{8}-[0-9a-f]{12}$/.test(reply.payload.action_id) || !/^[0-9a-f]{64}$/.test(reply.payload.confirmation_digest || "") ||
        !Array.isArray(reply.payload.seats)) { return false; }
      prepared = reply.payload;
      previewText("[data-new-team-preview-root]", [prepared.project_root, prepared.launcher, prepared.outcome].filter(Boolean).join(" · "));
      previewText("[data-new-team-preview-reason]", [prepared.replaces, prepared.reason].filter(Boolean).join(" "));
      var authority = page.querySelector("[data-new-team-authority]");
      authority.replaceChildren();
      var authorityLines = prepared.authority || [];
      authority.hidden = authorityLines.length === 0;
      if (authorityLines.length) {
        var header = document.createElement("p"); header.textContent = "Authority:"; authority.appendChild(header);
      }
      authorityLines.forEach(function (line) {
        var item = document.createElement("p"); item.textContent = "  " + line; authority.appendChild(item);
      });
      var list = page.querySelector("[data-new-team-preview-seats]");
      list.replaceChildren();
      prepared.seats.forEach(function (seat) {
        var card = document.createElement("article");
        card.className = "newteam-preview-seat";
        var heading = document.createElement("h3");
        heading.textContent = seat.type + " · " + seat.handle + " · " + seat.harness + " · " + seat.model;
        card.appendChild(heading);
        var command = document.createElement("code");
        command.textContent = (seat.argv || []).join(" ");
        card.appendChild(command);
        var facts = [seat.executable_identity && "Executable identity: " + seat.executable_identity,
          seat.cwd && "Working directory: " + seat.cwd, seat.worktree && "Worktree: " + seat.worktree,
          seat.wrapper && "Wrapper: " + seat.wrapper, seat.wrapper_identity && "Wrapper identity: " + seat.wrapper_identity,
          seat.approval_reviewer && "Approvals reviewer: " + seat.approval_reviewer,
          seat.terminal_only_reason && "Terminal only: " + seat.terminal_only_reason,
          seat.env_overlay_keys && seat.env_overlay_keys.length && "Environment keys: " + seat.env_overlay_keys.join(", "),
          seat.bypass_args && seat.bypass_args.length && "Approval bypass: " + seat.bypass_args.join(" ")].filter(Boolean);
        facts.forEach(function (fact) {
          var line = document.createElement("p"); line.textContent = fact; card.appendChild(line);
        });
        list.appendChild(card);
      });
      previewText("[data-new-team-trust-question]", prepared.trust_question);
      page.querySelector("[data-new-team-preview]").hidden = false;
      saveAttempt(value, prepared.action_id, false);
      return true;
    }
    // A started team is no longer a draft: the form returns to the configured team.
    function resetForm() {
      nameField.value = ""; missionField.value = "";
      renderRepository(config.repositories[0]); checkFolder(); showFolderGuidance(repoField.value, "");
      page.querySelector("[data-folder-search]").value = ""; filterFolders();
      closeFolderBrowser(false);
    }
    function receiveTeam(value, id, outcome) {
      var reply = outcome.reply;
      if (reply && !reply.action_id && outcome.status >= 400 && outcome.status < 500 && reply.reason) {
        pendingChoice = null; renderChoices();
        clearAttempt(value);
        showResult("Could not start the team: " + reply.reason, true);
        return;
      }
      if (!reply || reply.action_id !== id) {
        markUncertain(value, id, !reply ? "No readable result." : "The response did not match the saved action.");
        return;
      }
      if (Array.isArray(reply.choices) && reply.choices.length > 0) {
        if (!presentChoices(value, id, reply.choices)) { markUncertain(value, id, "The launch did not return a valid decision."); }
        return;
      }
      if (reply.indeterminate) {
        if (reply.outcome === "compensating") {
          pendingChoice = null; renderChoices();
          saveAttempt(value, id, true);
          showResult("Launch undo did not complete. Resume it in the owner terminal: amq team new --action-id " + id +
            " --mission " + quoteArg(value.mission), true);
        } else {
          markUncertain(value, id, reply.reason || "The team action is uncertain.");
        }
        return;
      }
      if (outcome.ok && reply.recipient === value.name + "-lead" && reply.id) {
        saveAttempt(value, id, false);
        pendingChoice = null; renderChoices();
        clearPrepared();
        showResult(reply.id + ": the lead has your ask. It stays on Requests until the lead closes it.", false);
        resetForm();
        return;
      }
      pendingChoice = null; renderChoices();
      if (reply.reason) {
        if (reply.outcome === "done" || reply.outcome === "refused" || reply.outcome === "launch undone") { clearAttempt(value); }
        showResult("Could not start the team: " + reply.reason, true);
        return;
      }
      markUncertain(value, id, "The team action result was not confirmed. Inspect its saved action.");
    }
    async function chooseDecision(index, decision) {
      if (pending || !pendingChoice) { return; }
      var choice = pendingChoice.choices[index];
      if (!choice || !choice.allowed_decisions.includes(decision)) { return; }
      var value = pendingChoice.value, id = pendingChoice.id;
      pending = true; lockForm(true);
      page.querySelectorAll("[data-new-team-choices] button").forEach(function (node) { node.disabled = true; });
      try {
        receiveTeam(value, id, await requestStart(value, choice.action_id, decision));
      } catch (_) {
        markUncertain(value, id, "No response. The action may have run.");
      } finally {
        pending = false; lockForm(!!pendingChoice); update(false);
      }
    }
    function update(clearResult) {
      if (clearResult) { clearPrepared(); }
      var value = draft(), characters = Array.from(value.mission).length;
      var problem = issue(value, characters), prior = attempt(value);
      if (missionCount) { missionCount.textContent = characters + " / " + config.mission_max_characters + " characters"; }
      if (start) { start.hidden = !!prepared || !!pendingChoice; start.disabled = pending || !!pendingChoice || !!(prior && prior.uncertain) || !live || !page.dataset.writeToken; start.title = prior && prior.uncertain ? "Inspect this saved action before retrying." : ""; }
      var confirm = page.querySelector("[data-new-team-confirm-start]");
      if (confirm) { confirm.disabled = pending || !!pendingChoice || !prepared || !!(prior && prior.uncertain); }
      if (clearResult && result) { result.textContent = ""; result.classList.remove("is-error"); }
      syncDraft(value);
    }
    page.addEventListener("input", function (event) {
      if (event.target === nameField || event.target === missionField || event.target.matches(".newteam-coder-select")) { update(true); }
      if (event.target.matches("[data-folder-search]")) { filterFolders(); }
      if (event.target.matches("[data-folder-path-input]")) {
        window.clearTimeout(folderCompletion);
        var typed = event.target.value.trim(), cut = typed.lastIndexOf("/");
        if (cut > 0) {
          var parent = typed.slice(0, cut) || "/", prefix = typed.slice(cut + 1);
          folderCompletion = window.setTimeout(function () { loadFolders(parent, prefix, true); }, 200);
        }
      }
    });
    page.addEventListener("change", function (event) {
      if (event.target === repoField) { renderRepository(repository(repoField.value)); }
      if (event.target === leadHarness) { fillModels(leadModel, repository(repoField.value), leadHarness.value, ""); }
      if (event.target.matches(".newteam-seat-harness")) {
        var row = event.target.closest(".newteam-coder");
        fillModels(row.querySelector(".newteam-coder-select"), repository(repoField.value), event.target.value, "");
      }
      if (event.target.matches("[data-new-team-repository]")) {
        var selected = repository(event.target.value);
        showFolderGuidance(selected.name, "");
        renderRepository(selected);
      }
      if (event.target.matches("[data-folder-custom]")) {
        repoField.value = "";
        showFolderGuidance("", event.target.dataset.folderCustom);
      }
      if (event.target.matches("[data-folder-browse-select]")) {
        folderState.selection = event.target.dataset.folderBrowseSelect;
        page.querySelector("[data-folder-open]").disabled = false;
        page.querySelector("[data-folder-use]").textContent = "Use " + folderLabel(folderState.selection);
      }
      update(true);
    });
    add.addEventListener("click", function () {
      var repo = repository(repoField.value), before = rows.querySelectorAll(".newteam-coder-select");
      var harnesses = rows.querySelectorAll(".newteam-seat-harness");
      appendRow(repo, before.length ? before[before.length - 1].value : repo.lead_model, true,
        harnesses.length ? harnesses[harnesses.length - 1].value : repo.harness);
      updateEmpty(); update(true);
    });
    rows.addEventListener("click", function (event) {
      var button = event.target.closest(".newteam-remove");
      if (!button || !rows.contains(button)) { return; }
      var removeRow = button.closest(".newteam-coder");
      var next = removeRow.nextElementSibling && removeRow.nextElementSibling.querySelector(".newteam-coder-select");
      removeRow.remove(); numberRows(); updateEmpty(); update(true);
      (next || add).focus({preventScroll:true});
    });
    page.querySelector("[data-folder-browse]").addEventListener("click", function () {
      page.querySelector("[data-folder-browser]").hidden = false;
      this.setAttribute("aria-expanded", "true");
      page.querySelector("#browser-title").focus({preventScroll:true});
      loadFolders(folderState.path, "", false);
    });
    page.querySelector("[data-folder-cancel]").addEventListener("click", function () { closeFolderBrowser(true); });
    page.querySelector("[data-folder-up]").addEventListener("click", function () { if (folderState.parent) { loadFolders(folderState.parent, "", false); } });
    page.querySelector("[data-folder-open]").addEventListener("click", function () { if (folderState.selection) { loadFolders(folderState.selection, "", false); } });
    page.querySelector("[data-folder-use]").addEventListener("click", function () { chooseFolder(folderState.selection || folderState.path); });
    page.querySelector("[data-folder-path-go]").addEventListener("click", function () {
      window.clearTimeout(folderCompletion);
      var input = page.querySelector("[data-folder-path-input]");
      if (input.value.trim()) { loadFolders(input.value.trim(), "", false); }
    });
    page.querySelector("[data-folder-crumbs]").addEventListener("click", function (event) {
      var button = event.target.closest("[data-folder-path]");
      if (button) { loadFolders(button.dataset.folderPath, "", false); }
    });
    if (start) {
      start.addEventListener("click", async function () {
        var value = draft(), problem = issue(value, Array.from(value.mission).length), prior = attempt(value);
        if (problem) { showResult(problem, true); update(false); return; }
        if (pending || pendingChoice || !live || !page.dataset.writeToken) { update(false); return; }
        if (prior && prior.uncertain) { showResult("Inspect the saved action before retrying: " + prior.id, true); return; }
        clearPrepared();
        pending = true; lockForm(true); start.setAttribute("aria-busy", "true");
        showResult("Preparing the team...", false);
        try {
          var outcome = await requestPreview(value);
          if (outcome.reply && outcome.reply.reason && !outcome.reply.payload) {
            showResult("Could not preview the team: " + outcome.reply.reason, true);
          } else if (!showPrepared(value, outcome.reply)) {
            showResult("The board returned an invalid team preview. Nothing was started.", true);
          } else {
            showResult("Review the prepared team, then start it.", false);
          }
        } catch (_) {
          showResult("Could not preview the team. Nothing was started.", true);
        } finally {
          pending = false; lockForm(false); start.removeAttribute("aria-busy");
          updateEmpty(); update(false);
        }
      });
    }
    var choiceList = page.querySelector("[data-new-team-choices]");
    if (choiceList) {
      choiceList.addEventListener("click", function (event) {
        var button = event.target.closest("button[data-new-team-choice-index]");
        if (button) { chooseDecision(Number(button.dataset.newTeamChoiceIndex), button.dataset.newTeamDecision); }
      });
    }
    var confirmStart = page.querySelector("[data-new-team-confirm-start]");
    if (confirmStart) {
      confirmStart.addEventListener("click", async function () {
        var value = draft(), id = prepared && prepared.action_id;
        if (pending || pendingChoice || !id || !startPayload(value)) { showResult("Preview the current team settings again.", true); clearPrepared(); update(false); return; }
        pending = true; lockForm(true); confirmStart.setAttribute("aria-busy", "true");
        showResult("Starting the confirmed team...", false);
        try {
          if (prepared.passkey_required) {
            if (!signoff) { showResult("Passkey support is unavailable. Use amq team new.", true); return; }
            var signed = await signoff(page, startEnvelope(value), function (message, error) { showResult(message, error); });
            if (!signed) { return; }
            if (!signed.response) { markUncertain(value, id, "No response. The action may have run."); return; }
            receiveTeam(value, id, {ok:signed.response.ok, status:signed.response.status, reply:signed.reply});
          } else {
            receiveTeam(value, id, await requestStart(value));
          }
        } catch (_) {
          markUncertain(value, id, "No response. The action may have run.");
        } finally {
          pending = false; lockForm(!!pendingChoice); confirmStart.removeAttribute("aria-busy");
          updateEmpty(); update(false);
        }
      });
    }
    var saved = readStore(), selected = saved.working;
    if (selected) {
      nameField.value = typeof selected.name === "string" ? selected.name : "";
      missionField.value = typeof selected.mission === "string" ? selected.mission : "";
      var draftRepository = (config.repositories || []).find(function (repo) { return (repo.aliases || []).includes(selected.repository); });
      if (draftRepository) { repoField.value = draftRepository.name; }
    }
    var repo = repository(repoField.value);
    renderRepository(repo); checkFolder();
    if (selected) {
      renderSavedSeats(repo, selected.seats);
      if (repo.launchers.includes(selected.launcher)) { fillLaunchers(repo, selected.launcher); }
    }
    update(false);
    if (selected && !draftRepository) {
      showResult((selected.repository ? "Folder " + selected.repository : "The folder of this draft") + " is not configured. The draft now uses " + repo.name + ".", true);
    }
    var foldersRead = false;
    showNewTeamFolders = function () {
      if (foldersRead || !live || !page.dataset.writeToken) { return; }
      foldersRead = true; loadFolders("~", "", false);
    };
    if (current === "new-team") { showNewTeamFolders(); }
  }
  var signoff = null;
  if (typeof amqSignoffFlow === "function") { signoff = amqSignoffFlow({fetch: fetch.bind(window), credentials: navigator.credentials, setTimeout: window.setTimeout.bind(window), clearTimeout: window.clearTimeout.bind(window)}); }
  function startNewTeam() {
    try { initializeNewTeam(); } catch (error) {
      console.error("New team initialization failed", error);
      var newTeamResult = document.querySelector("#new-team .newteam-result");
      if (newTeamResult) {
        newTeamResult.textContent = "New team could not be loaded. Reload the board or use amq team new.";
        newTeamResult.classList.toggle("is-error", true);
        newTeamResult.classList.toggle("is-load-failure", true);
      }
    }
  }
  startNewTeam();

  if (!live) { return; }
  var restoreReplacedControls = function () {};
  var restoreReplacedInbox = function () {};
  var captureAnswerDeliveries = function () { return new Map(); };
  var sendForms = new Map();
  var writeAuthority = document.querySelector("[data-write-token]");
  var writeToken = writeAuthority && writeAuthority.dataset ? writeAuthority.dataset.writeToken : "";
  // Reservation IDs are shared by sends, dispatch, and tool denials.
  function validActionId(id) { return typeof id === "string" && /^A-[0-9a-f]{8}-[0-9a-f]{12}$/.test(id); }
  function newActionId() {
    return "A-" + Math.floor(Date.now() / 60000).toString(16).padStart(8, "0") + "-" + Array.from(crypto.getRandomValues(new Uint8Array(6))).map(function (b) { return b.toString(16).padStart(2, "0"); }).join("");
  }
  var orders = document.getElementById("rules");
  if (orders && orders.dataset.writeToken) {
    orders.querySelectorAll("form").forEach(function (form) { form.hidden = false; });
  }
  if (writeAuthority) {
    document.addEventListener("submit", async function (event) {
      var form = event.target;
      if (!form.matches || !form.closest("#rules")) { return; }
      event.preventDefault();
      var button = form.querySelector("button");
      var status = form.querySelector('[role="status"]');
      if (button.disabled) { return; }
      if (Date.now() - confirmedAt > freshnessWindow * 1000) { status.textContent = "Update the board before changing standing orders."; return; }
      var add = form.hasAttribute("data-add-order");
      var change = form.hasAttribute("data-change-order");
      var payload = add ? {action: "add-order", text: form.elements.text.value} : change ?
        {action: "change-order", item: form.dataset.changeOrder, text: form.elements.text.value} :
        {action: "withdraw-order", item: form.dataset.withdrawOrder};
      if (add) {
        var kind = form.elements.audience_kind.value;
        var name = form.elements.audience_name.value;
        if ((kind && !name.trim()) || (!kind && name.trim())) {
          status.textContent = "Choose an audience type and enter its name, or leave both empty for all project seats.";
          return;
        }
        if (kind) { payload[kind === "role" ? "audience_role" : "audience_session"] = name; }
      }
      button.disabled = true;
      status.textContent = "Sending…";
      try {
        var response = await fetch("actions", {method: "POST", headers: {"Content-Type": "application/json", "X-AMQ-Write-Token": writeToken}, body: JSON.stringify(payload)});
        var reply = await response.json();
        if (response.ok && reply.id) {
          if (change && reply.reason === "replacement saved; withdrawal not recorded") {
            status.textContent = "Replacement saved; old order still active.";
          } else {
            status.textContent = add ? "Order added." : change ? "Order changed." : "Order withdrawn.";
            if (reply.reason) { status.textContent += " Saved; " + reply.reason; }
          }
          if (add) { form.reset(); button.disabled = false; }
        } else if (response.status >= 400 && response.status < 500 && reply.reason) {
          status.textContent = reply.reason;
          button.disabled = false;
        } else {
          status.textContent = "Delivery unconfirmed. Check the standing-orders thread before retrying.";
        }
      } catch (_) {
        status.textContent = "Delivery unconfirmed. Check the standing-orders thread before retrying.";
      }
    });
  }
  if (writeAuthority) {
  // Drafts survive an in-place snapshot replacement. An id stays paired with its exact text and kind,
  // even while the visible draft changes, so edit-back is the same attempt.
  if (writeAuthority) {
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
      if (!validActionId(form.dataset.actionId) && Date.now() - confirmedAt > freshnessWindow * 1000) { report("Update the published board first. Your choices are preserved.", true); return; }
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
      var requested = target.value;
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
            report("Replaced with " + requested + " for " + reply.recipient + ": " + reply.id + (reply.replayed ? " (saved result)" : "") + ". The saved conversation resumed; reported model IDs confirm the running model.", false);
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
      if (!savedAttempt && Date.now() - confirmedAt > freshnessWindow * 1000) {
        report("Update the published board before asking.", true);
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
      if (!savedAttempt && Date.now() - confirmedAt > freshnessWindow * 1000) { report("Update the published board before sending. Your draft and action id are preserved.", true); return; }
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
      function buttons() { return Array.from(row.querySelectorAll("button")); }
      function busy(value) { buttons().forEach(function (button) { button.disabled = value; }); }
      function stale() { return Date.now() - confirmedAt > freshnessWindow * 1000; }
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
            report("State is unconfirmed. Inspect the session before another attempt: " + (reply.check_thread || "amq session list --json"), true);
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
          if (stale()) { report("Update the published board before changing a session.", true); return; }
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
          if (stale()) { report("Update the published board before asking the lead.", true); return; }
          ask.dataset.actionId = validActionId(ask.dataset.actionId) ? ask.dataset.actionId : newActionId();
          var session = ask.dataset.session;
          var text = "Close this team safely, in this order:\n1. Tell every coder to exit gracefully.\n2. Confirm every coder has exited.\n3. Exit the lead seat yourself.\n4. Tell user that every seat is vacant and the owner can close the session from the board.\nDo not kill a live or uncertain seat.";
          return dispatch(ask, {action: "send.handle", action_id: ask.dataset.actionId, session: session, handle: ask.dataset.lead, kind: "todo", text: text});
        });
      }
    }
    document.querySelectorAll(".session-launch").forEach(bindSessionLaunch);
    function dispatchPayload(form) {
      var action = form.dataset.dispatchForm, item = form.dataset.item;
      var payload = {action: action, item: item};
      if (action === "dispatch.assign" || action === "dispatch.reopen") {
        var assignSeat = form.querySelector("[data-dispatch-seat]");
        var assignOpt = assignSeat && assignSeat.options[assignSeat.selectedIndex];
        if (!assignOpt || !assignOpt.value) { return {error: "Select a seat."}; }
        payload.handle = assignOpt.value;
        if (assignOpt.dataset.session) { payload.session = assignOpt.dataset.session; }
        var brief = form.querySelector("[data-dispatch-brief]");
        if (brief && brief.value.trim()) {
          if (new TextEncoder().encode(brief.value).length > Number(form.dataset.ownerSendMaxBytes)) {
            return {error: "The brief exceeds " + form.dataset.ownerSendLimit + "."};
          }
          payload.text = brief.value;
        }
        return {payload: payload};
      }
      payload.expect = form.dataset.expect;
      if (!payload.expect) { return {error: "Refresh the board to select the current assignment."}; }
      if (action === "instruction.accept" || action === "instruction.done" || action === "instruction.drop" || action === "instruction.again") {
        return {payload: payload};
      }
      if (action === "dispatch.move") {
        var moveSeat = form.querySelector("[data-dispatch-seat]");
        var moveOpt = moveSeat && moveSeat.options[moveSeat.selectedIndex];
        if (!moveOpt || !moveOpt.value) { return {error: "Select a seat."}; }
        payload.handle = moveOpt.value;
        if (form.dataset.session) { payload.session = form.dataset.session; }
        var moveReason = form.querySelector("[data-dispatch-reason]").value.trim();
        if (!moveReason) { return {error: "Enter a reason."}; }
        if (new TextEncoder().encode(moveReason).length > 1024) { return {error: "Reason exceeds 1024 bytes."}; }
        payload.reason = moveReason;
        return {payload: payload};
      }
      if (action === "dispatch.finish") {
        if (form.dataset.session) { payload.session = form.dataset.session; }
        var pr = form.querySelector("[data-dispatch-pr]").value.trim();
        var disp = form.querySelector("[data-dispatch-disposition]").value;
        var finReason = form.querySelector("[data-dispatch-reason]").value.trim();
        if (disp) {
          if (pr) { return {error: "Choose either a PR number or a disposition, not both."}; }
          if (!finReason) { return {error: "A disposition requires a reason."}; }
          if (new TextEncoder().encode(finReason).length > 1024) { return {error: "Reason exceeds 1024 bytes."}; }
          payload.disposition = disp;
          payload.reason = finReason;
        } else {
          if (finReason) { return {error: "Choose a disposition when giving a reason."}; }
          if (pr) {
            if (!/^[1-9][0-9]*$/.test(pr)) { return {error: "Enter a positive PR number."}; }
            payload.pr = pr;
          }
        }
        return {payload: payload};
      }
      return {error: "Unsupported dispatch action."};
    }
    function dispatchSignature(payload) {
      return JSON.stringify([payload.action, payload.item, payload.session || "", payload.handle || "", payload.text || "", payload.reason || "", payload.disposition || "", payload.pr || "", payload.expect || ""]);
    }
    function newOwnerActionId() {
      return "A-" + Math.floor(Date.now() / 60000).toString(16).padStart(8, "0") + "-" + Array.from(crypto.getRandomValues(new Uint8Array(6))).map(function (b) { return b.toString(16).padStart(2, "0"); }).join("");
    }
    document.addEventListener("input", function (event) {
      var form = event.target && event.target.closest && event.target.closest("[data-dispatch-form]");
      if (form) { delete form.dataset.actionId; delete form.dataset.draft; }
    });
    document.addEventListener("change", function (event) {
      var form = event.target && event.target.closest && event.target.closest("[data-dispatch-form]");
      if (form) { delete form.dataset.actionId; delete form.dataset.draft; }
    });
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
      if (!savedAttempt && Date.now() - confirmedAt > freshnessWindow * 1000) {
        report("Update the published board before dispatching. Your input is preserved.", true);
        return;
      }
      form.dataset.busy = "true";
      form.dataset.actionId = form.dataset.actionId || newOwnerActionId();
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
          if (built.payload.action === "dispatch.assign") { summary = (reply.replayed ? "Already assigned " : "Assigned ") + reply.item + " to " + reply.assignee + (reply.id ? " (" + reply.id + ")" : "") + "."; }
          else if (built.payload.action === "dispatch.reopen") { summary = (reply.replayed ? "Already reopened " : "Reopened ") + reply.item + " for " + reply.assignee + "."; }
          else if (built.payload.action === "dispatch.move") { summary = (reply.replayed ? "Already moved " : "Moved ") + reply.item + " to " + reply.assignee + "."; }
          else if (built.payload.action === "dispatch.finish") { summary = (reply.replayed ? "Already finished " : "Finished ") + reply.item + "."; }
          else if (built.payload.action === "instruction.accept") { summary = (reply.replayed ? "Already accepted " : "Accepted ") + reply.item + (reply.id ? " (" + reply.id + ")" : "") + "."; }
          else if (built.payload.action === "instruction.done") { summary = (reply.replayed ? "Already done " : "Done ") + reply.item + "."; }
          else if (built.payload.action === "instruction.drop") { summary = (reply.replayed ? "Already dropped " : "Dropped ") + reply.item + "."; }
          else if (built.payload.action === "instruction.again") { summary = (reply.replayed ? "Already asked again " : "Asked again ") + reply.item + "."; }
          report(summary, false);
          delete form.dataset.actionId; delete form.dataset.draft;
          var briefInput = form.querySelector("[data-dispatch-brief]");
          if (briefInput) { briefInput.value = ""; }
          var reasonInput = form.querySelector("[data-dispatch-reason]");
          if (reasonInput) { reasonInput.value = ""; }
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
  }
  var inbox = document.getElementById("inbox");
  if (inbox && inbox.dataset.writeToken) {
    function awayResult(message, error) {
      document.getElementById("inbox").querySelectorAll("[data-away-result]").forEach(function (node) {
        node.textContent = message;
        node.classList.toggle("answer-error", error);
      });
      say(message);
    }
    function localDateTime(value) {
      var pad = function (part) { return String(part).padStart(2, "0"); };
      return value.getFullYear() + "-" + pad(value.getMonth() + 1) + "-" + pad(value.getDate()) + "T" + pad(value.getHours()) + ":" + pad(value.getMinutes());
    }
    function restoreAwayControls() {
      var current = document.getElementById("inbox");
      if (!current || typeof current.querySelector !== "function") { return; }
      var startButton = current.querySelector("[data-away-start]");
      var returnButton = current.querySelector("[data-away-return]");
      if (!startButton && !returnButton) { return; }
      [startButton, returnButton].forEach(function (button) {
        if (!button || button.dataset.awayBound === "true") { return; }
        button.hidden = false;
        button.dataset.awayBound = "true";
        button.addEventListener("click", function () { changeAway(button); });
      });
      var startField = current.querySelector("[data-away-start-at]");
      var untilField = current.querySelector("[data-away-until]");
      if (startField && untilField && !startField.value && !untilField.value) {
        var now = new Date();
        startField.defaultValue = startField.value = localDateTime(now);
        untilField.defaultValue = untilField.value = localDateTime(new Date(now.getTime() + 24 * 60 * 60 * 1000));
      }
    }
    async function changeAway(button) {
      if (button.disabled) { return; }
      if (Date.now() - confirmedAt > freshnessWindow * 1000) { awayResult("Update the board before changing the away period.", true); return; }
      var starting = button.hasAttribute("data-away-start");
      var payload = {action: starting ? "away.start" : "away.return"};
      if (starting) {
        var startValue = document.getElementById("inbox").querySelector("[data-away-start-at]").value;
        var untilValue = document.getElementById("inbox").querySelector("[data-away-until]").value;
        var startDate = new Date(startValue);
        var untilDate = new Date(untilValue);
        if (!startValue || !untilValue || !Number.isFinite(startDate.getTime()) || !Number.isFinite(untilDate.getTime())) {
          awayResult("away was not set: enter valid start and end times", true);
          return;
        }
        payload.payload = JSON.stringify({started_at: startDate.toISOString(), until: untilDate.toISOString()});
      } else {
        payload.payload = JSON.stringify({id: button.dataset.awayId});
      }
      button.disabled = true;
      awayResult(starting ? "Setting away…" : "Recording your return…", false);
      try {
        var response = await fetch("actions", {method: "POST", headers: {"Content-Type": "application/json", "X-AMQ-Write-Token": writeToken}, body: JSON.stringify(payload)});
        var reply = await response.json().catch(function () { return null; });
        if (response.ok && reply && reply.ok) { window.location.reload(); return; }
        awayResult(reply && reply.reason ? reply.reason : starting ? "away was not set" : "return was not recorded", true);
        button.disabled = false;
      } catch (_) {
        awayResult(starting ? "away was not set" : "return was not recorded", true);
        button.disabled = false;
      }
    }
    restoreAwayControls();
    var auditChoices = new WeakMap();
    var validAuditDispositions = ["agree", "false_alarm", "not_worth_it"];
    var content = document.getElementById("content");
    function rows() { return content.querySelectorAll("[data-question], [data-overrule], [data-tool-approval], [data-dialog-item]"); }
    function auditContext(row) {
      var choices = auditChoices.get(row) || {};
      var findings = [];
      var complete = true;
      row.querySelectorAll(".audit-finding[data-finding-index]").forEach(function (finding) {
        var index = Number(finding.dataset.findingIndex);
        var disposition = choices[index];
        if (!Number.isInteger(index) || validAuditDispositions.indexOf(disposition) < 0) { complete = false; return; }
        findings.push({index: index, disposition: disposition});
      });
      if (!complete || !findings.length) { return null; }
      return {event: "review_disposition", version: 1, task: row.dataset.auditTask, reviewed_event: row.dataset.reviewedEvent, dispositions: findings};
    }
    function controls(row) { return row.querySelectorAll("[data-option], [data-answer], [data-overrule-option], [data-audit-disposition], [data-audit-submit], [data-audit-decline], [data-gate-action], [data-dialog-option], [data-dialog-text], [data-dialog-deny], .own-words textarea"); }
    function disable(row, disabled) { controls(row).forEach(function (node) { node.disabled = disabled; }); }
    var answerRows = new Map();
    var answerDeliveries = new Map();
    function deliveryState(row) {
      var state = row.dataset.delivery;
      if (["sending", "sent", "unconfirmed"].indexOf(state) < 0) { return null; }
      var line = row.querySelector(".answer-result"), note = row.querySelector(".answer-note"), check = row.querySelector(".check-thread");
      return {state:state, message:line ? line.textContent : "", note:note ? note.textContent : "", check:check ? {
        command:check.querySelector("input").value,
        buttonCommand:check.querySelector("button").dataset.command,
        buttonText:check.querySelector("button").textContent
      } : null};
    }
    function restoreDelivery(row, saved) {
      row.dataset.delivery = saved.state;
      disable(row, true);
      var line = row.querySelector(".answer-result");
      line.textContent = saved.message;
      line.classList.toggle("answer-error", saved.state === "unconfirmed");
      row.querySelector(".answer-note").textContent = saved.note;
      if (saved.state === "sent") {
        row.querySelectorAll(".options, .own-words, .audit-choices, .audit-batch-actions").forEach(function (node) { node.hidden = true; });
      }
      if (saved.state === "unconfirmed" && saved.check) {
        var check = row.querySelector(".check-thread");
        check.querySelector("input").value = saved.check.command;
        check.querySelector("button").dataset.command = saved.check.buttonCommand;
        check.querySelector("button").textContent = saved.check.buttonText;
        check.hidden = false;
      }
    }
    function rememberDelivery(row) {
      var delivery = deliveryState(row);
      if (delivery) { answerDeliveries.set(row.dataset.question, delivery); }
      else { answerDeliveries.delete(row.dataset.question); }
    }
    captureAnswerDeliveries = function (cards) {
      cards.forEach(function (row) {
        var delivery = deliveryState(row);
        if (delivery) { answerDeliveries.set(row.dataset.question, delivery); }
      });
      return answerDeliveries;
    };
    function result(row, message, note, error) {
      var line = row.querySelector(".answer-result");
      line.classList.toggle("answer-error", error);
      line.textContent = message;
      row.querySelector(".answer-note").textContent = note;
      say(message + " " + note);
    }
    function stale(row) {
      var elapsed = Date.now() - confirmedAt;
      if (Number.isFinite(elapsed) && elapsed <= freshnessWindow * 1000) { return false; }
      disable(row, true);
      row.querySelector(".answer-result").textContent = "";
      row.querySelector(".answer-note").textContent = "";
      return true;
    }
    content.addEventListener("click", function (event) {
      var button = event.target.closest("[data-audit-disposition]");
      if (!button) { return; }
      var row = button.closest("[data-question]");
      if (!row || !row.hasAttribute("data-owner-audit") || button.disabled || row.dataset.delivery || stale(row)) { return; }
      var index = Number(button.dataset.findingIndex);
      var disposition = button.dataset.auditDisposition;
      if (!Number.isInteger(index) || validAuditDispositions.indexOf(disposition) < 0) { return; }
      auditChoices.get(row)[index] = disposition;
      var chosen = 0;
      row.querySelectorAll("[data-audit-disposition]").forEach(function (choice) {
        var selected = choice === button;
        if (choice.dataset.findingIndex === button.dataset.findingIndex) { choice.setAttribute("aria-pressed", String(selected)); }
        if (choice.getAttribute("aria-pressed") === "true") { chosen++; }
      });
      var total = row.querySelectorAll(".audit-finding").length;
      row.querySelector(".audit-choice-status").textContent = chosen + " of " + total + " findings chosen.";
    });
    content.addEventListener("click", async function (event) {
      var button = event.target.closest("[data-gate-action]");
      if (!button) { return; }
      var row = button.closest("[data-tool-approval]");
      if (!row || button.disabled || row.dataset.delivery === "sending" || stale(row)) { return; }
      var action = button.dataset.gateAction, requestID = row.dataset.toolApproval;
      if (action !== "gate.deny" || !/^g-[0-9a-f]{32}$/.test(requestID)) { return; }
      if (row.dataset.gateConfirm !== action) {
        row.dataset.gateConfirm = action;
        button.textContent = "Confirm denial";
        result(row, "Confirm denial of this tool call.", "No request has been sent.", false);
        return;
      }
      if (!validActionId(row.dataset.actionId) || row.dataset.gateDecision !== action) {
        row.dataset.actionId = newActionId(); row.dataset.gateDecision = action;
      }
      row.dataset.delivery = "sending";
      disable(row, true);
      button.setAttribute("aria-busy", "true");
      result(row, "Recording denial…", "Only the request and journal ids are sent.", false);
      function failed(message) {
        delete row.dataset.delivery; delete row.dataset.gateConfirm;
        button.textContent = "Deny this tool call";
        disable(row, false);
        result(row, message, "The gate state remains authoritative.", true);
      }
      function unconfirmed() {
        row.dataset.delivery = "unconfirmed"; delete row.dataset.gateConfirm;
        button.textContent = "Deny this tool call";
        disable(row, false);
        result(row, "Decision unconfirmed. Update to inspect the gate state.", "Retrying uses the same journal id.", true);
      }
      if (!navigator.onLine) { failed("Not recorded: the board server did not answer."); button.removeAttribute("aria-busy"); return; }
      try {
        var response = await fetch("actions", {method: "POST", headers: {"Content-Type": "application/json", "X-AMQ-Write-Token": inbox.dataset.writeToken}, body: JSON.stringify({action: action, item: requestID, action_id: row.dataset.actionId})});
        var reply = await response.json().catch(function () { return null; });
        if (response.ok && reply && reply.id === requestID) {
          row.dataset.delivery = "sent";
          row.querySelector(".gate-actions").hidden = true;
          result(row, "Owner decision recorded: denied.", "The tool result and gate state remain authoritative. Update shows the final state.", false);
        } else if (response.status >= 400 && response.status < 500 && reply && reply.reason) {
          failed("Not recorded: " + reply.reason + ".");
        } else { unconfirmed(); }
      } catch (_) { unconfirmed(); }
      finally { button.removeAttribute("aria-busy"); }
    });
    content.addEventListener("click", async function (event) {
      var button = event.target.closest("[data-dialog-option], [data-dialog-text], [data-dialog-deny]");
      if (!button) { return; }
      var row = button.closest("[data-dialog-item]");
      if (!row || button.disabled || row.dataset.delivery === "sending" || row.dataset.delivery === "holding") { return; }
      var label = button.dataset.dialogLabel || button.textContent;
      button.dataset.dialogLabel = label;
      if (stale(row)) { delete row.dataset.dialogConfirm; button.textContent = label; return; }
      var denial = button.dataset.dialogDeny !== undefined;
      if (denial && row.dataset.dialogConfirm !== button.dataset.dialogDeny) {
        row.dataset.dialogConfirm = button.dataset.dialogDeny;
        button.textContent = "Confirm denial";
        result(row, "Confirm denial of this permission request.", "No request has been sent.", false);
        return;
      }
      var dialogID = row.dataset.dialogItem.slice("agent-dialog/".length);
      var clickDigest = row.dataset.dialogDigest;
      var payload = {action: "dialog.answer", item: row.dataset.dialogItem, expect: clickDigest};
      if (button.dataset.dialogOption !== undefined) { payload.option = button.dataset.dialogOption; }
      else if (denial) { payload.option = button.dataset.dialogDeny; }
      else {
        payload.text = row.querySelector(".own-words textarea").value;
        if (!payload.text.trim()) { result(row, "Enter an answer.", "", true); return; }
      }
      function failed(message) {
        delete row.dataset.delivery; delete row.dataset.dialogConfirm;
        button.textContent = label;
        disable(row, false);
        result(row, message, "The dialog remains authoritative. Update before retrying.", true);
      }
      function unconfirmed() {
        row.dataset.delivery = "unconfirmed"; delete row.dataset.dialogConfirm;
        button.textContent = label;
        disable(row, false);
        result(row, "Answer unconfirmed. Update to inspect the dialog state.", "Do not repeat a choice without checking it.", true);
      }
      async function sendAnswer(keepalive) {
        if (!navigator.onLine) { failed("Not recorded: the board server did not answer."); return; }
        row.dataset.delivery = "sending";
        disable(row, true);
        button.textContent = "Sending…";
        button.setAttribute("aria-busy", "true");
        result(row, "Recording answer…", "The digest covers the request and binding.", false);
        try {
          var response, reply;
          if (button.dataset.dialogSignoff === "true") {
            if (!signoff) {
              failed("Not recorded: passkey support is unavailable. Use the terminal or phone answer path.");
              return;
            }
            var signed = await signoff(row, payload, function (message, error) { result(row, message, "", error); });
            if (!signed) {
              delete row.dataset.delivery;
              disable(row, false);
              button.textContent = label;
              return;
            }
            if (!signed.response) { unconfirmed(); return; }
            response = signed.response;
            reply = signed.reply;
          } else {
            response = await fetch("actions", {method: "POST", headers: {"Content-Type": "application/json", "X-AMQ-Write-Token": writeToken}, body: JSON.stringify(payload), keepalive: keepalive});
            reply = await response.json().catch(function () { return null; });
          }
          if (response.ok && reply && reply.ok && reply.id === dialogID) {
            row.dataset.delivery = "sent";
            row.querySelectorAll(".options, .own-words").forEach(function (node) { node.hidden = true; });
            if (reply.replayed) {
              result(row, "Already approved; nothing new was sent.", "Update shows the dialog outcome.", false);
            } else {
              result(row, "Answer recorded: " + (payload.text || button.dataset.dialogChoice || payload.option) + ".", "Update shows the dialog outcome.", false);
            }
          } else if (response.status >= 400 && response.status < 500 && reply && reply.reason) {
            failed("Not recorded: " + reply.reason + ".");
          } else { unconfirmed(); }
        } catch (_) { unconfirmed(); }
        finally { button.textContent = label; button.removeAttribute("aria-busy"); }
      }
      var holdLabel = payload.text || button.dataset.dialogChoice || payload.option;
      delete row.dataset.dialogConfirm;
      button.textContent = label;
      if (button.dataset.dialogSignoff === "true") { return sendAnswer(false); }
      if (window.amqInboxKeys) {
        window.amqInboxKeys.holdThenSend(row, Number(document.body.dataset.answerHoldMs), sendAnswer, holdLabel, denial ? "deny" : "");
      } else { return sendAnswer(false); }
    });
    content.addEventListener("click", async function (event) {
      var button = event.target.closest("[data-option], [data-answer], [data-audit-submit], [data-audit-decline]");
      if (!button) { return; }
      var row = button.closest("[data-question]");
      if (!row || button.disabled || row.dataset.delivery || stale(row)) { return; }
      var payload = {action: "answer", item: row.dataset.question};
      var permissionWrite = button.dataset.permlearnWrite === "true";
      if (row.dataset.permlearn === "true") { payload.action = permissionWrite ? "permlearn.write" : "permlearn.block"; }
      if (payload.action === "permlearn.block" && row.dataset.permlearnConfirm !== button.dataset.option) {
        row.dataset.permlearnConfirm = button.dataset.option;
        button.textContent = "Confirm denial";
        result(row, "Confirm denial of this permission pattern.", "No decision has been sent.", false);
        return;
      }
      delete row.dataset.permlearnConfirm;
      if (button.hasAttribute("data-option")) { payload.option = button.dataset.option; }
      else if (button.hasAttribute("data-audit-submit")) {
        payload.context = auditContext(row);
        if (!payload.context) { result(row, "Choose a disposition for every finding.", "", true); return; }
      } else if (button.hasAttribute("data-audit-decline")) { payload.disposition = "declined"; }
      else {
        payload.text = row.querySelector(".own-words textarea").value;
        if (!payload.text.trim()) { result(row, "Enter an answer.", "", true); return; }
      }
      async function sendAnswer(keepalive) {
        if (stale(row)) {
          result(row, "Not sent: the board snapshot is too old.", "Update, then choose again.", true);
          return;
        }
        if (!navigator.onLine) {
          result(row, "Not sent: the board server did not answer. Nothing was sent.", "Try again, or copy the command from Details.", true);
          return;
        }
        var questionID = row.dataset.question;
        answerRows.set(questionID, row);
        function currentRow() { return answerRows.get(questionID) || row; }
        var target = currentRow();
        target.dataset.delivery = "sending";
        disable(target, true);
        var label = button.textContent;
        button.textContent = "Sending…";
        button.setAttribute("aria-busy", "true");
        result(target, "Sending…", "", false);
        rememberDelivery(target);
        function uncertain(command) {
          target = currentRow();
          target.dataset.delivery = "unconfirmed";
          var check = target.querySelector(".check-thread");
          if (command) { check.querySelector("input").value = command; check.querySelector("button").dataset.command = command; }
          check.querySelector("button").textContent = "Copy thread command (Run from the project folder)";
          check.hidden = false;
          result(target, "Delivery unconfirmed. Check the thread:", "", true);
          rememberDelivery(target);
        }
        try {
          var response, reply;
          if ((row.dataset.oneWay === "true" || permissionWrite) && (payload.option || payload.text)) {
            if (!signoff) {
              delete target.dataset.delivery;
              disable(target, false);
              result(target, "Not sent: passkey support is unavailable. Use the terminal or phone answer path.", "", true);
              answerDeliveries.delete(questionID);
              return;
            }
            var signed = await signoff(target, payload, function (message, error) { result(target, message, "", error); });
            if (!signed) {
              delete target.dataset.delivery;
              disable(target, false);
              answerDeliveries.delete(questionID);
              return;
            }
            if (!signed.response) { uncertain(); return; }
            response = signed.response;
            reply = signed.reply;
          } else {
            var request = {method: "POST", headers: {"Content-Type": "application/json", "X-AMQ-Write-Token": writeToken}, body: JSON.stringify(payload)};
            if (keepalive) { request.keepalive = true; }
            response = await fetch("actions", request);
            reply = await response.json();
          }
          target = currentRow();
          if (response.ok && reply.id) {
            target.dataset.delivery = "sent";
            target.querySelectorAll(".options, .own-words, .audit-choices, .audit-batch-actions").forEach(function (node) { node.hidden = true; });
            var clock = new Date().toLocaleTimeString([], {hour: "2-digit", minute: "2-digit", hour12: false});
            var answer = payload.context ? "review dispositions" : (payload.disposition || payload.option || payload.text);
            result(target, "Sent to " + reply.recipient + ": " + answer + ". " + clock + ".", "It moves to Answered at the next update.", false);
            rememberDelivery(target);
          } else if (response.status >= 400 && response.status < 500 && reply.reason) {
            delete target.dataset.delivery;
            disable(target, false);
            result(target, "Not sent: " + reply.reason + ".", "Details has the command to send it yourself.", true);
            answerDeliveries.delete(questionID);
          } else { uncertain(reply.check_thread); }
        } catch (_) { uncertain(); }
        finally { button.textContent = label; button.removeAttribute("aria-busy"); }
      }
      var holdLabel = payload.context ? "review dispositions" : (payload.disposition || payload.option || payload.text);
      if ((row.dataset.oneWay === "true" || permissionWrite) && (payload.option || payload.text)) {
        sendAnswer(false);
      } else if (window.amqInboxKeys) {
        window.amqInboxKeys.holdThenSend(row, Number(document.body.dataset.answerHoldMs), sendAnswer, holdLabel, button.dataset.effect);
      } else { sendAnswer(false); }
    });
    content.addEventListener("click", async function (event) {
      var button = event.target.closest("[data-overrule-option]");
      if (!button) { return; }
      var row = button.closest("[data-overrule]");
      if (!row || button.disabled || row.dataset.delivery || stale(row)) { return; }
      var option = button.dataset.overruleOption;
      if (!navigator.onLine) {
        result(row, "Not sent: the board server did not answer. Nothing was sent.", "Details has the copy commands.", true);
        return;
      }
      row.dataset.delivery = "sending";
      disable(row, true);
      var label = button.textContent;
      button.textContent = "Sending…";
      button.setAttribute("aria-busy", "true");
      result(row, "Sending…", "", false);
      function uncertain() {
        row.dataset.delivery = "unconfirmed";
        row.querySelector(".check-thread").hidden = false;
        result(row, "Delivery unconfirmed. Check the thread:", "", true);
      }
      try {
        var response = await fetch("actions", {method: "POST", headers: {"Content-Type": "application/json", "X-AMQ-Write-Token": writeToken}, body: JSON.stringify({action: "overrule", item: row.dataset.overrule, option: option})});
        var reply = await response.json();
        if (response.ok && reply.id) {
          row.dataset.delivery = "sent";
          button.closest("details").hidden = true;
          var clock = new Date().toLocaleTimeString([], {hour: "2-digit", minute: "2-digit", hour12: false});
          result(row, "Overrule sent to " + reply.recipient + ": " + option + ". " + clock + ".", "The row shows this reply at the next update.", false);
        } else if (response.status >= 400 && response.status < 500 && reply.reason) {
          delete row.dataset.delivery;
          disable(row, false);
          result(row, "Not sent: " + reply.reason + ".", "Details has the copy commands.", true);
        } else { uncertain(); }
      } catch (_) { uncertain(); }
      finally { button.textContent = label; button.removeAttribute("aria-busy"); }
    });
    restoreReplacedInbox = function (focusIndex, armedAnswers, deliveryStates) {
      var currentRows = rows();
      var currentAnswerRows = new Map();
      var currentInbox = document.getElementById("inbox");
      var currentQuestions = currentInbox ? Array.prototype.slice.call(currentInbox.querySelectorAll("[data-question]")) : [];
      // A settled card can disappear. Keep keyboard focus at the same position.
      var nextFocus = null;
      if (focusIndex >= 0 && !document.getElementById(saved.focus) && currentQuestions.length) {
        nextFocus = currentQuestions[Math.min(focusIndex, currentQuestions.length - 1)];
      }
      restoreAwayControls();
      currentRows.forEach(function (row) {
        if (row.dataset.question) { currentAnswerRows.set(row.dataset.question, row); }
        if (armedAnswers && armedAnswers.has(row.dataset.question)) {
          var label = armedAnswers.get(row.dataset.question);
          if (label === null) { row.dataset.reselectRequired = "true"; }
          else {
            var restored = window.amqInboxKeys && window.amqInboxKeys.restoreOption(row, label);
            if (!restored) { row.dataset.reselectRequired = "true"; }
          }
        }
        if (row.dataset.ownerAudit !== undefined) { auditChoices.set(row, {}); }
        var copies = row.querySelector(".owner-actions");
        if (copies) {
          copies.querySelectorAll(".copy").forEach(function (node) { node.hidden = true; });
          if (row.dataset.toolApproval) { var fallback = copies.querySelector(".command-unavailable"); if (fallback) { fallback.hidden = true; } }
        }
        if (row.dataset.overrule) {
          row.querySelectorAll(":scope > .overrule-details .copy").forEach(function (node) { node.hidden = true; });
        }
        row.querySelector(".answer-controls").hidden = false;
        row.querySelectorAll("[data-option], [data-overrule-option], [data-audit-disposition], [data-audit-submit], [data-audit-decline], [data-gate-action], [data-dialog-option], [data-dialog-text], [data-dialog-deny]").forEach(function (node) { node.hidden = false; });
        if (deliveryStates && deliveryStates.has(row.dataset.question)) { restoreDelivery(row, deliveryStates.get(row.dataset.question)); }
        if (!row.dataset.delivery) { stale(row); }
      });
      answerRows = currentAnswerRows;
      if (nextFocus) {
        nextFocus.focus();
        window.amqInboxKeys.requireReselect(nextFocus, "Focus moved. Pick 1-9 first.");
      }
    };
    restoreReplacedInbox();
    window.setInterval(function () { rows().forEach(function (row) { if (!row.dataset.delivery) { stale(row); } }); }, 30000);
  }
  var liveNode = document.getElementById("live");
  var liveText = document.getElementById("live-text");
  var liveFail = document.getElementById("live-fail");
  var liveFailText = document.getElementById("live-fail-text");
  var liveFailAge = document.getElementById("live-fail-age");
  var liveMessage = "", liveError = false, liveWaiting = false;
  function liveAge() {
    if (isNaN(publishedAt)) { return "the existing snapshot"; }
    var seconds = Math.max(0, Math.round((Date.now() - (isNaN(confirmedAt) ? publishedAt : confirmedAt)) / 1000));
    if (seconds < 60) { return seconds + " s ago"; }
    return ageText(seconds * 1000) + " ago";
  }
  function syncLiveStatus() {
    if (!liveNode || !liveFail) { return; }
    liveNode.hidden = liveError;
    liveFail.hidden = !liveError;
    liveFailAge.textContent = "Showing data from " + liveAge() + ".";
    if (liveError) {
      liveFailText.textContent = liveMessage || "Update failed. The board server did not answer.";
      return;
    }
    liveNode.classList.toggle("is-paused", liveWaiting);
    liveText.textContent = liveMessage || (liveWaiting ? "Live, the next update waits while you work" : "Live, updated " + liveAge());
  }
  function stateText(value) { liveMessage = value; syncLiveStatus(); }
  function stateError(value) { liveError = value; syncLiveStatus(); }
  syncLiveStatus();
  window.setInterval(syncLiveStatus, 1000);
  function freshPage(expected) {
    return fetch("", {cache:"no-store", credentials:"same-origin"}).then(function (response) {
      if (!response.ok) { throw new Error("page read failed"); }
      return response.text();
    }).then(function (html) {
      var next = new DOMParser().parseFromString(html, "text/html");
      if (!next || !next.documentElement || next.querySelector("parsererror")) { throw new Error("invalid page"); }
      var nextModelElement = next.getElementById("model");
      var nextModel = nextModelElement && JSON.parse(nextModelElement.textContent);
      if (!nextModel || nextModel.generation !== expected.generation ||
          (nextModel.published_at || nextModel.generated_at) !== (expected.published_at || expected.generated_at) ||
          (nextModel.confirmed_at || null) !== (expected.confirmed_at || null) ||
          (nextModel.overlay_revision || null) !== (expected.overlay_revision || null)) {
        throw new Error("page generation changed");
      }
      var currentViews = Array.prototype.slice.call(document.querySelectorAll("main#content > section.view"));
      var nextViews = Array.prototype.slice.call(next.querySelectorAll("main#content > section.view"));
      if (!nextViews.length || currentViews.length !== nextViews.length ||
          currentViews.some(function (view, i) { return view.id !== nextViews[i].id || view.dataset.view !== nextViews[i].dataset.view; })) {
        throw new Error("page views changed");
      }
      return {document:next, model:nextModel, views:nextViews};
    });
  }
  function restoreOrderControls() {
    var currentOrders = document.getElementById("rules");
    if (currentOrders) { currentOrders.querySelectorAll("form").forEach(function (form) { form.hidden = false; }); }
  }
  function applyFreshPage(page) {
    var scrollAnchor = captureSnapshotScrollAnchor();
    var detailPanel = document.querySelector("[data-team-detail]");
    var detailItem = detailPanel && !detailPanel.hidden ? detailPanel.querySelector("[data-team-detail-body] > [id]") : null;
    var detailScrollTop = detailItem && detailItem.id ? detailPanel.scrollTop : null;
    var detailItemId = detailItem ? detailItem.id : "";
    page.views.forEach(function (view) { serverViews[view.dataset.view] = view.cloneNode(true); });
    var currentViews = Array.prototype.slice.call(document.querySelectorAll("main#content > section.view"));
    var cards = Array.prototype.slice.call(document.querySelectorAll("#inbox [data-question]"));
    var focusIndex = cards.indexOf(document.activeElement);
    var armedAnswers = new Map();
    var deliveryStates = captureAnswerDeliveries(cards);
    cards.forEach(function (row) {
      var selected = row.querySelectorAll("[data-option]")[Number(row.dataset.armedOption) - 1];
      if (selected) { armedAnswers.set(row.dataset.question, selected.dataset.option); }
      else if (row.dataset.reselectRequired) { armedAnswers.set(row.dataset.question, null); }
    });
    save();
    var dispatchForms = new Map();
    sendForms = new Map();
    document.querySelectorAll("[data-owner-send-form]").forEach(function (form) {
      sendForms.set(form.dataset.session + "/" + form.dataset.handle, {text:form.querySelector("[data-owner-send-text]").value, kind:form.querySelector("[data-owner-send-kind]").value, id:form.dataset.actionId || "", draft:form.dataset.draft || ""});
    });
    document.querySelectorAll("[data-dispatch-form]").forEach(function (form) {
      dispatchForms.set(dispatchKey(form), form);
    });
    var replacedNewTeam = false;
    // The outcome of a start stays readable. The note of a preview goes with the preview.
    var teamOutcome = document.querySelector("#new-team .newteam-result:not(.is-load-failure)");
    if (teamOutcome && !teamOutcome.classList.contains("is-error") && document.querySelector("#new-team [data-new-team-preview]:not([hidden])")) { teamOutcome = null; }
    currentViews.forEach(function (view, i) {
      var nextView = page.views[i];
      nextView.querySelectorAll("[data-dispatch-form]").forEach(function (nextForm) {
        var key = dispatchKey(nextForm);
        var currentForm = dispatchForms.get(key);
        if (currentForm) { nextForm.replaceWith(currentForm); }
      });
      var preserveView = typeof amqSignoffPreserveRows === "function" && amqSignoffPreserveRows(view, nextView);
      // A running launch and its open decision exist only in the current form.
      var launching = view.id === "new-team" && view.querySelector('[aria-busy="true"], .newteam-decisions:not([hidden])');
      if (!preserveView && !launching) { view.replaceWith(nextView); replacedNewTeam = replacedNewTeam || view.id === "new-team"; }
    });
    views = Array.prototype.slice.call(document.querySelectorAll("main#content > section.view"));
    writeAuthority = document.querySelector("[data-write-token]");
    writeToken = writeAuthority ? writeAuthority.dataset.writeToken : "";
    var currentContent = document.getElementById("content");
    var nextContent = page.document.getElementById("content");
    var notice = currentContent.querySelector("[data-answer-notice]");
    var nextNotice = nextContent.querySelector("[data-answer-notice]");
    if (nextNotice) {
      if (notice) { notice.replaceWith(nextNotice); }
      else { currentContent.prepend(nextNotice); }
    } else if (notice) { notice.remove(); }
    var currentNavigation = document.querySelector("nav.navigation");
    var nextNavigation = page.document.querySelector("nav.navigation");
    if (currentNavigation && nextNavigation) { currentNavigation.replaceWith(nextNavigation); }
    var beforeTime = document.getElementById("live-time"), afterTime = page.document.getElementById("live-time");
    if (beforeTime && afterTime) { beforeTime.replaceWith(afterTime); }
    var currentStale = document.querySelector(".snapshot-stale"), nextStale = page.document.querySelector(".snapshot-stale");
    if (currentStale && nextStale) { currentStale.replaceWith(nextStale); }
    ["freshness-window", "board-tasks", "model"].forEach(function (id) {
      var before = document.getElementById(id), after = page.document.getElementById(id);
      if (before && after) { before.replaceWith(after); }
    });
    document.body.dataset.defaultView = page.document.body.dataset.defaultView;
    document.body.dataset.answerHoldMs = page.document.body.dataset.answerHoldMs;
    snapshot = page.model;
    ownerOverlayCleared = false;
    document.title = page.document.title;
    var menuCount = document.getElementById("menu-count");
    var waitingCount = snapshot.inbox && snapshot.inbox.count || 0;
    if (menuCount) { menuCount.textContent = waitingCount || ""; }
    if (menuButton) { menuButton.setAttribute("aria-label", waitingCount ? "Menu, " + waitingCount + " waiting in Inbox" : "Menu"); }
    timeNode = document.getElementById("live-time");
    publishedAt = timeNode ? Date.parse(timeNode.dateTime) : NaN;
    confirmedAt = timeNode && timeNode.dataset.confirmed ? Date.parse(timeNode.dataset.confirmed) : publishedAt;
    staleNode = document.querySelector(".snapshot-stale");
    freshnessNode = document.getElementById("freshness-window");
    freshnessWindow = freshnessNode ? Number(freshnessNode.textContent) : Infinity;
    attachableTasks = new Map();
    (snapshot.catalogue || []).forEach(addTask);
    taskLabels = new Map();
    document.querySelectorAll("#board-tasks option").forEach(function (option) {
      if (attachableTasks.has(option.dataset.taskId)) { taskLabels.set(option.value, option.dataset.taskId); }
    });
    restoreOrderControls();
    if (replacedNewTeam) {
      startNewTeam();
      var teamResult = document.querySelector("#new-team .newteam-result");
      if (teamOutcome && teamResult && !teamResult.textContent) { teamResult.textContent = teamOutcome.textContent; teamResult.className = teamOutcome.className; }
    }
    restoreReplacedControls();
    restoreReplacedInbox(focusIndex, armedAnswers, deliveryStates);
    restoreContentState(true);
    function restoreDetailScroll() {
      if (detailScrollTop === null || !detailItemId) { return; }
      var nextDetail = document.querySelector("[data-team-detail]");
      var nextItem = nextDetail && !nextDetail.hidden ? nextDetail.querySelector("[data-team-detail-body] > [id]") : null;
      if (nextItem && nextItem.id === detailItemId) { nextDetail.scrollTop = detailScrollTop; }
    }
    restoreDetailScroll();
    restoreSnapshotScrollAnchor(scrollAnchor);
    // selectView also restores the saved viewport on the next turn.
    window.setTimeout(function () { restoreDetailScroll(); restoreSnapshotScrollAnchor(scrollAnchor); }, 0);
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
    if (window.amqInboxKeys && window.amqInboxKeys.pending()) { return true; }
    var rows = document.querySelectorAll("#inbox [data-question], #inbox [data-overrule], #inbox [data-tool-approval], #inbox [data-dialog-item]");
    if (Array.prototype.some.call(rows, function (row) {
      return row.dataset.armedOption || row.dataset.reselectRequired || row.dataset.dialogConfirm || row.dataset.gateConfirm || row.dataset.delivery === "holding" || row.dataset.delivery === "sending" ||
        (!row.dataset.delivery && !!row.querySelector('[data-audit-disposition][aria-pressed="true"]'));
    })) { return true; }
    return !!document.querySelector('[aria-busy="true"]');
  }
  function snapshotFormDirty() {
    return Array.prototype.some.call(document.querySelectorAll("input, textarea, select"), function (field) {
      // Restored view state and generated copy commands are not drafts.
      if (field.id === "include-older" || field.readOnly || field.disabled ||
          (field.classList && field.classList.contains("view-search"))) { return false; }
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
    if (!automatic) { return !!(window.amqInboxKeys && window.amqInboxKeys.pending()); }
    if (document.hidden || snapshotOwnerActionPending()) { return true; }
    if (document.querySelector("dialog[open], .card-sheet[open]") || document.querySelector("[data-folder-browser]:not([hidden])") || snapshotFormDirty()) { return true; }
    var selection = window.getSelection && window.getSelection();
    if (selection && selection.isCollapsed === false) { return true; }
    var focused = document.activeElement;
    if (focused && focused !== document.body && focused.closest &&
        focused.closest('main#content, nav.navigation')) { return true; }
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
      applyFreshPage(page, model);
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
      if (!response.ok) { throw new Error("read failed"); }
      return response.json();
    }).then(function (model) {
      if (typeof model.generated_at !== "string") { throw new Error("invalid snapshot"); }
      if (typeof model.generation === "number" && typeof snapshot.generation === "number" && model.generation < snapshot.generation) { return; }
      var publicationError = (model.sources || []).find(function (source) { return source.name === "board-state" && source.status === "degraded"; });
      var overlayChanged = ownerOverlayCleared || (model.overlay_revision || null) !== (snapshot.overlay_revision || null);
      if (overlayChanged) { clearOwnerOverlay(); }
      if (typeof model.stale !== "boolean" || !Number.isFinite(model.published_age_seconds)) { throw new Error("invalid freshness"); }
      var previousPublication = snapshot.published_at || snapshot.generated_at;
      var holdChanged = typeof model.answer_hold_ms === "number" && model.answer_hold_ms !== Number(document.body.dataset.answerHoldMs);
      var newer = overlayChanged || holdChanged || model.generation !== snapshot.generation || (model.published_at || model.generated_at) !== previousPublication || (model.confirmed_at || null) !== (snapshot.confirmed_at || null);
      if (newer && snapshotUpdateBlocked(automatic)) {
        deferSnapshot(model);
        if (publicationError) { stateError(true); stateText(publicationError.detail); }
        return;
      }
      if (publicationError) {
        if (!overlayChanged) { deferredSnapshot = null; setSnapshotUpdateWaiting(false); }
        if (overlayChanged) {
          return updateSnapshot(model, automatic).then(function () { stateError(true); stateText(publicationError.detail); });
        }
        stateError(true); stateText(publicationError.detail); return;
      }
      if (newer) { return updateSnapshot(model, automatic); }
      stateError(false); stateText("");
    }).catch(function () {
      stateError(true); stateText("Update failed. The board server did not answer.");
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
  window.addEventListener("pagehide", function () {
    if (typeof amqSignoffCancelAll === "function") { amqSignoffCancelAll(); }
  });
  window.setInterval(function () { return check(true); }, 15000);
  window.addEventListener("amq-hold-end", function () { return check(true); });
})();
