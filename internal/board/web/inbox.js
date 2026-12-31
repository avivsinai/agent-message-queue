// The Inbox page script. The shared page script (page.js, loaded before this
// file) calls window.amqInbox: route(view) when the Inbox shows, filter(view)
// when it shows or its search changes, start(page) once every page script has
// run, on a page that can write, and pending() before a live update.
(function () {
  "use strict";
  // The address holds the Inbox route. The fragment names the tab, and the
  // shared page script shows its part: #inbox/answered, #inbox/between and
  // #inbox/mail (Messages). ?kind= and ?team= narrow the waiting items. A
  // kind or team counts only when the page has its chip or its select
  // option, so an unknown ?team= shows every team.
  function inboxRoute(view) {
    var params = new URLSearchParams(window.location.search || "");
    var kind = params.get("kind") || "all", team = params.get("team");
    function has(selector, value) {
      return Array.prototype.some.call(view.querySelectorAll(selector), value);
    }
    return {
      kind: has("[data-inbox-filter]", function (chip) { return chip.dataset.inboxFilter === kind; }) ? kind : "all",
      team: team && has("[data-inbox-team-select] option", function (option) { return option.value === team; }) ? team : null
    };
  }
  // routeInbox shows the chip and the team the address names. With nothing
  // waiting, Waiting shows the decided and answered lists under its line.
  function routeInbox(view) {
    var route = inboxRoute(view);
    view.querySelectorAll("[data-inbox-filter]").forEach(function (chip) { chip.setAttribute("aria-pressed", String(chip.dataset.inboxFilter === route.kind)); });
    var select = view.querySelector("[data-inbox-team-select]");
    if (select) { select.value = route.team || ""; }
    var waiting = view.querySelector('[data-inbox-panel="waiting"]'), quiet = view.querySelector("[data-inbox-quiet]");
    if (waiting && quiet && !waiting.hidden) { quiet.hidden = false; }
  }
  // A card's search text is read once: a live update replaces the card
  // node, and with it this cache entry.
  var inboxSearchTexts = new WeakMap();
  function inboxSearchText(row) {
    if (!inboxSearchTexts.has(row)) {
      inboxSearchTexts.set(row, Array.prototype.map.call(row.querySelectorAll(".eyebrow, .item-byline, .question-title, .question-text, .item-main, .row-title, .row-text, .row-meta"), function (node) { return node.textContent; }).join(" ").toLowerCase());
    }
    return inboxSearchTexts.get(row);
  }
  // searchRows narrows the rows of Answered, Between agents and Messages by
  // the search text, with one rule for every list. Under a search the count
  // of a list is the number of rows it shows, and a list with no row left
  // hides with its heading. A closed "Show n more" opens while a row in it
  // matches and closes again after. The line of a part shows when the search
  // leaves the part no row. The read line of Messages stays: it speaks of
  // every unread message.
  var searchOpened = {};
  function searchRows(view, query) {
    var each = function (nodes, act) { Array.prototype.forEach.call(nodes, act); };
    var seen = function (node) {
      return Array.prototype.filter.call(node.querySelectorAll("[data-inbox-row]"), function (row) { return !row.hidden; }).length;
    };
    each(view.querySelectorAll("[data-inbox-panel]"), function (panel) {
      each(panel.querySelectorAll("[data-inbox-row]"), function (row) {
        row.hidden = !!query && inboxSearchText(row).indexOf(query) === -1;
      });
      each(panel.querySelectorAll("[data-inbox-rows-more]"), function (more) {
        var found = !!query && seen(more) > 0;
        if (found && !more.open) { more.open = true; searchOpened[more.id] = true; }
        else if (!found && searchOpened[more.id]) { more.open = false; delete searchOpened[more.id]; }
        more.hidden = !!query && !found;
      });
      each(panel.querySelectorAll("[data-inbox-rows]"), function (list) {
        var count = list.querySelector("[data-inbox-rows-count]");
        list.hidden = !!query && seen(list) === 0;
        if (count) { count.textContent = String(seen(list)); }
      });
      var none = panel.querySelector("[data-inbox-search-empty]");
      if (none) { none.hidden = !query || seen(panel) > 0; }
    });
  }
  // filterInbox narrows the waiting items by kind, team and search text at
  // once. Search text is read only for items the kind and team let through.
  // A group with no item left hides with its heading.
  // The search text narrows the rows of the other parts too (searchRows).
  function filterInbox(view) {
    var route = inboxRoute(view);
    var search = view.querySelector(".view-search");
    var query = search ? search.value.trim().toLowerCase() : "";
    var narrowed = route.kind !== "all" || route.team !== null || !!query;
    var list = view.querySelector("[data-inbox-current]");
    var rows = list ? Array.prototype.slice.call(list.querySelectorAll("[data-inbox-kind]")) : [];
    var shown = 0;
    rows.forEach(function (row) {
      var visible = (route.kind === "all" || row.dataset.inboxKind === route.kind) &&
        (route.team === null || row.dataset.inboxTeam === route.team) &&
        (narrowed || row.dataset.inboxBeyondLimit !== "true" || "#" + row.id === window.location.hash) &&
        (!query || inboxSearchText(row).indexOf(query) !== -1);
      row.hidden = !visible;
      if (visible) { shown++; }
    });
    // A list's count is the rows the owner can see in it. With no filter it
    // is every row of the list: the "more" line speaks of the rows past the limit.
    Array.prototype.forEach.call(list ? list.querySelectorAll("[data-inbox-group]") : [], function (group) {
      var all = group.querySelectorAll("[data-inbox-kind]");
      var seen = Array.prototype.filter.call(all, function (row) { return !row.hidden; }).length;
      var count = group.querySelector(".inbox-group-count");
      group.hidden = !seen;
      if (count) { count.textContent = String(narrowed ? seen : all.length); }
    });
    var empty = view.querySelector("[data-inbox-filter-empty]");
    // With nothing waiting, a search reads the lists below, and their line
    // says when it finds no row.
    if (empty) { empty.hidden = shown !== 0 || rows.length === 0 && route.kind === "all" && route.team === null; }
    var more = view.querySelector("[data-inbox-more]");
    if (more) {
      var shownExtra = rows.filter(function (row) { return !row.hidden && row.dataset.inboxBeyondLimit === "true"; }).length;
      var remaining = Math.max(0, Number(more.dataset.inboxMoreCount) - shownExtra);
      more.hidden = narrowed || remaining === 0;
      var number = more.querySelector("[data-inbox-more-items]");
      if (remaining > 0 && number) { number.textContent = remaining + (remaining === 1 ? " more item" : " more items"); }
    }
    searchRows(view, query);
  }
  var holds = new Map();

  // A card's options are native radio inputs; choices adds the row "Answer
  // in your own words". A press on one chooses it and sends nothing.
  function options(row) {
    return Array.prototype.slice.call(row.querySelectorAll("[data-option]"));
  }
  function choices(row) {
    return Array.prototype.slice.call(row.querySelectorAll("[data-option], [data-own-words]"));
  }
  function chosen(row) {
    return choices(row).filter(function (input) { return input.checked; })[0] || null;
  }
  // wordsField is the text box of a row that sends the owner's words.
  function wordsField(input) {
    return input.closest(".option").querySelector("textarea");
  }
  // status puts one plain line where the card speaks: beside the bar button,
  // or on the result line of a card with no bar.
  function status(row, text) {
    var line = row.querySelector("[data-answer-say]") || row.querySelector(".answer-result");
    if (line) { line.textContent = text; }
  }
  // rowControl is what holds the focus of an item: the row that opens it.
  function rowControl(row) {
    return row.querySelector(".item-open > summary") || row;
  }

  // holdThenSend keeps the answer local until the hold ends, and draws the
  // clock with Undo and Send now. The caller owns the existing POST;
  // keepalive is true only when pagehide flushes it. hold.what names the act
  // ("Sending answer C"), hold.detail is the line under it, hold.say speaks
  // to a screen reader at the start and at 5 s, hold.undone runs after Undo.
  // The clock takes the place of the control that started it, so a second
  // press of a double press lands on Undo or Send now: both ignore a press
  // in the first half second.
  var holdSettleMs = 500;
  function holdThenSend(row, ms, send, hold) {
    if (holds.has(row)) { return holds.get(row); }
    if (!(ms > 0)) {
      send(false);
      return {cancel: function () {}, flush: function () {}};
    }
    var timer, ticker, done = false, left = ms, started = Date.now();
    function part(tag, name, text) {
      var node = document.createElement(tag);
      if (name) { node.className = name; }
      if (text) { node.textContent = text; }
      return node;
    }
    var box = part("div", "answer-hold");
    var meter = part("div", "answer-hold-meter"), fill = part("span");
    // The meter runs in a straight line for the whole hold. With reduced
    // motion the shared stylesheet stops the animation, and the width set
    // each second moves it one step at a time.
    fill.style.animationDuration = ms + "ms";
    meter.appendChild(fill);
    var title = part("h3", "answer-hold-title");
    var undo = document.createElement("button");
    undo.className = "btn primary";
    undo.textContent = "Undo";
    var now = document.createElement("button");
    now.className = "btn";
    now.textContent = "Send now";
    undo.type = now.type = "button";
    undo.dataset.undoAnswer = now.dataset.sendNow = "";
    var actions = part("div", "answer-hold-actions");
    actions.appendChild(undo);
    actions.appendChild(now);
    [meter, title, part("p", "", hold.detail || "Nothing is sent until the clock ends."), actions].forEach(function (node) { box.appendChild(node); });
    function clock() {
      var seconds = Math.ceil(left / 1000);
      title.textContent = hold.what + " in " + seconds + "\u00a0s";
      fill.style.width = (100 * left / ms) + "%";
      return seconds;
    }
    var first = clock();
    row.querySelector(".answer-controls").appendChild(box);
    row.dataset.delivery = "holding";
    undo.focus();
    if (hold.say) { hold.say(hold.what + " in " + first + " seconds. Undo stops it."); }

    function cleanup() {
      window.clearTimeout(timer);
      window.clearInterval(ticker);
      holds.delete(row);
      box.remove();
      delete row.dataset.delivery;
    }
    function cancel() {
      if (done) { return; }
      done = true;
      cleanup();
      if (holds.size === 0 && window.dispatchEvent) { window.dispatchEvent(new Event("amq-hold-end")); }
      if (hold.undone) { hold.undone(); }
      else { status(row, "Answer cancelled. Nothing was sent."); }
    }
    function flush(keepalive) {
      if (done) { return; }
      if (row.isConnected === false) { cancel(); return; }
      done = true;
      cleanup();
      send(keepalive === true);
    }
    // A clock that moved back does not lock the two buttons.
    function settled() {
      var age = Date.now() - started;
      return age < 0 || age >= holdSettleMs;
    }
    var controller = {cancel: cancel, flush: flush, settled: settled, cancelOnHide: hold.effect !== "allow"};
    holds.set(row, controller);
    timer = window.setTimeout(function () { flush(false); }, ms);
    ticker = window.setInterval(function () {
      left = Math.max(0, left - 1000);
      if (clock() === 5 && hold.say) { hold.say(hold.what + " in 5 seconds."); }
    }, 1000);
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
    function showMessageActions() {
      content.querySelectorAll("[data-message-action]").forEach(function (button) { button.hidden = false; });
    }
    // Dismiss and Bring back send the messages that the server drew in the
    // row. A second press sets the same mark again, so a retry is safe.
    async function changeMessages(button) {
      if (button.disabled) { return; }
      var row = button.closest("[data-inbox-row]"), line = row.querySelector("[data-message-result]");
      var restoring = button.dataset.messageAction === "message.restore";
      function report(text, error) {
        line.textContent = text;
        line.classList.toggle("answer-error", error);
        page.say(text);
      }
      // The row can leave its list: the focus then goes to the next one.
      var rows = Array.prototype.filter.call(row.parentNode.querySelectorAll("[data-inbox-row]"), function (other) { return !other.hidden; });
      var at = rows.indexOf(row), next = rows[at + 1] || rows[at - 1];
      button.disabled = true;
      button.setAttribute("aria-busy", "true");
      var failure = "";
      try {
        var response = await fetch("actions", {method: "POST", headers: {"Content-Type": "application/json", "X-AMQ-Write-Token": page.token()}, body: JSON.stringify({action: button.dataset.messageAction, payload: button.dataset.payload})});
        var reply = await response.json().catch(function () { return null; });
        if (!response.ok || !reply || !reply.ok) { failure = "Not done: " + (reply && reply.reason || "the board gave no reason") + "."; }
      } catch (_) { failure = "The board did not confirm this. Try again."; }
      button.removeAttribute("aria-busy");
      if (failure) { button.disabled = false; report(failure, true); return; }
      report(restoring ? "Brought back." : "Dismissed.", false);
      // An update does nothing while another check runs, so ask again.
      for (var tries = 0; tries < 6 && row.isConnected; tries++) {
        if (tries) { await new Promise(function (resolve) { setTimeout(resolve, 500); }); }
        await page.update();
      }
      // The update puts a lost focus on the page itself. A focus that the
      // owner moved meanwhile stays.
      if (row.isConnected || [document.body, content, null].indexOf(document.activeElement) === -1) { return; }
      var kept = document.getElementById(row.id), target = kept && !kept.closest("details:not([open])") ? kept : next && document.getElementById(next.id);
      target = target && target.querySelector("summary") || document.querySelector('[data-tab="inbox/mail"]');
      if (target) { target.focus(); }
    }
    showMessageActions();
    content.addEventListener("click", function (event) {
      var button = event.target.closest("[data-message-action]");
      if (button) { changeMessages(button); }
    });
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
    function controls(row) { return row.querySelectorAll("[data-overrule-option], [data-audit-disposition], [data-audit-submit], [data-audit-decline], [data-gate-action], [data-dialog-option], [data-dialog-text], [data-dialog-deny], .own-words textarea"); }
    // The page answers its cards itself, so their terminal fallbacks (copy
    // buttons, a no-command note) wait hidden. notSent shows them on a card
    // with no answer bar: the terminal is then the owner's way to answer. A
    // copy button copies without showing the command.
    function fallbacks(row) { return row.querySelectorAll("[data-terminal-fallback]"); }
    function notSent(row, message, note) {
      fallbacks(row).forEach(function (node) { node.hidden = false; });
      if (row.querySelector("[data-terminal-fallback] [data-project-folder], [data-terminal-fallback][data-project-folder]")) {
        note = (note ? note + " " : "") + "Run it from the project folder.";
      }
      result(row, message, note, true);
    }
    function disable(row, disabled) { controls(row).forEach(function (node) { node.disabled = disabled; }); }
    var answerRows = new Map();
    var answerDeliveries = new Map();
    var acknowledged = new Set();
    // A question card and an overrule row each keep their delivery across a
    // live update under one key.
    function deliveryKey(row) {
      if (row.dataset.question) { return row.dataset.question; }
      return row.dataset.overrule ? "overrule:" + row.dataset.overrule : "";
    }
    // A card with an answer bar shows one state at a time in the place of the
    // bar. show keeps that state under the card's key, so a live update draws
    // it again; the other rows keep theirs in their result lines.
    function hasBar(row) { return !!row.querySelector("[data-answer-bar]"); }
    // passkey is the published passkey state; a card reads the state of the
    // address that shows this page. The board's computer has its own key, and
    // the private address has another.
    var passkey = page.passkey ? page.passkey() : null;
    function onThisComputer() { return /^(localhost|127\.0\.0\.1|\[::1\])$/.test(window.location.hostname || "localhost"); }
    function passkeyHere() { return !passkey ? "" : onThisComputer() ? passkey.state || "" : passkey.proxy || ""; }
    function passkeySetup() { return "amq-board passkey add" + (onThisComputer() ? "" : " --address " + window.location.origin); }
    // A one-way door on an address with no passkey cannot send from the page:
    // the card says so before the owner chooses.
    function needsPasskey(row) { return row.dataset.oneWay === "true" && passkeyHere() === "unregistered"; }
    // passkeyChecked is what the last Check again found, for the cards that
    // still wait for the setup.
    var passkeyChecked = "";
    // passkeyWaits holds, per card, the stop of a passkey prompt that is open.
    var passkeyWaits = new Map();
    // An update that brought no newer page leaves the page out of date.
    var updateTried = false;
    function agent(row) { return row.dataset.answerTo || "the agent"; }
    function holdMs() { return Number(document.body.dataset.answerHoldMs); }
    function write(node, parts) {
      node.textContent = "";
      (parts || []).forEach(function (part) {
        if (typeof part === "string") { node.appendChild(document.createTextNode(part)); return; }
        var mark = document.createElement(part.code ? "code" : "strong");
        mark.textContent = part.code || part.strong;
        node.appendChild(mark);
      });
    }
    // A reason from the server can name a command between backticks: the
    // card shows it as code.
    function coded(text) {
      var parts = String(text).split("`");
      if (parts.length % 2 === 0) { return [text]; }
      return parts.map(function (part, i) { return i % 2 ? {code: part} : part; }).filter(function (part) { return part !== ""; });
    }
    function plain(parts) { return (parts || []).map(function (part) { return typeof part === "string" ? part : part.code || part.strong; }).join(""); }
    function sentence(text) {
      text = String(text || "").replace(/^Not sent: /, "").trim();
      if (!text) { return "The board refused the answer."; }
      text = text.charAt(0).toUpperCase() + text.slice(1);
      return /[.!?]$/.test(text) ? text : text + ".";
    }
    function nameOf(input) { return input.hasAttribute("data-own-words") ? {own: true} : {option: input.dataset.option}; }
    function named(row, name) {
      return choices(row).filter(function (input) { return name.own ? input.hasAttribute("data-own-words") : input.dataset.option === name.option; })[0] || null;
    }
    // The command that sends the chosen answer from a terminal: the option's
    // own, or the one that reads the owner's words.
    function copyOf(row, input) {
      var free = row.querySelector("[data-own-words]");
      var from = input.dataset.answerCommand ? input : free && free.dataset.answerCommand ? free : null;
      if (!from) { return null; }
      var where = from.hasAttribute("data-project-folder") ? " in the project folder" : "";
      var copy = {command: from.dataset.answerCommand, folder: where !== ""};
      if (from === input && input.hasAttribute("data-option")) {
        copy.label = "Copy the command for answer " + input.dataset.letter;
        copy.note = "The command sends the same answer from a terminal" + where + ".";
      } else {
        copy.label = "Copy the answer command";
        copy.note = "The command reads your answer from a terminal" + where + ".";
      }
      return copy;
    }
    // attemptOf reads the chosen row: what it sends and how the card names it.
    // missing says why the row cannot send yet.
    function attemptOf(row) {
      var input = chosen(row);
      if (!input) { return null; }
      var own = input.hasAttribute("data-own-words"), field = wordsField(input);
      var payload = {action: "answer", item: row.dataset.question};
      if (row.dataset.teamRequest === "true") {
        payload.action = row.dataset.answerAction;
        payload.action_id = row.dataset.question;
      }
      if (row.dataset.oneWay === "true") { payload.expect = row.dataset.questionDigest || ""; }
      var permissionWrite = input.dataset.permlearnWrite === "true";
      if (row.dataset.permlearn === "true") { payload.action = permissionWrite ? "permlearn.write" : "permlearn.block"; }
      if (!own) { payload.option = input.dataset.option; }
      if (field) { payload.text = field.value; }
      var attempt = {payload: payload, chosen: nameOf(input), effect: input.dataset.effect, copy: copyOf(row, input),
        // A one-way door and a permission write go through the passkey: no
        // hold on the page, no undo.
        signed: row.dataset.oneWay === "true" || permissionWrite};
      if (own) {
        attempt.button = attempt.signed ? "Confirm your answer with your passkey" : "Send your answer";
        attempt.name = "your answer"; attempt.words = ["your words"];
        attempt.answered = [{strong: "in your own words"}];
      } else {
        var letter = input.dataset.letter;
        attempt.button = attempt.signed ? "Confirm " + letter + " with your passkey" : "Send answer " + letter;
        attempt.name = "answer " + letter;
        attempt.words = field ? [{strong: payload.option}, " and your words"] : [{strong: payload.option}];
        attempt.answered = field ? [{strong: letter + " · " + payload.option}, " with your words"] : [{strong: letter + " · " + payload.option}];
      }
      if (row.dataset.teamRequest === "true" && !own) {
        if (payload.option === "Approve") {
          attempt.button = "Approve team"; attempt.name = "team approval";
        } else if (payload.option === "Check again") {
          // Recovery repeats the signed approval; it is not a refusal.
          attempt.button = "Check team start"; attempt.name = "team check";
        } else {
          attempt.button = "Decline team"; attempt.name = "team refusal";
        }
        attempt.words = [{strong: payload.option}];
        attempt.answered = [{strong: payload.option}];
      }
      attempt.what = "Sending " + attempt.name;
      attempt.sending = attempt.what + " to " + agent(row) + "…";
      attempt.detail = "To " + agent(row) + ". Nothing is sent until the clock ends.";
      if (row.dataset.teamRequest === "true" && !own) {
        attempt.detail = "The server checks this exact saved request again before creating anything.";
      }
      if (field && !field.value.trim()) { attempt.missing = own ? "Write your answer first." : "Write what to change first."; }
      return attempt;
    }
    function acknowledgement(row) {
      var telling = "Telling " + agent(row) + " you saw it";
      return {acknowledge: true, payload: {action: "answer", item: row.dataset.question, disposition: "acknowledge", text: "Acknowledged."},
        chosen: null, copy: null, signed: false, name: "your message", what: telling, sending: telling + "…", detail: "Nothing is sent until the clock ends."};
    }
    // ready is the bar of a card that waits for the owner: what the button
    // sends, or why it cannot send yet.
    function ready(row, attempt) {
      var to = agent(row);
      var label = attempt ? attempt.button : "Choose an answer";
      if (!page.fresh()) {
        // The update keeps the choice and the words, so nothing is lost.
        var old = updateTried ? "The update did not bring a newer page, so this page is still out of date." : "This page is out of date. Update it, then answer.";
        return {label: label, off: true, update: true, say: [old + " Your choice and your words stay."]};
      }
      updateTried = false;
      if (!attempt) {
        return {label: label, off: true, say: [row.dataset.oneWay === "true" ? "Then the board asks for your passkey and sends it to " + to + " at once." : "Then one press sends it to " + to + "."]};
      }
      if (attempt.missing) { return {label: label, off: true, say: [attempt.missing]}; }
      var seconds = Math.ceil(holdMs() / 1000);
      var tail = attempt.signed ? " at once. There is no undo." : seconds > 0 ? ". You can undo for " + seconds + "\u00a0s." : " at once.";
      return {label: label, off: false, say: ["Sends "].concat(attempt.words, [" to " + to + tail])};
    }
    // drawn holds, for each card, what its bar was drawn for. The browser can
    // change a choice or a text with no event (it restores them when the owner
    // comes back to the page): the bar button sends only what the bar names.
    var drawn = new WeakMap();
    function sends(attempt) { return attempt ? JSON.stringify(attempt.payload) : ""; }
    // draw shows the one state of a card with a bar: the bar (ready, nothing
    // chosen, sending), the hold clock, a notice (not sent, saved and not
    // finished, not confirmed), or the folded receipt (sent, answered in
    // another place).
    function draw(row) {
      var bar = row.querySelector("[data-answer-bar]");
      if (!bar) { return; }
      var state = row.dataset.delivery || "", view = answerDeliveries.get(deliveryKey(row)) || {};
      // A refused answer, and a saved choice that is not finished, leave the
      // options open: another choice starts again. An old page leaves them
      // open too: only the send waits for the update.
      var locked = state !== "" && !reopens(state);
      choices(row).forEach(function (input) {
        input.disabled = locked;
        var field = wordsField(input);
        if (field) { field.disabled = locked; }
      });
      var tell = row.querySelector("[data-acknowledge]");
      if (tell) { tell.disabled = state !== "" || !page.fresh(); }
      var folded = state === "sent" || state === "closed";
      row.classList.toggle("is-folded", folded);
      var receipt = row.querySelector("[data-answer-receipt]");
      receipt.hidden = !folded;
      if (folded) {
        write(receipt.querySelector(".answer-receipt-line"), view.receipt);
        receipt.querySelector(".answer-check").hidden = state !== "sent";
        receipt.querySelector("[data-retry]").hidden = state !== "closed";
      }
      // With no passkey for this address the notice stands where the bar is,
      // and the door sentence promises no passkey step.
      var setup = state === "" && needsPasskey(row);
      var step = row.querySelector("[data-door-step]");
      if (step) { step.hidden = needsPasskey(row); }
      bar.hidden = setup || (state !== "" && state !== "sending");
      if (!bar.hidden) {
        var attempt = attemptOf(row);
        drawn.set(row, sends(attempt));
        var plan = state === "sending" ? {label: view.label || "Sending…", off: true, say: view.say} : ready(row, attempt);
        var button = bar.querySelector("[data-answer]");
        button.textContent = plan.label;
        button.disabled = plan.off;
        if (state === "sending") { button.setAttribute("aria-busy", "true"); } else { button.removeAttribute("aria-busy"); }
        write(bar.querySelector("[data-answer-say]"), plan.say);
        // Cancel exists only while the passkey prompt is open.
        bar.querySelector("[data-answer-cancel]").hidden = !(state === "sending" && view.cancel);
        bar.querySelector("[data-answer-update]").hidden = !plan.update;
      }
      var notice = row.querySelector("[data-answer-state]");
      var refused = state === "refused", saved = state === "saved", unconfirmed = state === "unconfirmed";
      var told = refused || saved || unconfirmed;
      notice.hidden = !told && !setup;
      notice.classList.toggle("is-error", refused);
      notice.classList.toggle("is-warning", saved || unconfirmed || setup);
      var words = told ? coded(view.text) : setup ? ["Run ", {code: passkeySetup()}, " once in a terminal, or answer from a terminal."] : [];
      var choice = setup && chosen(row), terminal = refused ? view.copy : choice ? copyOf(row, choice) : null;
      notice.querySelector(".answer-state-title").textContent = refused ? "Not sent" : saved ? "Saved, not finished" : unconfirmed ? "Not confirmed" :
        setup ? "This answer needs a passkey. No passkey is set up here." : "";
      // The line is a status: it is written only when its words change.
      var line = notice.querySelector(".answer-result");
      if (line.textContent !== plain(words)) { write(line, words); }
      notice.querySelector(".answer-note").textContent = told ? view.note || "" : terminal ? terminal.note : "";
      // Try again exists only for an answer that is known not sent and can go
      // again as it is, and for a saved choice that the server says the same
      // step can finish. On a page that is out of date the update comes first.
      var retry = notice.querySelector("[data-answer-retry]"), update = notice.querySelector("[data-answer-update]"), add = notice.querySelector("[data-passkey-setup]");
      var copy = notice.querySelector("[data-answer-copy]"), check = notice.querySelector(".check-thread");
      var again = (refused || saved) && !!view.attempt;
      retry.hidden = !again || !page.fresh();
      update.hidden = !again || page.fresh();
      add.hidden = !setup;
      if (setup) { add.dataset.command = passkeySetup(); }
      notice.querySelector("[data-passkey-again]").hidden = !setup;
      notice.querySelector("[data-passkey-said]").textContent = passkeyChecked || "After the setup:";
      // Before a choice the copy button says what it waits for.
      var waits = setup && !choice && choices(row).some(function (input) { return input.dataset.answerCommand; });
      copy.hidden = !terminal && !waits;
      copy.disabled = waits;
      if (terminal) {
        copy.textContent = terminal.label;
        copy.dataset.command = terminal.command;
        if (terminal.folder) { copy.dataset.projectFolder = ""; } else { delete copy.dataset.projectFolder; }
      } else if (waits) {
        copy.textContent = "Choose an answer to copy its command";
        delete copy.dataset.command;
      }
      var thread = check.querySelector("button");
      if (unconfirmed && view.check) { thread.dataset.command = view.check; }
      check.hidden = !(unconfirmed && thread.dataset.command);
      notice.querySelector(".answer-state-actions").hidden = retry.hidden && update.hidden && add.hidden && copy.hidden && check.hidden;
    }
    // reopens says that a card in this state takes another choice.
    function reopens(state) { return state === "refused" || state === "saved"; }
    function show(row, state, view) {
      if (state) { row.dataset.delivery = state; view.state = state; answerDeliveries.set(deliveryKey(row), view); }
      else { delete row.dataset.delivery; answerDeliveries.delete(deliveryKey(row)); }
      draw(row);
    }
    // A state change can remove the control that had the focus: the focus
    // stays on the card, at its next step, and the page does not scroll.
    function moveFocus(row, node) {
      var active = document.activeElement;
      if (node && (!active || active === document.body || row.contains(active))) { node.focus({preventScroll: true}); }
    }
    // A changed choice or text draws the bar again, and puts a refused answer
    // back to ready: Try again sends only what was refused.
    function changed(row) {
      if (reopens(row.dataset.delivery)) { show(row, ""); }
      else if (!row.dataset.delivery) { draw(row); }
    }
    function deliveryState(row) {
      var state = row.dataset.delivery;
      if (["sending", "sent", "unconfirmed"].indexOf(state) < 0) { return null; }
      var line = row.querySelector(".answer-result"), note = row.querySelector(".answer-note"), check = row.querySelector(".check-thread");
      return {state:state, message:line ? line.textContent : "", note:note ? note.textContent : "", check:check ? {
        command:check.querySelector("button").dataset.command,
        text:check.querySelector("button").textContent
      } : null};
    }
    // An acknowledged card stays open for an answer; its line says what was told.
    function markAcknowledged(row) {
      row.dataset.acknowledged = "true";
      var line = row.querySelector(".answer-ack");
      if (line) { line.textContent = "You told " + agent(row) + " that you saw it. The question stays open."; }
    }
    function restoreDelivery(row, saved) {
      row.dataset.delivery = saved.state;
      disable(row, true);
      var line = row.querySelector(".answer-result");
      line.textContent = saved.message;
      line.classList.toggle("answer-error", saved.state === "unconfirmed");
      row.querySelector(".answer-note").textContent = saved.note;
      if (saved.state === "sent") {
        row.querySelectorAll(".audit-choices, .audit-batch-actions, .overrule-details").forEach(function (node) { node.hidden = true; });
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
    // picked holds the questions whose option the owner pressed. A press on
    // the option that is already chosen is a choice too, and it fires no
    // change event: a live update keeps it when the recommendation moves.
    var picked = new Set();
    // capture reads what a live update must keep: the focused card's
    // position, each choice the owner changed and each typed text, and the
    // delivery states.
    function capture() {
      var current = document.getElementById("inbox");
      var questions = current ? Array.prototype.slice.call(current.querySelectorAll("[data-question]")) : [];
      var kept = new Map();
      questions.forEach(function (row) {
        if (!hasBar(row)) { return; }
        var all = choices(row), input = chosen(row), texts = [];
        var touched = picked.has(row.dataset.question) || all.some(function (choice) { return choice.checked !== choice.defaultChecked; });
        all.forEach(function (choice) {
          var field = wordsField(choice);
          if (field && field.value) { texts.push([nameOf(choice), field.value]); }
        });
        if (touched || texts.length) { kept.set(row.dataset.question, {touched: touched, chosen: input ? nameOf(input) : null, texts: texts}); }
      });
      (current ? Array.prototype.slice.call(current.querySelectorAll("[data-question], [data-overrule]")) : []).forEach(function (row) {
        if (hasBar(row)) { return; }
        var delivery = deliveryState(row);
        if (delivery) { answerDeliveries.set(deliveryKey(row), delivery); }
      });
      var active = document.activeElement;
      var open = (current ? Array.prototype.slice.call(current.querySelectorAll(".item-open")) : []).filter(function (fold) { return fold.open; }).map(function (fold) { return fold.id; });
      return {focusIndex: questions.indexOf(active && active.matches && active.matches(".item-open > summary") ? active.closest("[data-question]") : active), choices: kept, deliveries: answerDeliveries, open: open};
    }
    // rechoose puts a kept choice and kept texts on a new card. An option that
    // is gone leaves none chosen: the page never picks another for the owner.
    function rechoose(row, kept) {
      if (kept.touched) {
        var input = kept.chosen && named(row, kept.chosen);
        choices(row).forEach(function (choice) { choice.checked = choice === input; });
      }
      kept.texts.forEach(function (pair) {
        var choice = named(row, pair[0]), field = choice && wordsField(choice);
        if (field) { field.value = pair[1]; }
      });
    }
    function result(row, message, note, error) {
      var line = row.querySelector(".answer-result");
      line.classList.toggle("answer-error", error);
      line.textContent = message;
      row.querySelector(".answer-note").textContent = note;
      page.say(message + " " + note);
    }
    function stale(row) {
      if (hasBar(row)) { draw(row); return !page.fresh(); }
      if (page.fresh()) { return false; }
      disable(row, true);
      row.querySelector(".answer-result").textContent = "";
      row.querySelector(".answer-note").textContent = "";
      return true;
    }
    var questionChanged = "The question changed. Reload the page.";
    // deliver posts one answer and returns what is known about it: sent (the
    // server has it), refused (nothing was sent, and why), closed (answered in
    // another place), changed (the question is not what this page shows),
    // saved (the choice is recorded and the work is not finished), cancelled
    // (the owner closed the passkey prompt), or unknown. Refused may be sent
    // again; saved only when the server says so. The server's outcome code
    // decides closed and changed, never its words.
    async function deliver(row, attempt, keepalive, prompt) {
      try {
        var response, reply;
        if (attempt.signed) {
          if (!page.signoff) {
            return {kind: "refused", why: "Not sent: this browser has no passkey support. Open the page in Safari or Chrome, or answer in the terminal."};
          }
          var stop = null;
          var signed = await page.signoff(row, attempt.payload, function (message, error, forbidden, outcome) {
            if (!error) { return; }
            stop = outcome === "closed" || outcome === "changed" ? {kind: outcome} : {kind: "refused", why: message};
          }, prompt);
          // A cancelled prompt made no assertion: nothing was sent.
          if (!signed && !stop && prompt && prompt.signal && prompt.signal.aborted) { return {kind: "cancelled"}; }
          if (!signed) { return stop || {kind: "refused", why: "the passkey step did not finish"}; }
          if (!signed.response) { return {kind: "unknown"}; }
          response = signed.response;
          reply = signed.reply;
        } else {
          var request = {method: "POST", headers: {"Content-Type": "application/json", "X-AMQ-Write-Token": page.token()}, body: JSON.stringify(attempt.payload)};
          if (keepalive) { request.keepalive = true; }
          response = await fetch("actions", request);
          reply = await response.json();
        }
        // What the reply says comes before the HTTP status: an unknown result
        // or a saved choice is never "not sent".
        if (reply.indeterminate || reply.check_thread) { return {kind: "unknown", command: reply.check_thread, reason: reply.reason}; }
        if (response.ok && reply.id) { return {kind: "sent", reply: reply}; }
        if (reply.outcome === "choice_saved") { return {kind: "saved", why: reply.reason, retry: reply.retry === true}; }
        if (response.status >= 400 && response.status < 500 && reply.reason) {
          // A closed item was answered elsewhere: a second answer, from the
          // page or a terminal, would answer it twice. A changed question
          // cannot take this answer until the owner reads it again.
          return reply.outcome === "closed" || reply.outcome === "changed" ? {kind: reply.outcome} : {kind: "refused", why: reply.reason};
        }
        return {kind: "unknown", command: reply.check_thread, reason: reply.reason};
      } catch (_) { return {kind: "unknown"}; }
    }
    // sendFromBar sends the attempt of a card with a bar and shows where it
    // ended. A live update can replace the card while the send runs: the
    // outcome goes to the card on the page now. saved is true for Try again
    // on a choice that the board already recorded: a failure of that try is
    // never "not sent".
    async function sendFromBar(row, attempt, keepalive, saved) {
      var key = deliveryKey(row), to = agent(row);
      answerRows.set(key, row);
      function current() { return answerRows.get(key) || row; }
      // nextTry is the button of a notice that sends again: Try again, or the
      // update that comes first on a page that is out of date.
      function nextTry(target) { return target.querySelector(page.fresh() ? "[data-answer-retry]" : "[data-answer-state] [data-answer-update]"); }
      // unfinished shows a recorded choice whose work is not finished. again
      // is the attempt that Try again sends, or null for no Try again.
      function unfinished(target, why, again) {
        var kept = {attempt: again, chosen: attempt.chosen, text: sentence(why)};
        show(target, "saved", kept);
        page.say("Saved, not finished. " + kept.text);
        moveFocus(target, again ? nextTry(target) : target);
      }
      // Refused means that nothing was sent, so the card offers Try again.
      function refuse(target, why) {
        if (saved) { unfinished(target, why, attempt); return; }
        var view = {attempt: attempt, chosen: attempt.chosen, copy: attempt.copy, note: attempt.copy ? attempt.copy.note : "",
          text: sentence(why) + " Nothing reached " + to + "."};
        show(target, "refused", view);
        page.say("Not sent. " + view.text);
        moveFocus(target, nextTry(target));
      }
      if (!page.fresh()) { refuse(row, "the page was out of date. Update the page, then try again"); return; }
      if (!navigator.onLine) { refuse(row, "the board server did not answer"); return; }
      // A signed answer waits for the passkey first. Cancel closes the prompt
      // and returns to the chosen answer; once the send starts it has no stop.
      var prompt = null;
      if (attempt.signed) {
        var stopper = typeof AbortController === "function" ? new AbortController() : null;
        prompt = {signal: stopper ? stopper.signal : null, sending: function () {
          passkeyWaits.delete(key);
          show(current(), "sending", {chosen: attempt.chosen, say: [attempt.sending]});
        }};
        if (stopper) { passkeyWaits.set(key, stopper); }
        show(row, "sending", {chosen: attempt.chosen, label: "Waiting for your passkey…", say: ["Nothing is sent until you confirm."], cancel: !!stopper});
        page.say("Waiting for your passkey. Nothing is sent until you confirm.");
      } else {
        show(row, "sending", {chosen: attempt.chosen, say: [attempt.sending]});
      }
      var outcome = await deliver(row, attempt, keepalive, prompt);
      passkeyWaits.delete(key);
      var target = current();
      if (outcome.kind === "cancelled") {
        show(target, "");
        status(target, "Cancelled. Nothing was sent.");
        page.say("Cancelled. Nothing was sent.");
        moveFocus(target, target.querySelector("[data-answer]"));
      } else if (outcome.kind === "sent" && attempt.acknowledge) {
        acknowledged.add(key);
        show(target, "");
        markAcknowledged(target);
        page.say("You told " + to + " that you saw it. The question stays open.");
        moveFocus(target, target);
      } else if (outcome.kind === "sent") {
        var clock = new Date().toLocaleTimeString([], {hour: "2-digit", minute: "2-digit", hour12: false});
        // Answered lists questions only: a review leaves the Inbox.
        var after = target.dataset.review !== undefined ? "The review leaves the Inbox at the next update." : "It moves to Answered at the next update.";
        var receipt = ["You answered "].concat(attempt.answered, [" at " + clock + ". Delivered to " + (outcome.reply.recipient || to) + ". " + after]);
        if (target.dataset.teamRequest === "true") {
          var teamOutcome = outcome.reply.outcome || "answered";
          var teamWords = {created: "Team created", declined: "Team request declined; no team was created", expired: "Team request expired; no team was created", changed: "The saved plan changed; no team was created"};
          receipt = [(teamWords[teamOutcome] || "Team request answered") + " at " + clock + ". The board recorded the outcome. " + after];
        }
        show(target, "sent", {receipt: receipt});
        page.say(plain(receipt));
        moveFocus(target, target);
      } else if (outcome.kind === "closed") {
        var closed = [saved ? "Answered or closed in another place." : "Answered or closed in another place. Nothing was sent from this page."];
        show(target, "closed", {receipt: closed});
        page.say(closed[0]);
        moveFocus(target, target);
      } else if (outcome.kind === "changed" && saved) {
        unfinished(target, questionChanged, null);
      } else if (outcome.kind === "changed") {
        // The same answer cannot match the question as it is now: no Try
        // again, and no command that would send the old answer.
        show(target, "refused", {chosen: attempt.chosen, text: questionChanged});
        page.say("Not sent. " + questionChanged);
        moveFocus(target, target);
      } else if (outcome.kind === "refused") {
        refuse(target, outcome.why);
      } else if (outcome.kind === "saved") {
        // The board recorded the choice and did not finish the work, so the
        // notice does not say that nothing was sent. It keeps the attempt, and
        // so offers Try again, only when the server says that a retry is right.
        unfinished(target, outcome.why, outcome.retry ? attempt : null);
      } else {
        // The answer may have reached the agent: the card offers no way to
        // send again, only the thread.
        var view = {chosen: attempt.chosen, check: outcome.command || "", note: outcome.reason ? sentence(outcome.reason) : "",
          text: "The board does not know if " + to + " got " + attempt.name + ". Read the thread before you answer again."};
        show(target, "unconfirmed", view);
        page.say("Not confirmed. " + view.text);
        var thread = target.querySelector(".check-thread");
        moveFocus(target, thread.hidden ? target : thread.querySelector("button"));
      }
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
      holdThenSend(row, holdMs(), sendAnswer, {what: "Sending \"" + holdLabel + "\"", effect: denial ? "deny" : "", say: page.say});
    });
    // The bar button is the one control that sends an answer; "Tell … you saw
    // it" sends a status. Both wait out the hold, except a one-way door and a
    // permission write, which the passkey confirms and sends at once.
    content.addEventListener("click", function (event) {
      var button = event.target.closest("[data-answer], [data-acknowledge]");
      if (!button) { return; }
      var row = button.closest("[data-question]");
      if (!row || button.disabled || row.dataset.delivery) { return; }
      var attempt = button.hasAttribute("data-acknowledge") ? acknowledgement(row) : attemptOf(row);
      if (!page.fresh() || !attempt || attempt.missing) { draw(row); return; }
      // The form no longer holds what the bar names: show what it holds now,
      // and send nothing on this press.
      if (!attempt.acknowledge && sends(attempt) !== drawn.get(row)) { draw(row); return; }
      if (attempt.signed) { sendFromBar(row, attempt, false); return; }
      holdThenSend(row, holdMs(), function (keepalive) { return sendFromBar(row, attempt, keepalive); }, {
        what: attempt.what, detail: attempt.detail, effect: attempt.effect, say: page.say,
        undone: function () {
          draw(row);
          status(row, "Stopped. Nothing was sent.");
          page.say("Stopped. Nothing was sent.");
          moveFocus(row, attempt.acknowledge ? row : row.querySelector("[data-answer]"));
        }});
      draw(row);
    });
    content.addEventListener("click", function (event) {
      var button = event.target.closest("[data-answer-retry]");
      if (!button) { return; }
      var row = button.closest("[data-question]");
      var view = row && answerDeliveries.get(deliveryKey(row));
      if (!view || !reopens(row.dataset.delivery) || !view.attempt) { return; }
      sendFromBar(row, view.attempt, false, row.dataset.delivery === "saved");
    });
    content.addEventListener("click", function (event) {
      var button = event.target.closest("[data-answer-cancel]");
      var row = button && button.closest("[data-question]");
      var wait = row && passkeyWaits.get(deliveryKey(row));
      if (wait) { wait.abort(); }
    });
    // Update runs the page's own live update, which keeps each choice and
    // each typed text. A page that stays out of date says so.
    content.addEventListener("click", function (event) {
      var button = event.target.closest("[data-answer-update]");
      if (!button || !page.update) { return; }
      var key = deliveryKey(button.closest("[data-question]"));
      button.disabled = true;
      page.update().then(function () {
        updateTried = !page.fresh();
        cards().forEach(function (row) { if (hasBar(row)) { draw(row); } });
        page.say(updateTried ? "The update did not bring a newer page. Your choice and your words stay." : "The page is up to date.");
        // The update can replace the card: the focus goes to its next step.
        var row = answerRows.get(key);
        if (!row) { return; }
        row.querySelectorAll("[data-answer-update]").forEach(function (node) { node.disabled = false; });
        moveFocus(row, Array.prototype.filter.call(row.querySelectorAll("[data-answer-retry], [data-answer], [data-answer-update]"), function (node) {
          for (var at = node; at && at !== row; at = at.parentNode) { if (at.hidden) { return false; } }
          return !node.disabled;
        })[0] || row);
      });
    });
    // Check again reads the passkey state from the board, with no page update.
    content.addEventListener("click", function (event) {
      var button = event.target.closest("[data-passkey-check]");
      var row = button && button.closest("[data-question]");
      if (!row) { return; }
      var key = deliveryKey(row);
      fetch("", {cache: "no-store", credentials: "same-origin"}).then(function (response) {
        return response.ok ? response.text() : Promise.reject(new Error("refused"));
      }).then(function (html) {
        var model = new DOMParser().parseFromString(html, "text/html").getElementById("model");
        passkey = JSON.parse(model.textContent).passkey || null;
        return passkeyHere() === "unregistered" ? "No passkey is set up here yet." : "";
      }).catch(function () { return "The board server did not answer."; }).then(function (problem) {
        passkeyChecked = problem;
        cards().forEach(function (card) { if (hasBar(card)) { draw(card); } });
        var current = answerRows.get(key) || row;
        page.say(problem || "A passkey is set up. Choose an answer.");
        if (!problem) { moveFocus(current, current); }
      });
    });
    var pressed = null;
    content.addEventListener("pointerdown", function (event) { pressed = event.target.closest(".option"); });
    content.addEventListener("click", function (event) {
      var input = event.target.closest("[data-option], [data-own-words]");
      var row = input && input.closest("[data-question]");
      if (row && !input.disabled) { picked.add(row.dataset.question); }
    });
    content.addEventListener("change", function (event) {
      var input = event.target.closest("[data-option], [data-own-words]");
      var row = input && input.closest("[data-question]");
      if (!row) { return; }
      picked.add(row.dataset.question);
      changed(row);
      // A pointer press on a row that takes words goes on to its text box; a
      // key press stays in the radio group.
      var field = pressed && pressed.contains(input) && wordsField(input);
      pressed = null;
      if (field) { field.focus(); }
    });
    content.addEventListener("input", function (event) {
      var field = event.target.closest(".options textarea");
      var row = field && field.closest("[data-question]");
      if (row) { changed(row); }
    });
    content.addEventListener("click", async function (event) {
      var button = event.target.closest("[data-audit-submit], [data-audit-decline]");
      if (!button) { return; }
      var row = button.closest("[data-question]");
      if (!row || button.disabled || row.dataset.delivery || stale(row)) { return; }
      var payload = {action: "answer", item: row.dataset.question};
      if (row.dataset.oneWay === "true") { payload.expect = row.dataset.questionDigest || ""; }
      if (button.hasAttribute("data-audit-submit")) {
        payload.context = auditContext(row);
        if (!payload.context) { result(row, "Choose a disposition for every finding.", "", true); return; }
      } else { payload.disposition = "declined"; }
      var answer = payload.context ? "review dispositions" : payload.disposition;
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
        row.dataset.delivery = "sending";
        disable(row, true);
        var label = button.textContent;
        button.textContent = "Sending…";
        button.setAttribute("aria-busy", "true");
        result(row, "Sending…", "", false);
        rememberDelivery(row);
        var outcome = await deliver(row, {payload: payload, signed: false}, keepalive, null);
        var target = currentRow();
        if (outcome.kind === "sent") {
          target.dataset.delivery = "sent";
          target.querySelectorAll(".audit-choices, .audit-batch-actions").forEach(function (node) { node.hidden = true; });
          var clock = new Date().toLocaleTimeString([], {hour: "2-digit", minute: "2-digit", hour12: false});
          // Answered lists questions only: a review leaves the Inbox.
          var after = target.dataset.review !== undefined ? "The review leaves the Inbox at the next update." : "It moves to Answered at the next update.";
          result(target, "Sent to " + outcome.reply.recipient + ": " + answer + ". " + clock + ".", after, false);
        } else if (outcome.kind === "closed" || outcome.kind === "refused") {
          delete target.dataset.delivery;
          disable(target, false);
          if (outcome.kind === "closed") { result(target, "Not sent: it was already answered or closed.", "Reload the page.", true); }
          else { notSent(target, "Not sent: " + outcome.why + ".", "Copy the answer and run it in your terminal."); }
        } else {
          target.dataset.delivery = "unconfirmed";
          var check = target.querySelector(".check-thread");
          if (outcome.command) { check.querySelector("button").dataset.command = outcome.command; }
          check.querySelector("button").textContent = "Copy thread command (Run from the project folder)";
          check.hidden = false;
          result(target, "Delivery unconfirmed. Check the thread:", outcome.reason || "", true);
        }
        rememberDelivery(target);
        button.textContent = label;
        button.removeAttribute("aria-busy");
      }
      // The answer is valid now: an earlier warning no longer applies.
      var warning = row.querySelector(".answer-result");
      if (warning && warning.textContent) { result(row, "", "", false); }
      holdThenSend(row, holdMs(), sendAnswer, {what: "Sending \"" + answer + "\"", say: page.say});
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
    // The Inbox has two keys of its own, and neither sends: Escape stops
    // a hold, and Enter on the row of the open item goes to the send button.
    // Every other key is the browser's: Tab, the arrows of the radio group,
    // Space and Enter.
    function onInboxKey(event) {
      pressed = null;
      if (event.ctrlKey || event.metaKey || event.altKey || event.isComposing || event.target.isContentEditable) { return; }
      if (event.target.closest("input, textarea, select, [contenteditable=true]")) { return; }
      var row = event.target.closest("[data-question], [data-dialog-item]");
      var currentInbox = document.getElementById("inbox");
      if (!row || !currentInbox || !currentInbox.contains(row)) { return; }
      var hold = holds.get(row);
      if (event.key === "Escape" && hold) { event.preventDefault(); hold.cancel(); return; }
      if (event.key !== "Enter" || !row.dataset.question || row.dataset.delivery) { return; }
      if (event.target !== rowControl(row)) { return; }
      // A closed row shows no send button: Enter opens it, as Space does.
      // With no answer chosen Enter closes the open item.
      var fold = row.querySelector(".item-open");
      var send = row.querySelector("[data-answer]");
      if ((!fold || fold.open) && send && !send.disabled) { event.preventDefault(); send.focus(); }
    }
    content.addEventListener("keydown", onInboxKey);
    content.addEventListener("click", function (event) {
      var button = event.target.closest("[data-undo-answer], [data-send-now]");
      if (!button) { return; }
      var row = button.closest("[data-question]");
      if (!row) { row = button.closest("[data-dialog-item]"); }
      var hold = row && holds.get(row);
      if (!hold) { return; }
      event.preventDefault();
      if (!hold.settled()) { return; }
      if (button.hasAttribute("data-send-now")) { hold.flush(false); } else { hold.cancel(); }
    });
    // The browser puts back choices and texts when the owner returns to the
    // page, after the cards were drawn: draw the bars again from the form.
    window.addEventListener("pageshow", function () {
      cards().forEach(function (row) { if (hasBar(row)) { draw(row); } });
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
      var keptChoices = snapshot && snapshot.choices, deliveryStates = snapshot && snapshot.deliveries;
      var currentRows = cards();
      var currentAnswerRows = new Map();
      if (page.passkey) { passkey = page.passkey(); }
      var currentInbox = document.getElementById("inbox");
      var currentQuestions = currentInbox ? Array.prototype.slice.call(currentInbox.querySelectorAll("[data-question]")) : [];
      // A settled card can disappear. Keep keyboard focus at the same position.
      var nextFocus = null;
      if (focusIndex >= 0 && !document.getElementById(savedFocus) && currentQuestions.length) {
        nextFocus = currentQuestions[Math.min(focusIndex, currentQuestions.length - 1)];
      }
      // The item the owner had open stays the open one, and with every row
      // closed none opens. The first item opens only when that item left.
      var keptOpen = snapshot && snapshot.open;
      if (keptOpen && currentInbox) {
        var stillOpen = keptOpen.filter(function (id) { return document.getElementById(id); });
        if (!keptOpen.length || stillOpen.length) {
          currentInbox.querySelectorAll(".item-open").forEach(function (fold) { fold.open = stillOpen.indexOf(fold.id) !== -1; });
        }
      }
      restoreAwayControls();
      showMessageActions();
      currentRows.forEach(function (row) {
        var key = deliveryKey(row);
        if (key) { currentAnswerRows.set(key, row); }
        if (row.dataset.ownerAudit !== undefined) { auditChoices.set(row, {}); }
        fallbacks(row).forEach(function (node) { node.hidden = true; });
        row.querySelector(".answer-controls").hidden = false;
        row.querySelectorAll("[data-overrule-option], [data-audit-disposition], [data-audit-submit], [data-audit-decline], [data-gate-action], [data-dialog-option], [data-dialog-text], [data-dialog-deny]").forEach(function (node) { node.hidden = false; });
        var saved = deliveryStates && deliveryStates.get(key);
        if (hasBar(row)) {
          // The options render disabled on every page; draw enables them on
          // the live page, and a delivery state or an old page locks them.
          if (keptChoices && keptChoices.has(key)) { rechoose(row, keptChoices.get(key)); }
          if (saved && saved.chosen) { rechoose(row, {touched: true, chosen: saved.chosen, texts: []}); }
          if (saved) { row.dataset.delivery = saved.state; }
          if (acknowledged.has(key)) { markAcknowledged(row); }
          draw(row);
          return;
        }
        if (saved) { restoreDelivery(row, saved); }
        if (!row.dataset.delivery) { stale(row); }
      });
      answerRows = currentAnswerRows;
      if (nextFocus) { rowControl(nextFocus).focus(); }
    }
    restore();
    window.setInterval(function () { cards().forEach(function (row) { if (!row.dataset.delivery) { stale(row); } }); }, 30000);
    return {restore: restore, capture: capture};
  }

  window.amqInbox = {route: routeInbox, filter: filterInbox, start: start, pending: function () { return holds.size > 0; }};
  // One item is open at a time: the rows share one details name. An item
  // that holds an answer, or says that its answer did not go, leaves that
  // group and stays open while another row opens.
  document.addEventListener("toggle", function (event) {
    var fold = event.target;
    var view = fold.matches && fold.matches(".item-open") && fold.closest('section[data-view="inbox"]');
    if (!view) { return; }
    view.querySelectorAll(".item-open").forEach(function (other) {
      var busy = !!other.closest(".owner-item").dataset.delivery;
      if (busy) { other.removeAttribute("name"); other.open = true; }
      else if (!other.hasAttribute("name")) { other.setAttribute("name", "inbox-open"); }
    });
  }, true);
  // A kind chip and the team select change the address, then the Inbox
  // reads it again. A kind chip keeps the team and the select keeps the
  // kind; Show all clears both (its shared clear-search class clears the
  // search text).
  function narrowInbox(view, change) {
    var params = new URLSearchParams(window.location.search || "");
    change(params);
    var query = params.toString();
    history.replaceState(null, "", window.location.pathname + (query ? "?" + query : "") + "#inbox");
    routeInbox(view);
    filterInbox(view);
  }
  document.addEventListener("click", function (event) {
    var chip = event.target.closest && event.target.closest("[data-inbox-filter], [data-inbox-filter-reset]");
    var view = chip && chip.closest('section[data-view="inbox"]');
    if (!view) { return; }
    narrowInbox(view, function (params) {
      if (chip.hasAttribute("data-inbox-filter-reset")) { params.delete("kind"); params.delete("team"); }
      else if (chip.dataset.inboxFilter === "all") { params.delete("kind"); }
      else { params.set("kind", chip.dataset.inboxFilter); }
    });
  });
  document.addEventListener("change", function (event) {
    var select = event.target.closest && event.target.closest("[data-inbox-team-select]");
    var view = select && select.closest('section[data-view="inbox"]');
    if (!view) { return; }
    narrowInbox(view, function (params) {
      if (select.value) { params.set("team", select.value); } else { params.delete("team"); }
    });
  });
}());
