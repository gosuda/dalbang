import 'dart:async';
import 'dart:typed_data';

import 'package:flutter_markdown_plus/flutter_markdown_plus.dart';
import 'package:material_ui/material_ui.dart';

import '../api/api.dart';
import '../state/bot_feed.dart';
import '../state/surfaces.dart';
import '../state/voice_session.dart';
import '../state/workspace.dart';
import '../voice/devices.dart';
import '../voice/pcm.dart';
import 'act.dart';
import 'approval_card.dart';
import 'mcp_question.dart';
import 'secure_form.dart';
import 'voice.dart';

/// What a recording made in the composer becomes: words in the draft, or a
/// voice memo posted to the bot.
enum _Take { dictation, memo }

/// ChatView shows a bot's chat under the banners of its state, renders
/// each answer as Markdown as it arrives, and takes new messages: typed,
/// dictated, as a voice memo, or in a voice conversation.
class ChatView extends StatefulWidget {
  const ChatView({
    super.key,
    required this.workspace,
    required this.feed,
    required this.openChannels,
    required this.voice,
  });

  final Workspace workspace;
  final BotFeed feed;

  /// Opens the bot's channel settings, for a failed channel's banner.
  final VoidCallback openChannels;
  final VoiceDevices voice;

  @override
  State<ChatView> createState() => _ChatViewState();
}

class _ChatViewState extends State<ChatView> {
  final _draft = TextEditingController();
  var _sending = false;

  /// The voice conversation open over the chat, if any.
  VoiceSession? _talk;

  /// The recording under way, its microphone, what it heard, and the end
  /// of the microphone's audio, which holds the last of it. The microphone
  /// is held from the tap, while it starts, so no second tap starts one.
  _Take? _recording;
  Microphone? _microphone;
  StreamSubscription<Uint8List>? _heard;
  Recording? _take;
  Completer<void>? _heardAll;

  /// The recording being ended and sent, from the tap that stops it: its
  /// microphone stops, drains and is let go, then what it heard goes out.
  /// It takes over from the recording above in the same step, so the voice
  /// buttons are never idle while a microphone still has the device.
  _Take? _ending;

  /// A recording the speech service did not take, and its message, kept for
  /// Retry.
  ({_Take take, Uint8List audio, String message})? _refused;

  @override
  void dispose() {
    _talk?.dispose();
    unawaited(_heard?.cancel());
    unawaited(_microphone?.dispose());
    _draft.dispose();
    super.dispose();
  }

  /// _talkWith opens a voice conversation in the chosen mode. It runs in
  /// the person's tap, which a browser asks before a page plays sound.
  void _talkWith(VoiceMode mode) {
    _talk?.dispose();
    final talk = VoiceSession(
      feed: widget.feed,
      api: widget.workspace.api,
      mode: mode,
      devices: widget.voice,
    );
    setState(() => _talk = talk);
    unawaited(talk.start());
  }

  void _endTalk() {
    _talk?.dispose();
    setState(() => _talk = null);
  }

  /// _record starts a recording that becomes take.
  Future<void> _record(_Take take) async {
    final microphone = widget.voice.microphone();
    setState(() => _microphone = microphone);
    final Stream<Uint8List> audio;
    try {
      audio = await microphone.listen();
    } on Exception catch (e) {
      if (mounted) {
        setState(() => _microphone = null);
      }
      await microphone.dispose();
      _snack('Cannot record: $e');
      return;
    }
    if (!mounted) {
      await microphone.dispose();
      return;
    }
    final recording = Recording();
    final heardAll = Completer<void>();
    setState(() {
      _recording = take;
      _microphone = microphone;
      _take = recording;
      _heardAll = heardAll;
      _refused = null;
    });
    _heard = audio.listen(
      (chunk) {
        // A recording stops by itself at the most a recording may hold.
        if (recording.add(chunk)) {
          unawaited(_stopRecording());
        }
      },
      onError: (Object e) {
        _snack('Cannot record: $e');
        unawaited(_stopRecording(send: false));
      },
      onDone: heardAll.complete,
      cancelOnError: true,
    );
  }

  /// _stopRecording ends the recording under way and, unless send is
  /// false, sends what it holds. The voice buttons stay held from the tap
  /// to the end, whichever way it ends.
  Future<void> _stopRecording({bool send = true}) async {
    final take = _recording;
    final microphone = _microphone;
    final recording = _take;
    final heardAll = _heardAll;
    if (take == null ||
        microphone == null ||
        recording == null ||
        heardAll == null) {
      return;
    }
    setState(() {
      _recording = null;
      _microphone = null;
      _heard = null;
      _take = null;
      _heardAll = null;
      _ending = take;
    });
    try {
      // The microphone's audio ends after stop with what it still held; a
      // failed recording has ended already.
      await microphone.stop();
      if (send) {
        await heardAll.future;
      }
      await microphone.dispose();
      final audio = recording.take();
      if (!send) {
        return;
      }
      if (audio.isEmpty) {
        _snack('Nothing was recorded.');
        return;
      }
      if (mounted) {
        await _submit(take, audio);
      }
    } finally {
      if (mounted) {
        setState(() => _ending = null);
      }
    }
  }

  /// _submit sends a recording: its words go into the draft, for the
  /// person to edit, or to the bot as a voice memo. A speech service that
  /// does not answer leaves the recording for Retry, which holds the voice
  /// buttons from here, as a stopped recording already does.
  Future<void> _submit(_Take take, Uint8List audio) async {
    final api = widget.workspace.api;
    setState(() {
      _ending = take;
      _refused = null;
    });
    try {
      switch (take) {
        case _Take.dictation:
          final words = await api.transcribe(audio);
          if (mounted && words.isNotEmpty) {
            final draft = _draft.text.trimRight();
            _draft.text = draft.isEmpty ? words : '$draft $words';
          }
        case _Take.memo:
          await api.postVoiceMemo(widget.feed.bot.id, audio);
      }
    } on ApiException catch (e) {
      if (e.code == ErrorCode.unavailable) {
        _refused = (take: take, audio: audio, message: e.message);
      } else {
        _snack('Not sent: $e');
      }
    } on Exception catch (e) {
      _snack('Not sent: $e');
    } finally {
      if (mounted) {
        setState(() => _ending = null);
      }
    }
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
      listenable: Listenable.merge([workspace, feed, ?_talk]),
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
            if (_talk case final talk?)
              VoicePanel(
                session: talk,
                realtimeOffered:
                    workspace.server?.voice == VoiceSupport.realtime,
                chooseRealtime: (on) =>
                    _talkWith(on ? VoiceMode.realtime : VoiceMode.pipeline),
                end: _endTalk,
              ),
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

  Widget _composer(ServerStatus? server) {
    final refused = _refused;
    return Padding(
      padding: const EdgeInsets.all(12),
      child: Column(
        crossAxisAlignment: CrossAxisAlignment.stretch,
        children: [
          if (refused != null)
            _BannerView(
              ChatBanner(refused.message, error: true),
              buttons: [
                (
                  'Retry',
                  () => unawaited(_submit(refused.take, refused.audio)),
                ),
              ],
            ),
          Row(
            children: [
              Expanded(
                child: TextField(
                  controller: _draft,
                  minLines: 1,
                  maxLines: 6,
                  decoration: const InputDecoration(labelText: 'Message'),
                ),
              ),
              ..._voiceButtons(server),
              IconButton(
                tooltip: 'Send',
                icon: const Icon(Icons.send),
                onPressed: _sending ? null : _send,
              ),
            ],
          ),
        ],
      ),
    );
  }

  /// _voiceButtons are Dictate, Record a voice memo and Talk, each of which
  /// turns into its stop while it records; a server without voice says so
  /// where the microphone goes.
  List<Widget> _voiceButtons(ServerStatus? server) {
    final voice = server?.voice;
    if (voice == null) {
      return const [];
    }
    if (!voice.any) {
      return const [
        IconButton(
          tooltip: 'Voice is not set up on this server',
          icon: Icon(Icons.mic_off_outlined),
          onPressed: null,
        ),
      ];
    }
    // One recording at a time, and none while a conversation holds the
    // microphone.
    final idle = _microphone == null && _ending == null && _talk == null;
    Widget take(_Take take, String start, String stop, IconData icon) =>
        _recording == take
        ? IconButton(
            tooltip: stop,
            icon: const Icon(Icons.stop_circle_outlined),
            onPressed: () => unawaited(_stopRecording()),
          )
        : IconButton(
            tooltip: start,
            icon: Icon(icon),
            onPressed: idle ? () => unawaited(_record(take)) : null,
          );
    return [
      take(_Take.dictation, 'Dictate', 'Stop dictating', Icons.mic),
      take(
        _Take.memo,
        'Record a voice memo',
        'Stop and send the voice memo',
        Icons.voicemail,
      ),
      IconButton(
        tooltip: 'Talk with ${widget.feed.bot.name}',
        icon: const Icon(Icons.record_voice_over),
        onPressed: idle ? () => _talkWith(VoiceMode.pipeline) : null,
      ),
    ];
  }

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
      inConversation: _talk?.open ?? false,
    ),
    TranscriptEntry(:final line) => _transcriptView(line),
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

  /// _transcriptView shows a spoken line of a voice conversation, on the
  /// side of who spoke it, marked when the person cut it short.
  Widget _transcriptView(VoiceTranscript line) {
    final user = line.from == Speaker.user;
    final theme = Theme.of(context);
    return Align(
      alignment: user ? Alignment.centerRight : Alignment.centerLeft,
      child: Card(
        color: user ? theme.colorScheme.primaryContainer : null,
        child: Padding(
          padding: const EdgeInsets.all(12),
          child: Column(
            crossAxisAlignment: CrossAxisAlignment.start,
            children: [
              Text(
                user ? 'You said' : '${widget.feed.bot.name} said',
                style: theme.textTheme.labelMedium,
              ),
              Text(line.text),
              if (line.cut)
                Text('Interrupted', style: theme.textTheme.labelMedium),
            ],
          ),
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
