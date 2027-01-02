"use strict";
const $ = (id) => document.getElementById(id);
const post = async (path, sub) => {
  const res = await fetch(path, { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ endpoint: sub.endpoint }) });
  if (!res.ok) throw new Error(await res.text());
};

function waitingTitle(v) {
  const followed = v.followed || 0;
  let title = followed && !v.partial && !v.count ? "" : v.partial && v.count === 0
    ? "No known requests waiting. The list is incomplete."
    : (v.partial ? "At least " : "") + (v.count === 1 ? "1 request waiting" : v.count + " requests waiting");
  if (followed) {
    title += (title ? (title.endsWith(".") ? " " : ". ") : "") + (followed === 1
      ? "1 followed item has a result" : followed + " followed items have results");
  }
  return title;
}

async function refresh() {
  try {
    const res = await fetch("waiting");
    if (!res.ok) throw new Error();
    const v = await res.json();
    $("title").textContent = waitingTitle(v);
    $("list").replaceChildren(...(v.details || []).concat(v.followed_details || []).map((text) => {
      const li = document.createElement("li");
      li.textContent = text;
      return li;
    }));
  } catch {
    $("list").replaceChildren();
    $("title").textContent = "Request count unavailable";
  }
}

let reg;
async function draw(note) {
  const sub = await reg.pushManager.getSubscription();
  $("toggle").hidden = false;
  $("toggle").textContent = sub ? "Turn off" : "Turn on notifications";
  $("state").textContent = note || (sub ? "On." : "Off.");
}

async function toggle() {
  $("toggle").disabled = true;
  try {
    let sub = await reg.pushManager.getSubscription();
    if (sub) {
      await post("unsubscribe", sub);
      await sub.unsubscribe();
    } else {
      // Safari allows the question only directly after the tap.
      if ((await Notification.requestPermission()) !== "granted") {
        return await draw("Your browser blocks notifications for this page. Allow them in its settings.");
      }
      const key = await (await fetch("key")).text();
      sub = await reg.pushManager.subscribe({ userVisibleOnly: true, applicationServerKey: key });
      try { await post("subscribe", sub); } catch (e) { await sub.unsubscribe(); throw e; }
    }
    await draw();
  } catch (e) {
    await draw("Could not update notifications. " + e.message);
  } finally {
    $("toggle").disabled = false;
  }
}

async function start() {
  const ios = /iPhone|iPad/.test(navigator.userAgent) || (navigator.platform === "MacIntel" && navigator.maxTouchPoints > 1);
  if (ios && !matchMedia("(display-mode: standalone)").matches && !navigator.standalone) {
    $("state").textContent = "On an iPhone or iPad, tap Share, then Add to Home Screen. Open AMQ from there and turn notifications on.";
    return;
  }
  if (!("serviceWorker" in navigator) || !("PushManager" in window)) {
    $("state").textContent = "This browser does not support notifications.";
    return;
  }
  await navigator.serviceWorker.register("sw.js");
  reg = await navigator.serviceWorker.ready;
  $("toggle").onclick = toggle;
  const sub = await reg.pushManager.getSubscription();
  if (sub) await post("subscribe", sub).catch(() => {}); // the browser can change the address
  await draw();
}

$("board").href = boardLink;
refresh();
setInterval(() => { if (!document.hidden) refresh(); }, 15000);
document.addEventListener("visibilitychange", () => { if (!document.hidden) refresh(); });
start().catch((e) => { $("state").textContent = "Notifications are unavailable. " + e.message; });
