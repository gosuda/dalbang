import 'package:web/web.dart' as web;

import 'browser.dart';

Browser browser() => const _PopupBrowser();

final class _PopupBrowser implements Browser {
  const _PopupBrowser();

  @override
  BrowserWindow open() {
    final popup = web.window.open('', '_blank', 'popup,width=520,height=720');
    // The page the popup shows comes from another site; without an opener
    // it cannot navigate the app's tab.
    popup?.opener = null;
    return _Popup(popup);
  }
}

final class _Popup implements BrowserWindow {
  const _Popup(this._window);

  final web.Window? _window;

  @override
  Future<void> show(Uri url) async {
    final window = _window;
    if (window == null) {
      throw Exception(
        'The browser blocked the window. Allow pop-ups for this site, then '
        'try again.',
      );
    }
    window.location.href = url.toString();
  }

  @override
  void close() => _window?.close();
}
