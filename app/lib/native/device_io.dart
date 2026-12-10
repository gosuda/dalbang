import 'dart:io';

import 'package:app_links/app_links.dart';

import '../state/browser.dart';
import '../state/notifier.dart';
import 'app_auth.dart';
import 'device.dart';
import 'loopback.dart';

/// device is a native build's: system notifications, links of the
/// dalbang scheme, and the browser sign-in that suits the platform.
Future<Device> device() async => Device(
  notifier: await platformNotifier(),
  links: AppLinks().uriLinkStream,
  // flutter_appauth covers Android, iOS and macOS; Windows and Linux get
  // the loopback redirect of RFC 8252.
  appSignIn: Platform.isWindows || Platform.isLinux
      ? LoopbackSignIn((url) => platformBrowser().open().show(url))
      : const AppAuthSignIn(),
);
