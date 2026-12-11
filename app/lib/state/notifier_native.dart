import 'dart:async';
import 'dart:convert';
import 'dart:io';

import 'package:flutter/foundation.dart';
import 'package:flutter_local_notifications/flutter_local_notifications.dart';

import '../native/tray.dart';
import 'notifier.dart';

/// The system's notifications on Android, iOS, macOS, Windows and Linux,
/// with the tray on the three desktops.
Future<Notifier> notifier() async {
  final plugin = FlutterLocalNotificationsPlugin();
  final desktop = Platform.isMacOS || Platform.isWindows || Platform.isLinux;
  final system = SystemNotifier(
    plugin,
    tray: desktop ? DesktopTray.create() : null,
    reveal: desktop ? DesktopTray.showWindow : null,
  );
  final bool? ready;
  try {
    ready = await plugin.initialize(
      settings: const InitializationSettings(
        android: AndroidInitializationSettings('@mipmap/ic_launcher'),
        // Permission is asked when the person turns notifications on.
        iOS: DarwinInitializationSettings(
          requestAlertPermission: false,
          requestSoundPermission: false,
          requestBadgePermission: false,
        ),
        macOS: DarwinInitializationSettings(
          requestAlertPermission: false,
          requestSoundPermission: false,
          requestBadgePermission: false,
        ),
        linux: LinuxInitializationSettings(defaultActionName: 'Open'),
        windows: WindowsInitializationSettings(
          appName: 'dalbang',
          appUserModelId: 'Gosuda.Dalbang',
          guid: 'de7798a6-3c23-46ce-9eab-fb925c7b5a3d',
        ),
      ),
      onDidReceiveNotificationResponse: (response) =>
          system.tapped(response.payload),
    );
  } on Exception catch (e, stack) {
    // A desktop without a notification service, such as a bare Linux
    // session, refuses; the app runs on, and Settings says it cannot
    // notify.
    _report(e, stack);
    return system;
  }
  system._ready = ready ?? false;
  // A notification on Linux lives only as long as the app, so none starts
  // it, and that plugin has no launch details to read.
  if (!Platform.isLinux) {
    final launch = await plugin.getNotificationAppLaunchDetails();
    if (launch != null && launch.didNotificationLaunchApp) {
      system.tapped(launch.notificationResponse?.payload);
    }
  }
  return system;
}

/// noticePayload is what a notification carries back when tapped: the
/// notice and its bot.
String noticePayload(Notice notice) =>
    jsonEncode({'notice': notice.id, 'bot': notice.botId});

/// openingOf reads a tapped notification's payload; null for one without a
/// bot, such as the computer's.
Opening? openingOf(String? payload) {
  if (payload == null) {
    return null;
  }
  return switch (jsonDecode(payload)) {
    {'notice': final String notice, 'bot': final String bot} => Opening(
      bot,
      noticeId: notice,
    ),
    _ => null,
  };
}

/// SystemNotifier shows each notice as one system notification. The system
/// numbers notifications, so each notice id gets the next number while it
/// shows.
final class SystemNotifier implements Notifier {
  SystemNotifier(this._plugin, {this._tray, this._reveal});

  final FlutterLocalNotificationsPlugin _plugin;
  final DesktopTray? _tray;

  /// Shows and focuses the app's window, which a desktop's tray can hide
  /// and a tap on a notification does not bring back by itself; null on a
  /// phone, whose system opens the app.
  final void Function()? _reveal;
  final _numbers = <String, int>{};
  var _next = 1;

  /// Whether the system took the app's notification setup.
  var _ready = false;

  @override
  final openings = Openings();

  @override
  WebPush? get webPush => null;

  @override
  Future<bool> enable() async {
    if (!_ready) {
      return false;
    }
    if (Platform.isAndroid) {
      return await _plugin
              .resolvePlatformSpecificImplementation<
                AndroidFlutterLocalNotificationsPlugin
              >()
              ?.requestNotificationsPermission() ??
          false;
    }
    if (Platform.isIOS) {
      return await _plugin
              .resolvePlatformSpecificImplementation<
                IOSFlutterLocalNotificationsPlugin
              >()
              ?.requestPermissions(alert: true, sound: true) ??
          false;
    }
    if (Platform.isMacOS) {
      return await _plugin
              .resolvePlatformSpecificImplementation<
                MacOSFlutterLocalNotificationsPlugin
              >()
              ?.requestPermissions(alert: true, sound: true) ??
          false;
    }
    // Windows and Linux ask no permission of an app.
    return true;
  }

  @override
  void show(Notice notice) {
    if (!_ready) {
      return;
    }
    final number = _numbers.putIfAbsent(notice.id, () => _next++);
    _tray?.count = _numbers.length;
    unawaited(
      _deliver(
        _plugin.show(
          id: number,
          title: notice.title,
          body: notice.body,
          notificationDetails: const NotificationDetails(
            android: AndroidNotificationDetails(
              'attention',
              'Needs you',
              channelDescription:
                  'Cards, forms, questions and answers from your bots',
              importance: Importance.high,
              priority: Priority.high,
            ),
          ),
          payload: noticePayload(notice),
        ),
      ),
    );
  }

  @override
  void dismiss(String id) {
    final number = _numbers.remove(id);
    if (number == null) {
      return;
    }
    _tray?.count = _numbers.length;
    unawaited(_deliver(_plugin.cancel(id: number)));
  }

  /// tapped brings the window up and opens the chat of the notice the
  /// person tapped.
  void tapped(String? payload) {
    if (openingOf(payload) case final opening?) {
      _reveal?.call();
      openings.open(opening);
    }
  }
}

/// _deliver waits for the system, and reports a notification it refused to
/// the framework's error log; the bot's badge and banner still show it.
Future<void> _deliver(Future<void> call) async {
  try {
    await call;
  } on Exception catch (e, stack) {
    _report(e, stack);
  }
}

void _report(Exception e, StackTrace stack) => FlutterError.reportError(
  FlutterErrorDetails(
    exception: e,
    stack: stack,
    library: 'dalbang notifications',
  ),
);
