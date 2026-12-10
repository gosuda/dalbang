import 'package:material_ui/material_ui.dart';

import '../api/api.dart';
import '../state/bot_feed.dart';
import '../state/browser.dart';

/// McpQuestionPrompt stands in the chat for a question an MCP server asks
/// during a call of the bot's. Its words are the server's, not the bot's. A
/// form question takes its fields here; a URL question's page opens in the
/// browser, never inside the app, and the person says when they are done.
class McpQuestionPrompt extends StatefulWidget {
  const McpQuestionPrompt({
    super.key,
    required this.question,
    required this.answer,
    required this.browser,
  });

  final QuestionEntry question;
  final Future<void> Function(
    McpAnswerAction action, {
    Map<String, Object?>? content,
  })
  answer;
  final Browser browser;

  @override
  State<McpQuestionPrompt> createState() => _McpQuestionPromptState();
}

class _McpQuestionPromptState extends State<McpQuestionPrompt> {
  late final _text = {
    for (final f in widget.question.request.fields)
      if (f.type != McpFieldType.boolean && f.choices.isEmpty)
        f.name: TextEditingController(),
  };
  final _chosen = <String, Set<String>>{};
  final _checked = <String, bool>{};

  @override
  void dispose() {
    for (final c in _text.values) {
      c.dispose();
    }
    super.dispose();
  }

  /// The value field holds, or null when it holds none or one its type
  /// cannot take.
  Object? _value(McpField field) {
    final text = _text[field.name]?.text.trim() ?? '';
    final chosen = _chosen[field.name] ?? const <String>{};
    return switch (field.type) {
      McpFieldType.boolean => _checked[field.name] ?? false,
      McpFieldType.array when field.choices.isNotEmpty =>
        chosen.isEmpty ? null : chosen.toList(),
      McpFieldType.array =>
        text.isEmpty ? null : [for (final item in text.split(',')) item.trim()],
      McpFieldType.string when field.choices.isNotEmpty => chosen.firstOrNull,
      McpFieldType.string => text.isEmpty ? null : text,
      McpFieldType.number => num.tryParse(text),
      McpFieldType.integer => int.tryParse(text),
    };
  }

  /// The form's content, or null while a required field is empty or a
  /// number does not read as one.
  Map<String, Object?>? get _content {
    final content = <String, Object?>{};
    for (final field in widget.question.request.fields) {
      final value = _value(field);
      final text = _text[field.name]?.text.trim() ?? '';
      if (value == null && (field.required || text.isNotEmpty)) {
        return null;
      }
      if (value != null) {
        content[field.name] = value;
      }
    }
    return content;
  }

  Future<void> _send(
    McpAnswerAction action, {
    Map<String, Object?>? content,
  }) async {
    try {
      await widget.answer(action, content: content);
    } on Exception catch (e) {
      if (mounted) {
        ScaffoldMessenger.of(
          context,
        ).showSnackBar(SnackBar(content: Text('The answer was not sent: $e')));
      }
    }
  }

  @override
  Widget build(BuildContext context) {
    final request = widget.question.request;
    final theme = Theme.of(context);
    final closed = _closedText(widget.question);
    return Card(
      child: Padding(
        padding: const EdgeInsets.all(16),
        child: Column(
          crossAxisAlignment: CrossAxisAlignment.start,
          children: [
            Text(switch (request.mode) {
              McpQuestionMode.form =>
                '${request.server} asks: ${request.message}',
              McpQuestionMode.url =>
                '${request.server} asks you to open ${request.url!.host}: ${request.message}',
            }, style: theme.textTheme.titleMedium),
            Text(
              "The question is the MCP server ${request.server}'s, not your bot's.",
              style: theme.textTheme.bodySmall,
            ),
            const SizedBox(height: 8),
            if (closed != null)
              Text(closed, style: theme.textTheme.labelLarge)
            else ...[
              if (request.mode == McpQuestionMode.form)
                for (final field in request.fields) _fieldView(field),
              Wrap(spacing: 8, children: _buttons(request)),
            ],
          ],
        ),
      ),
    );
  }

  List<Widget> _buttons(McpElicitationRequested request) =>
      switch (request.mode) {
        McpQuestionMode.form => [
          FilledButton(
            onPressed: _content == null
                ? null
                : () => _send(McpAnswerAction.accept, content: _content),
            child: const Text('Submit'),
          ),
          OutlinedButton(
            onPressed: () => _send(McpAnswerAction.decline),
            child: const Text('Decline'),
          ),
        ],
        McpQuestionMode.url => [
          FilledButton(
            onPressed: () => widget.browser.open().show(request.url!),
            child: const Text('Open'),
          ),
          OutlinedButton(
            onPressed: () => _send(McpAnswerAction.accept),
            child: const Text('Done'),
          ),
          OutlinedButton(
            onPressed: () => _send(McpAnswerAction.decline),
            child: const Text('Decline'),
          ),
        ],
      };

  Widget _fieldView(McpField field) {
    final label =
        '${field.title ?? field.name}${field.required ? ' (required)' : ''}';
    void changed() => setState(() {});
    return switch (field) {
      McpField(type: McpFieldType.boolean) => CheckboxListTile(
        value: _checked[field.name] ?? false,
        contentPadding: EdgeInsets.zero,
        title: Text(label),
        subtitle: field.description == null ? null : Text(field.description!),
        onChanged: (v) => setState(() => _checked[field.name] = v ?? false),
      ),
      McpField(choices: [_, ...]) => Column(
        crossAxisAlignment: CrossAxisAlignment.start,
        children: [
          Text(label),
          Wrap(
            spacing: 8,
            children: [
              for (final choice in field.choices)
                FilterChip(
                  label: Text(choice),
                  selected: _chosen[field.name]?.contains(choice) ?? false,
                  onSelected: (on) => setState(() {
                    final chosen = _chosen.putIfAbsent(field.name, () => {});
                    if (field.type == McpFieldType.string) {
                      chosen.clear();
                    }
                    on ? chosen.add(choice) : chosen.remove(choice);
                  }),
                ),
            ],
          ),
        ],
      ),
      _ => TextField(
        controller: _text[field.name],
        keyboardType:
            field.type == McpFieldType.number ||
                field.type == McpFieldType.integer
            ? TextInputType.number
            : TextInputType.text,
        decoration: InputDecoration(
          labelText: label,
          helperText: field.type == McpFieldType.array
              ? [?field.description, 'Separate items with commas.'].join(' ')
              : field.description,
        ),
        onChanged: (_) => changed(),
      ),
    };
  }

  static String? _closedText(QuestionEntry q) =>
      switch ((q.closed?.outcome, q.closedHere)) {
        _ when q.endedByCall != null => 'Stopped',
        (null, false) => null,
        (null, true) => 'Sending…',
        (McpQuestionOutcome.accepted, true) => 'Answered',
        (McpQuestionOutcome.accepted, false) => 'Answered on another device',
        (McpQuestionOutcome.declined || McpQuestionOutcome.cancelled, _) =>
          'Declined',
        (McpQuestionOutcome.expired, _) => 'Expired',
        (McpQuestionOutcome.stopped, _) => 'Stopped',
      };
}
