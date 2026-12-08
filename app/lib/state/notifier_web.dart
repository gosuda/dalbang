import 'dart:js_interop';

import 'package:web/web.dart' as web;

import 'notifier.dart';

/// The browser's notifications, shown while the page is open.
Notifier? notifier() => _BrowserNotifier();

final class _BrowserNotifier implements Notifier {
  final _shown = <String, web.Notification>{};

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
    _shown[notice.id] = web.Notification(
      notice.title,
      web.NotificationOptions(body: notice.body, tag: notice.id),
    );
  }

  @override
  void dismiss(String id) => _shown.remove(id)?.close();
}
