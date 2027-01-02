importScripts("target.js");
self.addEventListener("install", (event) => event.waitUntil(self.skipWaiting()));
self.addEventListener("activate", (event) => event.waitUntil(self.clients.claim()));
self.addEventListener("push", (event) => event.waitUntil(show()));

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

async function show() {
  let title = "AMQ request count unavailable", body = "";
  try {
    const res = await fetch("waiting", { signal: AbortSignal.timeout(6000) });
    if (!res.ok) throw new Error();
    const v = await res.json();
    title = waitingTitle(v);
    body = (v.details || []).concat(v.followed_details || []).slice(0, 3).join("\n");
  } catch { /* An empty push must still show a notice offline. */ }
  await self.registration.showNotification(title, { body, tag: "amq", renotify: true });
}
self.addEventListener("notificationclick", (event) => {
  event.notification.close();
  event.waitUntil(self.clients.openWindow(boardLink));
});
