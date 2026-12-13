import 'dart:async';
import 'dart:convert';

import 'package:clock/clock.dart';
import 'package:shared_preferences/shared_preferences.dart';

/// How long the server keeps an MCP sign-in or an X link (docs/api.md): a
/// return that comes later names nothing.
const mcpSignInLife = Duration(minutes: 10);

/// McpStarts remembers which MCP sign-ins or X links this client started,
/// by their state, so it takes up only the returns of those: every page of
/// the origin sees every return on the web, and the system hands a native
/// app every dalbang:// link.
abstract interface class McpStarts {
  /// add records that this client started the sign-in or link named state, now.
  Future<void> add(String state);

  /// take forgets state, and reports whether this client started that
  /// sign-in or link less than [mcpSignInLife] ago. A sign-in returns once, so the
  /// next take of it is false.
  Future<bool> take(String state);

  /// clear forgets every sign-in and link, as a sign-out must: a return that comes
  /// after it finishes nothing, whoever signs in next.
  Future<void> clear();
}

/// MemoryMcpStarts forget with the page or the process. They are the web's:
/// a tab that did not start a sign-in or link must not take its return up, which
/// storage that every tab of the origin shares would let it do.
final class MemoryMcpStarts implements McpStarts {
  final _started = <String, DateTime>{};

  @override
  Future<void> add(String state) async {
    _started.removeWhere((_, at) => _lapsed(at));
    _started[state] = clock.now();
  }

  @override
  Future<bool> take(String state) async {
    final at = _started.remove(state);
    return at != null && !_lapsed(at);
  }

  @override
  Future<void> clear() async => _started.clear();

  static bool _lapsed(DateTime at) =>
      clock.now().difference(at) >= mcpSignInLife;
}

/// StoredMcpStarts keep them on the device, which a native sign-in or X
/// link needs: the person signs in in the system browser, and the system may end the
/// app meanwhile, so the link that returns starts a process that must still
/// know what the one before it started.
final class StoredMcpStarts implements McpStarts {
  StoredMcpStarts([SharedPreferencesAsync? prefs])
    : this._(prefs, 'dalbang.mcp_sign_ins');

  /// The X links this client started, separately from its MCP sign-ins, so a
  /// return of one kind can never be taken for the other.
  StoredMcpStarts.xLinks([SharedPreferencesAsync? prefs])
    : this._(prefs, 'dalbang.x_links');

  StoredMcpStarts._(SharedPreferencesAsync? prefs, this._key)
    : _prefs = prefs ?? SharedPreferencesAsync();

  final String _key;

  /// The most sign-ins kept; a person has a few under way at most.
  static const _most = 16;

  final SharedPreferencesAsync _prefs;

  /// Calls run one after the other, since each reads the set and writes it
  /// back whole.
  Future<void> _turn = Future.value();

  @override
  Future<void> add(String state) => _inTurn(() async {
    final started = await _read()
      ..remove(state)
      ..[state] = clock.now().millisecondsSinceEpoch;
    while (started.length > _most) {
      started.remove(started.keys.first);
    }
    await _write(started);
  });

  @override
  Future<bool> take(String state) => _inTurn(() async {
    final started = await _read();
    final at = started.remove(state);
    await _write(started);
    return at != null;
  });

  @override
  Future<void> clear() => _inTurn(() => _prefs.remove(_key));

  Future<T> _inTurn<T>(Future<T> Function() body) {
    final result = _turn.then((_) => body());
    _turn = result.then((_) {}, onError: (Object _) {});
    return result;
  }

  /// _read returns the sign-ins kept and not lapsed, oldest first. What the
  /// device holds that is no map of times is as if it held none, and so is a
  /// time that lies ahead of the clock.
  Future<Map<String, int>> _read() async {
    final text = await _prefs.getString(_key);
    if (text == null) {
      return {};
    }
    final Object? kept;
    try {
      kept = jsonDecode(text);
    } on FormatException {
      return {};
    }
    final now = clock.now().millisecondsSinceEpoch;
    return {
      if (kept case final Map<String, Object?> map)
        for (final MapEntry(:key, :value) in map.entries)
          if (value is int &&
              value <= now &&
              now - value < mcpSignInLife.inMilliseconds)
            key: value,
    };
  }

  Future<void> _write(Map<String, int> started) =>
      _prefs.setString(_key, jsonEncode(started));
}
