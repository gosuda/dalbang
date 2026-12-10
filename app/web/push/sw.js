// The service worker of dalbang's Web Push (docs/api.md, Web Push). It
// shows each push as the notification it names, and opens the bot's chat
// when the person taps it. It holds no token and offers no action, so a
// notification can neither acknowledge nor decide anything; the page it
// opens acknowledges once the chat is in front.
'use strict';

self.addEventListener('install', () => self.skipWaiting());

self.addEventListener('activate', (event) => {
  event.waitUntil(self.clients.claim());
});

self.addEventListener('push', (event) => {
  const push = event.data.json();
  event.waitUntil(
    self.registration.showNotification(push.title, {
      body: push.body,
      tag: push.attention_id,
      data: { bot_id: push.bot_id },
    }),
  );
});

self.addEventListener('notificationclick', (event) => {
  event.notification.close();
  const bot = event.notification.data.bot_id;
  const root = new URL('../', self.registration.scope);
  event.waitUntil(
    (async () => {
      const pages = await self.clients.matchAll({
        type: 'window',
        includeUncontrolled: true,
      });
      // The app's own page, not a page a bot published under /p/.
      const page = pages.find((p) => {
        const url = new URL(p.url);
        return url.origin === root.origin && url.pathname === root.pathname;
      });
      if (page) {
        await page.focus();
        page.postMessage({ bot_id: bot });
        return;
      }
      const opened = new URL(root);
      opened.searchParams.set('bot', bot);
      await self.clients.openWindow(opened.href);
    })(),
  );
});
