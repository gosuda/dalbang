import 'notifier_native.dart'
    if (dart.library.js_interop) 'notifier_web.dart'
    as platform;

/// A notification about one bot or the computer. A notice with the id of
/// an earlier one replaces it.
final class Notice {
  const Notice(this.id, this.title, this.body);

  final String id;
  final String title;
  final String body;
}

/// Notifier shows and removes the device's notifications.
abstract interface class Notifier {
  /// Asks the person to let the app notify; true once they have.
  Future<bool> enable();

  void show(Notice notice);

  void dismiss(String id);
}

/// The notifier of the platform the app runs on, or null where the app has
/// no way to notify.
Notifier? platformNotifier() => platform.notifier();
