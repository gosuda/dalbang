import 'package:material_ui/material_ui.dart';

import '../api/api.dart';
import '../state/bot_feed.dart';
import 'secret_fields.dart';

/// SecureFormPrompt stands in the chat for a bot's request for a value the
/// vault lacks. The values go into a form outside the chat, never into it.
class SecureFormPrompt extends StatelessWidget {
  const SecureFormPrompt({
    super.key,
    required this.botName,
    required this.form,
    required this.answer,
    required this.decline,
  });

  final String botName;
  final FormEntry form;
  final Future<void> Function(FormAnswer answer) answer;
  final Future<void> Function() decline;

  @override
  Widget build(BuildContext context) {
    final request = form.request;
    final theme = Theme.of(context);
    return Card(
      child: Padding(
        padding: const EdgeInsets.all(16),
        child: Column(
          crossAxisAlignment: CrossAxisAlignment.start,
          children: [
            Text(
              '$botName asks for ${request.name}',
              style: theme.textTheme.titleMedium,
            ),
            const SizedBox(height: 8),
            Text(request.reason),
            if (request.origins.isNotEmpty)
              Text('Filled only at: ${request.origins.join(', ')}'),
            if (request.envName case final env?)
              Text('Given to commands as $env'),
            if (request.expiresAt case final expiresAt? when form.open)
              Text(
                'Answer by ${TimeOfDay.fromDateTime(expiresAt.toLocal()).format(context)}, '
                'or the request lapses.',
              ),
            const SizedBox(height: 8),
            if (_closedText(form) case final text?)
              Text(text, style: theme.textTheme.labelLarge)
            else
              Wrap(
                spacing: 8,
                children: [
                  FilledButton(
                    onPressed: () => _open(context),
                    child: const Text('Open form'),
                  ),
                  OutlinedButton(
                    onPressed: () => _run(context, decline),
                    child: const Text('Decline'),
                  ),
                ],
              ),
          ],
        ),
      ),
    );
  }

  static String? _closedText(FormEntry form) =>
      switch ((form.closed?.outcome, form.closedHere)) {
        (null, false) => null,
        (null, true) => 'Sending…',
        (FormOutcome.submitted, true) => 'Sent to the vault',
        (FormOutcome.submitted, false) => 'Answered on another device',
        (FormOutcome.declined, _) => 'Declined',
        (FormOutcome.expired, _) => 'Expired',
        (FormOutcome.stopped, _) => 'Stopped',
      };

  Future<void> _open(BuildContext context) async {
    final sent = await showDialog<FormAnswer>(
      context: context,
      builder: (_) => SecureFormDialog(request: form.request),
    );
    if (sent != null && context.mounted) {
      await _run(context, () => answer(sent));
    }
  }

  static Future<void> _run(
    BuildContext context,
    Future<void> Function() call,
  ) async {
    try {
      await call();
    } on Exception catch (e) {
      if (context.mounted) {
        ScaffoldMessenger.of(context)
            .showSnackBar(SnackBar(content: Text('The form was not sent: $e')));
      }
    }
  }
}

/// SecureFormDialog takes the values of a Secure Form. Every value field is
/// obscured, and the dialog answers the values only as Secrets.
class SecureFormDialog extends StatefulWidget {
  const SecureFormDialog({super.key, required this.request});

  final SecureFormRequested request;

  @override
  State<SecureFormDialog> createState() => _SecureFormDialogState();
}

class _SecureFormDialogState extends State<SecureFormDialog> {
  late final _values = SecretFields(widget.request.kind);
  final _username = TextEditingController();
  var _save = true;

  @override
  void dispose() {
    _values.dispose();
    _username.dispose();
    super.dispose();
  }

  void _send() {
    final answer = FormAnswer(
      username: _username.text,
      values: _values.take(),
      save: _save,
    );
    Navigator.of(context).pop(answer);
  }

  @override
  Widget build(BuildContext context) {
    final request = widget.request;
    return AlertDialog(
      title: Text(request.name),
      content: SizedBox(
        width: 420,
        child: SingleChildScrollView(
          child: Column(
            mainAxisSize: MainAxisSize.min,
            crossAxisAlignment: CrossAxisAlignment.stretch,
            children: [
              const Text(
                'The values go straight into your vault. The bot never sees '
                'them, and the chat never shows them.',
              ),
              if (request.kind == VaultKind.login)
                TextField(
                  controller: _username,
                  autocorrect: false,
                  decoration: const InputDecoration(labelText: 'Username'),
                ),
              ..._values.fields(onChanged: () => setState(() {})),
              CheckboxListTile(
                value: _save,
                contentPadding: EdgeInsets.zero,
                title: const Text('Save in the vault for later tasks'),
                onChanged: (v) => setState(() => _save = v ?? _save),
              ),
            ],
          ),
        ),
      ),
      actions: [
        TextButton(
          onPressed: () => Navigator.of(context).pop(),
          child: const Text('Cancel'),
        ),
        FilledButton(
          onPressed: _values.complete ? _send : null,
          child: const Text('Send'),
        ),
      ],
    );
  }
}
