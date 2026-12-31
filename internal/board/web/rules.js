(function () {
  "use strict";
  // Rules: the search box, the Active and All chips, the tool permission
  // chips, and the standing-rule forms. page.js calls window.amqRules:
  // filter(view) when Rules shows or its search changes, and restore() after
  // a live update replaces the section.
  var stateFilter = "active", permissionFilter = "all";
  // The words a search reads on a card; buttons and form fields are not read.
  var searchParts = ".meta, .order-text, .rules-title, .rules-words pre, .rules-tags";
  function cardText(card) {
    return Array.prototype.map.call(card.querySelectorAll(searchParts), function (node) { return node.textContent; }).join(" ").toLowerCase();
  }
  // pick presses the chip of a row that names value, or else the fallback
  // chip, and returns the pressed value.
  function pick(view, attr, value, fallback) {
    var chips = Array.prototype.slice.call(view.querySelectorAll("[" + attr + "]"));
    if (!chips.some(function (chip) { return chip.getAttribute(attr) === value; })) { value = fallback; }
    chips.forEach(function (chip) { chip.setAttribute("aria-pressed", String(chip.getAttribute(attr) === value)); });
    return value;
  }
  // filterRules shows the cards the search text and both chip rows let
  // through. A search hides a group with no matching card, and Active hides
  // a group whose cards are all settled. The permission chips narrow only
  // the permission cards, so their group keeps its chips.
  function filterRules(view) {
    if (!view || view.dataset.view !== "rules") { return; }
    stateFilter = pick(view, "data-rules-filter", stateFilter, "active");
    permissionFilter = pick(view, "data-permission-filter", permissionFilter, "all");
    var search = view.querySelector(".view-search");
    var query = search ? search.value.trim().toLowerCase() : "";
    var groupsShown = 0;
    Array.prototype.forEach.call(view.querySelectorAll("[data-rules-group]"), function (group) {
      var cards = group.querySelectorAll("[data-rules-card]");
      var matched = 0, shown = 0;
      Array.prototype.forEach.call(cards, function (card) {
        var match = (stateFilter === "all" || !card.classList.contains("closed")) && (!query || cardText(card).indexOf(query) !== -1);
        var kind = card.dataset.permissionKind;
        card.hidden = !(match && (!kind || permissionFilter === "all" || kind === permissionFilter));
        if (match) { matched++; }
        if (!card.hidden) { shown++; }
      });
      group.hidden = matched === 0 && (!!query || cards.length > 0);
      if (!group.hidden) { groupsShown++; }
      // With no decided pattern the list says so itself; chips would only add zeros.
      var bar = group.querySelector("[data-permission-filters]");
      if (bar) { bar.hidden = cards.length === 0; }
      var empty = group.querySelector("[data-permission-empty]");
      if (empty) { empty.hidden = matched === 0 || shown !== 0; }
    });
    var none = view.querySelector("[data-rules-empty]");
    if (none) { none.hidden = groupsShown !== 0; }
  }
  // The standing-rule forms are hidden until the page has write authority.
  function showRuleForms() {
    var rules = document.getElementById("rules");
    if (rules && rules.dataset.writeToken) { rules.querySelectorAll("form").forEach(function (form) { form.hidden = false; }); }
  }
  // Only the standing-rule forms post here. The one-time instruction forms in
  // the same section are dispatch forms, and page.js sends them.
  async function submitRule(form) {
    var rules = form.closest("#rules");
    var token = rules && rules.dataset.writeToken;
    if (!token) { return; }
    var button = form.querySelector("button");
    var status = form.querySelector('[role="status"]');
    if (button.disabled) { return; }
    // The page has no update control, and its automatic update waits while
    // a form has words. A reload clears typed words, so say to copy them.
    if (!window.amqPage.fresh()) {
      status.textContent = "Reload the page before changing standing orders." + (form.elements.text && form.elements.text.value.trim() ? " Copy your words first: a reload clears them." : "");
      return;
    }
    var add = form.hasAttribute("data-add-order");
    var change = form.hasAttribute("data-change-order");
    var payload = add ? {action: "add-order", text: form.elements.text.value} : change ?
      {action: "change-order", item: form.dataset.changeOrder, text: form.elements.text.value} :
      {action: "withdraw-order", item: form.dataset.withdrawOrder};
    if (add) {
      var kind = form.elements.audience_kind.value;
      var name = form.elements.audience_name.value;
      if ((kind && !name.trim()) || (!kind && name.trim())) {
        status.textContent = "Choose an audience type and enter its name, or leave both empty for all agents in this project.";
        return;
      }
      if (kind) { payload[kind === "role" ? "audience_role" : "audience_session"] = name; }
    }
    button.disabled = true;
    status.textContent = "Sending…";
    try {
      var response = await fetch("actions", {method: "POST", headers: {"Content-Type": "application/json", "X-AMQ-Write-Token": token}, body: JSON.stringify(payload)});
      var reply = await response.json();
      if (response.ok && reply.id) {
        if (change && reply.reason === "replacement saved; withdrawal not recorded") {
          status.textContent = "Replacement saved; old order still active.";
        } else {
          status.textContent = add ? "Rule added." : change ? "Rule changed." : "Rule removed.";
          if (reply.reason) { status.textContent += " Saved; " + reply.reason; }
        }
        if (add) { form.reset(); button.disabled = false; }
      } else if (response.status >= 400 && response.status < 500 && reply.reason) {
        status.textContent = reply.reason;
        button.disabled = false;
      } else {
        status.textContent = "Delivery unconfirmed. Check the standing-orders thread before retrying.";
      }
    } catch (_) {
      status.textContent = "Delivery unconfirmed. Check the standing-orders thread before retrying.";
    }
  }
  document.addEventListener("click", function (event) {
    var chip = event.target.closest && event.target.closest("#rules [data-rules-filter], #rules [data-permission-filter]");
    if (!chip) { return; }
    event.preventDefault();
    if (chip.hasAttribute("data-rules-filter")) { stateFilter = chip.dataset.rulesFilter; } else { permissionFilter = chip.dataset.permissionFilter; }
    filterRules(chip.closest(".view"));
  });
  document.addEventListener("submit", function (event) {
    var form = event.target;
    if (!form.matches || !form.matches("#rules form:is([data-add-order], [data-change-order], [data-withdraw-order])")) { return; }
    event.preventDefault();
    submitRule(form);
  });
  window.amqRules = {filter: filterRules, restore: showRuleForms};
  showRuleForms();
  // page.js chose the first view before this script ran.
  filterRules(document.querySelector('section[data-view="rules"]'));
}());
