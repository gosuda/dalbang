import 'dart:async';

import 'package:material_ui/material_ui.dart';

import '../api/api.dart';
import '../state/voice_session.dart';
import '../voice/devices.dart';
import 'act.dart';

/// VoicePanel shows a voice conversation above the bot's chat, where its
/// spoken lines and cards appear: what it is doing, Stop speaking while a
/// reply plays, Stop now while its task runs, Talk in pipeline mode once
/// the socket is open, the realtime switch where the server has a realtime
/// model, and why it ended, with Retry.
class VoicePanel extends StatelessWidget {
  const VoicePanel({
    super.key,
    required this.session,
    required this.realtimeOffered,
    required this.chooseRealtime,
    required this.end,
  });

  final VoiceSession session;

  /// Whether the server has a realtime model, which alone offers the
  /// realtime switch.
  final bool realtimeOffered;
  final ValueChanged<bool> chooseRealtime;
  final VoidCallback end;

  @override
  Widget build(BuildContext context) => ListenableBuilder(
    listenable: Listenable.merge([session, session.feed]),
    builder: (context, _) {
      final scheme = Theme.of(context).colorScheme;
      final ending = _endText(session);
      return ColoredBox(
        color: ending == null
            ? scheme.secondaryContainer
            : scheme.errorContainer,
        child: Padding(
          padding: const EdgeInsets.symmetric(horizontal: 16, vertical: 8),
          child: Column(
            crossAxisAlignment: CrossAxisAlignment.start,
            children: [
              Row(
                children: [
                  const Icon(Icons.graphic_eq),
                  const SizedBox(width: 8),
                  Expanded(
                    child: Semantics(
                      liveRegion: true,
                      child: Text(ending ?? _stateText(session.state)),
                    ),
                  ),
                  if (realtimeOffered)
                    MergeSemantics(
                      child: Row(
                        children: [
                          const Text('Realtime'),
                          Switch(
                            value: session.mode == VoiceMode.realtime,
                            onChanged: chooseRealtime,
                          ),
                        ],
                      ),
                    ),
                  IconButton(
                    tooltip: 'End the conversation',
                    icon: const Icon(Icons.call_end),
                    onPressed: end,
                  ),
                ],
              ),
              Wrap(
                spacing: 8,
                runSpacing: 8,
                children: ending != null
                    ? [
                        TextButton(
                          onPressed: () => unawaited(session.retry()),
                          child: const Text('Retry'),
                        ),
                      ]
                    : [
                        if (session.mode == VoiceMode.pipeline)
                          FilledButton(
                            onPressed: session.open
                                ? () => session.pushing
                                      ? session.release()
                                      : unawaited(session.press())
                                : null,
                            child: Text(
                              session.pushing ? 'Done talking' : 'Talk',
                            ),
                          ),
                        if (session.replying)
                          OutlinedButton(
                            onPressed: () => unawaited(session.stopSpeaking()),
                            child: const Text('Stop speaking'),
                          ),
                        if (_taskRuns(session))
                          OutlinedButton(
                            onPressed: () => act(
                              context,
                              session.stopTask,
                              'Could not stop the task',
                            ),
                            child: const Text('Stop now'),
                          ),
                      ],
              ),
            ],
          ),
        ),
      );
    },
  );

  /// _taskRuns reports whether the conversation follows a task that, as
  /// far as the bot's events say, has not ended.
  static bool _taskRuns(VoiceSession session) {
    final id = session.taskId;
    return id != null && !session.feed.taskEnded(id);
  }

  static String _stateText(VoiceState? state) => switch (state) {
    null => 'Connecting…',
    VoiceState.listening => 'Listening',
    VoiceState.thinking => 'Thinking',
    VoiceState.speaking => 'Speaking',
  };

  /// _endText says why the conversation ended, or null while it lasts. An
  /// error frame's message names the fix, such as a speech service that
  /// does not answer.
  static String? _endText(VoiceSession session) => switch (session.ended) {
    ApiException(:final message) || DeviceException(:final message) => message,
    final Object other => 'The conversation stopped: $other',
    null when session.closed => 'The conversation ended.',
    null => null,
  };
}
