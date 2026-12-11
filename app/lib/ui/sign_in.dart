import 'dart:async';

import 'package:material_ui/material_ui.dart';

import '../api/api.dart';
import '../native/native_sign_in.dart';
import '../state/browser.dart';
import '../state/sso.dart';

enum _Mode { signIn, invite, setUp, organisation }

/// SignInScreen asks for the server's address, then signs in, accepts an
/// invite, or signs in at the person's organisation. A server that reports
/// it is not set up gets the first-run screen instead, which claims it with
/// the setup token. A native build signs in through the system browser, so
/// the password never passes through the app.
class SignInScreen extends StatefulWidget {
  const SignInScreen({
    super.key,
    required this.gateway,
    required this.onSignedIn,
    required this.browser,
    required this.ssoReturns,
    this.opened,
    this.initialServer = '',
    this.appSignIn,
  });

  final Gateway gateway;
  final void Function(Api api, Uri server) onSignedIn;

  /// Where an organisation's sign-in page opens.
  final Browser browser;
  final SsoReturns ssoReturns;

  /// The sign-in return the client opened on, if any (row 33).
  final SsoResult? opened;
  final String initialServer;

  /// The browser sign-in of a native build; null on the web.
  final NativeSignIn? appSignIn;

  @override
  State<SignInScreen> createState() => _SignInScreenState();
}

class _SignInScreenState extends State<SignInScreen> {
  late final _server = TextEditingController(text: widget.initialServer);
  final _secret = TextEditingController();
  final _name = TextEditingController();
  final _email = TextEditingController();
  final _password = TextEditingController();
  var _mode = _Mode.signIn;
  var _busy = false;
  String? _serverError;
  String? _error;

  /// The server whose answer to GET /v1/server the screen holds, and that
  /// answer.
  Uri? _probed;
  var _claimed = true;

  /// The organisation sign-in this screen started, which only its verifier
  /// can finish and only a return naming its challenge belongs to; it lives
  /// in this object alone.
  Pkce? _pending;
  late final StreamSubscription<SsoResult> _arrivals;

  @override
  void initState() {
    super.initState();
    _arrivals = widget.ssoReturns.arrivals.listen(_returned);
    if (widget.opened case final opened?) {
      _error = switch (opened) {
        SsoRefused(:final error) => ssoErrorText(error),
        SsoGranted() => switch (widget.ssoReturns.returnTo) {
          SsoReturnTo.web =>
            'Your sign-in goes on in the window you started it from. You '
                'can close this one.',
          SsoReturnTo.app =>
            'This sign-in was started before the app last opened. Start it '
                'again.',
        },
      };
    }
    if (widget.initialServer.isNotEmpty) {
      _probe();
    }
  }

  @override
  void dispose() {
    _cancelAttempt();
    unawaited(_arrivals.cancel());
    _cancelAttempt();
    for (final c in [_server, _secret, _name, _email, _password]) {
      c.dispose();
    }
    super.dispose();
  }

  /// _startSso opens the browser window inside the person's tap, then asks
  /// the server for the organisation's sign-in page, bound to a new
  /// challenge, and shows it there.
  Future<void> _startSso(Uri server) async {
    final window = widget.browser.open();
    final pkce = Pkce.generate();
    _pending = null;
    setState(() {
      _busy = true;
      _error = null;
    });
    try {
      final page = await widget.gateway.startSso(
        server,
        email: _email.text.trim(),
        challenge: pkce.challenge,
        returnTo: widget.ssoReturns.returnTo,
      );
      _pending = pkce;
      await window.show(page);
    } on Exception catch (e) {
      window.close();
      _pending = null;
      _fail(e);
    } finally {
      if (mounted) {
        setState(() => _busy = false);
      }
    }
  }

  /// _returned finishes the sign-in this screen started. A return naming
  /// another challenge, or none, is not this screen's: every page of the
  /// origin sees it, and exchanging another page's grant would use it up.
  Future<void> _returned(SsoResult result) async {
    final (pkce, server) = (_pending, _probed);
    if (pkce == null || server == null || result.challenge != pkce.challenge) {
      return;
    }
    _pending = null;
    switch (result) {
      case SsoRefused(:final error):
        setState(() => _error = ssoErrorText(error));
      case SsoGranted(:final code):
        setState(() => _busy = true);
        try {
          widget.onSignedIn(
            await widget.gateway.exchangeSso(
              server,
              code: code,
              verifier: pkce.verifier,
            ),
            server,
          );
        } on Exception catch (e) {
          _fail(e);
        } finally {
          if (mounted) {
            setState(() => _busy = false);
          }
        }
    }
  }

  void _fail(Exception e) {
    if (mounted) {
      setState(
        () => _error = e is ApiException || e is AppSignInFailed
            ? e.toString()
            : 'Cannot reach the server: $e',
      );
    }
  }

  bool get _firstRun => _probed != null && !_claimed;

  /// Whether signing in happens in the system browser.
  bool get _inBrowser => _mode == _Mode.signIn && widget.appSignIn != null;

  /// _probe asks the server whether it is set up.
  Future<void> _probe() async {
    final server = parseServerAddress(_server.text);
    setState(() {
      _serverError = server == null
          ? 'Enter an address that starts with http:// or https://'
          : null;
      _error = null;
    });
    if (server == null) {
      return;
    }
    setState(() => _busy = true);
    try {
      final claimed = await widget.gateway.setupClaimed(server);
      if (mounted) {
        setState(() {
          _probed = server;
          _claimed = claimed;
          _mode = claimed ? _Mode.signIn : _Mode.setUp;
        });
      }
    } on Exception catch (e) {
      if (mounted) {
        setState(() => _error = 'Cannot reach the server: $e');
      }
    } finally {
      if (mounted) {
        setState(() => _busy = false);
      }
    }
  }

  /// Counts the sign-ins started, so one the person cancelled while the
  /// browser had it, or one of a screen that went away, ends without a
  /// session: its code is not exchanged, and the session of an exchange
  /// already under way is discarded.
  var _attempt = 0;

  /// Completes when the browser sign-in under way is given up.
  Completer<void>? _cancel;

  /// _cancelAttempt ends the sign-in under way: a browser it waits for
  /// stops, and a code it brings back later is never exchanged.
  void _cancelAttempt() {
    _attempt++;
    if (_cancel case final cancel? when !cancel.isCompleted) {
      cancel.complete();
    }
  }

  Future<void> _submit() async {
    final server = _probed;
    if (server == null) {
      return _probe();
    }
    final attempt = ++_attempt;
    final appSignIn = widget.appSignIn;
    final Future<Api> Function() open;
    switch (_mode) {
      case _Mode.organisation:
        return _startSso(server);
      case _Mode.signIn when appSignIn != null:
        open = () => appSignIn
            .authorize(server, cancel: (_cancel = Completer()).future)
            .then(
              (code) => attempt == _attempt
                  ? widget.gateway.exchangeAppCode(server, code)
                  : throw const AppSignInFailed('access_denied'),
            );
      case _Mode.signIn:
        open = () => widget.gateway.signIn(
          server,
          email: _email.text,
          password: _password.text,
        );
      case _Mode.setUp:
        open = () => widget.gateway.setUp(
          server,
          token: _secret.text,
          email: _email.text,
          name: _name.text,
          password: _password.text,
        );
      case _Mode.invite:
        open = () => widget.gateway.acceptInvite(
          server,
          code: _secret.text,
          email: _email.text,
          name: _name.text,
          password: _password.text,
        );
    }
    setState(() {
      _busy = true;
      _error = null;
    });
    try {
      final api = await open();
      if (!mounted || attempt != _attempt) {
        await api.discard();
        return;
      }
      _password.clear();
      _secret.clear();
      widget.onSignedIn(api, server);
    } on Exception catch (e) {
      if (attempt == _attempt) {
        _fail(e);
      }
    } finally {
      if (mounted && attempt == _attempt) {
        setState(() => _busy = false);
      }
    }
  }

  /// _cancelBrowser gives up the sign-in the browser has: the person
  /// closed its tab, or changed their mind.
  void _cancelBrowser() => setState(() {
    _cancelAttempt();
    _busy = false;
  });

  void _changeServer() => setState(() {
    _probed = null;
    _error = null;
  });

  @override
  Widget build(BuildContext context) {
    final probed = _probed;
    return Scaffold(
      appBar: AppBar(title: Text(_firstRun ? 'Set up this server' : 'dalbang')),
      body: Center(
        child: ConstrainedBox(
          constraints: const BoxConstraints(maxWidth: 420),
          child: ListView(
            padding: const EdgeInsets.all(24),
            children: [
              if (probed == null)
                _field(
                  _server,
                  'Server address',
                  error: _serverError,
                  url: true,
                )
              else
                ListTile(
                  contentPadding: EdgeInsets.zero,
                  title: Text(probed.toString()),
                  subtitle: _firstRun
                      ? const Text(
                          'This server is new. Claim it with the setup token '
                          'from the operator log; you become its first admin.',
                        )
                      : null,
                  trailing: TextButton(
                    onPressed: _busy ? null : _changeServer,
                    child: const Text('Change server'),
                  ),
                ),
              if (probed != null && !_firstRun) ...[
                SegmentedButton<_Mode>(
                  segments: const [
                    ButtonSegment(value: _Mode.signIn, label: Text('Sign in')),
                    ButtonSegment(value: _Mode.invite, label: Text('Invite')),
                    ButtonSegment(
                      value: _Mode.organisation,
                      label: Text('Organisation'),
                    ),
                  ],
                  selected: {_mode},
                  onSelectionChanged: (modes) => setState(() {
                    _mode = modes.single;
                    _secret.clear();
                    _error = null;
                  }),
                ),
                const SizedBox(height: 16),
              ],
              if (probed != null && _inBrowser)
                Padding(
                  padding: const EdgeInsets.only(bottom: 12),
                  child: Text(
                    'Your browser opens ${probed.host} to sign you in. Sign in '
                    'there and allow this app; then come back here.',
                  ),
                )
              else if (probed != null) ...[
                if (_mode == _Mode.setUp) _field(_secret, 'Setup token'),
                if (_mode == _Mode.invite) _field(_secret, 'Invite code'),
                if (_mode != _Mode.signIn) _field(_name, 'Name'),
                _field(_email, 'Email'),
                if (_mode != _Mode.organisation)
                  _field(_password, 'Password', obscure: true),
              ],
              if (_error case final error?)
                Padding(
                  padding: const EdgeInsets.only(bottom: 12),
                  child: Text(
                    error,
                    style: TextStyle(
                      color: Theme.of(context).colorScheme.error,
                    ),
                  ),
                ),
              if (_busy && _inBrowser)
                TextButton(
                  onPressed: _cancelBrowser,
                  child: const Text('Cancel the browser sign-in'),
                ),
              FilledButton(
                onPressed: _busy ? null : _submit,
                child: Text(switch ((probed, _mode)) {
                  (null, _) => 'Continue',
                  (_, _Mode.signIn) when _inBrowser =>
                    'Sign in with your browser',
                  (_, _Mode.signIn) => 'Sign in',
                  (_, _Mode.setUp) => 'Set up this server',
                  (_, _Mode.invite) => 'Join',
                  (_, _Mode.organisation) => 'Continue with your organisation',
                }),
              ),
            ],
          ),
        ),
      ),
    );
  }

  Widget _field(
    TextEditingController controller,
    String label, {
    String? error,
    bool obscure = false,
    bool url = false,
  }) => Padding(
    padding: const EdgeInsets.only(bottom: 12),
    child: TextField(
      controller: controller,
      obscureText: obscure,
      keyboardType: url ? TextInputType.url : null,
      autocorrect: false,
      decoration: InputDecoration(labelText: label, errorText: error),
      onSubmitted: (_) => _busy ? null : _submit(),
    ),
  );
}

/// ssoErrorText is row 33's words for why an organisation's sign-in failed.
String ssoErrorText(SsoError error) => switch (error) {
  SsoError.unauthenticated =>
    "Your organisation's sign-in did not let you in. Ask your team's owner to "
        'invite you, or sign in with your password and link your account.',
  SsoError.expired => 'The sign-in took too long. Start it again.',
  SsoError.unavailable =>
    "Your organisation's sign-in could not be reached. Try again later.",
};
