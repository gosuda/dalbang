import 'dart:async';

import 'package:flutter_markdown_plus/flutter_markdown_plus.dart';
import 'package:material_ui/material_ui.dart';

import '../api/api.dart';
import 'approval_card.dart';

/// ChatScreen shows a bot's event stream as a chat, renders the bot's
/// answers as Markdown as they arrive, and takes new messages.
class ChatScreen extends StatefulWidget {
  const ChatScreen({
    super.key,
    required this.chat,
    required this.bot,
    required this.openLiveView,
  });

  final ChatApi chat;
  final Bot bot;
  final VoidCallback openLiveView;

  @override
  State<ChatScreen> createState() => _ChatScreenState();
}

sealed class _Entry {}

final class _Message extends _Entry {
  _Message(this.posted);

  final MessagePosted posted;
}

final class _Approval extends _Entry {
  _Approval(this.request);

  final ApprovalRequested request;
  ApprovalDecided? decided;
}

class _ChatScreenState extends State<ChatScreen> {
  final _entries = <_Entry>[];
  final _approvals = <String, _Approval>{};
  final _draft = TextEditingController();
  late final StreamSubscription<BotEvent> _events;
  TaskStateChanged? _task;
  String? _ended;
  var _sending = false;

  @override
  void initState() {
    super.initState();
    _events = widget.chat
        .watchBot(widget.bot.id)
        .listen(
          (e) => setState(() => _apply(e.payload)),
          onError: (Object e) => setState(() => _ended = _endText(e)),
        );
  }

  @override
  void dispose() {
    unawaited(_events.cancel());
    _draft.dispose();
    super.dispose();
  }

  void _apply(EventPayload payload) {
    switch (payload) {
      case MessagePosted():
        _entries.add(_Message(payload));
      case TaskStateChanged():
        _task = payload;
      case ApprovalRequested():
        final approval = _Approval(payload);
        _approvals[payload.approvalId] = approval;
        _entries.add(approval);
      case ApprovalDecided():
        // Only a card's first decision counts.
        final approval = _approvals[payload.approvalId];
        if (approval != null && approval.decided == null) {
          approval.decided = payload;
        }
    }
  }

  static String _endText(Object e) => switch (e) {
    ApiException(code: ErrorCode.notFound) => 'This bot is gone.',
    ApiException(code: ErrorCode.unauthenticated) =>
      'Your session has ended. Sign in again.',
    _ => 'The chat stopped: $e',
  };

  Future<void> _send() async {
    final text = _draft.text;
    if (text.trim().isEmpty || _sending) {
      return;
    }
    setState(() => _sending = true);
    try {
      await widget.chat.postMessage(widget.bot.id, text);
      if (mounted) {
        _draft.clear();
      }
    } on Exception catch (e) {
      _snack('Not sent: $e');
    } finally {
      if (mounted) {
        setState(() => _sending = false);
      }
    }
  }

  Future<void> _stop(String taskId) async {
    try {
      await widget.chat.stopTask(taskId);
    } on Exception catch (e) {
      _snack('Could not stop the task: $e');
    }
  }

  void _snack(String text) {
    if (mounted) {
      ScaffoldMessenger.of(context).showSnackBar(SnackBar(content: Text(text)));
    }
  }

  @override
  Widget build(BuildContext context) {
    final task = _task;
    return Scaffold(
      appBar: AppBar(
        title: Text(widget.bot.name),
        actions: [
          IconButton(
            tooltip: 'Live view',
            icon: const Icon(Icons.desktop_windows_outlined),
            onPressed: widget.openLiveView,
          ),
        ],
      ),
      body: Column(
        children: [
          if (_ended case final ended?)
            ColoredBox(
              color: Theme.of(context).colorScheme.errorContainer,
              child: ListTile(title: Text(ended)),
            ),
          if (task != null)
            ListTile(
              dense: true,
              title: Text(_stateText(task)),
              trailing: task.to.ended
                  ? null
                  : TextButton(
                      onPressed: () => _stop(task.taskId),
                      child: const Text('Stop'),
                    ),
            ),
          Expanded(
            child: ListView(
              padding: const EdgeInsets.all(12),
              children: [for (final entry in _entries) _entryView(entry)],
            ),
          ),
          Padding(
            padding: const EdgeInsets.all(12),
            child: Row(
              children: [
                Expanded(
                  child: TextField(
                    controller: _draft,
                    minLines: 1,
                    maxLines: 6,
                    decoration: const InputDecoration(labelText: 'Message'),
                  ),
                ),
                IconButton(
                  tooltip: 'Send',
                  icon: const Icon(Icons.send),
                  onPressed: _sending ? null : _send,
                ),
              ],
            ),
          ),
        ],
      ),
    );
  }

  Widget _entryView(_Entry entry) => switch (entry) {
    _Message(posted: MessagePosted(from: Speaker.user, :final text)) => Align(
      alignment: Alignment.centerRight,
      child: Card(
        color: Theme.of(context).colorScheme.primaryContainer,
        child: Padding(padding: const EdgeInsets.all(12), child: Text(text)),
      ),
    ),
    _Message(posted: MessagePosted(from: Speaker.assistant, :final text)) =>
      Padding(
        padding: const EdgeInsets.symmetric(vertical: 8),
        // The bot's text can carry what it read on the web, so Markdown never
        // fetches an image, which would tell a stranger's server that the
        // message was read, and a link opens nothing by itself.
        child: MarkdownBody(
          data: text,
          imageBuilder: (uri, title, alt) => Text('[image: ${alt ?? uri}]'),
        ),
      ),
    final _Approval approval => ApprovalCard(
      key: ValueKey(approval.request.approvalId),
      request: approval.request,
      decided: approval.decided,
      decide: (verdict) =>
          widget.chat.decide(approval.request.approvalId, verdict),
    ),
  };

  static String _stateText(TaskStateChanged task) => switch (task.to) {
    TaskState.idle => 'Idle',
    TaskState.thinking => 'Thinking',
    TaskState.working => 'Working',
    TaskState.waiting => 'Waiting for your approval',
    TaskState.blocked => 'Blocked: ${task.problem}',
    TaskState.done when task.stopped => 'Stopped',
    TaskState.done => 'Done',
    TaskState.failed => 'Failed: ${task.problem}',
  };
}
