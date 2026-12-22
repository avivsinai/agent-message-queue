(function () {
  "use strict";
  // One team is open at a time. The chat opens at its newest message and
  // follows new messages only while the reader is already at that end.
  var positions = {};
  function panes(view) {
    return Array.prototype.slice.call(view.querySelectorAll("[data-team-chat]"));
  }
  function remember(pane) {
    if (pane.closest(".team-session").hidden) { return; }
    positions[pane.dataset.teamChat] = {
      top: pane.scrollTop,
      atBottom: pane.scrollHeight - pane.scrollTop - pane.clientHeight < 24
    };
  }
  function bind(view) {
    panes(view).forEach(function (pane) {
      if (pane.dataset.teamScrollBound) { return; }
      pane.dataset.teamScrollBound = "true";
      pane.addEventListener("scroll", function () { remember(pane); });
    });
  }
  function syncDisclosures(view) {
    Array.prototype.forEach.call(view.querySelectorAll(".team-more"), function (more) {
      var text = more.parentElement.querySelector(".team-text");
      if (text) { text.classList.toggle("clamped", !more.open); }
    });
  }
  function decodedFragment(value) {
    try { return decodeURIComponent(value); }
    catch (e) { return ""; }
  }
  function requestedTeam() {
    return decodedFragment(window.location.hash.slice(1));
  }
  function selectTeam(view) {
    var articles = Array.prototype.slice.call(view.querySelectorAll(".team-session"));
    var id = requestedTeam();
    var requested = id.indexOf("team/") === 0;
    var name = requested ? id.slice(5) : "";
    var valid = requested && /^[a-z0-9_][a-z0-9_-]*$/.test(name);
    var selected = null;
    if (valid) {
      selected = document.getElementById(id);
      if (!selected || selected.closest(".view") !== view) { selected = null; }
    } else if (!requested) {
      selected = articles.filter(function (article) { return !article.hidden; })[0] || articles[0] || null;
    }
    articles.forEach(function (article) { article.hidden = article !== selected; });
    view.dataset.teamSelected = selected ? selected.id : "";
    var title = view.querySelector("[data-team-title]");
    if (title) { title.textContent = selected ? selected.dataset.teamName : requested && valid ? name : "Team"; }
    Array.prototype.forEach.call(view.querySelectorAll("[data-team-state]"), function (chip) {
      chip.hidden = !selected || chip.dataset.teamState !== selected.id;
    });
    var primary = document.querySelector("[data-primary-team]");
    if (primary) { primary.setAttribute("href", selected ? "#" + selected.id : "#teams"); }
    Array.prototype.forEach.call(document.querySelectorAll('[data-view-link="teams"]'), function (link) {
      if (!view.hidden && selected && decodedFragment(link.getAttribute("href")) === "#" + selected.id) { link.setAttribute("aria-current", "page"); }
      else { link.removeAttribute("aria-current"); }
    });
    var empty = view.querySelector("[data-team-empty]");
    if (empty && view.hasAttribute("data-team-record-error")) {
      empty.hidden = false;
      return selected;
    }
    if (empty) {
      empty.hidden = !!selected;
      empty.textContent = !articles.length && !requested ? "No teams are available." : !valid ? "This is not a team name. Pick a team in the index." : "No team has this name. Closed resumable teams remain in the index.";
    }
    bind(view);
    return selected;
  }
  function restore(view) {
    if (!view) { return; }
    var selected = selectTeam(view);
    if (window.amqRenderTeamOrg) { window.amqRenderTeamOrg(view, selected ? selected.dataset.teamSession : null); }
    if (window.amqSyncTeamPanel) { window.amqSyncTeamPanel(view); }
    syncDisclosures(view);
    panes(view).forEach(function (pane) {
      if (pane.closest(".team-session").hidden) { return; }
      var saved = positions[pane.dataset.teamChat];
      pane.scrollTop = !saved || saved.atBottom ? pane.scrollHeight : Math.min(saved.top, pane.scrollHeight);
      remember(pane);
    });
  }
  function move(node, parent, next) {
    var saved = panes(node).map(function (pane) {
      var previous = positions[pane.dataset.teamChat];
      return {pane:pane, top:previous ? previous.top : pane.scrollTop, atBottom:previous ? previous.atBottom : true};
    });
    parent.insertBefore(node, next);
    saved.forEach(function (entry) {
      entry.pane.scrollTop = entry.atBottom ? entry.pane.scrollHeight : Math.min(entry.top, entry.pane.scrollHeight);
      remember(entry.pane);
    });
  }
  window.amqMoveTeamChat = move;
  window.amqRestoreTeamChat = restore;
  function initialize() {
    // Preserve the reading position before native disclosure activation can
    // move the scroll pane. Pointer, Enter and Space all dispatch click.
    document.addEventListener("click", function (event) {
      var summary = event.target.closest && event.target.closest(".team-more > summary");
      if (!summary) { return; }
      var pane = summary.closest("[data-team-chat]");
      if (!pane) { return; }
      event.preventDefault();
      positions[pane.dataset.teamChat] = {top: pane.scrollTop, atBottom: false};
      summary.parentElement.open = !summary.parentElement.open;
      var text = summary.parentElement.parentElement.querySelector(".team-text");
      if (text) { text.classList.toggle("clamped", !summary.parentElement.open); }
    }, true);
    // The page root also publishes data-view. Only its section has teams.
    var selected = document.querySelector('section[data-view="teams"]');
    if (selected) { restore(selected); }
  }
  if (document.readyState === "loading") {
    document.addEventListener("DOMContentLoaded", initialize, {once:true});
  } else {
    initialize();
  }
}());
