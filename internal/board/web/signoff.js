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
  function post(path, body, token) {
    return deps.fetch(path, {method: "POST", headers: {"Content-Type": "application/json", "X-AMQ-Write-Token": token}, body: JSON.stringify(body)});
  }
  return async function (row, payload, report) {
    if (!deps.credentials || typeof deps.credentials.get !== "function") {
      report("Not sent: passkey support is unavailable. Use the terminal or phone answer path.", true);
      return null;
    }
    var token = row.closest("[data-write-token]").dataset.writeToken;
    var challengeResponse;
    try {
      challengeResponse = await post("signoff/challenge", payload, token);
    } catch (_) {
      report("Not sent: the board did not issue a passkey challenge.", true);
      return null;
    }
    var challenge = await challengeResponse.json().catch(function () { return null; });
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
    if (!credential) {
      report("Not sent: no passkey assertion was created.", true);
      return null;
    }
    var answer = {
      action: payload.action,
      item: payload.item,
      option: payload.option,
      text: payload.text || "",
      nonce: challenge.nonce,
      credential_id: amqSignoffBase64(credential.rawId),
      client_data_json: amqSignoffBase64(credential.response.clientDataJSON),
      authenticator_data: amqSignoffBase64(credential.response.authenticatorData),
      signature: amqSignoffBase64(credential.response.signature)
    };
    var verification;
    try {
      verification = await post("signoff/verify", answer, token);
    } catch (_) {
      report("Not sent: the board could not verify the passkey. Use the terminal or phone answer path.", true);
      return null;
    }
    var verified = await verification.json().catch(function () { return null; });
    if (!verification.ok) {
      report("Not sent: " + ((verified && verified.reason) || "passkey verification failed") + ".", true);
      return null;
    }
    var controls = row.querySelector(".answer-controls");
    var undo = document.createElement("button");
    undo.type = "button";
    undo.className = "signoff-undo";
    undo.textContent = "Undo";
    controls.appendChild(undo);
    report("Passkey confirmed. Undo for 15 seconds; no answer has been sent.", false);
    var cancelled = await new Promise(function (resolve) {
      var finished = false;
      function finish(value) {
        if (finished) { return; }
        finished = true;
        deps.clearTimeout(timer);
        if (undo.parentNode) { undo.parentNode.removeChild(undo); }
        resolve(value);
      }
      var timer = deps.setTimeout(function () { finish(false); }, 15000);
      undo.addEventListener("click", function () { finish(true); }, {once: true});
    });
    if (cancelled) {
      try {
        var cancellation = await post("signoff/cancel", {nonce: answer.nonce}, token);
        if (!cancellation.ok) { throw new Error("cancel refused"); }
        report("Undone. No answer was sent.", false);
      } catch (_) {
        report("No answer was sent, but the board did not confirm Undo.", true);
      }
      return null;
    }
    report("Sending the signed one-way answer…", false);
    try {
      var response = await post("signoff/answer", {action: answer.action, item: answer.item, option: answer.option, text: answer.text, nonce: answer.nonce}, token);
      var reply = await response.json().catch(function () { return null; });
      return {response: response, reply: reply};
    } catch (_) {
      return {response: null, reply: null};
    }
  };
}
