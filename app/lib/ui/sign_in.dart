import 'package:material_ui/material_ui.dart';

import '../api/api.dart';

enum _Mode { signIn, setUp, invite }

/// SignInScreen asks for the server's address and signs in, claims a new
/// instance with its setup token, or accepts an invite.
class SignInScreen extends StatefulWidget {
  const SignInScreen({
    super.key,
    required this.gateway,
    required this.onSignedIn,
    this.initialServer = '',
  });

  final Gateway gateway;
  final void Function(Api api) onSignedIn;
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

  @override
  void dispose() {
    for (final c in [_server, _secret, _name, _email, _password]) {
      c.dispose();
    }
    super.dispose();
  }

  Future<void> _submit() async {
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
      widget.onSignedIn(api);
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

  @override
  Widget build(BuildContext context) => Scaffold(
    appBar: AppBar(title: const Text('dalbang')),
    body: Center(
      child: ConstrainedBox(
        constraints: const BoxConstraints(maxWidth: 420),
        child: ListView(
          padding: const EdgeInsets.all(24),
          children: [
            SegmentedButton<_Mode>(
              segments: const [
                ButtonSegment(value: _Mode.signIn, label: Text('Sign in')),
                ButtonSegment(value: _Mode.setUp, label: Text('Set up')),
                ButtonSegment(value: _Mode.invite, label: Text('Invite')),
              ],
              selected: {_mode},
              onSelectionChanged: (modes) => setState(() {
                _mode = modes.single;
                _secret.clear();
                _error = null;
              }),
            ),
            const SizedBox(height: 16),
            _field(_server, 'Server address', error: _serverError, url: true),
            if (_mode == _Mode.setUp) _field(_secret, 'Setup token'),
            if (_mode == _Mode.invite) _field(_secret, 'Invite code'),
            if (_mode != _Mode.signIn) _field(_name, 'Name'),
            _field(_email, 'Email'),
            _field(_password, 'Password', obscure: true),
            if (_error case final error?)
              Padding(
                padding: const EdgeInsets.only(bottom: 12),
                child: Text(
                  error,
                  style: TextStyle(color: Theme.of(context).colorScheme.error),
                ),
              ),
            FilledButton(
              onPressed: _busy ? null : _submit,
              child: Text(switch (_mode) {
                _Mode.signIn => 'Sign in',
                _Mode.setUp => 'Set up this server',
                _Mode.invite => 'Join',
              }),
            ),
          ],
        ),
      ),
    ),
  );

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
