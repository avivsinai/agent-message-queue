(function () {
  "use strict";
  function element(tag, className, text) {
    var node = document.createElement(tag);
    if (className) { node.className = className; }
    if (text !== undefined) { node.textContent = text; }
    return node;
  }
  function seat(face, teamName, coordinator) {
    var node = element("span", "team-org-node station-" + face.state);
    node.id = "team-org-" + face.session + "-" + face.handle;
    node.draggable = false;
    node.setAttribute("data-team-org-node", "");
    node.setAttribute("data-handle", face.handle);
    node.setAttribute("data-session", face.session);
    node.setAttribute("data-state", face.state);
    node.setAttribute("data-waiting-count", String(face.waiting_count));
    if (teamName) { node.append(element("span", "team-org-lead-team", teamName)); }
    var button = element("button", "team-org-card-open");
    button.type = "button";
    button.id = node.id + "-open";
    button.setAttribute("data-team-org-open", "");
    button.setAttribute("data-team-session", face.session);
    button.setAttribute("data-team-handle", face.handle);
    button.setAttribute("aria-expanded", "false");
    button.setAttribute("aria-label", coordinator ? "Open coordinator details" : "Open " + face.handle + " team details");
    if (teamName) { button.setAttribute("data-team-org-lead", ""); }
    if (coordinator) { button.setAttribute("data-team-org-coordinator", ""); }
    var text = element("span", "team-org-card-text");
    text.append(
      element("span", "team-org-handle", face.handle),
      document.createTextNode(" · "),
      element("span", "team-org-model", face.model_label || face.model || "model not recorded"),
      document.createTextNode(" — "),
      element("span", "team-org-state", face.state_word),
      document.createTextNode(" — "),
      element("span", "team-org-waiting", String(face.waiting_count) + (face.waiting_count === 1 ? " question" : " questions")),
      document.createTextNode(" — "),
      element("span", "team-org-prompt", face.prompt_note || "prompt state not reported")
    );
    node.append(text, button);
    if (face.html_target) {
      var target = element("a", "team-org-target", waiting(face) ? "Inbox" : "Floor");
      target.setAttribute("href", "#" + face.html_target);
      target.setAttribute("data-handle", face.handle);
      target.setAttribute("data-session", face.session);
      node.append(target);
    }
    return node;
  }
  function waiting(face) { return !!face && face.waiting_count > 0; }
  function anyWaiting(faces) { return (faces || []).some(waiting); }
  function seats(faces, teamName) {
    var lastWait = -1;
    (faces || []).forEach(function (face, index) { if (waiting(face)) { lastWait = index; } });
    return (faces || []).map(function (face, index) {
      var item = element("li");
      if (waiting(face)) { item.setAttribute("data-team-org-waits", "true"); }
      if (index < lastWait) { item.setAttribute("data-team-org-path", "true"); }
      item.append(seat(face, teamName));
      return item;
    });
  }
  function group(label, faces, className, teamName) {
    if (!faces || !faces.length) { return null; }
    var item = element("li", className);
    if (anyWaiting(faces)) { item.setAttribute("data-team-org-waits", "true"); }
    item.append(element("span", "team-org-role", label));
    var list = element("ul");
    seats(faces, teamName).forEach(function (entry) { list.append(entry); });
    item.append(list);
    return item;
  }
  function team(face) {
    var item = element("li", "team-org-team");
    item.setAttribute("data-team-org-session", face.session);
    var members = (face.leads || []).concat(face.consultants || [], face.coders || [], face.others || []);
    if (anyWaiting(members)) { item.setAttribute("data-team-org-waits", "true"); }
    if ((face.leads || []).length !== 1 || face.lead_note) {
      var nameWrap = element("span", "team-org-name-wrap");
      nameWrap.append(element("span", "team-org-name", face.name));
      var name = element("button", "team-org-name-toggle");
      name.type = "button";
      name.setAttribute("aria-label", "Open " + face.name + " team details");
      name.id = "team-org-" + face.session + "-team:name-open";
      name.setAttribute("data-team-org-open", "");
      name.setAttribute("data-team-session", face.session);
      name.setAttribute("data-team-handle", "");
      name.setAttribute("data-team-org-lead", "");
      name.setAttribute("aria-expanded", "false");
      nameWrap.append(name);
      item.append(nameWrap);
    }
    if (face.record_read_error) {
      var error = element("p", "read-error", "record unreadable; hierarchy unavailable.");
      error.setAttribute("data-team-org-error", "");
      item.append(error);
      return item;
    }
    var branches = element("ul");
    if (face.lead_note) { branches.append(element("li", "team-org-missing", face.lead_note)); }
    if (face.seat_note) { branches.append(element("li", "team-org-missing", face.seat_note)); }
    var groups = [group("Team lead", face.leads, "team-org-leads", (face.leads || []).length === 1 && !face.lead_note ? face.name : ""),
      group("Consultants", face.consultants, "team-org-consultants"),
      group("Coders", face.coders, "team-org-coders"),
      group("Role not declared", face.others, "team-org-others")].filter(Boolean);
    var lastWaitGroup = -1;
    groups.forEach(function (entry, index) { if (entry.getAttribute("data-team-org-waits")) { lastWaitGroup = index; } });
    groups.forEach(function (entry, index) {
      if (index < lastWaitGroup) { entry.setAttribute("data-team-org-path", "true"); }
      branches.append(entry);
    });
    item.append(branches);
    return item;
  }
  function uniqueSeats(model) {
    var seen = {}, result = [];
    function add(face) {
      if (!face) { return; }
      var key = face.session + "/" + face.handle;
      if (seen[key]) { return; }
      seen[key] = true;
      result.push(face);
    }
    add(model.root);
    model.teams.forEach(function (face) {
      [face.leads, face.consultants, face.coders, face.others].forEach(function (faces) {
        (faces || []).forEach(add);
      });
    });
    return result;
  }
  function renderSummary(model, view) {
    var seats = uniqueSeats(model.team_org), waiting = 0, running = 0, unreadable = 0, words = [];
    seats.forEach(function (face) {
      waiting += face.waiting_count;
      if (face.state_word === "running") { running += 1; }
      if (face.state_word && words.indexOf(face.state_word) < 0) { words.push(face.state_word); }
    });
    model.team_org.teams.forEach(function (face) { if (face.record_read_error) { unreadable += 1; } });
    var summary = view.querySelector("[data-team-org-summary]");
    if (summary) {
      var text = seats.length + (seats.length === 1 ? " agent in " : " agents in ") + model.team_org.teams.length + (model.team_org.teams.length === 1 ? " team. " : " teams. ");
      var questionNote = model.team_org.question_note || "";
      var waitText = (questionNote ? "at least " : "") + (waiting === 1 ? "1 question waits for you" : waiting + " questions wait for you");
      if (unreadable) { waitText += " in readable teams"; }
      text += waitText + ", " + running + " running.";
      if (unreadable) {
        text += " " + unreadable + (unreadable === 1 ? " team unreadable; its questions are not counted." : " teams unreadable; their questions are not counted.");
      }
      if (questionNote) { text += " " + questionNote; }
      summary.textContent = text;
    }
    var legend = view.querySelector("[data-team-org-legend]");
    if (legend) {
      legend.textContent = "";
      words.forEach(function (word) { legend.append(element("span", "team-org-legend-item", word)); });
      var teamWaits = model.team_org.teams.some(function (face) {
        return anyWaiting((face.leads || []).concat(face.consultants || [], face.coders || [], face.others || []));
      });
      if (teamWaits) { legend.append(element("span", "team-org-legend-item team-org-legend-path", "path to who waits for you")); }
    }
  }
  var teamPanel = {node:null, home:null, next:null, card:null, session:"", handle:"", route:"", coordinator:false, active:false, closed:false};
  var boundTeamPanel = null, boundTeamPanelIndex = null;
  function teamPanelParts(view) {
    return {workspace:view.querySelector("[data-team-workspace]"), panel:view.querySelector("[data-team-detail]"), body:view.querySelector("[data-team-detail-body]")};
  }
  function moveTeamPanelNode(node, parent, next) {
    if (window.amqMoveTeamChat) { window.amqMoveTeamChat(node, parent, next || null); return; }
    parent.insertBefore(node, next || null);
  }
  function restoreTeamPanelNode() {
    if (teamPanel.node && teamPanel.home) {
      var next = teamPanel.next && teamPanel.next.parentElement === teamPanel.home ? teamPanel.next : null;
      moveTeamPanelNode(teamPanel.node, teamPanel.home, next);
      if (teamPanel.node.hasAttribute("data-team-coordinator") || teamPanel.node.hasAttribute("data-team-list-panel")) { teamPanel.node.hidden = true; }
      var homeView = teamPanel.home.closest(".view");
      if (homeView) { Array.prototype.forEach.call(homeView.querySelectorAll(".team-session"), function (article) { article.hidden = article.id !== teamPanel.route; }); }
    }
    teamPanel.node = null;
    teamPanel.home = null;
    teamPanel.next = null;
  }
  function teamArticleID(session) { return "team/" + (session === "" ? "base" : session); }
  function openTeamPanel(view, session, handle, card, coordinator) {
    var parts = teamPanelParts(view);
    if (!parts.panel || !parts.body) { return; }
    var target = coordinator ? "team-coordinator" : teamArticleID(session);
    if (card && card.getAttribute("data-team-panel-id")) { target = card.getAttribute("data-team-panel-id"); }
    var previousID = teamPanel.node ? teamPanel.node.id : "";
    if (teamPanel.node && teamPanel.node.id !== target) { restoreTeamPanelNode(); }
    var node = document.getElementById(target);
    if (!node) {
      parts.panel.hidden = true;
      if (parts.workspace) { parts.workspace.classList.remove("is-panel-open"); }
      return;
    }
    if (teamPanel.node !== node) {
      teamPanel.node = node;
      teamPanel.home = node.parentElement;
      teamPanel.next = node.nextSibling;
    }
    Array.prototype.forEach.call(view.querySelectorAll(".team-session"), function (article) { article.hidden = article !== node; });
    node.hidden = false;
    parts.panel.hidden = false;
    if (parts.workspace) { parts.workspace.classList.add("is-panel-open"); }
    if (node.parentElement !== parts.body) { moveTeamPanelNode(node, parts.body, null); }
    if (previousID !== node.id) { parts.panel.scrollTop = 0; }
    node.setAttribute("tabindex", "-1");
    if (teamPanel.card) { teamPanel.card.setAttribute("aria-expanded", "false"); }
    teamPanel.card = card || null;
    if (teamPanel.card) {
      teamPanel.card.setAttribute("aria-expanded", "true");
      teamPanel.card.setAttribute("aria-controls", node.id);
    }
    Array.prototype.forEach.call(view.querySelectorAll("[data-team-agent]"), function (agent) {
      var selected = node.contains(agent) && !!handle && agent.getAttribute("data-team-agent") === handle;
      agent.classList.toggle("is-selected", selected);
      if (selected) { agent.setAttribute("aria-current", "true"); }
      else { agent.removeAttribute("aria-current"); }
    });
    teamPanel.session = session;
    teamPanel.handle = handle;
    teamPanel.coordinator = coordinator;
    teamPanel.active = true;
    teamPanel.closed = false;
    return node;
  }
  function closeTeamPanel(view, restoreFocus) {
    var card = teamPanel.card;
    if (card) { card.setAttribute("aria-expanded", "false"); }
    restoreTeamPanelNode();
    var parts = teamPanelParts(view);
    if (parts.panel) { parts.panel.hidden = true; }
    if (parts.workspace) { parts.workspace.classList.remove("is-panel-open"); }
    teamPanel.closed = true;
    teamPanel.session = "";
    teamPanel.handle = "";
    teamPanel.coordinator = false;
    teamPanel.active = false;
    teamPanel.card = null;
    if (restoreFocus && card) { card.focus(); }
  }
  function teamPanelRouteArticle(view) {
    if (view.dataset && typeof view.dataset.teamSelected === "string") {
      if (!view.dataset.teamSelected) { return null; }
      var chosen = document.getElementById(view.dataset.teamSelected);
      return chosen && chosen.closest(".view") === view ? chosen : null;
    }
    var id = "";
    try { id = decodeURIComponent(window.location.hash.slice(1)); } catch (e) { return null; }
    if (id.indexOf("team/") === 0) {
      var requested = document.getElementById(id);
      return requested && requested.closest(".view") === view ? requested : null;
    }
    var selected = Array.prototype.filter.call(view.querySelectorAll(".team-session"), function (article) { return !article.hidden; })[0];
    if (!selected && teamPanel.coordinator && teamPanel.route) { selected = document.getElementById(teamPanel.route); }
    return selected || null;
  }
  var teamListFilter = "all";
  function applyTeamListFilter(container, kind) {
    var buttons = Array.prototype.slice.call(container.querySelectorAll("[data-team-list-filter]"));
    var valid = buttons.some(function (button) { return button.getAttribute("data-team-list-filter") === kind; });
    teamListFilter = valid ? kind : "all";
    buttons.forEach(function (button) { button.setAttribute("aria-pressed", String(button.getAttribute("data-team-list-filter") === teamListFilter)); });
    var shown = 0;
    Array.prototype.forEach.call(container.querySelectorAll("[data-team-list-row]"), function (row) {
      var groups = " " + (row.getAttribute("data-team-list-groups") || "") + " ";
      var visible = teamListFilter === "all" || groups.indexOf(" " + teamListFilter + " ") >= 0;
      row.hidden = !visible;
      if (visible) { shown++; }
    });
    var empty = container.querySelector("[data-team-list-empty]");
    if (empty) { empty.hidden = shown !== 0; }
    var table = container.querySelector("[data-team-list-table]");
    if (table) { table.hidden = shown === 0; }
  }
  function syncTeamPanel(view) {
    var selected = teamPanelRouteArticle(view), route = selected ? selected.id : "";
    if (route !== teamPanel.route) {
      teamPanel.route = route;
      teamPanel.closed = false;
      teamPanel.session = "";
      teamPanel.handle = "";
      teamPanel.coordinator = false;
      teamPanel.active = false;
    }
    var parts = teamPanelParts(view), canvas = canvasParts(view), active = teamPanelInputActive(canvas), listSurface = active && canvas.container.classList.contains("is-list");
    var cards = Array.prototype.slice.call(view.querySelectorAll("[data-team-org-open]")).filter(function (entry) {
      if (entry.hasAttribute("data-team-list-row")) { return false; }
      var inList = !!entry.closest("[data-team-list]");
      return !active || (listSurface ? inList : !inList);
    }), coordinatorSection = view.querySelector("[data-team-coordinator]");
    if (!active) {
      cards.forEach(function (card) { card.hidden = true; card.disabled = false; card.removeAttribute("aria-expanded"); card.removeAttribute("aria-controls"); });
      restoreTeamPanelNode();
      if (coordinatorSection) { coordinatorSection.hidden = false; }
      if (parts.panel) { parts.panel.hidden = true; }
      if (parts.workspace) { parts.workspace.classList.remove("is-panel-open"); }
      return;
    }
    cards.forEach(function (card) { card.hidden = false; card.disabled = false; card.setAttribute("aria-expanded", "false"); });
    if (coordinatorSection && (!teamPanel.node || !teamPanel.node.hasAttribute("data-team-coordinator"))) { coordinatorSection.hidden = true; }
    if (teamPanel.closed) { return; }
    if (teamPanel.active) {
      var card = cards.filter(function (entry) { return teamPanel.coordinator ? entry.hasAttribute("data-team-org-coordinator") : entry.getAttribute("data-team-session") === teamPanel.session && entry.getAttribute("data-team-handle") === teamPanel.handle; })[0];
      openTeamPanel(view, teamPanel.session, teamPanel.handle, card, teamPanel.coordinator);
    } else if (selected) {
      var session = selected.dataset.teamSession;
      var lead = cards.filter(function (entry) { return entry.getAttribute("data-team-session") === session && entry.hasAttribute("data-team-org-lead"); })[0];
      openTeamPanel(view, session, lead ? lead.getAttribute("data-team-handle") || "" : "", lead, false);
    }
  }
  function bindTeamPanel(view) {
    var parts = teamPanelParts(view), index = view.querySelector(".team-index");
    if (index && boundTeamPanelIndex !== index) {
      boundTeamPanelIndex = index;
      index.addEventListener("click", function (event) {
        if (!canvasActive(canvasParts(view))) { return; }
        var link = event.target.closest("a");
        if (!link) { return; }
        var href = "";
        try { href = decodeURIComponent(link.getAttribute("href")); } catch (e) { return; }
        if (href !== "#" + teamPanel.route) { return; }
        var selected = teamPanelRouteArticle(view);
        if (!selected) { return; }
        var session = selected.dataset.teamSession;
        var lead = Array.prototype.filter.call(view.querySelectorAll("[data-team-org-open]"), function (entry) { return entry.getAttribute("data-team-session") === session && entry.hasAttribute("data-team-org-lead"); })[0];
        var node = openTeamPanel(view, session, lead ? lead.getAttribute("data-team-handle") || "" : "", lead, false);
        if (node && node.focus) { node.focus({preventScroll:true}); }
      });
    }
    if (!parts.panel || boundTeamPanel === parts.panel) { return; }
    boundTeamPanel = parts.panel;
    var close = parts.panel.querySelector("[data-team-detail-close]");
    if (!close) {
      close = document.createElement("button");
      close.type = "button";
      close.className = "btn small ghost";
      close.setAttribute("data-team-detail-close", "");
      close.textContent = "Close";
      parts.panel.querySelector(".team-detail-bar").appendChild(close);
    }
    parts.panel.addEventListener("click", function (event) {
      if (event.target.closest("[data-team-detail-close]")) { closeTeamPanel(view, true); }
    });
    parts.panel.addEventListener("keydown", function (event) {
      if (event.key !== "Escape") { return; }
      if (event.target.matches("[data-owner-send-text]") && event.target.value.trim()) { return; }
      event.preventDefault();
      closeTeamPanel(view, true);
    });
  }
  window.amqSyncTeamPanel = syncTeamPanel;
  var canvasState = {k:1, anchor:null, dx:24, dy:24, mode:"canvas"};
  var canvasModeLoaded = false, canvasInitialized = false, canvasLayout = null, anchorFrame = null;
  var boundCanvasContainer = null, boundCanvasFrame = null, boundCanvasParts = null;
  var canvasDrag = null, suppressCanvasClick = false, canvasWheel = null;
  var canvasPinch = null, canvasTouches = {};
  function canvasParts(view) {
    return {container:view.querySelector(".team-org"), tree:view.querySelector("[data-team-org-tree]"),
      frame:view.querySelector("[data-team-org-frame]"), stage:view.querySelector("[data-team-org-stage]"),
      edges:view.querySelector("[data-team-org-edges]"), percent:view.querySelector("[data-team-org-percent]")};
  }
  function canvasActive(parts) {
    if (!parts || !parts.container || !parts.frame || !parts.container.classList.contains("is-canvas")) { return false; }
    var overflow = window.getComputedStyle(parts.frame).overflow;
    return overflow === "clip" || overflow === "hidden";
  }
  function teamPanelInputActive(parts) {
    if (canvasActive(parts)) { return true; }
    if (!parts || !parts.container || !parts.container.classList.contains("is-list")) { return false; }
    var list = parts.container.querySelector("[data-team-list]");
    return !!list && !list.hidden && window.getComputedStyle(list).display !== "none";
  }
  function loadCanvasMode(model) {
    if (canvasModeLoaded) { return; }
    canvasModeLoaded = true;
    try {
      var saved = window.sessionStorage.getItem("amq-board-ui:" + (model.dir || "") + ":team-chart");
      if (saved === "list" || saved === "canvas") { canvasState.mode = saved; }
    } catch (e) { /* storage is optional */ }
  }
  function saveCanvasMode(model) {
    try { window.sessionStorage.setItem("amq-board-ui:" + (model.dir || "") + ":team-chart", canvasState.mode); } catch (e) { /* storage is optional */ }
  }
  function clamp(value, low, high) { return Math.max(low, Math.min(high, value)); }
  function canvasCardScreen(card) {
    return {x:(card.x + card.width / 2) * canvasState.k + canvasState.dx, y:(card.y + card.height / 2) * canvasState.k + canvasState.dy};
  }
  function rememberCanvasAnchor() {
    if (!canvasLayout || !canvasLayout.cards.length) { return; }
    var active = document.activeElement, selected = null, best = Infinity;
    canvasLayout.cards.forEach(function (card) {
      if (selected) { return; }
      if (card.node === active || card.node.contains(active)) { selected = card; }
    });
    if (!selected) {
      var center = {x:canvasLayout.frame.clientWidth / 2, y:canvasLayout.frame.clientHeight / 2};
      canvasLayout.cards.forEach(function (card) {
        var point = canvasCardScreen(card), distance = Math.pow(point.x - center.x, 2) + Math.pow(point.y - center.y, 2);
        if (distance < best) { best = distance; selected = card; }
      });
    }
    if (selected) {
      canvasState.anchor = {session:selected.session, handle:selected.handle};
      anchorFrame = canvasCardScreen(selected);
    }
  }
  function applyCanvasTransform(parts, remember) {
    if (!canvasLayout || !parts.frame) { return; }
    var width = canvasLayout.width * canvasState.k, height = canvasLayout.height * canvasState.k;
    var frameWidth = parts.frame.clientWidth, frameHeight = parts.frame.clientHeight;
    canvasState.dx = clamp(canvasState.dx, width + 48 <= frameWidth ? 24 : frameWidth - width - 24, width + 48 <= frameWidth ? frameWidth - width - 24 : 24);
    canvasState.dy = clamp(canvasState.dy, height + 48 <= frameHeight ? 24 : frameHeight - height - 24, height + 48 <= frameHeight ? frameHeight - height - 24 : 24);
    parts.stage.style.transform = "translate(" + canvasState.dx + "px," + canvasState.dy + "px) scale(" + canvasState.k + ")";
    parts.frame.scrollLeft = 0;
    parts.frame.scrollTop = 0;
    if (parts.percent) { parts.percent.textContent = Math.round(canvasState.k * 100) + "%"; }
    canvasLayout.frame = parts.frame;
    if (remember !== false) { rememberCanvasAnchor(); }
  }
  function fitCanvas(parts, initial) {
    if (!canvasLayout) { return; }
    var width = parts.frame.clientWidth - 48, height = parts.frame.clientHeight - 48;
    if (initial) {
      canvasState.k = clamp(Math.min(1, width / canvasLayout.width), 0.75, 2);
      canvasState.dx = 24;
      canvasState.dy = 24;
      applyCanvasTransform(parts, true);
      return;
    }
    canvasState.k = clamp(Math.min(width / canvasLayout.width, height / canvasLayout.height), 0.5, 2);
    canvasState.dx = (parts.frame.clientWidth - canvasLayout.width * canvasState.k) / 2;
    canvasState.dy = (parts.frame.clientHeight - canvasLayout.height * canvasState.k) / 2;
    applyCanvasTransform(parts, false);
    canvasState.anchor = null;
    anchorFrame = null;
  }
  function zoomCanvas(parts, factor, x, y) {
    if (!canvasLayout || !canvasActive(parts)) { return; }
    var previous = canvasState.k, next = clamp(previous * factor, 0.5, 2);
    canvasState.k = next;
    canvasState.dx = x - (x - canvasState.dx) * next / previous;
    canvasState.dy = y - (y - canvasState.dy) * next / previous;
    applyCanvasTransform(parts, true);
  }
  function canvasOffset(node, tree, positions) {
    var x = 0, y = 0, current = node, top = null;
    while (current && current !== tree) {
      x += current.offsetLeft || 0;
      y += current.offsetTop || 0;
      if (current.classList && (current.classList.contains("team-org-root") || current.classList.contains("team-org-team"))) { top = current; }
      current = current.offsetParent;
    }
    positions.forEach(function (position) { if (position.node === top) { x += position.x; y += position.y; } });
    return {x:x, y:y};
  }
  function addCanvasEdge(parts, horizontal, x, y, length, waits) {
    if (length < 1) { return; }
    var edge = element("span", horizontal ? "team-org-edge team-org-edge-h" : "team-org-edge team-org-edge-v");
    if (waits) { edge.setAttribute("data-team-org-waits", "true"); }
    edge.style.setProperty("--x", x + "px");
    edge.style.setProperty("--y", y + "px");
    edge.style.setProperty(horizontal ? "--w" : "--h", length + "px");
    parts.edges.append(edge);
  }
  function connectCanvas(parts, from, to, waits) {
    var middle = (from.y + to.y) / 2;
    addCanvasEdge(parts, false, from.x, Math.min(from.y, middle), Math.abs(middle - from.y), waits);
    addCanvasEdge(parts, true, Math.min(from.x, to.x), middle, Math.abs(to.x - from.x), waits);
    addCanvasEdge(parts, false, to.x, Math.min(middle, to.y), Math.abs(to.y - middle), waits);
  }
  function layoutCanvas(parts) {
    if (!parts.frame || !parts.stage || !parts.edges || !canvasActive(parts) || !parts.frame.clientWidth) { canvasLayout = null; return; }
    var root = parts.tree.querySelector(".team-org-root"), teams = Array.prototype.slice.call(parts.tree.querySelectorAll("[data-team-org-session]"));
    var items = [];
    if (root) { items.push({node:root, width:260, x:24, y:24}); }
    var rootHeight = root ? root.offsetHeight : 0;
    teams.forEach(function (team) {
      var width = 520;
      team.style.setProperty("--team-width", width + "px");
      items.push({node:team, width:width, x:0, y:root ? rootHeight + 72 : 24});
    });
    var heights = items.map(function (item) { return item.node.offsetHeight; });
    var x = 24, stageWidth = 0, stageHeight = 0;
    items.forEach(function (item, index) {
      item.height = heights[index];
      if (!root || index) { item.x = x; x = item.x + item.width + 40; }
      item.node.style.setProperty("--x", item.x + "px");
      item.node.style.setProperty("--y", item.y + "px");
      stageWidth = Math.max(stageWidth, item.x + item.width + 24);
      stageHeight = Math.max(stageHeight, item.y + item.height + 24);
    });
    parts.edges.textContent = "";
    var cards = Array.prototype.slice.call(parts.tree.querySelectorAll("[data-team-org-node]")).map(function (node) {
      var point = canvasOffset(node, parts.tree, items);
      return {node:node, session:node.getAttribute("data-session"), handle:node.getAttribute("data-handle"),
        x:point.x, y:point.y, width:node.offsetWidth, height:node.offsetHeight, waits:Number(node.getAttribute("data-waiting-count")) > 0};
    });
    if (root) {
      var rootCard = cards.filter(function (card) { return root.contains(card.node); })[0];
      teams.forEach(function (team) {
        var position = items.filter(function (item) { return item.node === team; })[0];
        if (rootCard && position) {
          var leads = cards.filter(function (card) { return team.contains(card.node) && card.node.closest(".team-org-leads"); });
          var lead = leads.length === 1 && !team.querySelector(".team-org-name") ? leads[0] : null;
          var target = lead ? {x:lead.x + lead.width / 2, y:lead.y + lead.height / 2} : {x:position.x + position.width / 2, y:position.y};
          connectCanvas(parts, {x:rootCard.x + rootCard.width / 2, y:rootCard.y + rootCard.height}, target, team.getAttribute("data-team-org-waits") === "true");
        }
      });
    }
    teams.forEach(function (team) {
      var position = items.filter(function (item) { return item.node === team; })[0];
      var leads = cards.filter(function (card) { return team.contains(card.node) && card.node.closest(".team-org-leads"); });
      var lead = leads.length === 1 && !team.querySelector(".team-org-name") ? leads[0] : null;
      cards.forEach(function (card) {
        if (!team.contains(card.node) || card === lead) { return; }
        var from = lead ? {x:lead.x + lead.width / 2, y:lead.y + lead.height / 2} : {x:position.x + position.width / 2, y:position.y};
        connectCanvas(parts, from, {x:card.x + card.width / 2, y:card.y + card.height / 2}, card.waits);
      });
    });
    parts.stage.style.width = stageWidth + "px";
    parts.stage.style.height = stageHeight + "px";
    canvasLayout = {width:stageWidth, height:stageHeight, items:items, cards:cards, frame:parts.frame};
    var needsInitialFit = !canvasInitialized && !canvasState.anchor && !anchorFrame;
    canvasInitialized = true;
    var anchored = null;
    if (canvasState.anchor) {
      anchored = cards.filter(function (card) { return card.session === canvasState.anchor.session && card.handle === canvasState.anchor.handle; })[0];
    }
    if (anchored && anchorFrame) {
      canvasState.dx = anchorFrame.x - (anchored.x + anchored.width / 2) * canvasState.k;
      canvasState.dy = anchorFrame.y - (anchored.y + anchored.height / 2) * canvasState.k;
      applyCanvasTransform(parts, false);
    } else if (needsInitialFit) {
      fitCanvas(parts, true);
    } else {
      applyCanvasTransform(parts, false);
    }
  }
  function clearCanvas(parts) {
    if (canvasLayout) {
      canvasLayout.items.forEach(function (item) {
        item.node.style.removeProperty("--x");
        item.node.style.removeProperty("--y");
        item.node.style.removeProperty("--team-width");
      });
    }
    if (parts.stage) {
      parts.stage.style.removeProperty("transform");
      parts.stage.style.removeProperty("width");
      parts.stage.style.removeProperty("height");
      parts.stage.style.removeProperty("will-change");
    }
    if (parts.edges) { parts.edges.textContent = ""; }
    canvasLayout = null;
  }
  function cancelCanvasGesture() {
    canvasDrag = null;
    canvasPinch = null;
    canvasTouches = {};
    if (canvasWheel && canvasWheel.id) { window.cancelAnimationFrame(canvasWheel.id); }
    canvasWheel = null;
    if (boundCanvasParts) {
      boundCanvasParts.frame.classList.remove("is-dragging");
      boundCanvasParts.stage.style.removeProperty("will-change");
    }
  }
  function setCanvasMode(parts, model, mode) {
    cancelCanvasGesture();
    canvasState.mode = mode;
    saveCanvasMode(model);
    parts.container.classList.toggle("is-canvas", mode === "canvas");
    parts.container.classList.toggle("is-list", mode === "list");
    var list = parts.container.querySelector("[data-team-list]");
    if (list) { list.hidden = mode !== "list"; }
    if (mode === "list") { applyTeamListFilter(parts.container, teamListFilter); }
    Array.prototype.forEach.call(parts.container.querySelectorAll("[data-team-org-zoom], [data-team-org-fit], [data-team-org-percent]"), function (control) { control.hidden = mode !== "canvas"; });
    parts.frame.tabIndex = mode === "canvas" ? 0 : -1;
    Array.prototype.forEach.call(parts.container.querySelectorAll("[data-team-org-mode]"), function (button) {
      button.setAttribute("aria-pressed", String(button.getAttribute("data-team-org-mode") === mode));
    });
    if (mode === "canvas") { syncTeamPanel(parts.container.closest(".view")); layoutCanvas(parts); }
    else { clearCanvas(parts); syncTeamPanel(parts.container.closest(".view")); }
  }
  function revealCanvasFocus(parts, node) {
    if (!canvasLayout || !canvasActive(parts)) { return; }
    var card = canvasLayout.cards.filter(function (entry) { return entry.node === node; })[0];
    if (!card) { return; }
    var point = canvasCardScreen(card);
    if (canvasState.k < 0.75) { zoomCanvas(parts, 0.75 / canvasState.k, point.x, point.y); }
    var left = card.x * canvasState.k + canvasState.dx, top = card.y * canvasState.k + canvasState.dy;
    var right = left + card.width * canvasState.k, bottom = top + card.height * canvasState.k;
    if (left < 16) { canvasState.dx += 16 - left; }
    else if (right > parts.frame.clientWidth - 16) { canvasState.dx -= right - parts.frame.clientWidth + 16; }
    if (top < 16) { canvasState.dy += 16 - top; }
    else if (bottom > parts.frame.clientHeight - 16) { canvasState.dy -= bottom - parts.frame.clientHeight + 16; }
    applyCanvasTransform(parts, true);
  }
  function startCanvasPinch(parts) {
    var ids = Object.keys(canvasTouches);
    if (ids.length !== 2) { return; }
    var a = canvasTouches[ids[0]], b = canvasTouches[ids[1]];
    var rect = parts.frame.getBoundingClientRect();
    var x = (a.x + b.x) / 2 - rect.left, y = (a.y + b.y) / 2 - rect.top;
    if (canvasWheel && canvasWheel.id) { window.cancelAnimationFrame(canvasWheel.id); }
    canvasWheel = null;
    canvasDrag = null;
    canvasPinch = {ids:ids, k:canvasState.k, distance:Math.max(1, Math.hypot(a.x - b.x, a.y - b.y)),
      worldX:(x - canvasState.dx) / canvasState.k, worldY:(y - canvasState.dy) / canvasState.k};
    ids.forEach(function (id) { parts.frame.setPointerCapture(Number(id)); });
    suppressCanvasClick = true;
    parts.frame.classList.add("is-dragging");
    parts.stage.style.willChange = "transform";
  }
  function moveCanvasPinch(parts, event) {
    if (!canvasPinch || !canvasTouches[event.pointerId]) { return false; }
    canvasTouches[event.pointerId] = {x:event.clientX, y:event.clientY};
    var a = canvasTouches[canvasPinch.ids[0]], b = canvasTouches[canvasPinch.ids[1]];
    var rect = parts.frame.getBoundingClientRect();
    var x = (a.x + b.x) / 2 - rect.left, y = (a.y + b.y) / 2 - rect.top;
    event.preventDefault();
    canvasState.k = clamp(canvasPinch.k * Math.hypot(a.x - b.x, a.y - b.y) / canvasPinch.distance, 0.5, 2);
    canvasState.dx = x - canvasPinch.worldX * canvasState.k;
    canvasState.dy = y - canvasPinch.worldY * canvasState.k;
    applyCanvasTransform(parts, true);
    return true;
  }
  function bindCanvas(parts, model) {
    boundCanvasParts = parts;
    if (boundCanvasContainer !== parts.container) {
      boundCanvasContainer = parts.container;
      parts.container.addEventListener("click", function (event) {
        var open = event.target.closest("[data-team-org-open]");
        var filterButton = event.target.closest("[data-team-list-filter]");
        if (filterButton && canvasState.mode === "list") { applyTeamListFilter(parts.container, filterButton.getAttribute("data-team-list-filter")); return; }
        if (open) {
          if (!teamPanelInputActive(parts)) { return; }
          if (open.hasAttribute("data-team-list-row")) { open = open.querySelector("[data-team-list-open]") || open; }
          event.preventDefault();
          var coordinator = open.hasAttribute("data-team-org-coordinator"), lead = open.hasAttribute("data-team-org-lead"), session = open.getAttribute("data-team-session"), handle = open.getAttribute("data-team-handle") || "";
          var view = parts.container.closest(".view");
          if (lead) {
            var hash = "#" + teamArticleID(session);
            if (window.location.hash !== hash) {
              window.location.hash = hash;
              if (window.amqRestoreTeamChat) { window.amqRestoreTeamChat(view); }
            }
          }
          var listSurface = parts.container.classList.contains("is-list");
          var liveOpen = Array.prototype.filter.call(view.querySelectorAll("[data-team-org-open]"), function (entry) {
            var inList = !!entry.closest("[data-team-list]");
            return !entry.hasAttribute("data-team-list-row") && (listSurface ? inList : !inList) && entry.getAttribute("data-team-session") === session && (entry.getAttribute("data-team-handle") || "") === handle && entry.hasAttribute("data-team-org-coordinator") === coordinator && entry.hasAttribute("data-team-org-lead") === lead;
          })[0] || open;
          var panelNode = openTeamPanel(view, session, handle, liveOpen, coordinator);
          if (panelNode && panelNode.focus) { panelNode.focus({preventScroll:true}); }
          return;
        }
        var mode = event.target.closest("[data-team-org-mode]");
        var zoom = event.target.closest("[data-team-org-zoom]");
        var fit = event.target.closest("[data-team-org-fit]");
        if (mode) { setCanvasMode(parts, model, mode.getAttribute("data-team-org-mode")); }
        if (zoom && canvasActive(parts)) {
          var rect = parts.frame.getBoundingClientRect();
          zoomCanvas(parts, zoom.getAttribute("data-team-org-zoom") === "in" ? 1.25 : 0.8, rect.width / 2, rect.height / 2);
        }
        if (fit && canvasActive(parts)) { fitCanvas(parts, false); }
      });
    }
    if (boundCanvasFrame === parts.frame) { return; }
    boundCanvasFrame = parts.frame;
    parts.frame.addEventListener("scroll", function () { parts.frame.scrollLeft = 0; parts.frame.scrollTop = 0; });
    parts.frame.addEventListener("focusin", function (event) {
      var card = event.target.closest("[data-team-org-node]");
      if (card) { revealCanvasFocus(parts, card); }
    });
    parts.frame.addEventListener("keydown", function (event) {
      suppressCanvasClick = false;
      if (event.target !== parts.frame || !canvasActive(parts) || event.altKey || event.ctrlKey || event.metaKey) { return; }
      var rect = parts.frame.getBoundingClientRect();
      if (event.key === "+" || event.key === "=") { event.preventDefault(); zoomCanvas(parts, 1.25, rect.width / 2, rect.height / 2); }
      else if (event.key === "-" || event.key === "_") { event.preventDefault(); zoomCanvas(parts, 0.8, rect.width / 2, rect.height / 2); }
      else if (event.key === "0") { event.preventDefault(); fitCanvas(parts, false); }
      else if (event.key === "ArrowLeft" || event.key === "ArrowRight" || event.key === "ArrowUp" || event.key === "ArrowDown") {
        event.preventDefault();
        canvasState.dx += event.key === "ArrowLeft" ? 48 : event.key === "ArrowRight" ? -48 : 0;
        canvasState.dy += event.key === "ArrowUp" ? 48 : event.key === "ArrowDown" ? -48 : 0;
        applyCanvasTransform(parts, true);
      }
    });
    // WebKit reports trackpad pinch as gesture events, not Control-wheel.
    var gestureK = 1;
    parts.frame.addEventListener("gesturestart", function (event) {
      if (!canvasActive(parts)) { return; }
      event.preventDefault();
      gestureK = canvasState.k;
    });
    parts.frame.addEventListener("gesturechange", function (event) {
      if (!canvasActive(parts)) { return; }
      event.preventDefault();
      if (canvasPinch) { return; }
      var rect = parts.frame.getBoundingClientRect();
      var x = Number.isFinite(event.clientX) ? event.clientX - rect.left : rect.width / 2;
      var y = Number.isFinite(event.clientY) ? event.clientY - rect.top : rect.height / 2;
      zoomCanvas(parts, gestureK * event.scale / canvasState.k, x, y);
    });
    parts.frame.addEventListener("gestureend", function (event) { if (canvasActive(parts)) { event.preventDefault(); } });
    parts.frame.addEventListener("wheel", function (event) {
      if (!canvasActive(parts) || (!event.ctrlKey && !event.metaKey)) { return; }
      event.preventDefault();
      var rect = parts.frame.getBoundingClientRect();
      var delta = event.deltaY * (event.deltaMode === 1 ? 16 : 1);
      if (!canvasWheel) {
        canvasWheel = {delta:delta, x:event.clientX - rect.left, y:event.clientY - rect.top, id:0};
        parts.stage.style.willChange = "transform";
        canvasWheel.id = window.requestAnimationFrame(function () {
          var pending = canvasWheel;
          canvasWheel = null;
          parts.stage.style.removeProperty("will-change");
          if (pending) { zoomCanvas(parts, Math.exp(-pending.delta * 0.01), pending.x, pending.y); }
        });
      } else {
        canvasWheel.delta += delta;
        canvasWheel.x = event.clientX - rect.left;
        canvasWheel.y = event.clientY - rect.top;
      }
    }, {passive:false});
    parts.frame.addEventListener("pointerdown", function (event) {
      if (canvasPinch) { event.preventDefault(); return; }
      suppressCanvasClick = false;
      if (!canvasActive(parts) || event.button !== 0) { return; }
      if (event.pointerType === "touch") {
        canvasTouches[event.pointerId] = {x:event.clientX, y:event.clientY};
        if (Object.keys(canvasTouches).length === 2) { startCanvasPinch(parts); return; }
      }
      cancelCanvasGesture();
      if (event.pointerType === "touch") { canvasTouches[event.pointerId] = {x:event.clientX, y:event.clientY}; }
      canvasDrag = {id:event.pointerId, x:event.clientX, y:event.clientY, lastX:event.clientX, lastY:event.clientY, moved:false};
    });
    parts.frame.addEventListener("pointermove", function (event) {
      if (moveCanvasPinch(parts, event)) { return; }
      if (event.pointerType === "touch" && canvasTouches[event.pointerId]) { canvasTouches[event.pointerId] = {x:event.clientX, y:event.clientY}; }
      if (!canvasDrag || canvasDrag.id !== event.pointerId) { return; }
      var distance = Math.abs(event.clientX - canvasDrag.x) + Math.abs(event.clientY - canvasDrag.y);
      if (!canvasDrag.moved && distance > 4) {
        canvasDrag.moved = true;
        parts.frame.setPointerCapture(event.pointerId);
        parts.stage.style.willChange = "transform";
      }
      if (!canvasDrag.moved) { return; }
      event.preventDefault();
      parts.frame.classList.add("is-dragging");
      canvasState.dx += event.clientX - canvasDrag.lastX;
      canvasState.dy += event.clientY - canvasDrag.lastY;
      canvasDrag.lastX = event.clientX;
      canvasDrag.lastY = event.clientY;
      applyCanvasTransform(parts, true);
    });
    function endCanvasDrag(event) {
      if (event.type === "lostpointercapture" && event.target !== parts.frame) { return; }
      if (event.pointerType === "touch" && canvasPinch && canvasTouches[event.pointerId]) {
        suppressCanvasClick = true;
        cancelCanvasGesture();
        return;
      }
      if (event.pointerType === "touch") { delete canvasTouches[event.pointerId]; }
      if (!canvasDrag || canvasDrag.id !== event.pointerId) { return; }
      if (canvasDrag.moved && event.type === "pointerup") { suppressCanvasClick = true; }
      cancelCanvasGesture();
    }
    parts.frame.addEventListener("pointerup", endCanvasDrag);
    parts.frame.addEventListener("pointercancel", endCanvasDrag);
    parts.frame.addEventListener("lostpointercapture", endCanvasDrag);
    parts.frame.addEventListener("click", function (event) {
      if (!suppressCanvasClick) { return; }
      suppressCanvasClick = false;
      event.preventDefault();
      event.stopPropagation();
    }, true);
    if (!bindCanvas.resize) {
      bindCanvas.resize = true;
      // A press released outside the frame before the drag threshold never reaches the frame.
      window.addEventListener("pointerup", function (event) { if (canvasDrag && !canvasDrag.moved && canvasDrag.id === event.pointerId) { cancelCanvasGesture(); } }, true);
      window.addEventListener("resize", function () {
        if (!boundCanvasParts) { return; }
        if (canvasActive(boundCanvasParts)) { if (canvasLayout) { applyCanvasTransform(boundCanvasParts, false); } else { layoutCanvas(boundCanvasParts); } }
        syncTeamPanel(boundCanvasParts.container.closest(".view"));
      });
    }
  }
  function readModel() {
    var encoded = document.getElementById("model");
    if (!encoded) { return null; }
    try { return JSON.parse(encoded.textContent); }
    catch (e) { return null; }
  }
  function render(view, selectedSession) {
    if (!view) { return; }
    var container = view.querySelector(".team-org");
    var tree = view.querySelector("[data-team-org-tree]");
    cancelCanvasGesture();
    if (tree) { tree.textContent = ""; }
    if (!container || !tree) { return; }
    var model = readModel();
    if (selectedSession === null || selectedSession === undefined || !model || !model.team_org || !model.team_org.teams || !model.team_org.teams.length) {
      container.hidden = true;
      return;
    }
    container.hidden = false;
    renderSummary(model, view);
    var lastWaitTeam = -1;
    model.team_org.teams.forEach(function (face, index) {
      if (anyWaiting((face.leads || []).concat(face.consultants || [], face.coders || [], face.others || []))) { lastWaitTeam = index; }
    });
    container.removeAttribute("data-team-org-waits");
    if (lastWaitTeam >= 0) { container.setAttribute("data-team-org-waits", "true"); }
    if (model.team_org.root) {
      var root = element("li", "team-org-root"), rootSeat = seat(model.team_org.root, "", true);
      root.append(element("span", "team-org-role", "Coordinator · Head of the fleet"), rootSeat);
      tree.append(root);
    } else {
      tree.append(element("li", "team-org-missing", model.team_org.coordinator_note || "no coordinator recorded"));
    }
    model.team_org.teams.forEach(function (face, index) {
      var item = team(face);
      if (index < lastWaitTeam) { item.setAttribute("data-team-org-path", "true"); }
      tree.append(item);
    });
    var parts = canvasParts(view);
    if (parts.frame && parts.stage && parts.edges) {
      loadCanvasMode(model);
      container.setAttribute("data-team-org-enhanced", "true");
      bindCanvas(parts, model);
      bindTeamPanel(view);
      setCanvasMode(parts, model, canvasState.mode);
    }
  }
  window.amqRenderTeamOrg = render;
}());
