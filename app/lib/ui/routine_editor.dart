import 'dart:async';

import 'package:flutter/services.dart';
import 'package:material_ui/material_ui.dart';

import '../api/api.dart';
import 'loaded.dart';
import 'routines.dart';

/// RoutineEditor makes a routine, or edits one, and answers true once the
/// server has saved it. A save that made webhook triggers shows each new
/// key once, in a dialog over the editor.
class RoutineEditor extends StatefulWidget {
  const RoutineEditor({
    super.key,
    required this.routines,
    required this.vault,
    required this.botId,
    this.routine,
  });

  final RoutinesApi routines;
  final VaultApi vault;
  final String botId;
  final Routine? routine;

  @override
  State<RoutineEditor> createState() => _RoutineEditorState();
}

class _RoutineEditorState extends State<RoutineEditor> {
  late final _name = TextEditingController(text: widget.routine?.name);
  late final _instructions = TextEditingController(
    text: widget.routine?.instructions,
  );

  /// Only the owner's own pause shows as on: a routine a limit paused
  /// resumes by itself, and saving it as paused would make it the owner's
  /// pause, which never ends by itself.
  late var _paused = widget.routine?.pausedBy == PauseCause.owner;
  late final _triggers = [
    for (final t in widget.routine?.triggers ?? const <Trigger>[])
      TriggerDraft.of(t),
  ];
  final _logins = Loaded<List<VaultItem>>();
  var _busy = false;
  String? _error;

  @override
  void initState() {
    super.initState();
    unawaited(
      _logins.read(
        () async => [
          for (final item in await widget.vault.vaultItems())
            if (item.kind == VaultKind.login) item,
        ],
        () => mounted ? setState(() {}) : null,
      ),
    );
  }

  @override
  void dispose() {
    _name.dispose();
    _instructions.dispose();
    for (final t in _triggers) {
      t.dispose();
    }
    super.dispose();
  }

  Future<void> _save() async {
    final input = RoutineInput(
      name: _name.text,
      instructions: _instructions.text,
      paused: _paused,
      triggers: [for (final t in _triggers) t.input()],
    );
    setState(() {
      _busy = true;
      _error = null;
    });
    try {
      final routine = widget.routine;
      final saved = routine == null
          ? await widget.routines.createRoutine(widget.botId, input)
          : await widget.routines.updateRoutine(routine.id, input);
      for (final key in saved.keys) {
        if (!mounted) {
          return;
        }
        final endpoint = saved.routine.triggers
            .where((t) => t.id == key.triggerId)
            .firstOrNull
            ?.endpoint;
        await showDialog<void>(
          context: context,
          barrierDismissible: false,
          builder: (_) => WebhookKeyDialog(webhookKey: key, endpoint: endpoint),
        );
      }
      if (mounted) {
        Navigator.of(context).pop(true);
      }
    } on Exception catch (e) {
      if (mounted) {
        setState(() {
          _busy = false;
          _error = e.toString();
        });
      }
    }
  }

  void _add(TriggerKind kind) =>
      setState(() => _triggers.add(TriggerDraft(kind)));

  @override
  Widget build(BuildContext context) {
    final routine = widget.routine;
    return Scaffold(
      appBar: AppBar(
        title: Text(routine == null ? 'New routine' : 'Edit ${routine.name}'),
        actions: [
          TextButton(
            onPressed: _busy || _triggers.isEmpty ? null : _save,
            child: const Text('Save'),
          ),
        ],
      ),
      body: ListView(
        padding: const EdgeInsets.all(16),
        children: [
          const Text(routineLimitsText),
          TextField(
            controller: _name,
            decoration: const InputDecoration(labelText: 'Name'),
          ),
          TextField(
            controller: _instructions,
            minLines: 3,
            maxLines: 12,
            decoration: const InputDecoration(
              labelText: 'Instructions',
              helperText: 'Each run starts a task with these as its message.',
            ),
          ),
          SwitchListTile(
            title: const Text('Paused'),
            subtitle: switch (routine?.pausedBy) {
              PauseCause.runLimit || PauseCause.budget => Text(
                '${pauseText(routine?.pausedBy)}. It resumes by itself; '
                'saving it resumes it now.',
              ),
              _ => null,
            },
            value: _paused,
            onChanged: (v) => setState(() => _paused = v),
          ),
          const SizedBox(height: 8),
          Text(
            'Triggers (${_triggers.length} of $maxTriggers)',
            style: Theme.of(context).textTheme.titleMedium,
          ),
          for (final (i, draft) in _triggers.indexed)
            _TriggerCard(
              key: ObjectKey(draft),
              draft: draft,
              logins: _logins,
              changed: () => setState(() {}),
              remove: () => setState(() => _triggers.removeAt(i).dispose()),
            ),
          Wrap(
            spacing: 8,
            children: [
              for (final kind in TriggerKind.values)
                OutlinedButton.icon(
                  onPressed: _triggers.length >= maxTriggers
                      ? null
                      : () => _add(kind),
                  icon: const Icon(Icons.add),
                  label: Text('Add ${kind.label.toLowerCase()}'),
                ),
            ],
          ),
          if (_error case final error?) ErrorText(error),
        ],
      ),
    );
  }
}

enum TriggerKind {
  schedule('Schedule'),
  webhook('Webhook'),
  pageWatch('Page watch'),
  email('Email');

  const TriggerKind(this.label);

  final String label;
}

/// TriggerDraft is one trigger as the editor holds it: its kind, the id of
/// a trigger the routine has, and the text of every field. An update sends
/// the id back, so a webhook keeps its key and a watch what it last saw.
final class TriggerDraft {
  TriggerDraft(this.kind, {this.id, this.endpoint});

  factory TriggerDraft.of(Trigger trigger) {
    final draft = TriggerDraft(
      switch (trigger.spec) {
        ScheduleSpec() => TriggerKind.schedule,
        WebhookSpec() => TriggerKind.webhook,
        PageWatchSpec() => TriggerKind.pageWatch,
        EmailSpec() => TriggerKind.email,
      },
      id: trigger.id,
      endpoint: trigger.endpoint,
    );
    switch (trigger.spec) {
      case ScheduleSpec(:final syntax, :final rule, :final timeZone):
        draft
          ..syntax = syntax
          ..rule.text = rule
          ..timeZone.text = timeZone;
      case WebhookSpec():
        break;
      case PageWatchSpec(
        :final url,
        :final everyMinutes,
        :final change,
        :final text,
      ):
        draft
          ..url.text = url
          ..everyMinutes.text = '$everyMinutes'
          ..change = change
          ..phrase.text = text;
      case EmailSpec(
        :final mailboxItem,
        :final host,
        :final port,
        :final folder,
        :final from,
        :final subjectContains,
      ):
        draft
          ..mailboxItem = mailboxItem
          ..host.text = host
          ..port.text = '$port'
          ..folder.text = folder
          ..from.text = from
          ..subjectContains.text = subjectContains;
    }
    return draft;
  }

  final TriggerKind kind;
  final String? id;
  final String? endpoint;

  var syntax = ScheduleSyntax.cron;
  final rule = TextEditingController();
  final timeZone = TextEditingController(text: 'UTC');
  final url = TextEditingController();
  final everyMinutes = TextEditingController(text: '$minWatchMinutes');
  var change = WatchChange.text;
  final phrase = TextEditingController();
  String? mailboxItem;
  final host = TextEditingController();
  final port = TextEditingController(text: '993');
  final folder = TextEditingController(text: 'INBOX');
  final from = TextEditingController();
  final subjectContains = TextEditingController();

  /// input is the trigger to send. A number field that holds no number
  /// sends 0, which the server refuses with the field to fix.
  TriggerInput input() => TriggerInput(id: id, switch (kind) {
    TriggerKind.schedule => ScheduleSpec(
      syntax: syntax,
      rule: rule.text.trim(),
      timeZone: timeZone.text.trim(),
    ),
    TriggerKind.webhook => const WebhookSpec(),
    TriggerKind.pageWatch => PageWatchSpec(
      url: url.text.trim(),
      everyMinutes: int.tryParse(everyMinutes.text) ?? 0,
      change: change,
      text: phrase.text,
    ),
    TriggerKind.email => EmailSpec(
      mailboxItem: mailboxItem ?? '',
      host: host.text.trim(),
      port: int.tryParse(port.text) ?? 0,
      folder: folder.text.trim(),
      from: from.text.trim(),
      subjectContains: subjectContains.text,
    ),
  });

  void dispose() {
    for (final c in [
      rule,
      timeZone,
      url,
      everyMinutes,
      phrase,
      host,
      port,
      folder,
      from,
      subjectContains,
    ]) {
      c.dispose();
    }
  }
}

class _TriggerCard extends StatelessWidget {
  const _TriggerCard({
    super.key,
    required this.draft,
    required this.logins,
    required this.changed,
    required this.remove,
  });

  final TriggerDraft draft;
  final Loaded<List<VaultItem>> logins;
  final VoidCallback changed;
  final VoidCallback remove;

  @override
  Widget build(BuildContext context) => Card(
    child: Padding(
      padding: const EdgeInsets.all(12),
      child: Column(
        crossAxisAlignment: CrossAxisAlignment.stretch,
        children: [
          Row(
            children: [
              Expanded(
                child: Text(
                  draft.kind.label,
                  style: Theme.of(context).textTheme.titleSmall,
                ),
              ),
              IconButton(
                tooltip: 'Remove this ${draft.kind.label.toLowerCase()}',
                icon: const Icon(Icons.delete_outline),
                onPressed: remove,
              ),
            ],
          ),
          ..._fields(),
        ],
      ),
    ),
  );

  static final _digits = [FilteringTextInputFormatter.digitsOnly];

  List<Widget> _fields() => switch (draft.kind) {
    TriggerKind.schedule => [
      DropdownButtonFormField<ScheduleSyntax>(
        initialValue: draft.syntax,
        decoration: const InputDecoration(labelText: 'Rule syntax'),
        items: const [
          DropdownMenuItem(value: ScheduleSyntax.cron, child: Text('Cron')),
          DropdownMenuItem(
            value: ScheduleSyntax.rrule,
            child: Text('RRULE (RFC 5545)'),
          ),
        ],
        onChanged: (s) {
          draft.syntax = s ?? draft.syntax;
          changed();
        },
      ),
      TextField(
        controller: draft.rule,
        autocorrect: false,
        decoration: InputDecoration(
          labelText: 'Rule',
          helperText: draft.syntax == ScheduleSyntax.cron
              ? 'Five crontab fields, such as 0 9 * * 1-5'
              : 'Such as FREQ=WEEKLY;BYDAY=MO;BYHOUR=9;BYMINUTE=0',
        ),
      ),
      TextField(
        controller: draft.timeZone,
        autocorrect: false,
        decoration: const InputDecoration(
          labelText: 'Time zone',
          helperText: 'An IANA name, such as Asia/Seoul or UTC',
        ),
      ),
    ],
    TriggerKind.webhook => [
      Text(switch (draft.endpoint) {
        final endpoint? =>
          'Fired by POST $endpoint with its key. A lost key is replaced by '
              'removing this trigger and adding a new one.',
        null => 'Its key is shown once, when you save.',
      }),
    ],
    TriggerKind.pageWatch => [
      TextField(
        controller: draft.url,
        autocorrect: false,
        keyboardType: TextInputType.url,
        decoration: const InputDecoration(labelText: 'Page address (https)'),
      ),
      TextField(
        controller: draft.everyMinutes,
        inputFormatters: _digits,
        keyboardType: TextInputType.number,
        decoration: const InputDecoration(
          labelText: 'Check every, in minutes',
          helperText: '$minWatchMinutes or more',
        ),
      ),
      DropdownButtonFormField<WatchChange>(
        initialValue: draft.change,
        decoration: const InputDecoration(labelText: 'Run when'),
        items: const [
          DropdownMenuItem(
            value: WatchChange.text,
            child: Text('Its text changes'),
          ),
          DropdownMenuItem(
            value: WatchChange.appears,
            child: Text('A phrase appears'),
          ),
          DropdownMenuItem(
            value: WatchChange.disappears,
            child: Text('A phrase disappears'),
          ),
        ],
        onChanged: (c) {
          draft.change = c ?? draft.change;
          changed();
        },
      ),
      if (draft.change != WatchChange.text)
        TextField(
          controller: draft.phrase,
          decoration: const InputDecoration(labelText: 'Phrase'),
        ),
    ],
    TriggerKind.email => [
      switch ((logins.data, logins.error)) {
        (_, final String error) => Text('Cannot load the vault: $error'),
        (null, _) => const LinearProgressIndicator(),
        (final List<VaultItem> items, _) when items.isEmpty => const Text(
          'Save the mailbox as a login in the vault first, with '
          'https://<IMAP host> among its origins.',
        ),
        (final List<VaultItem> items, _) => DropdownButtonFormField<String>(
          initialValue: items.any((i) => i.id == draft.mailboxItem)
              ? draft.mailboxItem
              : null,
          isExpanded: true,
          decoration: const InputDecoration(
            labelText: 'Mailbox login',
            helperText:
                'The server signs in with it, only at the hosts it lists.',
          ),
          items: [
            for (final item in items)
              DropdownMenuItem(value: item.id, child: Text(item.name)),
          ],
          onChanged: (id) {
            draft.mailboxItem = id;
            changed();
          },
        ),
      },
      TextField(
        controller: draft.host,
        autocorrect: false,
        decoration: const InputDecoration(labelText: 'IMAP host'),
      ),
      TextField(
        controller: draft.port,
        inputFormatters: _digits,
        keyboardType: TextInputType.number,
        decoration: const InputDecoration(labelText: 'TLS port'),
      ),
      TextField(
        controller: draft.folder,
        decoration: const InputDecoration(labelText: 'Folder'),
      ),
      TextField(
        controller: draft.from,
        autocorrect: false,
        decoration: const InputDecoration(
          labelText: 'From (optional)',
          helperText: 'An address or @domain',
        ),
      ),
      TextField(
        controller: draft.subjectContains,
        decoration: const InputDecoration(
          labelText: 'Subject contains (optional)',
        ),
      ),
    ],
  };
}

/// WebhookKeyDialog shows a new webhook key, the only time it is shown.
/// The key lives in this dialog alone: once it closes, the client holds it
/// nowhere.
class WebhookKeyDialog extends StatelessWidget {
  const WebhookKeyDialog({
    super.key,
    required this.webhookKey,
    required this.endpoint,
  });

  final WebhookKey webhookKey;
  final String? endpoint;

  @override
  Widget build(BuildContext context) => AlertDialog(
    title: const Text('Webhook key'),
    content: Column(
      mainAxisSize: MainAxisSize.min,
      crossAxisAlignment: CrossAxisAlignment.start,
      children: [
        Text(
          'Copy this key now. It is shown only once; requests to $endpoint '
          'carry it as Authorization: Bearer <key>.',
        ),
        const SizedBox(height: 12),
        SelectableText(webhookKey.value),
      ],
    ),
    actions: [
      TextButton(
        onPressed: () async {
          await Clipboard.setData(ClipboardData(text: webhookKey.value));
          if (context.mounted) {
            ScaffoldMessenger.of(context)
                .showSnackBar(const SnackBar(content: Text('Key copied')));
          }
        },
        child: const Text('Copy'),
      ),
      FilledButton(
        onPressed: () => Navigator.of(context).pop(),
        child: const Text('Done'),
      ),
    ],
  );
}
