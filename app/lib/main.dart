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
import 'state/notifier.dart';
import 'ui/app_sign_in.dart';
import 'ui/local_files.dart';
import 'ui/shell.dart';
import 'ui/sign_in.dart';

Future<void> main() async {
  WidgetsFlutterBinding.ensureInitialized();
  final device = await platformDevice();
  runApp(
    DalbangApp(
      gateway: const HttpGateway(),
      notifier: device.notifier,
      marks: DeviceMarks.new,
      local: const DeviceFiles(),
      browser: platformBrowser(),
      links: device.links,
      appSignIn: device.appSignIn,
      page: device.page,
      lastServer: device.page == null ? await LastServer.load() : null,
    ),
  );
}

/// DalbangApp is the client: first run or sign in, then the shell. A web
/// build opened at /app-sign-in instead asks whether to sign in an app
/// (row 29), and a native build follows dalbang:// links (row 31).
class DalbangApp extends StatefulWidget {
  const DalbangApp({
    super.key,
    required this.gateway,
    required this.notifier,
    required this.marks,
    required this.local,
    required this.browser,
    this.links = const Stream.empty(),
    this.appSignIn,
    this.page,
    this.lastServer,
  });

  final Gateway gateway;
  final Notifier? notifier;

  /// The read marks of a server's bots on this device.
  final DeviceMarks Function(Uri server) marks;
  final LocalFiles local;

  /// Where sign-ins and link pages open.
  final Browser browser;

  /// The dalbang:// links the person opens.
  final Stream<Uri> links;

  /// The browser sign-in of a native build; null on the web.
  final NativeSignIn? appSignIn;

  /// The page a web build was opened at; null on a native one.
  final LaunchPage? page;

  /// The server a native build last signed in to; null on the web, whose
  /// page names its server.
  final LastServer? lastServer;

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

  /// The server the app is signed in to, and its session.
  (Uri, Api)? _session;

  /// The link whose server's sign-in shows, so its bot opens once signed in.
  OpenLink? _pending;

  @override
  void initState() {
    super.initState();
    _links = widget.links.listen(_onLink);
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
      null => _signIn(_serverToAsk),
      AppSignInRequest request => SignInScreen(
        gateway: widget.gateway,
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

  Widget _signIn(String server) => SignInScreen(
    key: ValueKey(server),
    gateway: widget.gateway,
    initialServer: server,
    appSignIn: widget.appSignIn,
    onSignedIn: (api, server) {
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
    },
  );

  Widget _shell(Api api, Uri server) => Shell(
    api: api,
    marks: widget.marks(server),
    notifier: widget.notifier,
    local: widget.local,
    browser: widget.browser,
    signOut: () async {
      await api.signOut();
      _session = null;
      _showSignIn(_serverToAsk);
    },
  );

  /// The server whose sign-in shows without a link: the page's own on the
  /// web, the last one signed in to on a native build.
  String get _serverToAsk =>
      widget.page?.address.origin ?? widget.lastServer?.address ?? '';

  void _showSignIn(String server) => unawaited(
    _navigator.currentState!.pushAndRemoveUntil(
      MaterialPageRoute<void>(builder: (_) => _signIn(server)),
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

  /// _askToSwitch is row 31: a link to another server asks first. Switch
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
      // The session stays valid on the server until it lapses; this app
      // forgets it either way and signs in to the other server.
    }
    _session = null;
    _pending = link;
    _showSignIn(link.server.toString());
  }
}
