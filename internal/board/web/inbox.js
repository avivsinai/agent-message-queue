// The Inbox page script. The shared page script (page.js, loaded before this
// file) calls window.amqInbox: route(view) when the Inbox shows, filter(view)
// when it shows or its search changes, start(page) once every page script has
// run, on a page that can write, and pending() before a live update.
(function () {
  "use strict";
  // The address holds the Inbox route: the fragment names the panel
  // (#inbox/answered ...), ?kind= and ?team= narrow the waiting cards. A kind
  // or team counts only when the page has its chip, so an unknown ?team=
  // shows every team. A panel the page no longer has, such as the old
  // #inbox/mail, opens Waiting.
  function inboxRoute(view) {
    var requested = "";
    try { requested = decodeURIComponent(window.location.hash); } catch (e) { /* Waiting is the safe route. */ }
    var params = new URLSearchParams(window.location.search || "");
    var kind = params.get("kind") || "all", team = params.get("team");
    function has(selector, key, value) {
      return Array.prototype.some.call(view.querySelectorAll(selector), function (chip) { return chip.dataset[key] === value; });
    }
    return {
      panel: {"#inbox/answered":"answered", "#inbox/between":"between"}[requested] || "waiting",
      kind: has("[data-inbox-filter]", "inboxFilter", kind) ? kind : "all",
      team: has("[data-inbox-team-filter]", "inboxTeam", team) ? team : null
    };
  }
  // routeInbox shows the panel and the chips the address names.
  function routeInbox(view) {
    var route = inboxRoute(view);
    view.querySelectorAll("[data-inbox-panel]").forEach(function (node) { node.hidden = node.dataset.inboxPanel !== route.panel; });
    view.querySelectorAll("[data-inbox-tab]").forEach(function (tab) { tab.setAttribute("aria-pressed", String(tab.dataset.inboxTab === route.panel)); });
    view.querySelectorAll("[data-inbox-filter]").forEach(function (chip) { chip.setAttribute("aria-pressed", String(route.panel === "waiting" && chip.dataset.inboxFilter === route.kind)); });
    view.querySelectorAll("[data-inbox-team-filter]").forEach(function (chip) { chip.setAttribute("aria-pressed", String((chip.dataset.inboxTeam || null) === route.team)); });
  }
  // A card's search text is read once: a live update replaces the card
  // node, and with it this cache entry.
  var inboxSearchTexts = new WeakMap();
  function inboxSearchText(row) {
    if (!inboxSearchTexts.has(row)) {
      inboxSearchTexts.set(row, Array.prototype.map.call(row.querySelectorAll(".eyebrow, .question-title, .question-text"), function (node) { return node.textContent; }).join(" ").toLowerCase());
    }
    return inboxSearchTexts.get(row);
  }
  // filterInbox narrows the waiting cards by kind, team and search text at
  // once. Search text is read only for cards the kind and team let through.
  function filterInbox(view) {
    var route = inboxRoute(view);
    var search = view.querySelector(".view-search");
    var query = search ? search.value.trim().toLowerCase() : "";
    var narrowed = route.kind !== "all" || route.team !== null || !!query;
    var list = view.querySelector("[data-inbox-current]");
    var rows = list ? Array.prototype.slice.call(list.children) : [];
    var shown = 0;
    rows.forEach(function (row) {
      var visible = (route.kind === "all" || row.dataset.inboxKind === route.kind) &&
        (route.team === null || row.dataset.inboxTeam === route.team) &&
        (narrowed || row.dataset.inboxBeyondLimit !== "true" || "#" + row.id === window.location.hash) &&
        (!query || inboxSearchText(row).indexOf(query) !== -1);
      row.hidden = !visible;
      if (visible) { shown++; }
    });
    var empty = view.querySelector("[data-inbox-filter-empty]");
    if (empty) { empty.hidden = shown !== 0 || rows.length === 0 && !narrowed; }
    // The read line belongs to the message cards: it hides when a filter
    // hides every message card. Unread mail with no card keeps it under All
    // and Messages, with no team or search narrowing.
    var read = view.querySelector("[data-owner-messages-read]");
    var mailMore = read && read.hasAttribute("data-owner-mail-more") && (route.kind === "all" || route.kind === "message") && route.team === null && !query;
    if (read) { read.hidden = !mailMore && !rows.some(function (row) { return !row.hidden && row.dataset.inboxKind === "message"; }); }
    var more = view.querySelector("[data-inbox-more]");
    if (more) {
      var shownExtra = rows.filter(function (row) { return !row.hidden && row.dataset.inboxBeyondLimit === "true" && row.dataset.inboxKind !== "message"; }).length;
      var remaining = Math.max(0, Number(more.dataset.inboxMoreCount) - shownExtra);
      more.hidden = narrowed || remaining === 0;
      if (remaining > 0) { more.textContent = remaining + (remaining === 1 ? " more item" : " more items") + " not shown here. Choose a kind or a team above to see them."; }
    }
  }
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
      button.classList.toggle("selected", armed);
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
  // recommendedOption is the box Accept recommendation and Enter fall back
  // to. The server marks it only where a default is allowed (never on a
  // one-way door).
  function recommendedOption(row) {
    return row.querySelector(".recommended-choice[data-option]");
  }
  function clearArmed(row) {
    delete row.dataset.armedOption;
    options(row).forEach(function (button) {
      button.classList.toggle("selected", false);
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

  // start wires the answer controls of a page that can write. page holds
  // what the shared page script owns: say, token() (the current write token;
  // a live update can change it), signoff, the action id helpers, and
  // fresh(), whether the shown snapshot is still current.
  // It returns the hooks a live update calls around replacing the cards.
  function start(page) {
    var inbox = document.getElementById("inbox");
    function awayResult(message, error) {
      document.getElementById("inbox").querySelectorAll("[data-away-result]").forEach(function (node) {
        node.textContent = message;
        node.classList.toggle("answer-error", error);
      });
      page.say(message);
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
      if (!page.fresh()) { awayResult("Reload the page before changing the away period.", true); return; }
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
        var response = await fetch("actions", {method: "POST", headers: {"Content-Type": "application/json", "X-AMQ-Write-Token": page.token()}, body: JSON.stringify(payload)});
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
    function cards() { return content.querySelectorAll("[data-question], [data-overrule], [data-tool-approval], [data-dialog-item]"); }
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
    function controls(row) { return row.querySelectorAll("[data-option], [data-answer], [data-accept-recommended], [data-acknowledge], [data-overrule-option], [data-audit-disposition], [data-audit-submit], [data-audit-decline], [data-gate-action], [data-dialog-option], [data-dialog-text], [data-dialog-deny], .own-words textarea"); }
    // The page answers its cards itself, so their terminal fallbacks (copy
    // buttons, a no-command note) wait hidden. notSent shows them: the
    // terminal is then the owner's way to answer. A copy button copies
    // without showing the command.
    function fallbacks(row) { return row.querySelectorAll("[data-terminal-fallback]"); }
    function notSent(row, message, note) {
      fallbacks(row).forEach(function (node) { node.hidden = false; });
      if (row.querySelector("[data-terminal-fallback] [data-project-folder], [data-terminal-fallback][data-project-folder]")) {
        note = (note ? note + " " : "") + "Run it from the project folder.";
      }
      result(row, message, note, true);
    }
    // A spent Acknowledge stays disabled: the card stays open for an answer.
    function disable(row, disabled) { controls(row).forEach(function (node) { node.disabled = disabled || (row.dataset.acknowledged === "true" && node.hasAttribute("data-acknowledge")); }); }
    // An option box is the answer button and keeps its words; a transient
    // label (Sending…, Confirm denial) goes in its state line instead.
    function labelNode(button) { return (button.querySelector && button.querySelector("[data-option-state]")) || button; }
    // The chosen box shows as selected while its row has a delivery state
    // (held, sending, sent, unconfirmed); inbox.css keys the look on that.
    function markChosen(row, label) {
      row.querySelectorAll(".option[data-option]").forEach(function (box) { box.classList.toggle("is-chosen", box.dataset.option === label); });
    }
    var answerRows = new Map();
    var answerDeliveries = new Map();
    // A question card and an overrule row each keep their delivery across a
    // live update under one key.
    function deliveryKey(row) {
      if (row.dataset.question) { return row.dataset.question; }
      return row.dataset.overrule ? "overrule:" + row.dataset.overrule : "";
    }
    function deliveryState(row) {
      var state = row.dataset.delivery;
      if (!state && row.dataset.acknowledged === "true") { return {state:"acknowledged"}; }
      if (["sending", "sent", "unconfirmed"].indexOf(state) < 0) { return null; }
      var line = row.querySelector(".answer-result"), note = row.querySelector(".answer-note"), check = row.querySelector(".check-thread");
      var chosen = row.querySelector(".option.is-chosen");
      return {state:state, chosen:chosen ? chosen.dataset.option : "", message:line ? line.textContent : "", note:note ? note.textContent : "", check:check ? {
        command:check.querySelector("button").dataset.command,
        text:check.querySelector("button").textContent
      } : null};
    }
    // An acknowledged card keeps its answer controls; only Acknowledge is spent.
    function markAcknowledged(row) {
      row.dataset.acknowledged = "true";
      var button = row.querySelector("[data-acknowledge]");
      if (button) { button.disabled = true; button.textContent = "Acknowledged"; }
      result(row, "Acknowledged. The question stays open.", "", false);
    }
    function restoreDelivery(row, saved) {
      if (saved.state === "acknowledged") { markAcknowledged(row); return; }
      row.dataset.delivery = saved.state;
      disable(row, true);
      var line = row.querySelector(".answer-result");
      line.textContent = saved.message;
      line.classList.toggle("answer-error", saved.state === "unconfirmed");
      row.querySelector(".answer-note").textContent = saved.note;
      if (saved.chosen) { markChosen(row, saved.chosen); }
      if (saved.state === "sent") {
        row.querySelectorAll(".own-words, .audit-choices, .audit-batch-actions, .overrule-details").forEach(function (node) { node.hidden = true; });
      }
      // An unconfirmed overrule can be tried again: the retry reuses its id.
      if (saved.state === "unconfirmed" && row.dataset.overrule) { disable(row, false); }
      if (saved.state === "unconfirmed" && saved.check) {
        var check = row.querySelector(".check-thread");
        check.querySelector("button").dataset.command = saved.check.command;
        check.querySelector("button").textContent = saved.check.text;
        check.hidden = false;
      }
    }
    function rememberDelivery(row) {
      var delivery = deliveryState(row);
      if (delivery) { answerDeliveries.set(deliveryKey(row), delivery); }
      else { answerDeliveries.delete(deliveryKey(row)); }
    }
    // capture reads what a live update must keep: the focused card's
    // position, each armed answer (null: pick again), and delivery states.
    function capture() {
      var current = document.getElementById("inbox");
      var questions = current ? Array.prototype.slice.call(current.querySelectorAll("[data-question]")) : [];
      var armed = new Map();
      questions.forEach(function (row) {
        var selected = options(row)[Number(row.dataset.armedOption) - 1];
        if (selected) { armed.set(row.dataset.question, selected.dataset.option); }
        else if (row.dataset.reselectRequired) { armed.set(row.dataset.question, null); }
      });
      (current ? Array.prototype.slice.call(current.querySelectorAll("[data-question], [data-overrule]")) : []).forEach(function (row) {
        var delivery = deliveryState(row);
        if (delivery) { answerDeliveries.set(deliveryKey(row), delivery); }
      });
      return {focusIndex: questions.indexOf(document.activeElement), armed: armed, deliveries: answerDeliveries};
    }
    function result(row, message, note, error) {
      var line = row.querySelector(".answer-result");
      line.classList.toggle("answer-error", error);
      line.textContent = message;
      row.querySelector(".answer-note").textContent = note;
      page.say(message + " " + note);
    }
    function stale(row) {
      if (page.fresh()) { return false; }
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
      if (!page.validActionId(row.dataset.actionId) || row.dataset.gateDecision !== action) {
        row.dataset.actionId = page.newActionId(); row.dataset.gateDecision = action;
      }
      row.dataset.delivery = "sending";
      disable(row, true);
      button.setAttribute("aria-busy", "true");
      result(row, "Recording denial…", "Only the request and journal ids are sent.", false);
      function failed(message) {
        delete row.dataset.delivery; delete row.dataset.gateConfirm;
        button.textContent = "Deny this tool call";
        disable(row, false);
        notSent(row, message, "The gate state remains authoritative.");
      }
      function unconfirmed() {
        row.dataset.delivery = "unconfirmed"; delete row.dataset.gateConfirm;
        button.textContent = "Deny this tool call";
        disable(row, false);
        result(row, "Decision unconfirmed. Update to inspect the gate state.", "Retrying uses the same journal id.", true);
      }
      if (!navigator.onLine) { failed("Not recorded: the board server did not answer."); button.removeAttribute("aria-busy"); return; }
      try {
        var response = await fetch("actions", {method: "POST", headers: {"Content-Type": "application/json", "X-AMQ-Write-Token": page.token()}, body: JSON.stringify({action: action, item: requestID, action_id: row.dataset.actionId})});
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
        notSent(row, message, "The dialog remains authoritative. Update before retrying.");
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
            if (!page.signoff) {
              failed("Not recorded: this browser has no passkey support. Open the page in Safari or Chrome, or answer in the terminal.");
              return;
            }
            var signed = await page.signoff(row, payload, function (message, error) { result(row, message, "", error); });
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
            response = await fetch("actions", {method: "POST", headers: {"Content-Type": "application/json", "X-AMQ-Write-Token": page.token()}, body: JSON.stringify(payload), keepalive: keepalive});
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
      holdThenSend(row, Number(document.body.dataset.answerHoldMs), sendAnswer, holdLabel, denial ? "deny" : "");
    });
    content.addEventListener("click", async function (event) {
      var button = event.target.closest("[data-option], [data-answer], [data-acknowledge], [data-audit-submit], [data-audit-decline]");
      if (!button) { return; }
      var row = button.closest("[data-question]");
      if (!row || button.disabled || row.dataset.delivery || stale(row)) { return; }
      var payload = {action: "answer", item: row.dataset.question};
      if (row.dataset.oneWay === "true") { payload.expect = row.dataset.questionDigest || ""; }
      var permissionWrite = button.dataset.permlearnWrite === "true";
      if (row.dataset.permlearn === "true") { payload.action = permissionWrite ? "permlearn.write" : "permlearn.block"; }
      if (payload.action === "permlearn.block" && row.dataset.permlearnConfirm !== button.dataset.option) {
        row.dataset.permlearnConfirm = button.dataset.option;
        labelNode(button).textContent = "Confirm denial";
        result(row, "Confirm denial of this permission pattern.", "No decision has been sent.", false);
        return;
      }
      // A resolved confirmation leaves no "Confirm denial" on any box.
      if (row.dataset.permlearnConfirm) { row.querySelectorAll("[data-option-state]").forEach(function (state) { state.textContent = ""; }); }
      delete row.dataset.permlearnConfirm;
      if (button.hasAttribute("data-option")) {
        payload.option = button.dataset.option;
        // Request changes on a review sends the owner's words with it.
        if (button.hasAttribute("data-option-words")) {
          payload.text = row.querySelector(".own-words textarea").value;
          if (!payload.text.trim()) { result(row, "Write what to change, then choose " + payload.option + ".", "", true); return; }
        } else if (row.querySelector("[data-option-words]") && row.querySelector(".own-words textarea").value.trim()) {
          // Approve sends no words: typed words would be dropped without a word.
          result(row, "Clear your words, or choose Request changes.", "", true); return;
        }
      }
      else if (button.hasAttribute("data-acknowledge")) { payload.disposition = "acknowledge"; payload.text = "Acknowledged."; }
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
          notSent(row, "Not sent: the board server did not answer. Nothing was sent.", "Try again, or copy the answer and run it in your terminal.");
          return;
        }
        var questionID = row.dataset.question;
        answerRows.set(questionID, row);
        function currentRow() { return answerRows.get(questionID) || row; }
        var target = currentRow();
        target.dataset.delivery = "sending";
        disable(target, true);
        var label = labelNode(button).textContent;
        labelNode(button).textContent = "Sending…";
        button.setAttribute("aria-busy", "true");
        result(target, "Sending…", "", false);
        rememberDelivery(target);
        function uncertain(command, reason) {
          target = currentRow();
          target.dataset.delivery = "unconfirmed";
          var check = target.querySelector(".check-thread");
          if (command) { check.querySelector("button").dataset.command = command; }
          check.querySelector("button").textContent = "Copy thread command (Run from the project folder)";
          check.hidden = false;
          result(target, "Delivery unconfirmed. Check the thread:", reason || "", true);
          rememberDelivery(target);
        }
        try {
          var response, reply;
          if ((row.dataset.oneWay === "true" || permissionWrite) && (payload.option || payload.text)) {
            if (!page.signoff) {
              delete target.dataset.delivery;
              disable(target, false);
              notSent(target, "Not sent: this browser has no passkey support. Open the page in Safari or Chrome, or answer in the terminal.", "");
              rememberDelivery(target);
              return;
            }
            var signed = await page.signoff(target, payload, function (message, error, unavailable) {
              // No answer can be signed here: the terminal is the way left.
              if (unavailable) { notSent(target, message, "Copy the answer and run it in your terminal."); }
              else { result(target, message, "", error); }
            });
            if (!signed) {
              delete target.dataset.delivery;
              disable(target, false);
              rememberDelivery(target);
              return;
            }
            if (!signed.response) { uncertain(); return; }
            response = signed.response;
            reply = signed.reply;
          } else {
            var request = {method: "POST", headers: {"Content-Type": "application/json", "X-AMQ-Write-Token": page.token()}, body: JSON.stringify(payload)};
            if (keepalive) { request.keepalive = true; }
            response = await fetch("actions", request);
            reply = await response.json();
          }
          target = currentRow();
          if (response.ok && reply.id && payload.disposition === "acknowledge") {
            delete target.dataset.delivery;
            markAcknowledged(target);
            disable(target, false);
            rememberDelivery(target);
            return;
          }
          if (response.ok && reply.id) {
            target.dataset.delivery = "sent";
            target.querySelectorAll(".own-words, .audit-choices, .audit-batch-actions").forEach(function (node) { node.hidden = true; });
            var clock = new Date().toLocaleTimeString([], {hour: "2-digit", minute: "2-digit", hour12: false});
            var answer = payload.context ? "review dispositions" : (payload.disposition || payload.option || payload.text);
            // Answered lists questions only: a review leaves the Inbox.
            var after = target.dataset.review !== undefined ? "The review leaves the Inbox at the next update." : "It moves to Answered at the next update.";
            result(target, "Sent to " + reply.recipient + ": " + answer + ". " + clock + ".", after, false);
            rememberDelivery(target);
          } else if (response.status >= 400 && response.status < 500 && reply.reason) {
            delete target.dataset.delivery;
            disable(target, false);
            // A closed item was answered elsewhere: a terminal answer would
            // answer it twice.
            if (reply.outcome === "closed") { result(target, "Not sent: it was already answered or closed.", "Reload the page.", true); }
            else { notSent(target, "Not sent: " + reply.reason + ".", "Copy the answer and run it in your terminal."); }
            rememberDelivery(target);
          } else { uncertain(reply.check_thread, reply.reason); }
        } catch (_) { uncertain(); }
        finally { if (payload.disposition !== "acknowledge" || !button.disabled) { labelNode(button).textContent = label; } button.removeAttribute("aria-busy"); }
      }
      var holdLabel = payload.context ? "review dispositions" : (payload.disposition || payload.option || payload.text);
      // The answer is valid now: an earlier warning no longer applies.
      var warning = row.querySelector(".answer-result");
      if (warning && warning.textContent) { result(row, "", "", false); }
      // An answer that is not an option leaves no box chosen.
      markChosen(row, payload.option);
      if ((row.dataset.oneWay === "true" || permissionWrite) && (payload.option || payload.text)) {
        sendAnswer(false);
      } else {
        holdThenSend(row, Number(document.body.dataset.answerHoldMs), sendAnswer, holdLabel, button.dataset.effect);
      }
    });
    // An overrule keeps one request id per decision and option until it is
    // sent. A retry after a failure, a live update or a reload reuses it, so
    // the board tells a retry from a second overrule and never sends twice.
    var overruleAttempts = new Map();
    function overruleStorageKey(row) { return page.storageKey + ":overrule:" + row.dataset.overrule; }
    function overruleActionId(row, option) {
      var attempt = overruleAttempts.get(row.dataset.overrule);
      if (!attempt) {
        try { attempt = JSON.parse(window.sessionStorage.getItem(overruleStorageKey(row)) || "null"); } catch (_) { attempt = null; }
      }
      if (!attempt || attempt.option !== option || !page.validActionId(attempt.id)) { attempt = {option: option, id: page.newActionId()}; }
      overruleAttempts.set(row.dataset.overrule, attempt);
      try { window.sessionStorage.setItem(overruleStorageKey(row), JSON.stringify(attempt)); } catch (_) { /* the retry still reuses the id on this page */ }
      return attempt.id;
    }
    function overruleDone(row) {
      overruleAttempts.delete(row.dataset.overrule);
      try { window.sessionStorage.removeItem(overruleStorageKey(row)); } catch (_) { /* storage is optional */ }
    }
    content.addEventListener("click", async function (event) {
      var button = event.target.closest("[data-overrule-option]");
      if (!button) { return; }
      var row = button.closest("[data-overrule]");
      if (!row || button.disabled || row.dataset.delivery === "sending" || row.dataset.delivery === "sent" || stale(row)) { return; }
      var option = button.dataset.overruleOption;
      if (!navigator.onLine) {
        notSent(row, "Not sent: the board server did not answer. Nothing was sent.", "Copy the command and run it in your terminal.");
        return;
      }
      var key = deliveryKey(row);
      answerRows.set(key, row);
      // A live update can replace the row while the send runs: the reply
      // goes to the row on the page now.
      function currentRow() { return answerRows.get(key) || row; }
      var actionId = overruleActionId(row, option);
      row.dataset.delivery = "sending";
      disable(row, true);
      var label = button.textContent;
      button.textContent = "Sending…";
      button.setAttribute("aria-busy", "true");
      result(row, "Sending…", "", false);
      rememberDelivery(row);
      function uncertain() {
        var target = currentRow();
        target.dataset.delivery = "unconfirmed";
        target.querySelector(".check-thread").hidden = false;
        disable(target, false);
        result(target, "Delivery unconfirmed. Check the thread:", "Trying again cannot send it twice.", true);
        rememberDelivery(target);
      }
      try {
        var response = await fetch("actions", {method: "POST", headers: {"Content-Type": "application/json", "X-AMQ-Write-Token": page.token()}, body: JSON.stringify({action: "overrule", action_id: actionId, item: row.dataset.overrule, option: option})});
        var reply = await response.json();
        var target = currentRow();
        if (response.ok && reply.id) {
          overruleDone(target);
          target.dataset.delivery = "sent";
          target.querySelectorAll(".overrule-details").forEach(function (node) { node.hidden = true; });
          var clock = new Date().toLocaleTimeString([], {hour: "2-digit", minute: "2-digit", hour12: false});
          result(target, "Overrule sent to " + reply.recipient + ": " + option + ". " + clock + ".", "The row shows this reply at the next update.", false);
          rememberDelivery(target);
        } else if (response.status >= 400 && response.status < 500 && reply.reason) {
          // Nothing was sent: a retry is a new overrule with a new id.
          overruleDone(target);
          delete target.dataset.delivery;
          disable(target, false);
          notSent(target, "Not sent: " + reply.reason + ".", "Copy the command and run it in your terminal.");
          rememberDelivery(target);
        } else { uncertain(); }
      } catch (_) { uncertain(); }
      finally { button.textContent = label; button.removeAttribute("aria-busy"); }
    });
    // Accept recommendation answers exactly as a click on the recommended box:
    // the same hold, permission and sign-off steps.
    content.addEventListener("click", function (event) {
      var accept = event.target.closest("[data-accept-recommended]");
      if (!accept || accept.disabled) { return; }
      var recommended = recommendedOption(accept.closest("[data-question]"));
      if (recommended) { event.preventDefault(); recommended.click(); }
    });
    // The answer keys: 1-9 arm a box, Enter sends, z undoes a hold.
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
        if (!button && !row.dataset.reselectRequired) {
          // One key must not send a denial or an answer of unknown effect:
          // Enter takes the recommended box only when it allows.
          button = recommendedOption(row);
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
        status(row, row.dataset.door === "one-way" ? "1-9 pick · Enter sign · e own words · j/k move" : "1-9 pick · Enter send · e own words · j/k move · z undo");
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
    // restore wires the cards a live update put in place, with what capture
    // kept; savedFocus is the id that held focus before the update.
    function restore(snapshot, savedFocus) {
      var focusIndex = snapshot ? snapshot.focusIndex : -1;
      var armedAnswers = snapshot && snapshot.armed, deliveryStates = snapshot && snapshot.deliveries;
      var currentRows = cards();
      var currentAnswerRows = new Map();
      var currentInbox = document.getElementById("inbox");
      var currentQuestions = currentInbox ? Array.prototype.slice.call(currentInbox.querySelectorAll("[data-question]")) : [];
      // A settled card can disappear. Keep keyboard focus at the same position.
      var nextFocus = null;
      if (focusIndex >= 0 && !document.getElementById(savedFocus) && currentQuestions.length) {
        nextFocus = currentQuestions[Math.min(focusIndex, currentQuestions.length - 1)];
      }
      restoreAwayControls();
      currentRows.forEach(function (row) {
        if (deliveryKey(row)) { currentAnswerRows.set(deliveryKey(row), row); }
        if (armedAnswers && armedAnswers.has(row.dataset.question)) {
          var label = armedAnswers.get(row.dataset.question);
          if (label === null) { row.dataset.reselectRequired = "true"; }
          else { restoreOption(row, label); }
        }
        if (row.dataset.ownerAudit !== undefined) { auditChoices.set(row, {}); }
        fallbacks(row).forEach(function (node) { node.hidden = true; });
        row.querySelector(".answer-controls").hidden = false;
        row.querySelectorAll("[data-option], [data-acknowledge], [data-overrule-option], [data-audit-disposition], [data-audit-submit], [data-audit-decline], [data-gate-action], [data-dialog-option], [data-dialog-text], [data-dialog-deny]").forEach(function (node) { node.hidden = false; });
        // Option boxes carry the words on every page and render disabled; the
        // live page enables them, then delivery and staleness may disable again.
        row.querySelectorAll("[data-option]").forEach(function (node) { node.disabled = false; });
        if (deliveryStates && deliveryStates.has(deliveryKey(row))) { restoreDelivery(row, deliveryStates.get(deliveryKey(row))); }
        if (!row.dataset.delivery) { stale(row); }
      });
      answerRows = currentAnswerRows;
      if (nextFocus) {
        nextFocus.focus();
        requireReselect(nextFocus, "Focus moved. Pick 1-9 first.");
      }
    }
    restore();
    window.setInterval(function () { cards().forEach(function (row) { if (!row.dataset.delivery) { stale(row); } }); }, 30000);
    return {restore: restore, capture: capture};
  }

  window.amqInbox = {route: routeInbox, filter: filterInbox, start: start, pending: function () { return holds.size > 0; }};
  document.addEventListener("click", function (event) {
    // An Inbox chip changes the address, then the Inbox reads it again. A
    // panel chip opens its panel. A kind chip keeps the team; a team chip
    // keeps the kind, and pressing the chosen team or All teams shows every
    // team; Show all clears both (its shared clear-search class clears the
    // search text). Kinds and teams filter the Waiting panel, so a chip
    // returns there.
    var chip = event.target.closest && event.target.closest("[data-inbox-filter], [data-inbox-team-filter], [data-inbox-filter-reset], [data-inbox-tab]");
    var view = chip && chip.closest('section[data-view="inbox"]');
    if (!view) { return; }
    if (chip.hasAttribute("data-inbox-tab")) { window.location.hash = "#inbox/" + chip.dataset.inboxTab; return; }
    var params = new URLSearchParams(window.location.search || "");
    if (chip.hasAttribute("data-inbox-team-filter")) {
      var team = chip.dataset.inboxTeam;
      if (!team || params.get("team") === team) { params.delete("team"); } else { params.set("team", team); }
    }
    else if (chip.hasAttribute("data-inbox-filter-reset")) { params.delete("kind"); params.delete("team"); }
    else if (chip.dataset.inboxFilter === "all") { params.delete("kind"); }
    else { params.set("kind", chip.dataset.inboxFilter); }
    var query = params.toString();
    history.replaceState(null, "", window.location.pathname + (query ? "?" + query : "") + "#inbox");
    routeInbox(view);
    filterInbox(view);
  });
}());
