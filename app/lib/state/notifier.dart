import 'package:flutter/foundation.dart';

import '../api/api.dart';
import 'notifier_native.dart'
    if (dart.library.js_interop) 'notifier_web.dart'
    as platform;

/// A notification about one bot or the computer. A notice with the id of
/// an earlier one replaces it.
final class Notice {
  const Notice(this.id, this.title, this.body, {this.botId});

  final String id;
  final String title;
  final String body;

  /// The bot whose chat a tap opens; null for the computer.
  final String? botId;
}

/// A request from outside the app's window to put a bot's chat in front:
/// a tapped notification, a link, or a page opened from a push.
final class Opening {
  const Opening(this.botId, {this.noticeId});

  final String botId;

  /// The notification the person tapped, which counts as seeing it; null
  /// for a link or a page.
  final String? noticeId;
}

/// Openings carries each Opening to the signed-in app. One that comes
/// before the app listens, such as the link or tap that started it, waits
/// for it.
final class Openings extends ChangeNotifier {
  Opening? _pending;

  void open(Opening opening) {
    _pending = opening;
    notifyListeners();
  }

  /// take returns the opening that waits, once.
  Opening? take() {
    final opening = _pending;
    _pending = null;
    return opening;
  }
}

/// Notifier shows and removes the device's notifications.
abstract interface class Notifier {
  /// Asks the person to let the app notify; true once they have.
  Future<bool> enable();

  void show(Notice notice);

  void dismiss(String id);

  /// What the person opened from outside the app's window.
  Openings get openings;

  /// The device's Web Push, or null where it has none: only a browser
  /// does.
  WebPush? get webPush;
}

/// WebPush is the browser's push subscription, which reaches the person
/// while no page of the app is open.
abstract interface class WebPush {
  /// The subscription the browser holds, or null.
  Future<PushSubscriptionInput?> current();

  /// Subscribes with the server's VAPID key, once the person allows
  /// notifications; null when they do not.
  Future<PushSubscriptionInput?> subscribe(String pushKey);

  Future<void> unsubscribe();
}

/// The notifier of the platform the app runs on.
Future<Notifier> platformNotifier() => platform.notifier();
