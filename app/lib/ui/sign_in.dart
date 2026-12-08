import 'package:material_ui/material_ui.dart';

import '../api/api.dart';

enum _Mode { signIn, invite, setUp }

/// SignInScreen asks for the server's address, then signs in or accepts an
/// invite. A server that reports it is not set up gets the first-run
/// screen instead, which claims it with the setup token; a server that
/// does not report offers setting up beside signing in.
class SignInScreen extends StatefulWidget {
  const SignInScreen({
    super.key,
    required this.gateway,
    required this.onSignedIn,
    this.initialServer = '',
  });

  final Gateway gateway;
  final void Function(Api api, Uri server) onSignedIn;
  final String initialServer;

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

  /// The server whose answer to GET /v1/server the screen holds.
  Uri? _probed;
  bool? _claimed;

  @override
  void initState() {
    super.initState();
    if (widget.initialServer.isNotEmpty) {
      _probe();
    }
  }

  @override
  void dispose() {
    for (final c in [_server, _secret, _name, _email, _password]) {
      c.dispose();
    }
    super.dispose();
  }

  bool get _firstRun => _probed != null && _claimed == false;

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
          _mode = claimed == false ? _Mode.setUp : _Mode.signIn;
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

  Future<void> _submit() async {
    final server = _probed;
    if (server == null) {
      return _probe();
    }
    setState(() {
      _busy = true;
      _error = null;
    });
    try {
      final api = await switch (_mode) {
        _Mode.signIn => widget.gateway.signIn(
          server,
          email: _email.text,
          password: _password.text,
        ),
        _Mode.setUp => widget.gateway.setUp(
          server,
          token: _secret.text,
          email: _email.text,
          name: _name.text,
          password: _password.text,
        ),
        _Mode.invite => widget.gateway.acceptInvite(
          server,
          code: _secret.text,
          email: _email.text,
          name: _name.text,
          password: _password.text,
        ),
      };
      _password.clear();
      _secret.clear();
      widget.onSignedIn(api, server);
    } on Exception catch (e) {
      if (mounted) {
        setState(
          () => _error = e is ApiException
              ? e.toString()
              : 'Cannot reach the server: $e',
        );
      }
    } finally {
      if (mounted) {
        setState(() => _busy = false);
      }
    }
  }

  void _changeServer() => setState(() {
    _probed = null;
    _claimed = null;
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
                  segments: [
                    const ButtonSegment(
                      value: _Mode.signIn,
                      label: Text('Sign in'),
                    ),
                    const ButtonSegment(
                      value: _Mode.invite,
                      label: Text('Invite'),
                    ),
                    if (_claimed == null)
                      const ButtonSegment(
                        value: _Mode.setUp,
                        label: Text('Set up'),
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
              if (probed != null) ...[
                if (_mode == _Mode.setUp) _field(_secret, 'Setup token'),
                if (_mode == _Mode.invite) _field(_secret, 'Invite code'),
                if (_mode != _Mode.signIn) _field(_name, 'Name'),
                _field(_email, 'Email'),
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
              FilledButton(
                onPressed: _busy ? null : _submit,
                child: Text(switch ((probed, _mode)) {
                  (null, _) => 'Continue',
                  (_, _Mode.signIn) => 'Sign in',
                  (_, _Mode.setUp) => 'Set up this server',
                  (_, _Mode.invite) => 'Join',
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
