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
  function seats(faces) {
    return (faces || []).map(function (face) {
      var item = element("li");
      item.append(seat(face));
      return item;
    });
  }
  function group(label, faces, className) {
    if (!faces || !faces.length) { return null; }
    var item = element("li", className);
    item.append(element("span", "team-org-role", label));
    var list = element("ul");
    seats(faces).forEach(function (entry) { list.append(entry); });
    item.append(list);
    return item;
  }
  function team(face) {
    var item = element("li", "team-org-team");
    item.setAttribute("data-team-org-session", face.session);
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
    [group("Team lead", face.leads, "team-org-leads"),
      group("Consultants", face.consultants, "team-org-consultants"),
      group("Coders", face.coders, "team-org-coders"),
      group("Role not declared", face.others, "team-org-others")].forEach(function (entry) {
      if (entry) { branches.append(entry); }
    });
    item.append(branches);
    return item;
  }
  function readModel() {
    var encoded = document.getElementById("model");
    if (!encoded) { return null; }
    try { return JSON.parse(encoded.textContent); }
    catch (e) { return null; }
  }
  function render(view, selectedID) {
    if (!view) { return; }
    var container = view.querySelector(".team-org");
    var tree = view.querySelector("[data-team-org-tree]");
    if (tree) { tree.textContent = ""; }
    if (!container || !tree) { return; }
    var session = null;
    if (selectedID === "team/base") { session = ""; }
    else if (selectedID && selectedID.indexOf("team/") === 0) { session = selectedID.slice(5); }
    var model = readModel();
    if (session === null || !model || !model.team_org || !model.team_org.teams) {
      container.hidden = true;
      return;
    }
    var teams = model.team_org.teams.filter(function (face) { return face.session === session; });
    if (!teams.length) {
      container.hidden = true;
      return;
    }
    container.hidden = false;
    if (model.team_org.root) {
      var root = element("li", "team-org-root");
      root.append(element("span", "team-org-role", "Coordinator"), seat(model.team_org.root));
      tree.append(root);
    } else {
      tree.append(element("li", "team-org-missing", model.team_org.coordinator_note || "no coordinator recorded"));
    }
    teams.forEach(function (face) { tree.append(team(face)); });
  }
  window.amqRenderTeamOrg = render;
}());
