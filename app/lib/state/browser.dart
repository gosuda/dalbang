import 'browser_native.dart'
    if (dart.library.js_interop) 'browser_web.dart'
    as platform;

/// A browser window for a page outside the app: an MCP sign-in, or a page
/// a bot published.
abstract interface class BrowserWindow {
  /// show opens url in the window. It throws when the device would not.
  Future<void> show(Uri url);

  /// close takes away a window that will show nothing.
  void close();
}

/// Browser opens windows of the device's browser.
abstract interface class Browser {
  /// open readies a window at once, inside the person's tap, since a web
  /// browser blocks a popup opened later; show fills it once its address
  /// is known.
  BrowserWindow open();
}

/// The browser of the platform the app runs on: the system browser on a
/// device, a popup on the web.
Browser platformBrowser() => platform.browser();
