var amqSignoffActiveRows = new Set();

function amqSignoffCancelAll() {
  Array.from(amqSignoffActiveRows).forEach(function (row) {
    if (row.amqSignoffCancel) { row.amqSignoffCancel(); }
  });
}

function amqSignoffPreserveRows(current, next) {
  if (current.amqSignoffCancel) {
    if (current.id && current.id === next.id) { return true; }
    // freshPage rejects changed view IDs, so this branch is defensive: a removed view cancels its hold.
    current.amqSignoffCancel();
  }
  var replacements = new Map();
  next.querySelectorAll(".owner-item").forEach(function (row) { replacements.set(row.id, row); });
  current.querySelectorAll(".owner-item").forEach(function (row) {
    if (!row.amqSignoffCancel) { return; }
    var replacement = replacements.get(row.id);
    if (replacement) { replacement.replaceWith(row); }
    else { row.amqSignoffCancel(); }
  });
  return false;
}

function amqSignoffBytes(value) {
  var text = String(value).replace(/-/g, "+").replace(/_/g, "/");
  while (text.length % 4) { text += "="; }
  var raw = atob(text);
  return Uint8Array.from(raw, function (char) { return char.charCodeAt(0); });
}

function amqSignoffBase64(value) {
  var bytes = new Uint8Array(value);
  var text = "";
  bytes.forEach(function (byte) { text += String.fromCharCode(byte); });
  return btoa(text).replace(/\+/g, "-").replace(/\//g, "_").replace(/=+$/g, "");
}

function amqSignoffFlow(deps) {
  function post(path, body, token, keepalive) {
    var options = {method: "POST", headers: {"Content-Type": "application/json", "X-AMQ-Write-Token": token}, body: JSON.stringify(body)};
    if (keepalive) { options.keepalive = true; }
    return deps.fetch(path, options);
  }
  return async function (row, payload, report) {
    var teamCreate = payload.action === "team.create";
    var token = row.closest("[data-write-token]").dataset.writeToken;
    var state = {cancelled: false, nonce: "", finish: null, cancelPromise: null, final: false};
    function sendCancel() {
      if (!state.nonce) { return Promise.resolve(); }
      if (!state.cancelPromise) {
        state.cancelPromise = post("signoff/cancel", {nonce: state.nonce}, token, true).then(function (response) {
          if (!response.ok) { throw new Error("cancel refused"); }
        });
      }
      return state.cancelPromise;
    }
    function cancel() {
      if (state.cancelled || state.final) { return; }
      state.cancelled = true;
      if (state.finish) { state.finish(true); }
      sendCancel().catch(function () {});
    }
    row.amqSignoffCancel = cancel;
    amqSignoffActiveRows.add(row);
    try {
      if (!deps.credentials || typeof deps.credentials.get !== "function") {
        report("Not sent: passkey support is unavailable. Use the terminal or phone answer path.", true);
        return null;
      }
      var challengeResponse;
      try {
        challengeResponse = await post("signoff/challenge", payload, token);
      } catch (_) {
        report("Not sent: the board did not issue a passkey challenge.", true);
        return null;
      }
      var challenge = await challengeResponse.json().catch(function () { return null; });
      if (challenge) { state.nonce = challenge.nonce || ""; }
      if (state.cancelled) {
        try { await sendCancel(); } catch (_) {}
        report(teamCreate ? "Undone. The team was not started." : "Undone. No answer was sent.", false);
        return null;
      }
      if (!challengeResponse.ok || !challenge) {
        report("Not sent: " + ((challenge && challenge.reason) || "the board refused the passkey challenge") + ".", true);
        return null;
      }
      var credential;
      try {
        credential = await deps.credentials.get({publicKey: {
          challenge: amqSignoffBytes(challenge.challenge),
          allowCredentials: [{id: amqSignoffBytes(challenge.credential_id), type: "public-key"}],
          rpId: challenge.rp_id,
          timeout: 60000,
          userVerification: "required"
        }});
      } catch (_) {
        report("Not sent: passkey confirmation failed. Use the terminal or phone answer path.", true);
        return null;
      }
      if (state.cancelled) {
        try { await sendCancel(); } catch (_) {}
        report(teamCreate ? "Undone. The team was not started." : "Undone. No answer was sent.", false);
        return null;
      }
      if (!credential) {
        report("Not sent: no passkey assertion was created.", true);
        return null;
      }
      var answer = {
        action: payload.action,
        item: payload.item,
        option: payload.option,
        text: payload.text || "",
        expect: payload.expect || "",
        nonce: challenge.nonce,
        credential_id: amqSignoffBase64(credential.rawId),
        client_data_json: amqSignoffBase64(credential.response.clientDataJSON),
        authenticator_data: amqSignoffBase64(credential.response.authenticatorData),
        signature: amqSignoffBase64(credential.response.signature)
      };
      if (teamCreate) { answer.action_id = payload.action_id; answer.payload = payload.payload; }
      var verification;
      try {
        verification = await post("signoff/verify", answer, token);
      } catch (_) {
        report("Not sent: the board could not verify the passkey. Use the terminal or phone answer path.", true);
        return null;
      }
      var verified = await verification.json().catch(function () { return null; });
      if (state.cancelled) {
        // Verify may have completed after the first cancel. Cancel its record too.
        try { await post("signoff/cancel", {nonce: answer.nonce}, token, true); } catch (_) {}
        report(teamCreate ? "Undone. The team was not started." : "Undone. No answer was sent.", false);
        return null;
      }
      if (!verification.ok) {
        report("Not sent: " + ((verified && verified.reason) || "passkey verification failed") + ".", true);
        return null;
      }
      var controls = row.querySelector(".answer-controls");
      var undo = document.createElement("button");
      undo.type = "button";
      undo.className = "btn small signoff-undo";
      undo.textContent = "Undo";
      controls.appendChild(undo);
      report(teamCreate ? "Passkey confirmed. Undo for 15 seconds; the team has not started." : "Passkey confirmed. Undo for 15 seconds; no answer has been sent.", false);
      var cancelled = await new Promise(function (resolve) {
        var finished = false;
        function finish(value) {
          if (finished) { return; }
          finished = true;
          state.finish = null;
          deps.clearTimeout(timer);
          if (undo.parentNode) { undo.parentNode.removeChild(undo); }
          resolve(value);
        }
        var timer = deps.setTimeout(function () { finish(false); }, 15000);
        state.finish = finish;
        undo.addEventListener("click", cancel, {once: true});
      });
      if (cancelled || state.cancelled) {
        try {
          await sendCancel();
          report(teamCreate ? "Undone. The team was not started." : "Undone. No answer was sent.", false);
        } catch (_) {
          report(teamCreate ? "The team was not started, but the board did not confirm Undo." : "No answer was sent, but the board did not confirm Undo.", true);
        }
        return null;
      }
      report(teamCreate ? "Starting the confirmed team…" : "Sending the signed one-way answer…", false);
      state.final = true;
      amqSignoffActiveRows.delete(row);
      delete row.amqSignoffCancel;
      try {
        var finalAnswer = {action: answer.action, item: answer.item, option: answer.option, text: answer.text, expect: answer.expect, nonce: answer.nonce};
        if (teamCreate) { finalAnswer.action_id = answer.action_id; finalAnswer.payload = answer.payload; }
        var response = await post("signoff/answer", finalAnswer, token);
        var reply = await response.json().catch(function () { return null; });
        return {response: response, reply: reply};
      } catch (_) {
        return {response: null, reply: null};
      }
    } finally {
      state.finish = null;
      amqSignoffActiveRows.delete(row);
      delete row.amqSignoffCancel;
    }
  };
}
