import 'dart:async';

import 'package:material_ui/material_ui.dart';

import '../api/api.dart';
import 'act.dart';
import 'loaded.dart';

/// MemoryScreen lists a bot's memory entries in every state, and edits,
/// deletes, approves and rejects them.
class MemoryScreen extends StatefulWidget {
  const MemoryScreen({super.key, required this.memory, required this.bot});

  final MemoryApi memory;
  final Bot bot;

  @override
  State<MemoryScreen> createState() => _MemoryScreenState();
}

class _MemoryScreenState extends State<MemoryScreen> {
  final _entries = Loaded<List<MemoryEntry>>();

  @override
  void initState() {
    super.initState();
    unawaited(_load());
  }

  Future<void> _load() => _entries.read(
    () => widget.memory.memory(widget.bot.id),
    () => mounted ? setState(() {}) : null,
  );

  /// _run runs call, then reads the entries again: a refused decision
  /// means another device decided first, which the new list shows.
  Future<void> _run(Future<void> Function() call, String failure) async {
    await act(context, call, failure);
    await _load();
  }

  Future<void> _edit(MemoryEntry entry) async {
    final input = await showDialog<MemoryInput>(
      context: context,
      builder: (_) => _MemoryDialog(entry: entry),
    );
    if (input != null) {
      await _run(
        () => widget.memory.updateMemory(entry.id, input),
        'Could not save the entry',
      );
    }
  }

  Future<void> _delete(MemoryEntry entry) async {
    if (await confirmDelete(context, 'this memory entry')) {
      await _run(
        () => widget.memory.deleteMemory(entry.id),
        'Could not delete the entry',
      );
    }
  }

  @override
  Widget build(BuildContext context) => Scaffold(
    appBar: AppBar(title: Text("${widget.bot.name}'s memory")),
    body: LoadedView(
      loaded: _entries,
      retry: _load,
      builder: (entries) => ListView(
        padding: const EdgeInsets.all(12),
        children: [
          const Padding(
            padding: EdgeInsets.all(4),
            child: Text(
              "Only active entries go into the bot's turns. A bot keeps at "
              'most 200 pending and active entries.',
            ),
          ),
          if (entries.isEmpty)
            const Padding(
              padding: EdgeInsets.all(16),
              child: Text('The memory is empty.'),
            ),
          for (final entry in entries) _entryCard(entry),
        ],
      ),
    ),
  );

  Widget _entryCard(MemoryEntry entry) {
    final theme = Theme.of(context);
    return Card(
      child: Padding(
        padding: const EdgeInsets.all(12),
        child: Column(
          crossAxisAlignment: CrossAxisAlignment.start,
          children: [
            Text(
              '${memoryKindLabel(entry.kind)} · ${_stateLabel(entry.state)}',
              style: theme.textTheme.labelLarge,
            ),
            const SizedBox(height: 4),
            Text(entry.text),
            const SizedBox(height: 4),
            Text(switch (entry.source) {
              ChatSource() => 'From a chat message',
              ToolCallSource() => 'From a tool result',
            }, style: theme.textTheme.bodySmall),
            if (entry.untrusted)
              Text(
                'Written by a turn that read outside content: a turn that '
                'reads it asks before reaching the network. Editing it '
                'clears this mark.',
                style: TextStyle(color: theme.colorScheme.error),
              ),
            Wrap(
              spacing: 8,
              children: [
                if (entry.state == MemoryState.pending)
                  for (final (label, verdict) in [
                    ('Approve', MemoryVerdict.approve),
                    ('Reject', MemoryVerdict.reject),
                  ])
                    TextButton(
                      onPressed: () => _run(
                        () => widget.memory.decideMemory(entry.id, verdict),
                        'Could not decide the entry',
                      ),
                      child: Text(label),
                    ),
                TextButton(
                  onPressed: () => _edit(entry),
                  child: const Text('Edit'),
                ),
                TextButton(
                  onPressed: () => _delete(entry),
                  child: const Text('Delete'),
                ),
              ],
            ),
          ],
        ),
      ),
    );
  }

  static String _stateLabel(MemoryState state) => switch (state) {
    MemoryState.pending => 'Awaiting your approval',
    MemoryState.active => 'Active',
    MemoryState.rejected => 'Rejected',
  };
}

String memoryKindLabel(MemoryKind kind) => switch (kind) {
  MemoryKind.preference => 'Preference',
  MemoryKind.rule => 'Rule',
  MemoryKind.fact => 'Fact',
  MemoryKind.workLog => 'Work log',
};

/// _MemoryDialog edits an entry's kind and text, and answers them.
class _MemoryDialog extends StatefulWidget {
  const _MemoryDialog({required this.entry});

  final MemoryEntry entry;

  @override
  State<_MemoryDialog> createState() => _MemoryDialogState();
}

class _MemoryDialogState extends State<_MemoryDialog> {
  late var _kind = widget.entry.kind;
  late final _text = TextEditingController(text: widget.entry.text);

  @override
  void dispose() {
    _text.dispose();
    super.dispose();
  }

  @override
  Widget build(BuildContext context) => AlertDialog(
    title: const Text('Edit memory entry'),
    content: SizedBox(
      width: 440,
      child: Column(
        mainAxisSize: MainAxisSize.min,
        crossAxisAlignment: CrossAxisAlignment.stretch,
        children: [
          DropdownButtonFormField<MemoryKind>(
            initialValue: _kind,
            decoration: const InputDecoration(labelText: 'Kind'),
            items: [
              for (final k in MemoryKind.values)
                DropdownMenuItem(value: k, child: Text(memoryKindLabel(k))),
            ],
            onChanged: (k) => setState(() => _kind = k ?? _kind),
          ),
          TextField(
            controller: _text,
            minLines: 2,
            maxLines: 8,
            maxLength: maxMemoryText,
            decoration: const InputDecoration(labelText: 'Text'),
            onChanged: (_) => setState(() {}),
          ),
        ],
      ),
    ),
    actions: [
      TextButton(
        onPressed: () => Navigator.of(context).pop(),
        child: const Text('Cancel'),
      ),
      FilledButton(
        onPressed: _text.text.trim().isEmpty
            ? null
            : () => Navigator.of(context).pop(MemoryInput(_kind, _text.text)),
        child: const Text('Save'),
      ),
    ],
  );
}
