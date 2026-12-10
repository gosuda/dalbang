import 'package:flutter/foundation.dart';
import 'package:material_ui/material_ui.dart';

import 'api/api.dart';
import 'api/http_api.dart';
import 'state/browser.dart';
import 'state/notifier.dart';
import 'state/device_marks.dart';
import 'ui/local_files.dart';
import 'ui/shell.dart';
import 'ui/sign_in.dart';
import 'voice/devices.dart';

void main() => runApp(
  DalbangApp(
    gateway: const HttpGateway(),
    notifier: platformNotifier(),
    marks: DeviceMarks.new,
    local: const DeviceFiles(),
    browser: platformBrowser(),
    voice: deviceVoice(),
  ),
);

/// DalbangApp is the client: first run or sign in, then the shell.
class DalbangApp extends StatelessWidget {
  const DalbangApp({
    super.key,
    required this.gateway,
    required this.notifier,
    required this.marks,
    required this.local,
    required this.browser,
    required this.voice,
  });

  final Gateway gateway;
  final Notifier? notifier;

  /// The read marks of a server's bots on this device.
  final DeviceMarks Function(Uri server) marks;
  final LocalFiles local;

  /// Where sign-ins and link pages open.
  final Browser browser;

  /// The microphone and speakers voice uses.
  final VoiceDevices voice;

  @override
  Widget build(BuildContext context) => MaterialApp(
    title: 'dalbang',
    theme: ThemeData(colorSchemeSeed: Colors.indigo),
    home: _signIn(),
  );

  // The server accepts WebSockets only from its own public origin, so a web
  // build works when that origin serves it, and the page's origin is the
  // address.
  Widget _signIn() => Builder(
    builder: (context) => SignInScreen(
      gateway: gateway,
      initialServer: kIsWeb ? Uri.base.origin : '',
      onSignedIn: (api, server) => Navigator.of(context).pushReplacement(
        MaterialPageRoute<void>(builder: (_) => _shell(api, server)),
      ),
    ),
  );

  Widget _shell(Api api, Uri server) => Builder(
    builder: (context) => Shell(
      api: api,
      marks: marks(server),
      notifier: notifier,
      local: local,
      browser: browser,
      voice: voice,
      signOut: () async {
        await api.signOut();
        if (context.mounted) {
          await Navigator.of(context).pushAndRemoveUntil(
            MaterialPageRoute<void>(builder: (_) => _signIn()),
            (_) => false,
          );
        }
      },
    ),
  );
}
