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
  var links = Array.prototype.slice.call(document.querySelectorAll("[data-view-link]"));
  var secondary = document.querySelector(".secondary-nav");
  var wide = window.matchMedia("(min-width: 960px)");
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
  function dispatchKey(form) {
    return [form.dataset.dispatchForm, form.dataset.item, form.dataset.session || "", form.dataset.expect || ""].join("\u0000");
  }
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
  // A fragment names a view (#view-inbox) or a record inside one, such as
  // an Inbox item the Needs-you attention line links to; a record opens its view.
  function hashTarget() {
    var id = "";
    try { id = decodeURIComponent(window.location.hash.slice(1)); } catch (e) { return null; }
    var node = id ? document.getElementById(id) : null;
    return node && !node.matches(".view") && node.closest(".view") ? node : null;
  }
  function selectView(focus, preserveScroll) {
    var requested = window.location.hash.replace(/^#view-/, "");
    var target = hashTarget();
    var teamRequested = false;
    try { teamRequested = decodeURIComponent(window.location.hash).indexOf("#team/") === 0; } catch (e) {}
    var chosen = target ? target.closest(".view") : views.find(function (view) { return view.dataset.view === requested || (teamRequested && view.dataset.view === "team"); });
    if (!chosen) { chosen = views.find(function (view) { return view.dataset.view === saved.view; }); }
    if (!chosen) { chosen = views.find(function (view) { return view.dataset.view === document.body.dataset.defaultView; }) || views[0]; }
    if (!chosen) { return; }
    current = chosen.dataset.view;
    root.setAttribute("data-view", current);
    views.forEach(function (view) { view.hidden = view !== chosen; });
    if (current === "team" && typeof window.amqRestoreTeamChat === "function") { window.amqRestoreTeamChat(chosen); }
    links.forEach(function (link) {
      if (current === "team" && link.dataset.viewLink === "team") { return; }
      if (link.dataset.viewLink === current) { link.setAttribute("aria-current", "page"); }
      else { link.removeAttribute("aria-current"); }
    });
    filter(chosen);
    placeSecondary();
    // The page decides its own scroll for every entry: a view address opens
    // at the top, a record fragment scrolls to its record. The browser
    // scrolls to a fragment's element before hashchange fires, and a young
    // document keeps retrying that jump, so the scroll is set here after
    // the view is shown and again on the next turn for the retries.
    if (!preserveScroll) { window.scrollTo(0, 0); }
    if (target && !preserveScroll) {
      keyboardNav = false;
      // A selected Team article starts below its shared title. Scroll the
      // view so a Projects, Roadmap, or Teams link never cuts off that title.
      if (target.matches(".team-session")) { target = target.closest(".view"); }
      if (target.matches(".card-sheet")) { target.open = true; }
      var disclosure = target.closest("details");
      if (disclosure) { disclosure.open = true; }
      var title = target.querySelector("h2") || target;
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
    var id = link.getAttribute("href").slice(1);
    if (window.location.hash !== "#" + id) { history.pushState(null, "", "#" + id); }
    if (event.detail === 0) { keyboardNav = true; }
    selectView(true);
  });
  window.addEventListener("popstate", function () { selectView(true); });
  window.addEventListener("hashchange", function () { selectView(true); });
  // The browser scrolls to the fragment after load, so the view opens from
  // the top once that scroll has happened.
  window.addEventListener("load", function () { window.setTimeout(function () { if (window.location.hash === "#view-" + current) { window.scrollTo(0, 0); document.body.setAttribute("tabindex", "-1"); document.body.focus({preventScroll: true}); document.body.removeAttribute("tabindex"); } }, 0); });
  document.addEventListener("toggle", function (event) { if (event.target.matches(".item-details")) { save(); } }, true);

  // Include older than 14 days folds the old Older-requests view into
  // Requests: one checkbox shows or hides its group.
  document.addEventListener("change", function (event) {
    if (!olderToggle || event.target !== olderToggle || !olderGroup) { return; }
    olderGroup.hidden = !olderToggle.checked;
    filter(olderGroup.closest(".view"));
    save();
  });
  // More is persistent content only for the selected desktop sidebar. The
  // default and every narrower viewport keep a dismissible top-bar menu.
  function sidebarActive() { return wide.matches && document.body.dataset.navigation === "sidebar"; }
  function placeSecondary(fromNavigationControl) {
    if (!secondary) { return; }
    var inside = fromNavigationControl === true || secondary.contains(document.activeElement);
    secondary.open = secondary.classList.contains("settings-nav") ? secondary.open : sidebarActive();
    if (!secondary.open && inside) { secondary.querySelector("summary").focus({preventScroll:true}); }
  }
  wide.addEventListener("change", placeSecondary);
  function closeMenu(focus) {
    if (sidebarActive() || !secondary || !secondary.open) { return false; }
    secondary.open = false;
    if (focus) { secondary.querySelector("summary").focus({preventScroll:true}); }
    return true;
  }
  document.addEventListener("click", function (event) { if (secondary && !secondary.contains(event.target)) { closeMenu(false); } });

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
    if (closeMenu(!!secondary && secondary.contains(document.activeElement))) { return; }
    sheets().forEach(function (sheet) { closeSheet(sheet, true); });
  });
  document.addEventListener("click", function (event) {
    var close = event.target.closest(".sheet-close");
    if (close) { closeSheet(close.closest(".card-sheet"), true); }
    if (!event.target.closest(".card-sheet")) {
      sheets().forEach(function (sheet) { closeSheet(sheet, false); });
    }
  });

  var theme = "system";
  try { theme = window.localStorage.getItem("amq-board-appearance") || theme; } catch (e) { /* use the system theme */ }
  function applyTheme(value) {
    if (value === "light" || value === "dark") { root.setAttribute("data-theme", value); }
    else { value = "system"; root.removeAttribute("data-theme"); }
    var appearance = document.getElementById("appearance");
    if (appearance) { appearance.value = value; }
  }
  applyTheme(theme);
  document.addEventListener("change", function (event) {
    if (!event.target.matches("#appearance")) { return; }
    applyTheme(event.target.value);
    try { window.localStorage.setItem("amq-board-appearance", event.target.value); } catch (e) { /* theme still applies to this view */ }
  });
  var placement = document.body.dataset.navigation || "top";
  try { placement = window.localStorage.getItem("amq-board-navigation") || placement; } catch (e) { /* use the top bar */ }
  function applyNavigation(value, fromControl) {
    if (value !== "sidebar") { value = "top"; }
    document.body.dataset.navigation = value;
    var navigation = document.getElementById("navigation");
    if (navigation) { navigation.value = value; }
    placeSecondary(fromControl);
  }
  applyNavigation(placement, false);
  document.addEventListener("change", function (event) {
    if (!event.target.matches("#navigation")) { return; }
    applyNavigation(event.target.value, true);
    try { window.localStorage.setItem("amq-board-navigation", event.target.value); } catch (e) { /* the choice still applies to this view */ }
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

  var timeNode = document.querySelector(".mast-gen time");
  var ageNode = document.getElementById("page-age");
  var sidebarAgeNode = document.getElementById("sidebar-page-age");
  var publishedAt = timeNode ? Date.parse(timeNode.dateTime) : NaN;
  var confirmedAt = timeNode && timeNode.dataset.confirmed ? Date.parse(timeNode.dataset.confirmed) : publishedAt;
  var staleNode = document.querySelector(".snapshot-stale");
  var freshnessNode = document.getElementById("freshness-window");
  // No bound from the server means no client timer: the page must not guess one.
  var freshnessWindow = freshnessNode ? Number(freshnessNode.textContent) : Infinity;
  function syncStaleOffset() {
    var height = sidebarAgeNode && staleNode && !staleNode.hidden ? staleNode.getBoundingClientRect().height : 0;
    root.style.setProperty("--snapshot-offset", height + "px");
  }
  if (staleNode && sidebarAgeNode) {
    window.addEventListener("resize", syncStaleOffset);
    if ("ResizeObserver" in window) { new ResizeObserver(syncStaleOffset).observe(staleNode); }
  }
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
    if (!ageNode || isNaN(publishedAt)) { return; }
    var publishedSeconds = Math.max(0, Date.now() - publishedAt) / 1000;
    var seconds = Math.max(0, Date.now() - confirmedAt) / 1000;
    var old = seconds > freshnessWindow;
    // This one class selects the template's whole current or stale
    // drawing. The timer owns no floor, station, health or age element.
    document.documentElement.classList.toggle("is-stale-snapshot", old);
    if (!old) { ageNode.textContent = " (" + (publishedSeconds < 60 ? "just now" : ageText(publishedSeconds * 1000) + " ago") + ")"; }
    if (sidebarAgeNode) { sidebarAgeNode.textContent = ageNode.textContent; }
    if (!staleNode) { return; }
    staleNode.hidden = !old;
    staleNode.textContent = old ? "STALE: published " + ageText(publishedSeconds * 1000) + " ago (" + timeNode.dateTime + "). Every number below is from then. Run amq-board sync." : "";
    syncStaleOffset();
  }
  syncStaleOffset(); tick(); window.setInterval(tick, 30000);
  if (!live) { return; }
  var restoreReplacedControls = function () {};
  var restoreReplacedInbox = function () {};
  var sendForms = new Map();
  var writeAuthority = document.querySelector("[data-write-token]");
  var writeToken = writeAuthority && writeAuthority.dataset ? writeAuthority.dataset.writeToken : "";
  // Reservation IDs are shared by sends, dispatch, and tool denials.
  function validActionId(id) { return typeof id === "string" && /^A-[0-9a-f]{8}-[0-9a-f]{12}$/.test(id); }
  function newActionId() {
    return "A-" + Math.floor(Date.now() / 60000).toString(16).padStart(8, "0") + "-" + Array.from(crypto.getRandomValues(new Uint8Array(6))).map(function (b) { return b.toString(16).padStart(2, "0"); }).join("");
  }
  var orders = document.getElementById("view-orders");
  if (orders && orders.dataset.writeToken) {
    orders.querySelectorAll("form").forEach(function (form) { form.hidden = false; });
  }
  if (writeAuthority) {
    document.addEventListener("submit", async function (event) {
      var form = event.target;
      if (!form.matches || !form.closest("#view-orders")) { return; }
      event.preventDefault();
      var button = form.querySelector("button");
      var status = form.querySelector('[role="status"]');
      if (button.disabled) { return; }
      if (Date.now() - confirmedAt > freshnessWindow * 1000) { status.textContent = "Update the board before changing standing orders."; return; }
      var add = form.hasAttribute("data-add-order");
      var payload = add ? {action: "add-order", text: form.elements.text.value} :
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
          status.textContent = add ? "Order added." : "Order withdrawn.";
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
      var slot = open.closest("tr").nextElementSibling;
      if (!panel || !slot) { return; }
      var form = panel.querySelector("form[data-model-change]");
      panel.hidden = !visible;
      open.setAttribute("aria-expanded", String(visible));
      if (form) { form.hidden = !visible; }
      var ask = panel.querySelector("[type=submit]");
      if (ask) { ask.hidden = !visible; }
      var notice = slot.querySelector("[data-model-request-state]");
      var response = slot.querySelector("[data-model-change-result]");
      slot.hidden = !visible && !notice && !response.textContent;
      if (visible && form) { form.querySelector("[data-model-target]").focus({preventScroll:true}); }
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
      return JSON.stringify([form.dataset.session || "", form.dataset.handle || "", form.dataset.currentModel || "", form.querySelector("[data-model-target]").value]);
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
          id: form.dataset.actionId || "", draft: draft};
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
        form.dataset.savedTarget = stored.target;
      }
      persistModel(form, false);
    }
    document.querySelectorAll("form[data-model-change]").forEach(function (form) {
      if (!form.querySelector("[data-model-target]")) { return; }
      var stored = readModel(form);
      if (stored.session !== undefined && (stored.session !== (form.dataset.session || "") || stored.handle !== form.dataset.handle)) { stored = {}; }
      if (typeof stored.current_model === "string") { form.dataset.currentModel = stored.current_model; }
      if (validActionId(stored.id) && typeof stored.target === "string") {
        form.dataset.actionId = stored.id;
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
      if (form.dataset.busy) { return; }
      var target = form.querySelector("[data-model-target]");
      var cell = form.closest('[data-model-change-area]');
      var output = cell.querySelector("[data-model-change-result]");
      function report(message, error) { output.hidden = !message; output.textContent = message; output.classList.toggle("is-error", error); say(message); }
      if (!target.value) { report("Choose a model alias declared by this team.", true); return; }
      if (form.dataset.draft !== undefined && modelSignature(form) !== form.dataset.draft) {
        delete form.dataset.actionId;
        form.dataset.currentModel = form.dataset.viewCurrentModel || "";
      }
      persistModel(form, false);
      if (!validActionId(form.dataset.actionId) && Date.now() - confirmedAt > freshnessWindow * 1000) { report("Update the published board first. Your choices are preserved.", true); return; }
      form.dataset.actionId = form.dataset.actionId || newActionId();
      form.dataset.draft = modelSignature(form);
      persistModel(form, true);
      form.dataset.busy = "true";
      var button = form.querySelector("[type=submit]");
      button.setAttribute("aria-busy", "true");
      form.querySelectorAll("button, select, textarea").forEach(function (node) { node.disabled = true; });
      var requested = target.value;
      var payload = {action: "model.change.request", action_id: form.dataset.actionId, handle: form.dataset.handle, kind: "question", model: target.value};
      if (form.dataset.session) { payload.session = form.dataset.session; }
      if (form.dataset.currentModel) { payload.current_model = form.dataset.currentModel; }
      report("Sending request…", false);
      try {
        var response = await fetch("actions", {method: "POST", headers: {"Content-Type": "application/json", "X-AMQ-Write-Token": writeToken}, body: JSON.stringify(payload)});
        var reply = await response.json().catch(function () { return null; });
        if (response.ok && reply && reply.id) {
          form.dataset.delivery = "sent";
          report("Requested " + requested + " from " + reply.recipient + ": " + reply.id + (reply.replayed ? " (saved result)" : "") + ". Model changes require new declared and reported model facts.", false);
          delete form.dataset.actionId;
          delete form.dataset.draft;
          clearModel(form);
          setModelToggle(modelToggleFor(form), false);
        } else if (reply && reply.indeterminate) {
          report("Result unknown. Inspect the saved thread after updating the board.", true);
        } else { report(reply && reply.reason || "No response. Retry the same request; the board prevents a duplicate send.", true); }
      } catch (_) { report("No response. Retry the same request; the board prevents a duplicate send.", true); }
      finally {
        delete form.dataset.busy;
        button.removeAttribute("aria-busy");
        form.querySelectorAll("button, select, textarea").forEach(function (node) { node.disabled = false; });
      }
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
            report((payload.action === "resume.session" ? "Reopen" : "Close") + " confirmed by AMQ. Updating the board…", false);
            try {
              var refreshed = await fetch("refresh", {cache: "no-store"});
              if (refreshed.ok) { window.location.reload(); return; }
            } catch (_) { /* the confirmed state will arrive at the next publication */ }
            report("AMQ confirmed the action. Click Refresh to read the new state.", false);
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
      if (validActionId(stored.id) && typeof stored.target === "string") { form.dataset.actionId = stored.id; form.dataset.savedTarget = stored.target; }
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
  var inbox = document.getElementById("view-inbox");
  if (inbox && inbox.dataset.writeToken) {
    var auditChoices = new WeakMap();
    var validAuditDispositions = ["agree", "false_alarm", "not_worth_it"];
    var content = document.getElementById("content");
    function rows() { return content.querySelectorAll("[data-question], [data-overrule], [data-tool-approval]"); }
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
    function controls(row) { return row.querySelectorAll("[data-option], [data-answer], [data-overrule-option], [data-audit-disposition], [data-audit-submit], [data-audit-decline], [data-gate-action], .own-words textarea"); }
    function disable(row, disabled) { controls(row).forEach(function (node) { node.disabled = disabled; }); }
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
      var button = event.target.closest("[data-option], [data-answer], [data-audit-submit], [data-audit-decline]");
      if (!button) { return; }
      var row = button.closest("[data-question]");
      if (!row || button.disabled || row.dataset.delivery || stale(row)) { return; }
      var payload = {action: "answer", item: row.dataset.question};
      if (button.hasAttribute("data-option")) { payload.option = button.dataset.option; }
      else if (button.hasAttribute("data-audit-submit")) {
        payload.context = auditContext(row);
        if (!payload.context) { result(row, "Choose a disposition for every finding.", "", true); return; }
      } else if (button.hasAttribute("data-audit-decline")) { payload.disposition = "declined"; }
      else {
        payload.text = row.querySelector(".own-words textarea").value;
        if (!payload.text.trim()) { result(row, "Enter an answer.", "", true); return; }
      }
      if (!navigator.onLine) {
        result(row, "Not sent: the board server did not answer. Nothing was sent.", "Try again, or copy the command from Details.", true);
        return;
      }
      row.dataset.delivery = "sending";
      disable(row, true);
      var label = button.textContent;
      button.textContent = "Sending…";
      button.setAttribute("aria-busy", "true");
      result(row, "Sending…", "", false);
      function uncertain(command) {
        row.dataset.delivery = "unconfirmed";
        var check = row.querySelector(".check-thread");
        if (command) { check.querySelector("input").value = command; check.querySelector("button").dataset.command = command; }
        check.querySelector("button").textContent = "Copy thread command (Run from the project folder)";
        check.hidden = false;
        result(row, "Delivery unconfirmed. Check the thread:", "", true);
      }
      try {
        var response = await fetch("actions", {method: "POST", headers: {"Content-Type": "application/json", "X-AMQ-Write-Token": writeToken}, body: JSON.stringify(payload)});
        var reply = await response.json();
        if (response.ok && reply.id) {
          row.dataset.delivery = "sent";
          row.querySelectorAll(".options, .own-words, .audit-choices, .audit-batch-actions").forEach(function (node) { node.hidden = true; });
          var clock = new Date().toLocaleTimeString([], {hour: "2-digit", minute: "2-digit", hour12: false});
          var answer = payload.context ? "review dispositions" : (payload.disposition || payload.option || payload.text);
          result(row, "Sent to " + reply.recipient + ": " + answer + ". " + clock + ".", "It moves to Answered at the next update.", false);
        } else if (response.status >= 400 && response.status < 500 && reply.reason) {
          delete row.dataset.delivery;
          disable(row, false);
          result(row, "Not sent: " + reply.reason + ".", "Details has the command to send it yourself.", true);
        } else { uncertain(reply.check_thread); }
      } catch (_) { uncertain(); }
      finally { button.textContent = label; button.removeAttribute("aria-busy"); }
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
    restoreReplacedInbox = function () {
      rows().forEach(function (row) {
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
        row.querySelectorAll("[data-option], [data-overrule-option], [data-audit-disposition], [data-audit-submit], [data-audit-decline], [data-gate-action]").forEach(function (node) { node.hidden = false; });
        stale(row);
      });
    };
    restoreReplacedInbox();
    window.setInterval(function () { rows().forEach(function (row) { if (!row.dataset.delivery) { stale(row); } }); }, 30000);
  }
  var states = Array.prototype.slice.call(document.querySelectorAll("#live-state, #sidebar-live-state"));
  var refreshButtons = Array.prototype.slice.call(document.querySelectorAll("#refresh, #sidebar-refresh"));
  function stateText(value) { states.forEach(function (node) { node.textContent = value; }); }
  function stateError(value) { states.forEach(function (node) { node.classList.toggle("is-error", value); }); }
  function refreshBusy(value) {
    refreshButtons.forEach(function (button) {
      button.disabled = value;
      if (value) { button.setAttribute("aria-busy", "true"); }
      else { button.removeAttribute("aria-busy"); }
    });
  }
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
          (nextModel.confirmed_at || null) !== (expected.confirmed_at || null)) {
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
    var currentOrders = document.getElementById("view-orders");
    if (currentOrders) { currentOrders.querySelectorAll("form").forEach(function (form) { form.hidden = false; }); }
  }
  function applyFreshPage(page) {
    var currentViews = Array.prototype.slice.call(document.querySelectorAll("main#content > section.view"));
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
      view.replaceWith(nextView);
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
    [".mast-gen time", ".sidebar-meta time"].forEach(function (selector) {
      var before = document.querySelector(selector), after = page.document.querySelector(selector);
      if (before && after) { before.replaceWith(after); }
    });
    var health = document.querySelector(".fleet-health"), nextHealth = page.document.querySelector(".fleet-health");
    if (health && nextHealth) { health.replaceWith(nextHealth); }
    else if (nextHealth && !health) { document.querySelector(".mast").appendChild(nextHealth); }
    else if (health) { health.remove(); }
    var currentStale = document.querySelector(".snapshot-stale"), nextStale = page.document.querySelector(".snapshot-stale");
    if (currentStale && nextStale) { currentStale.replaceWith(nextStale); }
    ["freshness-window", "board-tasks", "model"].forEach(function (id) {
      var before = document.getElementById(id), after = page.document.getElementById(id);
      if (before && after) { before.replaceWith(after); }
    });
    document.body.dataset.defaultView = page.document.body.dataset.defaultView;
    snapshot = page.model;
    secondary = document.querySelector(".secondary-nav");
    timeNode = document.querySelector(".mast-gen time");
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
    restoreReplacedControls();
    restoreReplacedInbox();
    restoreContentState(true);
    tick();
    stateError(false);
    stateText("");
  }
  function updateSnapshot(model) {
    stateError(false); stateText("Updating snapshot…");
    return freshPage(model).then(function (page) { applyFreshPage(page, model); });
  }
  var checking = false;
  function check() {
    if (checking) { return Promise.resolve(); }
    checking = true;
    return fetch("pane.json", {cache:"no-store"}).then(function (response) {
      if (!response.ok) { throw new Error("read failed"); }
      return response.json();
    }).then(function (model) {
      if (typeof model.generated_at !== "string") { throw new Error("invalid snapshot"); }
      var publicationError = (model.sources || []).find(function (source) { return source.name === "board-state" && source.status === "degraded"; });
      if (publicationError) { stateError(true); stateText(publicationError.detail); return; }
      if (typeof model.stale !== "boolean" || !Number.isFinite(model.published_age_seconds)) { throw new Error("invalid freshness"); }
      var previousPublication = snapshot.published_at || snapshot.generated_at;
      var newer = model.generation !== snapshot.generation || (model.published_at || model.generated_at) !== previousPublication || (model.confirmed_at || null) !== (snapshot.confirmed_at || null);
      if (newer) { return updateSnapshot(model); }
      stateError(false); stateText("");
    }).catch(function () {
      stateError(true); stateText("Refresh failed. Showing the existing snapshot.");
    }).finally(function () { checking = false; });
  }
  refreshButtons.forEach(function (button) { button.addEventListener("click", function () {
    refreshBusy(true); stateError(false); stateText("Checking for updates…");
    fetch("refresh", {cache:"no-store"}).then(function (response) {
      if (!response.ok) { throw new Error("refresh failed"); }
      return response.json();
    }).then(function () {
      stateText("");
      return check();
    }).catch(function () {
      stateError(true); stateText("Refresh failed. Showing the existing snapshot.");
    }).finally(function () { refreshBusy(false); });
  }); });
  window.setInterval(check, 15000);
})();
