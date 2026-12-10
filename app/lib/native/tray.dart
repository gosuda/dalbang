import 'package:nativeapi/nativeapi.dart' show Application, WindowManager;
import 'package:tray_manager/tray_manager.dart';

/// DesktopTray is the app's icon in the system tray of macOS, Windows and
/// Linux: it opens or hides the window, counts what needs the person, and
/// quits the app. It decides nothing about a bot.
final class DesktopTray {
  DesktopTray._(this._icon, this._count);

  /// create shows the tray icon, or returns null when the desktop gives
  /// none.
  static DesktopTray? create() {
    final icon = TrayIcon.create();
    final menu = Menu.create();
    final toggle = MenuItem.createWithLabelAndType(
      'Open or hide dalbang',
      MenuItemType.normal,
    );
    final count = MenuItem.createWithLabelAndType('', MenuItemType.normal);
    final quit = MenuItem.createWithLabelAndType('Quit', MenuItemType.normal);
    if (icon == null ||
        menu == null ||
        toggle == null ||
        count == null ||
        quit == null) {
      return null;
    }
    toggle.addListener((event) {
      if (event is MenuItemClickedEvent) {
        _toggleWindow();
      }
    });
    quit.addListener((event) {
      if (event is MenuItemClickedEvent) {
        Application.instance.quit(0);
      }
    });
    count.isEnabled = false;
    menu
      ..addItem(toggle)
      ..addItem(count)
      ..addSeparator()
      ..addItem(quit);
    icon
      ..icon = ImageAsset.fromAsset('assets/tray.png')
      ..setContextMenu(menu)
      ..setContextMenuTrigger(ContextMenuTrigger.rightClicked)
      ..setVisible(true);
    return DesktopTray._(icon, count)..count = 0;
  }

  // Held so the icon stays: a TrayIcon that is collected removes itself.
  final TrayIcon _icon;
  final MenuItem _count;

  /// count is the number of notices on show, each a thing that waits for
  /// the person.
  set count(int n) {
    final words = switch (n) {
      0 => 'Nothing needs you',
      1 => '1 thing needs you',
      _ => '$n things need you',
    };
    _count.label = words;
    _icon.setTooltip('dalbang: $words');
  }

  static void _toggleWindow() {
    final window = WindowManager.instance.getCurrent();
    if (window != null && window.isVisible) {
      window.hide();
    } else {
      showWindow();
    }
  }

  /// showWindow shows and focuses the app's window, as a tapped
  /// notification needs while the tray hides it.
  static void showWindow() {
    WindowManager.instance.getCurrent()
      ?..show()
      ..focus();
  }
}
