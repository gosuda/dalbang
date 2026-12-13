import 'package:url_launcher/url_launcher.dart';

import 'browser.dart';

Browser browser() => const _SystemBrowser();

final class _SystemBrowser implements Browser {
  const _SystemBrowser();

  @override
  BrowserWindow open() => const _SystemWindow();
}

/// A page in the system browser, which holds none of the app's tokens, so a
/// sign-in there reaches the app only as a dalbang:// link. The app reads
/// dalbang://sso links, those of single sign-on, dalbang://mcp-sign-in
/// links, those of MCP sign-ins, and dalbang://x-link links, those of X
/// links, and no other.
final class _SystemWindow implements BrowserWindow {
  const _SystemWindow();

  @override
  Future<void> show(Uri url) async {
    if (!await launchUrl(url, mode: LaunchMode.externalApplication)) {
      throw Exception('This device opened no browser for $url');
    }
  }

  @override
  void close() {}
}
