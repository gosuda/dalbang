import 'package:shared_preferences/shared_preferences.dart';

/// ReadMarks keeps, per bot, the seq of the last event this device showed,
/// so a message past it reads as unread after a restart too.
final class ReadMarks {
  /// Marks of the bots of server, in the device's preferences.
  ReadMarks(Uri server, [SharedPreferencesAsync? prefs])
    : _prefix = 'dalbang.shown.${server.origin}${server.path}|',
      _prefs = prefs ?? SharedPreferencesAsync();

  final String _prefix;
  final SharedPreferencesAsync _prefs;

  /// The last seq shown of botId's events, or 0 when none was.
  Future<int> shown(String botId) async =>
      await _prefs.getInt('$_prefix$botId') ?? 0;

  Future<void> setShown(String botId, int seq) =>
      _prefs.setInt('$_prefix$botId', seq);
}
