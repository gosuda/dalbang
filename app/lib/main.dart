import 'package:flutter/foundation.dart';
import 'package:material_ui/material_ui.dart';

import 'api/api.dart';
import 'api/http_api.dart';
import 'state/browser.dart';
import 'state/mcp_returns.dart';
import 'state/notifier.dart';
import 'state/device_marks.dart';
import 'state/sso.dart';
import 'ui/local_files.dart';
import 'ui/shell.dart';
import 'ui/sign_in.dart';
import 'voice/devices.dart';

Future<void> main() async {
  WidgetsFlutterBinding.ensureInitialized();
  final ssoReturns = platformSsoReturns();
  // Read before the first frame, so a sign-in return leaves the address
  // before anything else can see it. A platform that cannot say how the
  // app was opened still starts it: the sign-in is started again.
  SsoResult? opened;
  try {
    opened = await ssoReturns.opened();
  } on Exception catch (e, stack) {
    FlutterError.reportError(
      FlutterErrorDetails(
        exception: e,
        stack: stack,
        library: 'dalbang',
        context: ErrorDescription('while reading how the app was opened'),
      ),
    );
  }
  runApp(
    DalbangApp(
      gateway: const HttpGateway(),
      notifier: platformNotifier(),
      marks: DeviceMarks.new,
      local: const DeviceFiles(),
      browser: platformBrowser(),
      voice: deviceVoice(),
      returns: platformMcpReturns(),
      ssoReturns: ssoReturns,
      opened: opened,
    ),
  );
}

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
    required this.returns,
    required this.ssoReturns,
    this.opened,
  });

  final Gateway gateway;
  final Notifier? notifier;

  /// The read marks of a server's bots on this device.
  final DeviceMarks Function(Uri server) marks;
  final LocalFiles local;

  /// Where sign-ins and link pages open.
  final Browser browser;

  /// The returns of MCP sign-ins that reach this device, or null where the
  /// platform hears none.
  final Stream<McpReturn>? returns;

  /// How an organisation's sign-in comes back, and the return the client
  /// opened on, if any.
  final SsoReturns ssoReturns;
  final SsoResult? opened;

  /// The microphone and speakers voice uses.
  final VoiceDevices voice;

  @override
  Widget build(BuildContext context) => MaterialApp(
    title: 'dalbang',
    theme: ThemeData(colorSchemeSeed: Colors.indigo),
    home: _signIn(opened: opened),
  );

  // The server accepts WebSockets only from its own public origin, so a web
  // build works when that origin serves it, and the page's origin is the
  // address.
  /// _signIn is the sign-in screen; the first one shows the return the
  /// client opened on, and one after a sign-out none.
  Widget _signIn({SsoResult? opened}) => Builder(
    builder: (context) => SignInScreen(
      gateway: gateway,
      browser: browser,
      ssoReturns: ssoReturns,
      opened: opened,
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
      returns: returns,
      ssoReturns: ssoReturns,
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
