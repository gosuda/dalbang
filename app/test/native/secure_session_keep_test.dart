import 'dart:convert';

import 'package:dalbang/api/api.dart' show ProtocolException;
import 'package:dalbang/api/session_keep.dart';
import 'package:dalbang/native/secure_session_keep.dart';
import 'package:flutter/foundation.dart';
import 'package:flutter/services.dart';
import 'package:flutter_secure_storage/flutter_secure_storage.dart';
import 'package:flutter_test/flutter_test.dart';

/// RefusingStorage is a secure storage that fails every call, as a Linux
/// session without a keyring does.
final class RefusingStorage extends FlutterSecureStorage {
  const RefusingStorage();

  @override
  Future<String?> read({
    required String key,
    AppleOptions? iOptions,
    AndroidOptions? aOptions,
    LinuxOptions? lOptions,
    WebOptions? webOptions,
    AppleOptions? mOptions,
    WindowsOptions? wOptions,
  }) => Future.error(PlatformException(code: 'KeyringLocked'));

  @override
  Future<void> write({
    required String key,
    required String? value,
    AppleOptions? iOptions,
    AndroidOptions? aOptions,
    LinuxOptions? lOptions,
    WebOptions? webOptions,
    AppleOptions? mOptions,
    WindowsOptions? wOptions,
  }) => Future.error(PlatformException(code: 'KeyringLocked'));

  @override
  Future<void> delete({
    required String key,
    AppleOptions? iOptions,
    AndroidOptions? aOptions,
    LinuxOptions? lOptions,
    WebOptions? webOptions,
    AppleOptions? mOptions,
    WindowsOptions? wOptions,
  }) => Future.error(PlatformException(code: 'KeyringLocked'));
}

void main() {
  final server = Uri.parse('https://dalbang.test/');
  late Map<String, String> store;
  late SecureSessionKeep keep;
  late List<FlutterErrorDetails> reported;

  setUp(() {
    store = {};
    FlutterSecureStorage.setMockInitialValues(store);
    keep = const SecureSessionKeep(FlutterSecureStorage());
    // What the keeper reports goes to the framework's error log, which fails
    // a test that does not expect it.
    reported = [];
    final handler = FlutterError.onError;
    FlutterError.onError = reported.add;
    addTearDown(() => FlutterError.onError = handler);
  });

  test('a kept session reads back, held as one value of the secure storage '
      'with nothing but its server and refresh token', () async {
    await keep.save(KeptSession(server, 'refresh-1'));

    final kept = await keep.read();
    expect((kept?.server, kept?.refreshToken), (server, 'refresh-1'));
    expect(jsonDecode(store.values.single), {
      'server': 'https://dalbang.test/',
      'refresh_token': 'refresh-1',
    });
  });

  test('keeping a session replaces the one before, and forgetting deletes '
      'it', () async {
    await keep.save(KeptSession(server, 'refresh-1'));
    await keep.save(KeptSession(server, 'refresh-2'));
    expect((await keep.read())?.refreshToken, 'refresh-2');
    expect(store, hasLength(1));

    await keep.forget();
    expect(await keep.read(), isNull);
    expect(store, isEmpty);
  });

  test(
    'a value that is no kept session reads as none, and is reported',
    () async {
      store['dalbang.session'] =
          '{"server":"https://dalbang.test/","refresh_token":"r"}';
      expect((await keep.read())?.refreshToken, 'r');
      expect(reported, isEmpty);

      const values = [
        'not json',
        '{}',
        '{"server":"https://dalbang.test/"}',
        '{"server":"https://dalbang.test/","refresh_token":5}',
        '{"server":"ftp://dalbang.test/","refresh_token":"r"}',
        '{"server":"","refresh_token":"r"}',
      ];
      for (final value in values) {
        store['dalbang.session'] = value;
        expect(await keep.read(), isNull, reason: value);
      }

      expect(
        reported.map((r) => r.exception),
        everyElement(isA<ProtocolException>()),
      );
      expect(reported, hasLength(values.length));
    },
  );

  test('a storage that refuses keeps nothing and throws nothing, and the '
      'framework hears of each refusal', () async {
    const refusing = SecureSessionKeep(RefusingStorage());

    expect(await refusing.read(), isNull);
    await refusing.save(KeptSession(server, 'refresh-1'));
    await refusing.forget();

    expect(
      reported.map((r) => r.exception),
      everyElement(isA<PlatformException>()),
    );
    expect(reported, hasLength(3));
  });
}
