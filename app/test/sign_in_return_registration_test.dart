// An organisation's sign-in returns to the native app at dalbang://sso, an
// MCP server's at dalbang://mcp-sign-in, and an X link's at dalbang://x-link,
// as docs/api.md has it for return_to app. Each platform's runner must hand
// those links to the running app, which holds the sign-in's verifier and the
// states of the sign-ins and links it started. These check the registrations
// as text; building and opening a link on each platform needs its host.
import 'dart:io';

import 'package:flutter_test/flutter_test.dart';

void main() {
  test('Android opens dalbang://sso, mcp-sign-in and x-link in the app, '
      'outside Flutter routing', () {
    final manifest = File('android/app/src/main/AndroidManifest.xml')
        .readAsStringSync();
    for (final host in ['sso', 'mcp-sign-in', 'x-link']) {
      final filter = RegExp(
        r'<intent-filter>(?:(?!</intent-filter>).)*'
        r'android\.intent\.action\.VIEW(?:(?!</intent-filter>).)*'
        r'android\.intent\.category\.BROWSABLE(?:(?!</intent-filter>).)*'
        '<data android:scheme="dalbang" android:host="$host" />',
        dotAll: true,
      );
      expect(filter.hasMatch(manifest), isTrue, reason: host);
    }
    expect(
      manifest,
      contains(
        '<meta-data android:name="flutter_deeplinking_enabled" '
        'android:value="false" />',
      ),
    );
  });

  for (final plist in ['ios/Runner/Info.plist', 'macos/Runner/Info.plist']) {
    test('$plist claims the dalbang scheme', () {
      final text = File(plist).readAsStringSync();
      expect(
        RegExp(
          r'<key>CFBundleURLSchemes</key>\s*<array>\s*<string>dalbang</string>',
        ).hasMatch(text),
        isTrue,
      );
    });
  }

  test('Windows hands a link to the running app before it opens a window, '
      'and registers the scheme', () {
    final main = File('windows/runner/main.cpp').readAsStringSync();
    final send = main.indexOf('if (SendAppLinkToInstance())');
    expect(send, greaterThan(0));
    expect(send, lessThan(main.indexOf('window.Create(')));
    expect(main, contains(r'L"Software\\Classes\\dalbang"'));
    expect(main, contains(r'L"\" \"%1\""'));
  });

  test('Linux runs one instance, which reads each later command line', () {
    final app = File('linux/runner/my_application.cc').readAsStringSync();
    expect(app, isNot(contains('G_APPLICATION_NON_UNIQUE')));
    expect(app, contains('G_APPLICATION_HANDLES_COMMAND_LINE'));
  });

  test('Linux registers the running app as the handler of every dalbang:// '
      'link, which it gets as its command line', () {
    final app = File('linux/runner/my_application.cc').readAsStringSync();
    final startup = app.indexOf('static void my_application_startup(');
    expect(startup, greaterThan(0));
    expect(
      app.indexOf('register_link_handler();', startup),
      greaterThan(startup),
      reason: 'the first instance registers; a link starts a second one',
    );
    expect(app, contains('"x-scheme-handler/dalbang"'));
    expect(app, contains('" %u"'));
  });
}
