import 'dart:io';

import 'package:app_links/app_links.dart';
import 'package:flutter_secure_storage/flutter_secure_storage.dart';

import '../state/browser.dart';
import '../state/notifier.dart';
import 'app_auth.dart';
import 'device.dart';
import 'loopback.dart';
import 'secure_session_keep.dart';

/// device is a native build's: system notifications, links of the
/// dalbang scheme, and the browser sign-in that suits the platform.
Future<Device> device() async => Device(
  notifier: await platformNotifier(),
  links: AppLinks().uriLinkStream,
  // flutter_appauth covers Android and iOS; the desktop builds get the
  // loopback redirect of RFC 8252.
  appSignIn: Platform.isWindows || Platform.isLinux || Platform.isMacOS
      ? LoopbackSignIn((url) => platformBrowser().open().show(url))
      : const AppAuthSignIn(),
  // The data protection keychain of macOS needs the keychain-access-groups
  // entitlement, which only a build with a provisioning profile holds; the
  // legacy keychain needs none.
  sessions: const SecureSessionKeep(
    FlutterSecureStorage(
      mOptions: MacOsOptions(usesDataProtectionKeychain: false),
    ),
  ),
);
