// The demo page: ask for permission, get this browser's FCM token, register
// it for a demo_ user, and show pushes that arrive while the page is open.
// sw.js handles the rest (pushes while the page is in the background, and
// taps). Config comes from /demo/config.js (self.NOTIFY_DEMO).
import { initializeApp } from "https://www.gstatic.com/firebasejs/10.12.2/firebase-app.js";
import { getMessaging, getToken, onMessage } from "https://www.gstatic.com/firebasejs/10.12.2/firebase-messaging.js";

const cfg = self.NOTIFY_DEMO;
const $ = (id) => document.getElementById(id);

function log(msg) {
  $("log").textContent += `${new Date().toLocaleTimeString()}  ${msg}\n`;
}

function status(msg) {
  $("status").textContent = msg;
}

// postReceipt tells the API the notification was shown or tapped. The
// receipt token (data.rt) is the credential.
async function postReceipt(rt, event) {
  if (!rt) return;
  const res = await fetch("/v1/receipts/push", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ rt, event }),
  });
  log(`receipt ${event}: ${res.status}`);
}

async function registerDevice(user, token) {
  const res = await fetch(`/v1/users/${encodeURIComponent(user)}/devices`, {
    method: "POST",
    headers: { "Content-Type": "application/json", Authorization: `Bearer ${cfg.apiKey}` },
    body: JSON.stringify({ platform: "web", token }),
  });
  if (!res.ok) {
    const body = await res.json().catch(() => ({}));
    throw new Error(`register device: ${res.status} ${body.message || ""}`.trim());
  }
}

async function enable() {
  const user = $("user").value.trim();
  if (!user.startsWith(cfg.userPrefix)) {
    status(`The user ID must start with ${cfg.userPrefix}.`);
    return;
  }
  if (!("serviceWorker" in navigator) || !("Notification" in self)) {
    status("This browser can't receive web push.");
    return;
  }
  // Must run from the click: browsers ignore permission prompts that no
  // user gesture asked for.
  const perm = await Notification.requestPermission();
  if (perm !== "granted") {
    status(`Notifications are ${perm}. Allow them in the site settings and try again.`);
    return;
  }

  const reg = await navigator.serviceWorker.register("/demo/sw.js", { scope: "/demo/" });
  const messaging = getMessaging(initializeApp(cfg.firebase));
  const token = await getToken(messaging, { vapidKey: cfg.vapidKey, serviceWorkerRegistration: reg });
  await registerDevice(user, token);
  status(`Enabled for ${user}. Send it a push.`);
  log(`token ${token.slice(0, 16)}…`);

  // A push that arrives while this page is focused comes here, not to the
  // service worker, and nothing is shown unless we show it. Showing it
  // through the registration means a tap reaches sw.js's notificationclick,
  // as a background push does.
  onMessage(messaging, async ({ data = {} }) => {
    log(`push: ${data.title}`);
    await reg.showNotification(data.title || "Notification", { body: data.body, data, tag: data.rt });
    await postReceipt(data.rt, "delivered");
  });
}

$("prefix").textContent = cfg.userPrefix;
$("enable").addEventListener("click", () => {
  enable().catch((err) => {
    status("Failed.");
    log(String(err));
  });
});
