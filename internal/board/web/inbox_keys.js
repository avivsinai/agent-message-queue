(function () {
  "use strict";
  var holds = new Map();

  function rows(list) {
    return Array.prototype.slice.call(list.querySelectorAll("[data-question]")).filter(function (row) { return !row.hidden; });
  }
  function options(row) {
    return Array.prototype.slice.call(row.querySelectorAll("[data-option]"));
  }
  function status(row, text) {
    var line = row.querySelector(".answer-result");
    if (line) { line.textContent = text; }
  }
  function focusItem(list, index) {
    var items = rows(list);
    if (!items.length) { return; }
    index = (index + items.length) % items.length;
    items[index].focus();
  }
  function armOption(row, n) {
    var buttons = options(row);
    if (n < 1 || n > buttons.length) { return false; }
    buttons.forEach(function (button, i) {
      var armed = i === n - 1;
      button.classList.toggle("is-armed", armed);
      button.setAttribute("aria-pressed", String(armed));
    });
    delete row.dataset.reselectRequired;
    row.dataset.armedOption = String(n);
    status(row, "Option " + n + " armed: " + buttons[n - 1].dataset.option + ". Enter sends.");
    return true;
  }
  function restoreOption(row, label) {
    var buttons = options(row);
    for (var i = 0; i < buttons.length; i++) {
      if (buttons[i].dataset.option === label) { armOption(row, i + 1); return true; }
    }
    requireReselect(row, "Options changed. Pick 1-9 first.");
    return false;
  }
  function requireReselect(row, text) {
    clearArmed(row);
    row.dataset.reselectRequired = "true";
    if (!row.dataset.delivery) { status(row, text); }
  }
  function armedOption(row) {
    var n = Number(row.dataset.armedOption);
    if (!Number.isInteger(n) || n < 1) { return null; }
    return options(row)[n - 1] || null;
  }
  function clearArmed(row) {
    delete row.dataset.armedOption;
    options(row).forEach(function (button) {
      button.classList.toggle("is-armed", false);
      button.setAttribute("aria-pressed", "false");
    });
  }

  // holdThenSend keeps the answer local until the hold ends. The caller owns
  // the existing POST; keepalive is true only when pagehide flushes it.
  function holdThenSend(row, ms, send, label, effect) {
    if (holds.has(row)) { return holds.get(row); }
    if (!(ms > 0)) {
      send(false);
      return {cancel: function () {}, flush: function () {}};
    }
    var timer, done = false;
    var line = document.createElement("p");
    line.className = "answer-hold";
    line.setAttribute("role", "status");
    line.appendChild(document.createTextNode("Sending \"" + (label || "answer") + "\" in " + Math.ceil(ms / 1000) + " s. "));
    var undo = document.createElement("button");
    undo.type = "button";
    undo.className = "btn small";
    undo.dataset.undoAnswer = "";
    undo.textContent = "Undo (z)";
    line.appendChild(undo);
    row.querySelector(".answer-controls").appendChild(line);
    row.dataset.delivery = "holding";
    clearArmed(row);

    function cleanup() {
      window.clearTimeout(timer);
      holds.delete(row);
      line.remove();
      delete row.dataset.delivery;
    }
    function cancel() {
      if (done) { return; }
      done = true;
      cleanup();
      if (holds.size === 0 && window.dispatchEvent) { window.dispatchEvent(new Event("amq-hold-end")); }
      status(row, "Answer cancelled. Nothing was sent.");
    }
    function flush(keepalive) {
      if (done) { return; }
      if (row.isConnected === false) { cancel(); return; }
      done = true;
      cleanup();
      send(keepalive === true);
    }
    var controller = {cancel: cancel, flush: flush, cancelOnHide: effect !== "allow"};
    holds.set(row, controller);
    timer = window.setTimeout(function () { flush(false); }, ms);
    return controller;
  }

  window.amqInboxKeys = {holdThenSend: holdThenSend, restoreOption: restoreOption, requireReselect: requireReselect, pending: function () { return holds.size > 0; }};
  var inbox = document.getElementById("inbox");
  var content = document.getElementById("content");
  if (!inbox || !inbox.dataset.writeToken || !content) { return; }

  function onInboxKey(event) {
    if (event.ctrlKey || event.metaKey || event.altKey || event.isComposing || event.target.isContentEditable) { return; }
    if (event.target.closest("input, textarea, select, [contenteditable=true]")) { return; }
    var held = event.target.closest("[data-dialog-item]");
    held = held && holds.get(held);
    if ((event.key === "z" || event.key === "Escape") && held) { event.preventDefault(); held.cancel(); return; }
    var row = event.target.closest("[data-question]");
    var currentInbox = document.getElementById("inbox");
    if (!row || !currentInbox || !currentInbox.contains(row)) { return; }
    var key = event.key;
    var hold = holds.get(row);
    if (key === "z" || key === "Escape") {
      if (hold) { event.preventDefault(); hold.cancel(); return; }
      if (row.amqSignoffCancel) { event.preventDefault(); row.amqSignoffCancel(); return; }
    }
    if (key === "j" || key === "ArrowDown" || key === "k" || key === "ArrowUp") {
      event.preventDefault();
      var delta = key === "j" || key === "ArrowDown" ? 1 : -1;
      focusItem(currentInbox, rows(currentInbox).indexOf(row) + delta);
      return;
    }
    if (row.dataset.delivery) { return; }
    if (/^[1-9]$/.test(key)) {
      if (armOption(row, Number(key))) { event.preventDefault(); if (event.target !== row) { row.focus(); } }
    } else if (key === "Enter" && event.target === row) {
      var button = row.dataset.reselectRequired ? null : armedOption(row);
      if (!button && !row.dataset.reselectRequired && row.dataset.door !== "one-way") {
        button = row.querySelector(".recommended-choice[data-option]");
        if (button && button.hasAttribute("data-deny")) { button = null; }
      }
      if (!button) {
        event.preventDefault();
        status(row, row.dataset.door === "one-way" ? "One-way door: pick 1-9 first." : "Pick 1-9 first.");
        return;
      }
      event.preventDefault(); button.click();
    } else if (key === "e") {
      var own = row.querySelector(".own-words");
      if (own) {
        event.preventDefault(); own.open = true;
        var text = own.querySelector("textarea");
        if (text) { text.focus(); }
      }
    } else if (key === "?") {
      event.preventDefault();
      status(row, row.dataset.door === "one-way" ? "1-9 pick · Enter sign · e own words · j/k move · z undo" : "1-9 pick · Enter send · e own words · j/k move · z undo");
    }
  }
  content.addEventListener("keydown", onInboxKey);
  content.addEventListener("focusin", function (event) {
    var row = event.target.closest("[data-question]");
    if (!row || event.target === row || row.dataset.delivery || !row.dataset.armedOption) { return; }
    clearArmed(row);
    status(row, "");
  });
  content.addEventListener("click", function (event) {
    var button = event.target.closest("[data-undo-answer]");
    if (!button) { return; }
    var row = button.closest("[data-question]");
    if (!row) { row = button.closest("[data-dialog-item]"); }
    var hold = row && holds.get(row);
    if (hold) { event.preventDefault(); hold.cancel(); }
  });
  window.addEventListener("pagehide", function () {
    holds.forEach(function (hold, row) {
      if (row.dataset.door === "one-way" || hold.cancelOnHide) { hold.cancel(); }
      else { hold.flush(true); }
    });
  });
}());
