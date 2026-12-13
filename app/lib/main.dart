import 'dart:async';

import 'package:material_ui/material_ui.dart';

import 'api/api.dart';
import 'api/http_api.dart';
import 'native/device.dart';
import 'native/links.dart';
import 'native/native_sign_in.dart';
import 'state/browser.dart';
import 'state/device_marks.dart';
import 'state/last_server.dart';
import 'state/mcp_returns.dart';
import 'state/mcp_starts.dart';
import 'state/notifier.dart';
import 'state/sso.dart';
import 'ui/app_sign_in.dart';
import 'ui/email_confirmation.dart';
import 'ui/local_files.dart';
import 'ui/shell.dart';
import 'ui/sign_in.dart';
import 'voice/devices.dart';

Future<void> main() async {
  WidgetsFlutterBinding.ensureInitialized();
  final device = await platformDevice();
  final lastServer = device.page == null ? await LastServer.load() : null;
  final gateway = HttpGateway(
    keep: device.sessions,
    returnsToApp: returnsToApp,
  );
  // The restore starts before the first frame. Its failure is the app's to
  // handle once it listens; ignore keeps one that comes sooner from being
  // reported as unhandled.
  final restoring = device.sessions == null
      ? null
      : (gateway.restore()..ignore());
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
      gateway: gateway,
      restoring: restoring,
      notifier: device.notifier,
      marks: DeviceMarks.new,
      local: const DeviceFiles(),
      browser: platformBrowser(),
      voice: deviceVoice(),
      ssoReturns: ssoReturns,
      opened: opened,
      links: device.links,
      appSignIn: device.appSignIn,
      page: device.page,
      lastServer: lastServer,
      returns: platformMcpReturns(),
      mcpStarts: platformMcpStarts(),
      xStarts: platformXStarts(),
    ),
  );
}

/// DalbangApp is the client: first run or sign in, then the shell. A web
/// build opened at /app-sign-in instead asks whether to sign in an app
/// (row 34), one opened at /confirm-email asks whether to confirm an email
/// address (row 38), and a native build follows dalbang:// links (row 36).
class DalbangApp extends StatefulWidget {
  const DalbangApp({
    super.key,
    required this.gateway,
    required this.notifier,
    required this.marks,
    required this.local,
    required this.browser,
    required this.voice,
    this.returns = const Stream.empty(),
    required this.ssoReturns,
    this.opened,
    this.links = const Stream.empty(),
    this.appSignIn,
    this.page,
    this.lastServer,
    this.restoring,
    this.mcpStarts,
    this.xStarts,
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

  /// The returns of MCP sign-ins and X links that reach this device, and where
  /// the client remembers the MCP sign-ins it started, which a sign-out forgets.
  final Stream<McpReturn> returns;
  final McpStarts? mcpStarts;

  /// Where the client remembers the X links it started, which a sign-out
  /// forgets too.
  final McpStarts? xStarts;

  /// How an organisation's sign-in comes back, and the return the client
  /// opened on, if any.
  final SsoReturns ssoReturns;
  final SsoResult? opened;

  /// The dalbang:// links the person opens.
  final Stream<Uri> links;

  /// The browser sign-in of a native build; null on the web.
  final NativeSignIn? appSignIn;

  /// The page a web build was opened at; null on a native one.
  final LaunchPage? page;

  /// The server a native build last signed in to; null on the web, whose
  /// page names its server.
  final LastServer? lastServer;

  /// The restore of the session the device kept, which a native build starts
  /// before its first frame; null when nothing restores, as on the web. The
  /// app shows no sign-in until it ends.
  final Future<(Uri, Api)?>? restoring;

  @override
  State<DalbangApp> createState() => _DalbangAppState();
}

class _DalbangAppState extends State<DalbangApp> {
  final _navigator = GlobalKey<NavigatorState>();
  late final StreamSubscription<Uri> _links;

  /// What the page's query asks of an app sign-in; null for any other page.
  late final AppSignInQuery? _appSignIn = switch (widget.page?.address) {
    final address? when address.path == '/app-sign-in' => AppSignInQuery.parse(
      address.queryParametersAll,
    ),
    _ => null,
  };

  /// The token of the confirmation link the page was opened at, empty for
  /// the page without one; null for any other page.
  late final String? _emailToken = switch (widget.page?.address) {
    final address? => emailLinkToken(address),
    null => null,
  };

  /// The server the app is signed in to, and its session.
  (Uri, Api)? _session;

  /// The link whose server's sign-in shows, so its bot opens once signed in.
  OpenLink? _pending;

  /// The restore of the kept session, until it ends; null when none runs.
  Future<void>? _restoring;

  @override
  void initState() {
    super.initState();
    _links = widget.links.listen(_onLink);
    if (widget.restoring case final restoring?) {
      _restoring = _restore(restoring);
    }
    switch (_appSignIn) {
      case AppSignInRefused(:final back):
        widget.page!.leave(back);
      case null:
        // A page opened from a push names the bot, whose chat is put in
        // front once the person signs in.
        if (widget.page?.address.queryParameters['bot'] case final bot?
            when bot.isNotEmpty) {
          widget.notifier?.openings.open(Opening(bot));
        }
      case AppSignInRequest() || AppSignInBroken():
    }
  }

  @override
  void dispose() {
    unawaited(_links.cancel());
    super.dispose();
  }

  @override
  Widget build(BuildContext context) => MaterialApp(
    navigatorKey: _navigator,
    title: 'dalbang',
    theme: ThemeData(colorSchemeSeed: Colors.indigo),
    home: switch (_appSignIn) {
      null when _emailToken != null => EmailConfirmationScreen(
        gateway: widget.gateway,
        server: parseServerAddress(widget.page!.address.origin)!,
        token: _emailToken,
        leave: widget.page!.leave,
      ),
      null when _restoring != null => const _Splash(),
      null => _signIn(_serverToAsk, opened: widget.opened),
      AppSignInRequest request => SignInScreen(
        gateway: widget.gateway,
        browser: widget.browser,
        ssoReturns: widget.ssoReturns,
        initialServer: widget.page!.address.origin,
        onSignedIn: (api, _) => _navigator.currentState!.pushReplacement(
          MaterialPageRoute<void>(
            builder: (_) => AppSignInScreen(
              api: api,
              request: request,
              leave: widget.page!.leave,
            ),
          ),
        ),
      ),
      AppSignInRefused() => const Scaffold(
        body: Center(child: Text('Returning to the app…')),
      ),
      AppSignInBroken(:final reason) => AppSignInBrokenScreen(reason: reason),
    },
  );

  /// _signIn is the sign-in screen of server; the first one shows the return
  /// the client opened on, and one after a sign-out or a link none.
  Widget _signIn(String server, {SsoResult? opened}) => SignInScreen(
    key: ValueKey(server),
    gateway: widget.gateway,
    browser: widget.browser,
    ssoReturns: widget.ssoReturns,
    opened: opened,
    initialServer: server,
    appSignIn: widget.appSignIn,
    onSignedIn: (api, server) => _enter(api, server),
  );

  /// _restore waits for the session the device kept and enters it. It asks to
  /// sign in when the device kept none, when the server refused the session
  /// and when the server cannot be reached; in the last case the kept
  /// session waits for the next launch.
  Future<void> _restore(Future<(Uri, Api)?> restoring) async {
    (Uri, Api)? kept;
    try {
      kept = await restoring;
    } on Exception {
      // Signing in is what is left to ask.
    }
    // The navigator exists once the first frame is out.
    await WidgetsBinding.instance.endOfFrame;
    if (!mounted) {
      return;
    }
    _restoring = null;
    if (kept case (final server, final api)) {
      _enter(api, server);
    } else {
      _showSignIn(_serverToAsk, opened: widget.opened);
    }
  }

  /// _enter is the app signed in to server: it remembers the server, opens
  /// the bot of the link that asked for this sign-in, and shows the shell.
  void _enter(Api api, Uri server) {
    _session = (server, api);
    unawaited(widget.lastServer?.remember(server));
    if (_pending case final link? when sameServer(link.server, server)) {
      if (link.botId case final bot?) {
        widget.notifier?.openings.open(Opening(bot));
      }
    }
    _pending = null;
    unawaited(
      _navigator.currentState!.pushReplacement(
        MaterialPageRoute<void>(builder: (_) => _shell(api, server)),
      ),
    );
  }

  Widget _shell(Api api, Uri server) => Shell(
    api: api,
    marks: widget.marks(server),
    notifier: widget.notifier,
    local: widget.local,
    browser: widget.browser,
    voice: widget.voice,
    ssoReturns: widget.ssoReturns,
    returns: widget.returns,
    starts: widget.mcpStarts,
    xStarts: widget.xStarts,
    signOut: () async {
      await api.signOut();
      await _forgetSession();
      _showSignIn(_serverToAsk);
    },
  );

  /// _forgetSession drops the session, and the MCP sign-ins and X links it
  /// started, whose returns finish nothing for whoever signs in next.
  Future<void> _forgetSession() async {
    _session = null;
    await widget.mcpStarts?.clear();
    await widget.xStarts?.clear();
  }

  /// The server whose sign-in shows without a link: the page's own on the
  /// web, the last one signed in to on a native build.
  String get _serverToAsk =>
      widget.page?.address.origin ?? widget.lastServer?.address ?? '';

  void _showSignIn(String server, {SsoResult? opened}) => unawaited(
    _navigator.currentState!.pushAndRemoveUntil(
      MaterialPageRoute<void>(builder: (_) => _signIn(server, opened: opened)),
      (_) => false,
    ),
  );

  /// _onLink follows a dalbang:// link. It never changes the server or
  /// signs in by itself: a link to the server the app uses opens the bot's
  /// chat, one to another server asks first, and without a session it
  /// shows that server's sign-in.
  void _onLink(Uri uri) {
    final link = parseOpenLink(uri);
    if (link == null || _appSignIn != null) {
      return;
    }
    if (_restoring case final restoring?) {
      // The restore decides whether the app has a session to leave.
      unawaited(restoring.then((_) => _onLink(uri)));
      return;
    }
    if (_navigator.currentState == null) {
      // The link that started the app comes before the first frame.
      WidgetsBinding.instance.addPostFrameCallback((_) => _onLink(uri));
      return;
    }
    switch (_session) {
      case null:
        _pending = link;
        _showSignIn(link.server.toString());
      case (final server, _) when sameServer(link.server, server):
        if (link.botId case final bot?) {
          widget.notifier?.openings.open(Opening(bot));
        }
      case (final server, final api):
        unawaited(_askToSwitch(link, server, api));
    }
  }

  /// _askToSwitch is row 36: a link to another server asks first. Switch
  /// signs out of this server and shows the other's sign-in.
  Future<void> _askToSwitch(OpenLink link, Uri server, Api api) async {
    final context = _navigator.currentContext!;
    final host = link.server.authority;
    final switching = await showDialog<bool>(
      context: context,
      builder: (context) => AlertDialog(
        title: Text('Open $host?'),
        content: Text('This app is connected to ${server.authority}.'),
        actions: [
          TextButton(
            onPressed: () => Navigator.of(context).pop(false),
            child: const Text('Cancel'),
          ),
          FilledButton(
            onPressed: () => Navigator.of(context).pop(true),
            child: const Text('Switch'),
          ),
        ],
      ),
    );
    if (switching != true || !identical(_session?.$2, api)) {
      return;
    }
    try {
      await api.signOut();
    } on Exception {
      // The session stays valid on the server until it lapses, and the
      // device keeps it until another sign-in replaces it; this app signs in
      // to the other server either way.
    }
    await _forgetSession();
    _pending = link;
    _showSignIn(link.server.toString());
  }
}

/// _Splash covers the launch while the kept session restores, so the sign-in
/// does not show before the shell does.
class _Splash extends StatelessWidget {
  const _Splash();

  @override
  Widget build(BuildContext context) => const Scaffold(
    body: Center(
      child: CircularProgressIndicator(semanticsLabel: 'Signing in'),
    ),
  );
}
