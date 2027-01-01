(function () {
  "use strict";
  // The Team chart is a canvas: one transformed layer (.org-stage) inside a
  // fixed frame. Drag pans; Control or Command with the wheel, a trackpad
  // pinch, the zoom buttons and keys zoom. A plain wheel scrolls the page.
  // The server draws the chart and every details panel. This script keeps
  // the view {x, y, k}, its anchor seat, the open details and the List mode
  // in this closure, because a live update replaces the whole Teams section.
  // A null view means "fit the chart to its width" on the next render that
  // can measure it.
  // SHORTCUT: one pointer only; a two-finger touch pinch outside Safari needs a second pointer tracked here.
  var ZOOM_MIN = 0.5, ZOOM_MAX = 2, ZOOM_STEP = 1.25, PAN_STEP = 60, DRAG_START = 4, FIT_PAD = 24, READABLE = 0.75;
  var ZOOM_KEYS = {"+": ZOOM_STEP, "=": ZOOM_STEP, "-": 1 / ZOOM_STEP, "_": 1 / ZOOM_STEP};
  var PAN_KEYS = {ArrowLeft: [1, 0], ArrowRight: [-1, 0], ArrowUp: [0, 1], ArrowDown: [0, -1]};
  var chart = {view: null, selected: "", mode: "list", filter: "all", modeKey: null};
  var drag = null, swallowClick = false, bound = new WeakSet(), gestureK = 1, anchor = null, centres = [];
  function clamp(value, low, high) { return Math.min(high, Math.max(low, value)); }
  function clampZoom(k) { return clamp(k, ZOOM_MIN, ZOOM_MAX); }
  function teamsView(node) { return node && node.closest ? node.closest('section[data-view="teams"]') : null; }
  function parts(view) {
    var frame = view && view.querySelector("[data-team-org-frame]");
    if (!frame) { return null; }
    var tools = view.querySelector(".org-tools");
    return {frame:frame, stage:frame.querySelector("[data-team-org-stage]"), tools:tools, level:tools && tools.querySelector("[data-team-org-percent]")};
  }
  // A chart smaller than the frame stays inside it; a larger one keeps a
  // 24 px margin at its edges, so a pan never loses the chart.
  function bounds(offset, size, frameSize) {
    return size + 2 * FIT_PAD <= frameSize ? clamp(offset, FIT_PAD, frameSize - size - FIT_PAD) : clamp(offset, frameSize - size - FIT_PAD, FIT_PAD);
  }
  // The position of a seat's centre inside the stage, from the layout, not
  // getBoundingClientRect: during a glide that box is half-way.
  function seatCentre(p, node) {
    var x = 0, y = 0;
    for (var el = node; el && el !== p.stage; el = el.offsetParent) { x += el.offsetLeft; y += el.offsetTop; }
    return {x:x + node.offsetWidth / 2, y:y + node.offsetHeight / 2};
  }
  // The anchor is the focused seat, else the seat nearest the frame centre,
  // with its place on the screen. A live update puts that seat back there,
  // even when teams before it were added or removed. A fitted view has none.
  // A seat's centre does not change with zoom or pan: render() and a frame
  // resize measure the centres, so a pan or zoom only does arithmetic here.
  function measureCentres(p) {
    centres = Array.prototype.map.call(p.stage.querySelectorAll("[data-org-open]"), function (node) {
      var c = seatCentre(p, node);
      return {node:node, key:node.getAttribute("data-org-open"), x:c.x, y:c.y};
    });
  }
  function rememberAnchor(p) {
    var v = chart.view;
    anchor = null;
    if (!v || v.fitted) { return; }
    var cx = p.frame.clientWidth / 2, cy = p.frame.clientHeight / 2, best = Infinity, active = document.activeElement;
    centres.some(function (seat) {
      var sx = v.x + seat.x * v.k, sy = v.y + seat.y * v.k, d = (sx - cx) * (sx - cx) + (sy - cy) * (sy - cy);
      if (seat.node === active) { anchor = {key:seat.key, x:sx, y:sy}; return true; }
      if (d < best) { best = d; anchor = {key:seat.key, x:sx, y:sy}; }
      return false;
    });
  }
  function applyView(p, glide) {
    var v = chart.view;
    if (!p || !v) { return; }
    // A live update brings a new frame: it gets the height of the last fit.
    if (v.h) { p.frame.style.height = v.h + "px"; }
    var fw = p.frame.clientWidth, fh = p.frame.clientHeight;
    if (fw && fh) {
      v.x = bounds(v.x, p.stage.offsetWidth * v.k, fw);
      v.y = bounds(v.y, p.stage.offsetHeight * v.k, fh);
    }
    // Read before the writes below, so the anchor forces no layout.
    rememberAnchor(p);
    p.stage.classList.toggle("glide", !!glide);
    p.stage.style.transform = "translate(" + v.x + "px, " + v.y + "px) scale(" + v.k + ")";
    var text = Math.round(v.k * 100) + "%";
    if (p.level.textContent !== text) { p.level.textContent = text; }
  }
  // The first view fits the chart's width and stays readable: never below
  // 75%, centred, and a wider chart is then moved like any other. Fit (the
  // button or 0) shows the whole chart and may go down to 50%. The frame is
  // as high as the fitted chart, up to the height the style sheet gives it.
  function fitView(p, glide, whole) {
    if (!p) { return; }
    p.frame.style.height = "";
    var fw = p.frame.clientWidth, fh = p.frame.clientHeight, sw = p.stage.offsetWidth, sh = p.stage.offsetHeight;
    if (!fw || !fh || !sw || !sh) { return; }
    var k = Math.min(1, (fw - 2 * FIT_PAD) / sw);
    k = whole ? clampZoom(Math.min(k, (fh - 2 * FIT_PAD) / sh)) : clamp(k, READABLE, ZOOM_MAX);
    chart.view = {k:k, x:(fw - sw * k) / 2, y:FIT_PAD, fitted:whole ? "whole" : "width", h:Math.min(fh, Math.ceil(sh * k) + 2 * FIT_PAD)};
    applyView(p, glide);
  }
  function zoomAt(p, factor, px, py, glide) {
    var v = chart.view;
    if (!v) { return; }
    var k = clampZoom(v.k * factor);
    if (k === v.k) { return; }
    v.fitted = false;
    v.x = px - (px - v.x) * k / v.k;
    v.y = py - (py - v.y) * k / v.k;
    v.k = k;
    applyView(p, glide);
  }
  function zoomCenter(p, factor) { zoomAt(p, factor, p.frame.clientWidth / 2, p.frame.clientHeight / 2, true); }
  function panBy(p, dx, dy, glide) {
    if (!chart.view) { return; }
    chart.view.fitted = false;
    chart.view.x += dx;
    chart.view.y += dy;
    applyView(p, glide);
  }
  function bindFrame(p) {
    if (bound.has(p.frame)) { return; }
    bound.add(p.frame);
    var frame = p.frame;
    // A fitted chart stays fitted when its frame changes size: a window
    // narrows, a phone turns, a details panel opens. A chart the reader
    // moved or zoomed keeps its view. The seats may move in the chart with
    // the new size, so their centres are measured again and the anchor is
    // taken from them; a hidden or removed frame has no size and keeps the
    // last ones.
    if (typeof ResizeObserver === "function") {
      new ResizeObserver(function () {
        if (frame.clientWidth) { measureCentres(p); rememberAnchor(p); }
        if (chart.view && chart.view.fitted) { fitView(p, false, chart.view.fitted === "whole"); }
      }).observe(frame);
    }
    frame.addEventListener("pointerdown", function (event) {
      swallowClick = false;
      if (event.button !== 0) { return; }
      drag = {id:event.pointerId, x:event.clientX, y:event.clientY, moved:false};
    });
    frame.addEventListener("pointermove", function (event) {
      if (!drag || event.pointerId !== drag.id) { return; }
      var dx = event.clientX - drag.x, dy = event.clientY - drag.y;
      if (!drag.moved) {
        if (Math.abs(dx) + Math.abs(dy) < DRAG_START) { return; }
        drag.moved = true;
        frame.classList.add("dragging");
        try { frame.setPointerCapture(event.pointerId); } catch (e) { /* the pointer is already gone */ }
      }
      drag.x = event.clientX;
      drag.y = event.clientY;
      panBy(p, dx, dy, false);
    });
    function end(event) {
      if (!drag || event.pointerId !== drag.id) { return; }
      // The click that ends a drag must not open a node. The next press clears this.
      swallowClick = drag.moved && event.type === "pointerup";
      drag = null;
      frame.classList.remove("dragging");
    }
    frame.addEventListener("pointerup", end);
    frame.addEventListener("pointercancel", end);
    frame.addEventListener("lostpointercapture", function (event) { if (event.target === frame) { end(event); } });
    frame.addEventListener("click", function (event) {
      if (!swallowClick) { return; }
      swallowClick = false;
      event.stopPropagation();
      event.preventDefault();
    }, true);
    // A plain wheel scrolls the page past the chart. Control or Command with
    // the wheel zooms; Chrome and Firefox also send a trackpad pinch so.
    frame.addEventListener("wheel", function (event) {
      if (!chart.view || (!event.ctrlKey && !event.metaKey)) { return; }
      event.preventDefault();
      var r = frame.getBoundingClientRect();
      var unit = event.deltaMode === 1 ? 16 : event.deltaMode === 2 ? 400 : 1;
      zoomAt(p, Math.exp(-event.deltaY * unit * 0.01), event.clientX - r.left, event.clientY - r.top, false);
    }, {passive:false});
    // Safari sends a trackpad pinch as gesture events, with the scale since the gesture began.
    frame.addEventListener("gesturestart", function (event) {
      if (!chart.view) { return; }
      event.preventDefault();
      gestureK = chart.view.k;
    });
    frame.addEventListener("gesturechange", function (event) {
      if (!chart.view) { return; }
      event.preventDefault();
      var r = frame.getBoundingClientRect();
      var x = Number.isFinite(event.clientX) ? event.clientX - r.left : frame.clientWidth / 2;
      var y = Number.isFinite(event.clientY) ? event.clientY - r.top : frame.clientHeight / 2;
      zoomAt(p, gestureK * event.scale / chart.view.k, x, y, false);
    });
    frame.addEventListener("gestureend", function (event) { if (chart.view) { event.preventDefault(); } });
    frame.addEventListener("keydown", function (event) {
      var move = PAN_KEYS[event.key];
      if (event.metaKey || event.ctrlKey || event.altKey || !(move || ZOOM_KEYS[event.key] || event.key === "0")) { return; }
      event.preventDefault();
      if (move) { panBy(p, move[0] * PAN_STEP, move[1] * PAN_STEP, true); }
      else if (event.key === "0") { fitView(p, true, true); }
      else { zoomCenter(p, ZOOM_KEYS[event.key]); }
    });
    // Tab to a node off screen brings it into view, at 75% or more so it
    // can be read.
    frame.addEventListener("focusin", function (event) {
      var node = event.target.closest(".org-node, .lead-card"), v = chart.view;
      if (!node || !v) { return; }
      var c = seatCentre(p, node);
      if (v.k < READABLE) { zoomAt(p, READABLE / v.k, v.x + c.x * v.k, v.y + c.y * v.k, true); }
      var lx = c.x - node.offsetWidth / 2, ly = c.y - node.offsetHeight / 2;
      var left = v.x + lx * v.k, top = v.y + ly * v.k, right = left + node.offsetWidth * v.k, bottom = top + node.offsetHeight * v.k;
      var m = 16, fw = frame.clientWidth, fh = frame.clientHeight, dx = 0, dy = 0;
      if (left < m) { dx = m - left; } else if (right > fw - m) { dx = fw - m - right; }
      if (top < m) { dy = m - top; } else if (bottom > fh - m) { dy = fh - m - bottom; }
      if (dx || dy) { panBy(p, dx, dy, true); }
    });
  }
  function applySelection(view) {
    var open = null;
    Array.prototype.forEach.call(view.querySelectorAll("[data-org-detail]"), function (panel) {
      var hit = !!chart.selected && panel.getAttribute("data-org-detail") === chart.selected;
      panel.hidden = !hit;
      if (hit) { open = panel; }
    });
    if (!open) { chart.selected = ""; }
    var body = view.querySelector("[data-team-org-body]");
    if (body) { body.classList.toggle("with-detail", !!open); }
    Array.prototype.forEach.call(view.querySelectorAll("[data-org-open]"), function (button) {
      if (button.classList.contains("waits-pill")) { return; }
      var picked = !!open && button.getAttribute("data-org-open") === chart.selected;
      button.classList.toggle("picked", picked);
      button.setAttribute("aria-expanded", picked ? "true" : "false");
    });
    return open;
  }
  function applyFilter(view, kind) {
    var buttons = Array.prototype.slice.call(view.querySelectorAll(".chip[data-team-list-filter]"));
    chart.filter = buttons.some(function (b) { return b.getAttribute("data-team-list-filter") === kind; }) ? kind : "all";
    buttons.forEach(function (b) {
      var on = b.getAttribute("data-team-list-filter") === chart.filter;
      b.setAttribute("aria-pressed", String(on));
      b.classList.toggle("on", on);
    });
    var shown = 0;
    Array.prototype.forEach.call(view.querySelectorAll("[data-team-list-row]"), function (row) {
      var groups = " " + (row.getAttribute("data-team-list-groups") || "") + " ";
      row.hidden = chart.filter !== "all" && groups.indexOf(" " + chart.filter + " ") < 0;
      if (!row.hidden) { shown++; }
    });
    var empty = view.querySelector("[data-team-list-empty]"), table = view.querySelector("[data-team-list-table]");
    if (empty) { empty.hidden = shown !== 0; }
    if (table) { table.hidden = shown === 0; }
    // A filter opens the fold of agents not seen for 7 days when it shows one of them.
    var old = view.querySelector("[data-team-list-old]");
    if (old && chart.filter !== "all" && Array.prototype.some.call(old.querySelectorAll("[data-team-list-row]"), function (row) { return !row.hidden; })) { old.open = true; }
  }
  // The page opens the List, and a saved choice comes back on the next load.
  function storageKey() {
    if (chart.modeKey === null) {
      chart.modeKey = window.amqPage.storageKey + ":team-chart";
      try {
        var saved = window.localStorage.getItem(chart.modeKey);
        if (saved === "list" || saved === "canvas") { chart.mode = saved; }
      } catch (e) { /* storage is optional */ }
    }
    return chart.modeKey;
  }
  function applyMode(view) {
    var p = parts(view), list = view.querySelector("[data-team-list]");
    if (!p || !list) { return; }
    var listMode = chart.mode === "list";
    p.frame.hidden = listMode;
    if (p.tools) { p.tools.hidden = listMode; }
    list.hidden = !listMode;
    var switcher = view.querySelector("[data-team-org-switch]");
    if (switcher) { switcher.hidden = false; }
    Array.prototype.forEach.call(view.querySelectorAll("[data-team-org-mode]"), function (b) {
      b.setAttribute("aria-pressed", String(b.getAttribute("data-team-org-mode") === chart.mode));
    });
    if (listMode) { applyFilter(view, chart.filter); }
  }
  function render(view) {
    if (!view) { return; }
    storageKey();
    var page = view.querySelector("[data-team-org-page]"), p = parts(view);
    // Without a chart the page shows only the List of seats on no team.
    if (!p) { applySelection(view); applyFilter(view, chart.filter); return; }
    var layer = p.stage.querySelector(".org-chart");
    layer.style.width = Number(layer.getAttribute("data-team-org-width")) + "px";
    var column = Number(layer.getAttribute("data-team-org-column")) + "px";
    Array.prototype.forEach.call(layer.querySelectorAll(".org-col"), function (col) { col.style.flexBasis = column; });
    bindFrame(p);
    applySelection(view);
    applyMode(view);
    if (chart.mode !== "canvas" || (page && page.hidden)) { return; }
    measureCentres(p);
    var v = chart.view;
    if (!v || v.fitted) { fitView(p, false, !!v && v.fitted === "whole"); return; }
    var seat = anchor && centres.find(function (c) { return c.key === anchor.key; });
    if (seat) {
      v.x = anchor.x - seat.x * v.k;
      v.y = anchor.y - seat.y * v.k;
    }
    applyView(p, false);
  }
  function focus(node) { if (node) { node.focus({preventScroll:false}); } }
  // Closing the details gives focus back to the seat's shown node in the
  // chart or row in the List. With none shown, such as for a seat on no team
  // or a row a filter hides, focus goes to the first shown of the waits pill
  // and the pressed List filter, else to the Teams heading, which always shows.
  function closeDetails(view) {
    var was = chart.selected;
    chart.selected = "";
    applySelection(view);
    var shown = function (node) { return node && !node.closest("[hidden]"); };
    var target = Array.prototype.find.call(view.querySelectorAll("[data-org-open]"), function (b) {
      return b.getAttribute("data-org-open") === was && !b.classList.contains("waits-pill") && shown(b);
    }) || [view.querySelector(".waits-pill"), view.querySelector('.chip[data-team-list-filter][aria-pressed="true"]')].find(shown);
    if (!target) { target = view.querySelector("[data-team-org-page] h1"); target.tabIndex = -1; }
    focus(target);
  }
  // Escape closes the open details, unless it would drop a typed message.
  document.addEventListener("keydown", function (event) {
    if (event.key !== "Escape" || !chart.selected) { return; }
    var view = teamsView(event.target), page = view && view.querySelector("[data-team-org-page]");
    if (!page || page.hidden || !event.target.closest("[data-team-org-page]")) { return; }
    var draft = event.target.closest("[data-owner-send-text]");
    if (draft && String(draft.value || "").trim()) { return; }
    event.preventDefault();
    closeDetails(view);
  });
  // A press released outside the frame before a drag starts never reaches it.
  window.addEventListener("pointerup", function (event) { if (drag && !drag.moved && drag.id === event.pointerId) { drag = null; } }, true);
  document.addEventListener("click", function (event) {
    var view = teamsView(event.target);
    if (!view) { return; }
    var p = parts(view), target = event.target;
    var opener = target.closest("[data-org-open]");
    if (opener) {
      var key = opener.getAttribute("data-org-open");
      var closing = chart.selected === key && !opener.classList.contains("waits-pill");
      chart.selected = closing ? "" : key;
      var panel = applySelection(view);
      if (panel) { focus(panel.querySelector("[data-org-close]")); }
      return;
    }
    if (target.closest("[data-org-close]")) { closeDetails(view); return; }
    var modeButton = target.closest("[data-team-org-mode]");
    if (modeButton) {
      chart.mode = modeButton.getAttribute("data-team-org-mode") === "list" ? "list" : "canvas";
      try { window.localStorage.setItem(storageKey(), chart.mode); } catch (e) { /* storage is optional */ }
      render(view);
      focus(view.querySelector('[data-team-org-switch] [data-team-org-mode="' + chart.mode + '"]'));
      return;
    }
    var filter = target.closest("[data-team-list-filter]");
    if (filter) { applyFilter(view, filter.getAttribute("data-team-list-filter")); return; }
    if (!p) { return; }
    var zoom = target.closest("[data-team-org-zoom]");
    if (zoom) { zoomCenter(p, zoom.getAttribute("data-team-org-zoom") === "in" ? ZOOM_STEP : 1 / ZOOM_STEP); return; }
    if (target.closest("[data-team-org-fit]")) { fitView(p, true, true); }
  });
  window.amqRenderTeamOrg = render;
}());
