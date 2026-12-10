import 'dart:async';

import 'package:flutter_markdown_plus/flutter_markdown_plus.dart';
import 'package:material_ui/material_ui.dart';

import '../api/api.dart';
import '../state/bot_feed.dart';
import '../state/surfaces.dart';
import '../state/workspace.dart';
import 'act.dart';
import 'approval_card.dart';
import 'mcp_question.dart';
import 'secure_form.dart';

/// ChatView shows a bot's chat under the banners of its state, renders
/// each answer as Markdown as it arrives, and takes new messages.
class ChatView extends StatefulWidget {
  const ChatView({
    super.key,
    required this.workspace,
    required this.feed,
    required this.openChannels,
  });

  final Workspace workspace;
  final BotFeed feed;

  /// Opens the bot's channel settings, for a failed channel's banner.
  final VoidCallback openChannels;

  @override
  State<ChatView> createState() => _ChatViewState();
}

class _ChatViewState extends State<ChatView> {
  final _draft = TextEditingController();
  var _sending = false;

  @override
  void dispose() {
    _draft.dispose();
    super.dispose();
  }

  Future<void> _send() async {
    final text = _draft.text;
    if (text.trim().isEmpty || _sending) {
      return;
    }
    setState(() => _sending = true);
    try {
      await widget.feed.post(text);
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

  void _snack(String text) {
    if (mounted) {
      ScaffoldMessenger.of(context).showSnackBar(SnackBar(content: Text(text)));
    }
  }

  @override
  Widget build(BuildContext context) {
    final workspace = widget.workspace;
    final feed = widget.feed;
    return ListenableBuilder(
      listenable: Listenable.merge([workspace, feed]),
      builder: (context, _) {
        final task = feed.task;
        final banners = [
          ...computerBanners(
            workspace.computer,
            workspace.server,
            coldBootSeen: workspace.coldBootSeen,
          ),
          ...mcpBanners(workspace.mcpServers),
          ...workspace.teamBanners,
          if (workspace.chatUnshared(feed.bot)) unsharedBanner(feed.bot),
          ?taskBanner(task),
          ...routineBanners(feed),
          ...memoryBanners(feed, name: workspace.personName),
          ...channelBanners(feed),
        ];
        return Column(
          crossAxisAlignment: CrossAxisAlignment.stretch,
          children: [
            if (feed.ended case final ended?)
              _BannerView(ChatBanner(_endText(ended), error: true)),
            for (final banner in banners)
              _BannerView(banner, buttons: _buttons(banner.action)),
            if (task != null)
              ListTile(
                dense: true,
                title: Text(_stateText(task)),
                trailing: task.to.ended
                    ? null
                    : TextButton(
                        onPressed: () => act(
                          context,
                          () => feed.stop(task.taskId),
                          'Could not stop the task',
                        ),
                        child: const Text('Stop'),
                      ),
              ),
            // Reversed, so the chat opens at its newest entry and stays
            // there as entries arrive.
            Expanded(
              child: ListView(
                reverse: true,
                padding: const EdgeInsets.all(12),
                children: [
                  for (final entry in feed.entries.reversed) _entryView(entry),
                ],
              ),
            ),
            _composer(workspace.server),
          ],
        );
      },
    );
  }

  /// _buttons are the buttons of a banner with action: each its label and
  /// what it does.
  List<(String, VoidCallback)> _buttons(BannerAction? action) {
    final workspace = widget.workspace;
    void run(Future<void> Function() call, String failure) =>
        unawaited(act(context, call, failure));
    return switch (action) {
      null => const [],
      WakeComputer() => [
        ('Wake', () => run(workspace.wake, 'Could not wake the computer')),
      ],
      RecoverComputer() => [
        (
          'Recover',
          () => run(workspace.recover, 'Could not recover the computer'),
        ),
      ],
      DismissColdBoot() => [('Dismiss', workspace.dismissColdBoot)],
      DismissLostTeam() => [('Dismiss', workspace.dismissLostTeam)],
      DismissLimits() => [('Dismiss', workspace.dismissLimits)],
      DismissRetention() => [('Dismiss', workspace.dismissRetention)],
      SignInMcp(:final serverId) => [
        (
          'Sign in',
          () => run(
            () => workspace.signInMcp(serverId),
            'Could not start the sign-in',
          ),
        ),
      ],
      OpenChannels() => [('Open settings', widget.openChannels)],
      DecideMemory(:final entry) => [
        for (final (label, verdict) in [
          ('Approve', MemoryVerdict.approve),
          ('Reject', MemoryVerdict.reject),
        ])
          (
            label,
            () => run(
              () => widget.feed.decideMemory(entry, verdict),
              'Could not decide the memory entry',
            ),
          ),
      ],
    };
  }

  Widget _composer(ServerStatus? server) => Padding(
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
        // The client takes no voice, since docs/api.md has no speech route;
        // a server without voice says so where the microphone goes.
        if (server != null && !server.voice)
          const IconButton(
            tooltip: 'Voice is not set up on this server',
            icon: Icon(Icons.mic_off_outlined),
            onPressed: null,
          ),
        IconButton(
          tooltip: 'Send',
          icon: const Icon(Icons.send),
          onPressed: _sending ? null : _send,
        ),
      ],
    ),
  );

  Widget _entryView(FeedEntry entry) => switch (entry) {
    ChatMessage(posted: MessagePosted(from: Speaker.user, :final text)) =>
      Align(
        alignment: Alignment.centerRight,
        child: Card(
          color: Theme.of(context).colorScheme.primaryContainer,
          child: Padding(padding: const EdgeInsets.all(12), child: Text(text)),
        ),
      ),
    ChatMessage(posted: MessagePosted(from: Speaker.assistant, :final text)) =>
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
    final CardEntry card => ApprovalCard(
      key: ValueKey(card.request.approvalId),
      card: card,
      decide: (decision) => widget.feed.decide(card, decision),
    ),
    final DeniedEntry entry => _deniedView(entry.denied),
    ChannelTaskEntry(:final started) => _channelTaskView(started),
    final FormEntry form => SecureFormPrompt(
      key: ValueKey(form.request.formId),
      botName: widget.feed.bot.name,
      form: form,
      answer: (answer) => widget.feed.answer(form, answer),
      decline: () => widget.feed.decline(form),
    ),
    final QuestionEntry question => McpQuestionPrompt(
      key: ValueKey(question.request.elicitationId),
      question: question,
      answer: (action, {content}) =>
          widget.feed.answerQuestion(question, action, content: content),
      browser: widget.workspace.browser,
    ),
  };

  /// _channelTaskView stands above a task a channel's message started. The
  /// sender's name is the service's words, so it shows as neither the
  /// person's message nor the bot's.
  Widget _channelTaskView(ChannelTaskStarted started) {
    final theme = Theme.of(context);
    final service = serviceWords(started.kind);
    return Card(
      child: Padding(
        padding: const EdgeInsets.all(16),
        child: Column(
          crossAxisAlignment: CrossAxisAlignment.start,
          children: [
            Text(channelTaskText(started)),
            Text(
              "The sender's name is $service's words, not your bot's or yours.",
              style: theme.textTheme.bodySmall,
            ),
          ],
        ),
      ),
    );
  }

  /// _deniedView says a call did not run because Auto Review denied it,
  /// with the review model's reason, so the person sees why the bot was
  /// stopped.
  Widget _deniedView(ReviewDenied denied) {
    final theme = Theme.of(context);
    return Card(
      child: Padding(
        padding: const EdgeInsets.all(16),
        child: Column(
          crossAxisAlignment: CrossAxisAlignment.start,
          children: [
            Text(
              'Auto Review stopped: ${denied.tool}',
              style: theme.textTheme.titleMedium,
            ),
            const SizedBox(height: 8),
            Text('Action: ${denied.action}'),
            Text('Target: ${denied.target}'),
            Text('Auto Review: ${denied.reason}'),
            const SizedBox(height: 8),
            Text('The action did not run', style: theme.textTheme.labelLarge),
          ],
        ),
      ),
    );
  }

  static String _endText(Object e) => switch (e) {
    ApiException(code: ErrorCode.notFound) => 'This bot is gone.',
    ApiException(code: ErrorCode.unauthenticated) =>
      'Your session has ended. Sign in again.',
    _ => 'The chat stopped: $e',
  };

  static String _stateText(TaskStateChanged task) => switch (task.to) {
    TaskState.idle => 'Idle',
    TaskState.thinking => 'Thinking',
    TaskState.working => 'Working',
    TaskState.waiting => 'Waiting for you',
    TaskState.blocked => 'Blocked',
    TaskState.done when task.stopped => 'Stopped',
    TaskState.done => 'Done',
    TaskState.failed => 'Failed',
  };
}

class _BannerView extends StatelessWidget {
  const _BannerView(this.banner, {this.buttons = const []});

  final ChatBanner banner;

  /// Each button's label and what it does.
  final List<(String, VoidCallback)> buttons;

  @override
  Widget build(BuildContext context) {
    final scheme = Theme.of(context).colorScheme;
    return Semantics(
      liveRegion: true,
      container: true,
      child: ColoredBox(
        color: banner.error ? scheme.errorContainer : scheme.secondaryContainer,
        child: Padding(
          padding: const EdgeInsets.symmetric(horizontal: 16, vertical: 8),
          child: Row(
            children: [
              Expanded(
                child: Column(
                  crossAxisAlignment: CrossAxisAlignment.start,
                  children: [
                    Text(banner.text),
                    if (banner.detail case final detail?) Text(detail),
                  ],
                ),
              ),
              for (final (label, onPressed) in buttons)
                if (banner.action is DismissBanner)
                  IconButton(
                    tooltip: label,
                    icon: const Icon(Icons.close),
                    onPressed: onPressed,
                  )
                else
                  TextButton(onPressed: onPressed, child: Text(label)),
            ],
          ),
        ),
      ),
    );
  }
}
