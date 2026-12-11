import 'package:material_ui/material_ui.dart';

import '../api/api.dart';

/// EmailSection shows the caller's address in Settings, and what the server
/// does about notification email for it (state table row 37): it mails a
/// confirmed address, and for an address nobody confirmed it offers to mail
/// the link that confirms it. The address can be changed, with the password,
/// which leaves the new one unconfirmed.
class EmailSection extends StatefulWidget {
  const EmailSection({super.key, required this.api});

  final Api api;

  @override
  State<EmailSection> createState() => _EmailSectionState();
}

class _EmailSectionState extends State<EmailSection> {
  late Future<(Account, ServerStatus)> _read = _load();
  var _busy = false;

  /// The address a confirmation was mailed to, until the section reads again.
  String? _sentTo;

  /// _load reads both at once. A failure of the first is the one to show; the
  /// status is read to its end, so a failure of its own is no unhandled one.
  Future<(Account, ServerStatus)> _load() async {
    final status = widget.api.serverStatus()..ignore();

    return (await widget.api.me(), await status);
  }

  void _reload() => setState(() {
    _sentTo = null;
    _read = _load();
  });

  Future<void> _send(String address) async {
    setState(() => _busy = true);
    try {
      await widget.api.sendEmailConfirmation();
      if (mounted) {
        setState(() => _sentTo = address);
      }
    } on ApiException catch (e) {
      if (mounted) {
        _tell(_sendRefusal(e));
        if (e.code == ErrorCode.conflict) {
          _reload();
        }
      }
    } on Exception catch (e) {
      _tell('Could not send the confirmation: $e');
    } finally {
      if (mounted) {
        setState(() => _busy = false);
      }
    }
  }

  static String _sendRefusal(ApiException e) => switch (e.code) {
    ErrorCode.rateLimited =>
      'A confirmation went out already. Open the link in it, or ask again '
          'in an hour.',
    ErrorCode.unavailable =>
      'The server could not send the email. Check the address, or try again '
          'later.',
    ErrorCode.conflict => 'This address is confirmed already.',
    _ => 'Could not send the confirmation: $e',
  };

  void _tell(String message) {
    if (mounted) {
      ScaffoldMessenger.of(context)
          .showSnackBar(SnackBar(content: Text(message)));
    }
  }

  Future<void> _change() async {
    final changed = await showDialog<Account>(
      context: context,
      builder: (_) => _ChangeEmailDialog(api: widget.api),
    );
    if (changed != null && mounted) {
      _reload();
    }
  }

  @override
  Widget build(BuildContext context) => FutureBuilder(
    future: _read,
    builder: (context, snapshot) => switch (snapshot) {
      AsyncSnapshot(data: (final account, final status)) => _view(
        account,
        status,
      ),
      AsyncSnapshot(:final Object error) => Row(
        children: [
          Expanded(child: Text('Cannot read your email address: $error')),
          TextButton(onPressed: _reload, child: const Text('Retry')),
        ],
      ),
      _ => const LinearProgressIndicator(),
    },
  );

  Widget _view(Account account, ServerStatus status) => Column(
    crossAxisAlignment: CrossAxisAlignment.start,
    children: [
      ListTile(
        contentPadding: EdgeInsets.zero,
        title: Text(account.email),
        subtitle: Text(switch (status.email) {
          EmailState.available =>
            'Confirmed. dalbang emails this address when a bot needs you and '
                'no device has seen it.',
          EmailState.unconfirmed =>
            'Not confirmed: dalbang sends no notification email to this '
                'address, so a notification ends at the push.',
          EmailState.unavailable => 'This server sends no notification email.',
        }),
      ),
      if (_sentTo case final address?)
        Text('Sent to $address. Open the link in it within an hour.'),
      Wrap(
        spacing: 8,
        children: [
          if (status.email == EmailState.unconfirmed)
            FilledButton.tonal(
              onPressed: _busy ? null : () => _send(account.email),
              child: const Text('Send confirmation'),
            ),
          TextButton(
            onPressed: _busy ? null : _change,
            child: const Text('Change address'),
          ),
        ],
      ),
    ],
  );
}

/// _ChangeEmailDialog asks for the new address and the caller's password, and
/// keeps its refusals in view so the person can fix what they typed.
class _ChangeEmailDialog extends StatefulWidget {
  const _ChangeEmailDialog({required this.api});

  final AccountApi api;

  @override
  State<_ChangeEmailDialog> createState() => _ChangeEmailDialogState();
}

class _ChangeEmailDialogState extends State<_ChangeEmailDialog> {
  final _email = TextEditingController();
  final _password = TextEditingController();
  var _busy = false;
  String? _error;

  @override
  void dispose() {
    _email.dispose();
    _password.dispose();
    super.dispose();
  }

  Future<void> _change() async {
    setState(() {
      _busy = true;
      _error = null;
    });
    try {
      final account = await widget.api.changeEmail(
        _email.text.trim(),
        _password.text,
      );
      if (mounted) {
        Navigator.of(context).pop(account);
      }
    } on ApiException catch (e) {
      if (mounted) {
        setState(() => _error = _refusal(e));
      }
    } on Exception catch (e) {
      if (mounted) {
        setState(() => _error = 'Could not change the address: $e');
      }
    } finally {
      if (mounted) {
        setState(() => _busy = false);
      }
    }
  }

  static String _refusal(ApiException e) => switch ((e.code, e.field)) {
    (ErrorCode.invalid, 'password') => 'That is not your password.',
    (ErrorCode.invalid, 'email') => 'That is not an email address.',
    (ErrorCode.conflict, _) => 'Another account has this address.',
    // The server words the two refusals that share this code: an address a
    // provider owns, and an account whose address follows its provider.
    (ErrorCode.ssoDomain, _) => e.message,
    (ErrorCode.rateLimited, _) =>
      'Too many wrong passwords. Try again in a while.',
    _ => 'Could not change the address: $e',
  };

  @override
  Widget build(BuildContext context) => AlertDialog(
    title: const Text('Change address'),
    content: Column(
      mainAxisSize: MainAxisSize.min,
      children: [
        const Text(
          'The new address is unconfirmed until you open the link dalbang '
          'mails to it. You sign in with it from now on.',
        ),
        TextField(
          controller: _email,
          decoration: const InputDecoration(labelText: 'New email'),
          keyboardType: TextInputType.emailAddress,
        ),
        TextField(
          controller: _password,
          decoration: const InputDecoration(labelText: 'Password'),
          obscureText: true,
        ),
        if (_error case final error?)
          Padding(
            padding: const EdgeInsets.only(top: 12),
            child: Text(
              error,
              style: TextStyle(color: Theme.of(context).colorScheme.error),
            ),
          ),
      ],
    ),
    actions: [
      TextButton(
        onPressed: _busy ? null : () => Navigator.of(context).pop(),
        child: const Text('Cancel'),
      ),
      FilledButton(
        onPressed: _busy ? null : _change,
        child: const Text('Change'),
      ),
    ],
  );
}
