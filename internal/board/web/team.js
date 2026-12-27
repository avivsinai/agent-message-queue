(function () {
  "use strict";
  // #teams shows the Team chart; #team/<name> shows that one team. The chat
  // opens at its newest message and follows new messages only while the
  // reader is already at that end. A live update replaces the section, so
  // the reading position, the messages shown in full and the open Change
  // controls live here and go back on every restore.
  var BOTTOM_SLACK = 24;
  var positions = {}, shownMessages = {}, openChanges = {};
  function panes(view) {
    return Array.prototype.slice.call(view.querySelectorAll("[data-team-chat]"));
  }
  function remember(pane) {
    if (pane.closest(".team-session").hidden) { return; }
    positions[pane.dataset.teamChat] = {
      top: pane.scrollTop,
      atBottom: pane.scrollHeight - pane.scrollTop - pane.clientHeight < BOTTOM_SLACK
    };
  }
  function bind(view) {
    panes(view).forEach(function (pane) {
      if (pane.dataset.teamScrollBound) { return; }
      pane.dataset.teamScrollBound = "true";
      pane.addEventListener("scroll", function () { remember(pane); });
    });
  }
  function messageKey(button) {
    return button.closest("[data-team-chat]").dataset.teamChat + "/" + button.dataset.teamMore;
  }
  function showMessage(button, shown) {
    var text = document.getElementById(button.getAttribute("aria-controls"));
    if (text) { text.classList.toggle("clamped", !shown); }
    button.setAttribute("aria-expanded", String(shown));
    button.textContent = shown ? "Show less" : "Show all";
  }
  function showChange(button, open) {
    var panel = document.getElementById(button.getAttribute("aria-controls"));
    if (panel) { panel.hidden = !open; }
    button.setAttribute("aria-expanded", String(open));
  }
  function syncDisclosures(view) {
    Array.prototype.forEach.call(view.querySelectorAll("[data-team-more]"), function (button) {
      showMessage(button, !!shownMessages[messageKey(button)]);
    });
    Array.prototype.forEach.call(view.querySelectorAll("[data-team-change]"), function (button) {
      showChange(button, !!openChanges[button.getAttribute("aria-controls")]);
    });
  }
  function decodedFragment(value) {
    try { return decodeURIComponent(value); }
    catch (e) { return ""; }
  }
  function selectTeam(view) {
    var articles = Array.prototype.slice.call(view.querySelectorAll(".team-session"));
    var id = decodedFragment(window.location.hash.slice(1));
    var requested = id.indexOf("team/") === 0;
    var name = requested ? id.slice(5) : "";
    var valid = requested && /^[a-z0-9_][a-z0-9_-]*$/.test(name);
    var selected = null;
    if (valid) {
      selected = document.getElementById(id);
      if (!selected || selected.closest(".view") !== view) { selected = null; }
    }
    articles.forEach(function (article) { article.hidden = article !== selected; });
    var page = view.querySelector("[data-team-org-page]");
    if (page) { page.hidden = requested; }
    var missing = view.querySelector("[data-team-missing]");
    if (missing) {
      missing.hidden = !requested || !!selected;
      var title = missing.querySelector("[data-team-missing-title]");
      if (title) { title.textContent = valid ? name : "Team"; }
      var empty = missing.querySelector("[data-team-empty]");
      if (empty) { empty.textContent = view.hasAttribute("data-team-record-error") ? "Team records could not be read." : !valid ? "This is not a team name." : "No open team has this name. A closed team leaves the sidebar and the team chart."; }
    }
    bind(view);
    return selected;
  }
  function restore(view) {
    if (!view) { return; }
    var selected = selectTeam(view);
    if (window.amqRenderTeamOrg) { window.amqRenderTeamOrg(view); }
    syncDisclosures(view);
    if (!selected) { return; }
    panes(selected).forEach(function (pane) {
      var saved = positions[pane.dataset.teamChat];
      pane.scrollTop = !saved || saved.atBottom ? pane.scrollHeight : Math.min(saved.top, pane.scrollHeight);
      remember(pane);
    });
  }
  window.amqRestoreTeamChat = restore;
  function initialize() {
    document.addEventListener("click", function (event) {
      var target = event.target.closest ? event.target : null;
      var more = target && target.closest("[data-team-more]");
      if (more) {
        // Keep the reader where they are: a longer message must not pull the pane to its end.
        var pane = more.closest("[data-team-chat]");
        positions[pane.dataset.teamChat] = {top: pane.scrollTop, atBottom: false};
        var key = messageKey(more);
        shownMessages[key] = !shownMessages[key];
        showMessage(more, shownMessages[key]);
        return;
      }
      var change = target && target.closest("[data-team-change]");
      if (change) {
        var id = change.getAttribute("aria-controls");
        openChanges[id] = !openChanges[id];
        showChange(change, openChanges[id]);
      }
    });
    // The page root also publishes data-view. Only its section has teams.
    var section = document.querySelector('section[data-view="teams"]');
    if (section) { restore(section); }
  }
  if (document.readyState === "loading") {
    document.addEventListener("DOMContentLoaded", initialize, {once:true});
  } else {
    initialize();
  }
}());
