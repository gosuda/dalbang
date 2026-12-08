import 'package:shared_preferences/shared_preferences.dart';

/// DeviceMarks keeps what this device did with each bot's events: the seq
/// of the last one it showed, so a message past it reads as unread after
/// a restart too; and the cards and forms it decided, so a replayed
/// decision still reads as this device's.
final class DeviceMarks {
  /// Marks of the bots of server, in the device's preferences.
  DeviceMarks(Uri server, [SharedPreferencesAsync? prefs])
    : _prefix = 'dalbang.${server.origin}${server.path}|',
      _prefs = prefs ?? SharedPreferencesAsync();

  /// How many decided cards and forms are kept per bot. A replay needs
  /// only the ones still in the history it shows, newest last.
  static const keptDecisions = 200;

  final String _prefix;
  final SharedPreferencesAsync _prefs;

  /// The last seq shown of botId's events, or 0 when none was.
  Future<int> shown(String botId) async =>
      await _prefs.getInt('${_prefix}shown|$botId') ?? 0;

  Future<void> setShown(String botId, int seq) =>
      _prefs.setInt('${_prefix}shown|$botId', seq);

  /// The ids of botId's cards and forms this device decided.
  Future<Set<String>> decided(String botId) async =>
      (await _prefs.getStringList('${_prefix}decided|$botId') ?? []).toSet();

  Future<void> addDecided(String botId, String id) async {
    final ids = [
      ...?await _prefs.getStringList('${_prefix}decided|$botId'),
      id,
    ];
    await _prefs.setStringList(
      '${_prefix}decided|$botId',
      ids.sublist(ids.length > keptDecisions ? ids.length - keptDecisions : 0),
    );
  }
}
