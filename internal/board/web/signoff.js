// Rows with a signed answer in progress.
var amqSignoffActiveRows = new Set();

// A live update keeps an active row, so the prompt's result has a card.
function amqSignoffPreserveRows(current, next) {
  var replacements = new Map();
  next.querySelectorAll(".owner-item").forEach(function (row) { replacements.set(row.id, row); });
  current.querySelectorAll(".owner-item").forEach(function (row) {
    var replacement = amqSignoffActiveRows.has(row) && replacements.get(row.id);
    if (replacement) { replacement.replaceWith(row); }
  });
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
  function post(path, payload, token, keepalive) {
    return deps.fetch(path, {method: "POST", headers: {"Content-Type": "application/json", "X-AMQ-Write-Token": token}, body: payload, keepalive: keepalive});
  }
  // prompt is optional: its signal closes the passkey prompt, and sending()
  // runs when the signed answer goes to the board. After that nothing stops it.
  return async function (row, payload, report, prompt) {
    var signal = prompt && prompt.signal || undefined;
    var token = row.closest("[data-write-token]").dataset.writeToken;
    amqSignoffActiveRows.add(row);
    try {
      if (!deps.credentials || typeof deps.credentials.get !== "function") {
        report("Not sent: this browser has no passkey support. Open the page in Safari or Chrome, or answer in the terminal.", true, true);
        return null;
      }
      var challengeResponse;
      try {
        challengeResponse = await post("signoff/challenge", JSON.stringify(payload), token, false);
      } catch (_) {
        report("Not sent: the board did not issue a passkey challenge.", true);
        return null;
      }
      var challenge = await challengeResponse.json().catch(function () { return null; });
      if (!challengeResponse.ok || !challenge) {
        // The fourth value is the server's outcome code of a refusal, when it
        // names one.
        report("Not sent: " + ((challenge && challenge.reason) || "the board refused the passkey challenge") + ".", true, challengeResponse.status === 403, challenge && challenge.outcome);
        return null;
      }
      if (signal && signal.aborted) { return null; }
      report("Confirm this answer with your passkey. It is sent at once.", false);
      var credential;
      try {
        credential = await deps.credentials.get({signal: signal, publicKey: {
          challenge: amqSignoffBytes(challenge.challenge),
          allowCredentials: challenge.credential_ids.map(function (id) { return {id: amqSignoffBytes(id), type: "public-key"}; }),
          rpId: challenge.rp_id,
          timeout: 60000,
          userVerification: "required"
        }});
      } catch (_) {
        // A prompt that the owner cancelled on the page is not a failure.
        if (signal && signal.aborted) { return null; }
        report("Not sent: passkey confirmation failed. If the page is open inside another app, open it in Safari or Chrome. You can also answer in the terminal.", true);
        return null;
      }
      if (!credential) {
        report("Not sent: no passkey assertion was created.", true);
        return null;
      }
      var bodyFields = {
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
      if (payload.action_id) { bodyFields.action_id = payload.action_id; }
      var body = JSON.stringify(bodyFields);
      report("Sending…", false);
      if (prompt && prompt.sending) { prompt.sending(); }
      try {
        // Browsers refuse a keepalive body over this limit.
        var response = await post("signoff/answer", body, token, new TextEncoder().encode(body).length < 64 * 1024);
        return {response: response, reply: await response.json().catch(function () { return null; })};
      } catch (_) {
        // The board may have the answer: the caller reports it as unconfirmed.
        return {response: null, reply: null};
      }
    } finally {
      amqSignoffActiveRows.delete(row);
    }
  };
}
