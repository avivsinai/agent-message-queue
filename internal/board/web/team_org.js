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
    if (face.root) {
      var root = element("li", "team-org-root");
      root.append(element("span", "team-org-role", "Coordinator"), seat(face.root));
      branches.append(root);
    } else {
      branches.append(element("li", "team-org-missing", face.coordinator_note || "no coordinator recorded"));
    }
    [group("Team lead", face.leads, "team-org-leads"),
      group("Consultants", face.consultants, "team-org-consultants"),
      group("Coders", face.coders, "team-org-coders")].forEach(function (entry) {
      if (entry) { branches.append(entry); }
    });
    item.append(branches);
    return item;
  }
  function render(view) {
    if (!view) { return; }
    var tree = view.querySelector("[data-team-org-tree]");
    if (!tree || !snapshot.team_org || !snapshot.team_org.teams) { return; }
    tree.textContent = "";
    snapshot.team_org.teams.forEach(function (face) { tree.append(team(face)); });
  }
  window.amqRenderTeamOrg = render;
}());
