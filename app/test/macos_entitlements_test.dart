import 'dart:io';

import 'package:flutter_test/flutter_test.dart';

/// Whether the plist grants key: `<key>key</key>` followed by `<true/>`.
bool grants(String plist, String key) =>
    RegExp('<key>${RegExp.escape(key)}</key>\\s*<true/>').hasMatch(plist);

void main() {
  // file_selector_macos's README: a sandboxed app needs a user-selected
  // entitlement for its dialogs, and saving a download needs read-write.
  for (final build in ['DebugProfile', 'Release']) {
    test('the sandboxed $build build may read and write chosen files', () {
      final plist = File('macos/Runner/$build.entitlements').readAsStringSync();
      expect(grants(plist, 'com.apple.security.app-sandbox'), isTrue);
      expect(
        grants(plist, 'com.apple.security.files.user-selected.read-write'),
        isTrue,
      );
    });

    // record's README: a sandboxed app records only with audio input.
    test('the sandboxed $build build may record from the microphone', () {
      final plist = File('macos/Runner/$build.entitlements').readAsStringSync();
      expect(grants(plist, 'com.apple.security.device.audio-input'), isTrue);
    });
  }

  // Apple ends an app that asks for the microphone without saying why.
  for (final platform in ['ios', 'macos']) {
    test('the $platform app says why it asks for the microphone', () {
      final plist = File('$platform/Runner/Info.plist').readAsStringSync();
      expect(
        RegExp(
          r'<key>NSMicrophoneUsageDescription</key>\s*<string>[^<]+</string>',
        ).hasMatch(plist),
        isTrue,
      );
    });
  }
}
