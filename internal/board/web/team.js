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
  function restore(view) {
    panes(view).forEach(function (pane) {
      var saved = positions[pane.dataset.teamChat];
      pane.scrollTop = !saved || saved.atBottom ? pane.scrollHeight : Math.min(saved.top, pane.scrollHeight);
    });
  }
  window.amqRestoreTeamChat = restore;
  document.addEventListener("DOMContentLoaded", function () {
    panes(document).forEach(function (pane) {
      pane.addEventListener("scroll", function () { remember(pane); });
    });
    // Expansion changes the distance to the end without a scroll event.
    // Remember that new reading position, rather than jumping to the end
    // when the reader opens a long message and later returns to the view.
    document.addEventListener("toggle", function (event) {
      if (!event.target.matches || !event.target.matches(".team-more")) { return; }
      var pane = event.target.closest("[data-team-chat]");
      if (pane) { remember(pane); }
    }, true);
    var selected = document.querySelector('[data-view="team"]');
    if (selected) { restore(selected); }
  });
}());
