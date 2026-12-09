(function () {
  "use strict";
  // Reference behavior: a pane opens at its newest message and follows new
  // messages at the end. It retains an older reading position across views.
  var positions = {};
  function panes(view) {
    return Array.prototype.slice.call(view.querySelectorAll("[data-team-chat]"));
  }
  function remember(pane) {
    positions[pane.dataset.teamChat] = {
      top: pane.scrollTop,
      atBottom: pane.scrollHeight - pane.scrollTop - pane.clientHeight < 24
    };
  }
  function syncDisclosures(view) {
    Array.prototype.forEach.call(view.querySelectorAll(".team-more"), function (more) {
      var text = more.parentElement.querySelector(".team-text");
      if (text) { text.classList.toggle("clamped", !more.open); }
    });
  }
  function restore(view) {
    syncDisclosures(view);
    panes(view).forEach(function (pane) {
      var saved = positions[pane.dataset.teamChat];
      pane.scrollTop = !saved || saved.atBottom ? pane.scrollHeight : Math.min(saved.top, pane.scrollHeight);
    });
  }
  window.amqRestoreTeamChat = restore;
  function initialize() {
    panes(document).forEach(function (pane) {
      pane.addEventListener("scroll", function () { remember(pane); });
    });
    // Use the native disclosure's activation event, before its default
    // behavior can move the scroll pane. Pointer and keyboard activation
    // both dispatch click, and the open attribute exposes the new state.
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
    var selected = document.querySelector('[data-view="team"]');
    if (selected) { restore(selected); }
  }
  if (document.readyState === "loading") {
    document.addEventListener("DOMContentLoaded", initialize, {once:true});
  } else {
    initialize();
  }
}());
