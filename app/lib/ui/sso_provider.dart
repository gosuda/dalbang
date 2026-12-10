import 'package:material_ui/material_ui.dart';

import '../api/api.dart';
import 'loaded.dart';

/// SsoProviderScreen is where the instance admin sets a team's OpenID
/// Connect provider. The server never answers the client secret, so the
/// form starts empty and an empty secret keeps the stored one; the secret
/// typed is cleared once saved.
class SsoProviderScreen extends StatefulWidget {
  const SsoProviderScreen({
    super.key,
    required this.teams,
    required this.teamId,
  });

  final TeamsApi teams;
  final String teamId;

  @override
  State<SsoProviderScreen> createState() => _SsoProviderScreenState();
}

class _SsoProviderScreenState extends State<SsoProviderScreen> {
  final _issuer = TextEditingController();
  final _clientId = TextEditingController();
  final _secret = TextEditingController();
  final _domain = TextEditingController();
  SsoProvider? _saved;
  var _removed = false;
  String? _field;
  String? _error;
  var _busy = false;

  @override
  void dispose() {
    for (final c in [_issuer, _clientId, _secret, _domain]) {
      c.dispose();
    }
    super.dispose();
  }

  Future<void> _run(Future<void> Function() call) async {
    setState(() {
      _busy = true;
      _field = null;
      _error = null;
    });
    try {
      await call();
    } on ApiException catch (e) {
      if (mounted) {
        setState(() {
          _field = e.code == ErrorCode.invalid ? e.field : null;
          _error = e.toString();
        });
      }
    } on Exception catch (e) {
      if (mounted) {
        setState(() => _error = e.toString());
      }
    } finally {
      if (mounted) {
        setState(() => _busy = false);
      }
    }
  }

  Future<void> _save() => _run(() async {
    final saved = await widget.teams.setSso(
      widget.teamId,
      SsoProviderInput(
        issuer: _issuer.text.trim(),
        clientId: _clientId.text.trim(),
        clientSecret: _secret.text,
        emailDomain: _domain.text.trim(),
      ),
    );
    _secret.clear();
    if (mounted) {
      setState(() {
        _saved = saved;
        _removed = false;
      });
    }
  });

  Future<void> _remove() => _run(() async {
    await widget.teams.removeSso(widget.teamId);
    if (mounted) {
      setState(() {
        _saved = null;
        _removed = true;
      });
    }
  });

  @override
  Widget build(BuildContext context) => Scaffold(
    appBar: AppBar(title: const Text('Sign-in provider')),
    body: ListView(
      padding: const EdgeInsets.all(16),
      children: [
        const Text(
          "The team's members sign in at this OpenID Connect provider. Its "
          'redirect URI is this server\'s address followed by '
          '/v1/sso/callback. Saving replaces the provider the team has.',
        ),
        _input(
          _issuer,
          'Issuer',
          'issuer',
          hint: 'https://accounts.example.com',
        ),
        _input(_clientId, 'Client ID', 'client_id'),
        _input(
          _secret,
          'Client secret',
          'client_secret',
          obscure: true,
          helper: 'Leave empty to keep the stored secret.',
        ),
        _input(_domain, 'Email domain', 'email_domain', hint: 'example.com'),
        if (_error case final error? when _field == null) ErrorText(error),
        if (_saved case final saved?)
          ListTile(
            leading: const Icon(Icons.check),
            title: Text('Saved: ${saved.issuer}'),
            subtitle: Text(
              'Client ${saved.clientId}, for addresses at ${saved.emailDomain}',
            ),
          ),
        if (_removed)
          const ListTile(
            leading: Icon(Icons.check),
            title: Text('The team has no sign-in provider now.'),
          ),
        const SizedBox(height: 16),
        FilledButton(
          onPressed: _busy ? null : _save,
          child: const Text('Save'),
        ),
        TextButton(
          onPressed: _busy ? null : _remove,
          child: const Text('Remove the provider'),
        ),
      ],
    ),
  );

  Widget _input(
    TextEditingController c,
    String label,
    String field, {
    String? hint,
    String? helper,
    bool obscure = false,
  }) => TextField(
    controller: c,
    obscureText: obscure,
    autocorrect: false,
    decoration: InputDecoration(
      labelText: label,
      hintText: hint,
      helperText: helper,
      errorText: _field == field ? _error : null,
    ),
  );
}
