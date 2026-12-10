import 'dart:async';
import 'dart:convert';
import 'dart:js_interop';

import 'package:web/web.dart' as web;

import '../api/api.dart';
import 'notifier.dart';

/// The browser's notifications, shown while the page is open, and its Web
/// Push, which reaches the person while it is not. A page served over plain
/// http on another machine is no secure context, and browsers give it no
/// service worker, so it has no Web Push.
Future<Notifier> notifier() async =>
    _BrowserNotifier(web.window.isSecureContext ? const _BrowserPush() : null);

final class _BrowserNotifier implements Notifier {
  _BrowserNotifier(this.webPush) {
    if (webPush == null) {
      return;
    }
    // A push notification the person tapped while a page of the app is
    // open: the service worker names the bot to the page.
    web.window.navigator.serviceWorker.onmessage = (web.MessageEvent event) {
      if (event.data.dartify() case {'bot_id': final String bot}) {
        openings.open(Opening(bot));
      }
    }.toJS;
  }

  final _shown = <String, web.Notification>{};

  @override
  final openings = Openings();

  @override
  final WebPush? webPush;

  @override
  Future<bool> enable() async {
    if (web.Notification.permission == 'default') {
      await web.Notification.requestPermission().toDart;
    }
    return web.Notification.permission == 'granted';
  }

  @override
  void show(Notice notice) {
    if (web.Notification.permission != 'granted') {
      return;
    }
    _shown.remove(notice.id)?.close();
    if (webPush != null) {
      unawaited(_closePushed(notice.id));
    }
    final shown = web.Notification(
      notice.title,
      web.NotificationOptions(body: notice.body, tag: notice.id),
    );
    if (notice.botId case final bot?) {
      shown.onclick = (web.Event _) {
        web.window.focus();
        openings.open(Opening(bot, noticeId: notice.id));
      }.toJS;
    }
    _shown[notice.id] = shown;
  }

  /// dismiss closes the page's notification of id and the one a push
  /// showed for it, which the service worker tags alike.
  @override
  void dismiss(String id) {
    _shown.remove(id)?.close();
    if (webPush != null) {
      unawaited(_closePushed(id));
    }
  }

  static Future<void> _closePushed(String tag) async {
    final registration = await web.window.navigator.serviceWorker
        .getRegistration(_scope)
        .toDart;
    if (registration == null) {
      return;
    }
    final shown = await registration
        .getNotifications(web.GetNotificationOptions(tag: tag))
        .toDart;
    for (final notification in shown.toDart) {
      notification.close();
    }
  }
}

/// The service worker that shows pushes. Its own scope keeps it apart from
/// the worker the Flutter loader registers at the root, which unregisters
/// itself and would take the subscription with it.
const _worker = 'push/sw.js';
const _scope = 'push/';

final class _BrowserPush implements WebPush {
  const _BrowserPush();

  @override
  Future<PushSubscriptionInput?> current() async {
    final registration = await web.window.navigator.serviceWorker
        .getRegistration(_scope)
        .toDart;
    final subscription = await registration?.pushManager
        .getSubscription()
        .toDart;
    return subscription == null ? null : _input(subscription);
  }

  @override
  Future<PushSubscriptionInput?> subscribe(String pushKey) async {
    if ((await web.Notification.requestPermission().toDart).toDart !=
        'granted') {
      return null;
    }
    final registration = await web.window.navigator.serviceWorker
        .register(_worker.toJS, web.RegistrationOptions(scope: _scope))
        .toDart;
    await _activated(registration);
    final subscription = await registration.pushManager
        .subscribe(
          web.PushSubscriptionOptionsInit(
            userVisibleOnly: true,
            applicationServerKey: base64Url
                .decode(base64Url.normalize(pushKey))
                .toJS,
          ),
        )
        .toDart;
    return _input(subscription);
  }

  @override
  Future<void> unsubscribe() async {
    final registration = await web.window.navigator.serviceWorker
        .getRegistration(_scope)
        .toDart;
    final subscription = await registration?.pushManager
        .getSubscription()
        .toDart;
    await subscription?.unsubscribe().toDart;
  }

  /// _activated waits until registration has an active worker, which a
  /// push subscription needs.
  static Future<void> _activated(web.ServiceWorkerRegistration registration) {
    final worker = registration.installing ?? registration.waiting;
    if (registration.active != null || worker == null) {
      return Future.value();
    }
    final done = Completer<void>();
    worker.onstatechange = (web.Event _) {
      if (worker.state == 'activated' && !done.isCompleted) {
        done.complete();
      }
    }.toJS;
    return done.future;
  }

  static PushSubscriptionInput _input(web.PushSubscription subscription) {
    String key(String name) => base64Url
        .encode(subscription.getKey(name)!.toDart.asUint8List())
        .replaceAll('=', '');
    return PushSubscriptionInput(
      endpoint: Uri.parse(subscription.endpoint),
      p256dh: key('p256dh'),
      auth: key('auth'),
    );
  }
}
