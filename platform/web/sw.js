// VIGIL technician app service worker: shows push notifications and handles their buttons.
const TOKEN_KEY = '/__vigil/token';

self.addEventListener('install', () => self.skipWaiting());
self.addEventListener('activate', (e) => e.waitUntil(self.clients.claim()));

// The app hands its sign-in token over so the "Acknowledge" button works from the lock screen.
self.addEventListener('message', (e) => {
  if (e.data && e.data.type === 'token') {
    e.waitUntil(caches.open('vigil').then((c) => e.data.token
      ? c.put(TOKEN_KEY, new Response(e.data.token))
      : c.delete(TOKEN_KEY)));
  }
});

self.addEventListener('push', (e) => {
  let d = {};
  try { d = e.data ? e.data.json() : {}; } catch { d = { title: 'VIGIL', body: e.data ? e.data.text() : '' }; }
  const critical = d.severity === 'critical';
  const opts = {
    body: d.body || '',
    tag: d.tag || 'vigil',
    renotify: true,
    requireInteraction: critical,
    // Android needs PNGs: a colour icon, and a white-on-transparent badge for the status bar.
    icon: '/icon-192.png',
    badge: '/badge-96.png',
    vibrate: critical ? [300, 120, 300, 120, 600] : [200],
    data: { url: d.url || '/tech', alertId: d.alertId },
    actions: d.alertId && d.severity !== 'resolved' ? [{ action: 'ack', title: 'Acknowledge' }, { action: 'open', title: 'Open' }] : [],
  };
  e.waitUntil(Promise.all([
    self.registration.showNotification(d.title || 'VIGIL', opts),
    self.clients.matchAll({ type: 'window' }).then((cs) => cs.forEach((c) => c.postMessage({ type: 'push', data: d }))),
  ]));
});

self.addEventListener('notificationclick', (e) => {
  e.notification.close();
  const { url, alertId } = e.notification.data || {};
  if (e.action === 'ack' && alertId) {
    e.waitUntil(caches.open('vigil').then((c) => c.match(TOKEN_KEY)).then((r) => r ? r.text() : '').then((tok) =>
      fetch(`/api/alerts/${alertId}/ack`, { method: 'POST', headers: { authorization: 'Bearer ' + tok } })
    ).then((r) => self.registration.showNotification(r.ok ? 'Acknowledged' : 'Could not acknowledge', {
      body: r.ok ? 'Escalation stopped for this alert.' : 'Open the app and try again.', tag: 'vigil-ack', icon: '/icon-192.png', badge: '/badge-96.png' })));
    return;
  }
  e.waitUntil(self.clients.matchAll({ type: 'window', includeUncontrolled: true }).then((cs) => {
    for (const c of cs) if (new URL(c.url).pathname === '/tech') { c.focus(); c.postMessage({ type: 'open', alertId }); return; }
    return self.clients.openWindow(url || '/tech');
  }));
});
