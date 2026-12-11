import 'dart:convert';

import 'package:flutter/foundation.dart';
import 'package:flutter_secure_storage/flutter_secure_storage.dart';

import '../api/api.dart';
import '../api/session_keep.dart';

/// SecureSessionKeep keeps the session in the system's secure storage, the
/// Keychain, the Android Keystore, the Secret Service or the Windows
/// credential store, and nowhere else: no preference or file of the app
/// holds it. A device whose storage refuses, such as a Linux session without
/// a keyring, keeps no session: the framework's error log hears of each
/// refusal, and the person signs in at each launch.
final class SecureSessionKeep implements SessionKeep {
  const SecureSessionKeep(this._storage);

  final FlutterSecureStorage _storage;

  /// The key of the one value kept: the JSON of the server and its refresh
  /// token.
  static const _key = 'dalbang.session';

  @override
  Future<KeptSession?> read() async {
    try {
      final text = await _storage.read(key: _key);
      return text == null ? null : _decode(text);
    } on Exception catch (e, stack) {
      _report(e, stack);
      return null;
    }
  }

  @override
  Future<void> save(KeptSession session) => _refusal(
    () => _storage.write(
      key: _key,
      value: jsonEncode({
        'server': session.server.toString(),
        'refresh_token': session.refreshToken,
      }),
    ),
  );

  @override
  Future<void> forget() => _refusal(() => _storage.delete(key: _key));

  /// _decode reads a kept session, and throws ProtocolException for a value
  /// that is none: not JSON, a field missing or of the wrong type, or a
  /// server that is no http or https address.
  static KeptSession _decode(String text) {
    final kept = JsonObject.decode(text);
    final server = parseServerAddress(kept.string('server'));
    if (server == null) {
      throw const ProtocolException(
        'the kept server is no http or https address',
      );
    }
    return KeptSession(server, kept.string('refresh_token'));
  }

  /// _refusal runs a write to the storage, and reports its refusal.
  static Future<void> _refusal(Future<void> Function() write) async {
    try {
      await write();
    } on Exception catch (e, stack) {
      _report(e, stack);
    }
  }

  static void _report(Exception e, StackTrace stack) =>
      FlutterError.reportError(
        FlutterErrorDetails(
          exception: e,
          stack: stack,
          library: 'dalbang session',
        ),
      );
}
