import 'package:material_ui/material_ui.dart';

import '../api/api.dart';

/// EmailConfirmationScreen is the page a confirmation email links to (state
/// table row 38). Opening the link changes nothing, since mail scanners open
/// links: only Confirm sends the token, which needs no session.
class EmailConfirmationScreen extends StatefulWidget {
  const EmailConfirmationScreen({
    super.key,
    required this.gateway,
    required this.server,
    required this.token,
    required this.leave,
  });

  final Gateway gateway;

  /// The server that mailed the link, which is the one the page came from.
  final Uri server;

  /// The token of the link; empty for a page that has none.
  final String token;

  /// Sends the browser to an address, leaving the page.
  final void Function(Uri url) leave;

  @override
  State<EmailConfirmationScreen> createState() =>
      _EmailConfirmationScreenState();
}

class _EmailConfirmationScreenState extends State<EmailConfirmationScreen> {
  var _busy = false;

  /// The address that Confirm confirmed.
  String? _confirmed;
  String? _error;

  Future<void> _confirm() async {
    setState(() {
      _busy = true;
      _error = null;
    });
    try {
      final email = await widget.gateway.confirmEmail(
        widget.server,
        widget.token,
      );
      if (mounted) {
        setState(() => _confirmed = email);
      }
    } on ApiException catch (e) {
      if (mounted) {
        setState(() => _error = _refusal(e));
      }
    } on Exception catch (e) {
      if (mounted) {
        setState(() => _error = 'Could not confirm: $e');
      }
    } finally {
      if (mounted) {
        setState(() => _busy = false);
      }
    }
  }

  /// _refusal says what a refused link means to the person.
  static String _refusal(ApiException e) => switch (e.code) {
    ErrorCode.notFound => 'This link was used already, or is not one.',
    ErrorCode.expired => 'This link has lapsed. Ask for a new one in Settings.',
    ErrorCode.conflict =>
      'This link was for an address the account no longer has. Ask for a new '
          'one in Settings.',
    ErrorCode.invalid =>
      'This link is not complete. Open the link in the email again.',
    _ => 'Could not confirm: $e',
  };

  @override
  Widget build(BuildContext context) {
    final textTheme = Theme.of(context).textTheme;
    final open = TextButton(
      onPressed: () => widget.leave(widget.server),
      child: const Text('Open dalbang'),
    );
    return Scaffold(
      appBar: AppBar(title: const Text('dalbang')),
      body: Center(
        child: ConstrainedBox(
          constraints: const BoxConstraints(maxWidth: 420),
          child: ListView(
            padding: const EdgeInsets.all(24),
            shrinkWrap: true,
            children: [
              if (_confirmed case final email?) ...[
                Text('Confirmed $email.', style: textTheme.titleLarge),
                const SizedBox(height: 12),
                const Text(
                  'dalbang emails you when a bot needs you and nothing else '
                  'reached you.',
                ),
                const SizedBox(height: 24),
                Align(alignment: Alignment.centerRight, child: open),
              ] else if (widget.token.isEmpty) ...[
                Text('This link is not complete.', style: textTheme.titleLarge),
                const SizedBox(height: 12),
                const Text('Open the link in the email again.'),
                const SizedBox(height: 24),
                Align(alignment: Alignment.centerRight, child: open),
              ] else ...[
                Text(
                  'Confirm this email address for dalbang notifications?',
                  style: textTheme.titleLarge,
                ),
                const SizedBox(height: 12),
                Text(
                  'Confirm only if you asked dalbang at '
                  '${widget.server.host} to send notifications to this '
                  'address.',
                ),
                if (_error case final error?)
                  Padding(
                    padding: const EdgeInsets.only(top: 12),
                    child: Text(
                      error,
                      style: TextStyle(
                        color: Theme.of(context).colorScheme.error,
                      ),
                    ),
                  ),
                const SizedBox(height: 24),
                Row(
                  mainAxisAlignment: MainAxisAlignment.end,
                  children: [
                    TextButton(
                      onPressed: _busy
                          ? null
                          : () => widget.leave(widget.server),
                      child: const Text('Cancel'),
                    ),
                    const SizedBox(width: 8),
                    FilledButton(
                      onPressed: _busy ? null : _confirm,
                      child: const Text('Confirm'),
                    ),
                  ],
                ),
              ],
            ],
          ),
        ),
      ),
    );
  }
}
