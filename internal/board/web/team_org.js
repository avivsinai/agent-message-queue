(function () {
  "use strict";
  function element(tag, className, text) {
    var node = document.createElement(tag);
    if (className) { node.className = className; }
    if (text !== undefined) { node.textContent = text; }
    return node;
  }
  function seat(face) {
    var node = element(face.target ? "a" : "span", "team-org-node station-" + face.state);
    node.setAttribute("data-team-org-node", "");
    node.setAttribute("data-handle", face.handle);
    node.setAttribute("data-state", face.state);
    node.setAttribute("data-waiting-count", String(face.waiting_count));
    if (face.target) { node.setAttribute("href", "#" + face.target); }
    node.append(
      element("span", "team-org-handle", face.handle),
      document.createTextNode(" · "),
      element("span", "team-org-model", face.model || "model not recorded"),
      document.createTextNode(" — "),
      element("span", "team-org-state", face.state_word),
      document.createTextNode(" — "),
      element("span", "team-org-waiting", String(face.waiting_count) + (face.waiting_count === 1 ? " question" : " questions"))
    );
    return node;
  }
  function waiting(face) { return !!face && face.waiting_count > 0; }
  function anyWaiting(faces) { return (faces || []).some(waiting); }
  function seats(faces) {
    var lastWait = -1;
    (faces || []).forEach(function (face, index) { if (waiting(face)) { lastWait = index; } });
    return (faces || []).map(function (face, index) {
      var item = element("li");
      if (waiting(face)) { item.setAttribute("data-team-org-waits", "true"); }
      if (index < lastWait) { item.setAttribute("data-team-org-path", "true"); }
      item.append(seat(face));
      return item;
    });
  }
  function group(label, faces, className) {
    if (!faces || !faces.length) { return null; }
    var item = element("li", className);
    if (anyWaiting(faces)) { item.setAttribute("data-team-org-waits", "true"); }
    item.append(element("span", "team-org-role", label));
    var list = element("ul");
    seats(faces).forEach(function (entry) { list.append(entry); });
    item.append(list);
    return item;
  }
  function team(face) {
    var item = element("li", "team-org-team");
    item.setAttribute("data-team-org-session", face.session);
    var members = (face.leads || []).concat(face.consultants || [], face.coders || [], face.others || []);
    if (anyWaiting(members)) { item.setAttribute("data-team-org-waits", "true"); }
    item.append(element("span", "team-org-name", face.name));
    if (face.record_read_error) {
      var error = element("p", "read-error", "record unreadable; hierarchy unavailable.");
      error.setAttribute("data-team-org-error", "");
      item.append(error);
      return item;
    }
    var branches = element("ul");
    if (face.lead_note) { branches.append(element("li", "team-org-missing", face.lead_note)); }
    if (face.seat_note) { branches.append(element("li", "team-org-missing", face.seat_note)); }
    var groups = [group("Team lead", face.leads, "team-org-leads"),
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
      var root = element("li", "team-org-root");
      root.append(element("span", "team-org-role", "Coordinator · Head of the org"), seat(model.team_org.root));
      tree.append(root);
    } else {
      tree.append(element("li", "team-org-missing", model.team_org.coordinator_note || "no coordinator recorded"));
    }
    model.team_org.teams.forEach(function (face, index) {
      var item = team(face);
      if (index < lastWaitTeam) { item.setAttribute("data-team-org-path", "true"); }
      tree.append(item);
    });
  }
  window.amqRenderTeamOrg = render;
}());
