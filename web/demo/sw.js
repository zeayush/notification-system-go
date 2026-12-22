// The demo's service worker: shows pushes that arrive while the page isn't
// focused, and reports receipts. The API sends web devices data-only
// messages (title and body in data), so the Firebase SDK never shows a
// notification itself and every one passes through here.

// Registered before the Firebase SDK loads, so it sees taps first; Firebase's
// own handler ignores notifications it didn't create.
self.addEventListener("notificationclick", (event) => {
  const data = event.notification.data || {};
  event.notification.close();
  // data.link is a tracked click URL: following it records CLICKED.
  event.waitUntil(Promise.all([postReceipt(data.rt, "opened"), clients.openWindow(data.link || "/demo/")]));
});

importScripts(
  "/demo/config.js",
  "https://www.gstatic.com/firebasejs/10.12.2/firebase-app-compat.js",
  "https://www.gstatic.com/firebasejs/10.12.2/firebase-messaging-compat.js",
);

firebase.initializeApp(self.NOTIFY_DEMO.firebase);

firebase.messaging().onBackgroundMessage(({ data = {} }) =>
  Promise.all([
    self.registration.showNotification(data.title || "Notification", { body: data.body, data, tag: data.rt }),
    postReceipt(data.rt, "delivered"),
  ]),
);

function postReceipt(rt, event) {
  if (!rt) return Promise.resolve();
  return fetch("/v1/receipts/push", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ rt, event }),
  }).catch(() => {}); // a lost receipt only leaves the status at SENT
}
