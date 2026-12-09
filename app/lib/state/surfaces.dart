// What each surface shows for the server's state, as docs/state-table.md
// maps it: the sidebar badge, the chat banner, the live-view overlay and
// the notification. Each is a pure function of the state, so every widget
// that shows a surface shows the same thing.
library;

import 'package:clock/clock.dart';

import '../api/api.dart';
import 'bot_feed.dart';
import 'notifier.dart';

/// The badge on a bot's row in the sidebar.
enum BotBadge {
  needsAttention('Needs attention'),
  failed('Failed'),
  blocked('Blocked'),
  unread('Unread');

  const BotBadge(this.label);

  final String label;
}

/// botBadge picks the badge of the most pressing of the bot's states: a
/// card or form that waits for the person, then an ended or stuck task,
/// then an unread answer.
BotBadge? botBadge(BotFeed feed) => switch (feed) {
  _ when feed.openCards.isNotEmpty || feed.openForms.isNotEmpty =>
    BotBadge.needsAttention,
  BotFeed(task: TaskStateChanged(to: TaskState.failed)) => BotBadge.failed,
  BotFeed(task: TaskStateChanged(to: TaskState.blocked)) => BotBadge.blocked,
  _ when feed.unread => BotBadge.unread,
  _ => null,
};

/// The computer chip at the top of the sidebar.
final class ComputerChip {
  const ComputerChip(this.label, {required this.diskWarning});

  /// "Waking" or "Failed", or null when the computer's state needs no word.
  final String? label;

  /// The server's disk is nearly full.
  final bool diskWarning;
}

ComputerChip computerChip(ComputerStatus? computer, ServerStatus? server) =>
    ComputerChip(switch (computer?.state) {
      ComputerState.provisioning || ComputerState.booting => 'Waking',
      ComputerState.failed => 'Failed',
      _ => null,
    }, diskWarning: server?.diskNearlyFull ?? false);

/// What a banner's button does.
enum BannerAction { wake, recover, dismissColdBoot }

final class ChatBanner {
  const ChatBanner(this.text, {this.action, this.error = false});

  final String text;
  final BannerAction? action;

  /// Whether the banner reports a failure rather than a passing state.
  final bool error;
}

/// The words of row 17 for each step a computer can fail in.
String causeWords(FailureCause cause) => switch (cause) {
  FailureCause.provisioning => 'being set up',
  FailureCause.booting => 'starting',
  FailureCause.resetting => 'resetting',
  FailureCause.running => 'running',
};

/// computerBanners are the banners every bot's chat shows for the account's
/// computer and the server. coldBootSeen is the since of a cold-boot
/// fallback the person dismissed.
List<ChatBanner> computerBanners(
  ComputerStatus? computer,
  ServerStatus? server, {
  DateTime? coldBootSeen,
}) => [
  if (computer != null && computer.state.waking)
    const ChatBanner(
      'Waking your computer. A first wake downloads the desktop and can '
      'take a few minutes.',
    ),
  if (computer
      case ComputerStatus(
        state: ComputerState.ready,
        coldBootFallback: true,
        :final since,
      )
      when since != coldBootSeen)
    const ChatBanner(
      'Your computer restarted instead of resuming. Your files are safe; '
      'windows that were open are closed.',
      action: BannerAction.dismissColdBoot,
    ),
  if (computer?.failure case final failure?)
    ChatBanner(
      'Your computer failed while ${causeWords(failure.cause)}. '
      'Fix: ${failure.fix}',
      action: BannerAction.recover,
      error: true,
    ),
  if (server?.diskNearlyFull ?? false)
    const ChatBanner(
      "The server's disk is nearly full, so hibernating or waking a computer "
      'may fail. Fix: tell the operator.',
      error: true,
    ),
];

const _budgetText =
    "This month's token budget is used up. Fix: tasks run again when the "
    'month turns in UTC, or when the operator raises the budget.';

/// taskBanner is the banner of a bot's chat for its latest task, or null
/// while the task is neither blocked nor failed.
ChatBanner? taskBanner(TaskStateChanged? task) => switch (task) {
  TaskStateChanged(to: TaskState.blocked, :final problem?) => switch (problem) {
    TaskProblem.model => const ChatBanner(
      'The model provider is not answering. The task goes on by itself when '
      'it does.',
    ),
    TaskProblem.computer => const ChatBanner(
      'The task waits for your computer. Fix: wake it, or recover it if it '
      'failed.',
      action: BannerAction.wake,
    ),
    TaskProblem.budget => const ChatBanner(_budgetText),
    TaskProblem.stepLimit || TaskProblem.internal => _failedBanner(problem),
  },
  TaskStateChanged(to: TaskState.failed, :final problem?) => _failedBanner(
    problem,
  ),
  _ => null,
};

ChatBanner _failedBanner(TaskProblem problem) => ChatBanner(switch (problem) {
  TaskProblem.model =>
    'The model refused or kept cutting its answer short. Fix: rephrase the '
        "request, or choose another model in the bot's settings.",
  TaskProblem.computer =>
    'The task could not go on without your computer. Fix: recover or wake '
        'the computer, then ask again.',
  TaskProblem.stepLimit =>
    'The task used every step a task may take. Fix: ask again with a '
        'narrower request.',
  TaskProblem.budget => _budgetText,
  TaskProblem.internal =>
    'Something went wrong on the server. Fix: ask again; if it repeats, '
        'give the operator the time it happened.',
}, error: true);

/// What covers the live view.
sealed class LiveOverlay {
  const LiveOverlay();
}

final class WakingOverlay extends LiveOverlay {
  const WakingOverlay();
}

final class FailedOverlay extends LiveOverlay {
  const FailedOverlay(this.fix);

  final String fix;
}

/// The computer is off: absent, hibernated, resetting or destroyed.
final class AsleepOverlay extends LiveOverlay {
  const AsleepOverlay();
}

/// The computer's status cannot be read, for the reason the server gave.
final class UnreachableOverlay extends LiveOverlay {
  const UnreachableOverlay(this.problem);

  final String problem;
}

/// The screen socket ended for a reason other than an unavailable screen,
/// so the last picture is stale until the person reconnects.
final class ScreenLostOverlay extends LiveOverlay {
  const ScreenLostOverlay();
}

final class WaitingForScreenOverlay extends LiveOverlay {
  const WaitingForScreenOverlay({required this.retry});

  /// The socket closed, so the person can retry.
  final bool retry;
}

/// How far the screen socket has come.
enum ScreenPhase {
  /// No socket is open or wanted.
  idle,

  /// The socket is open and no screen has come yet.
  waiting,

  /// The screen is on.
  showing,

  /// The server closed the socket because the screen is unavailable.
  unavailable,

  /// The socket ended for another reason.
  closed,
}

/// liveOverlay is what covers the live view, or null when the screen shows.
/// A computer whose status cannot be read covers it with the reason.
LiveOverlay? liveOverlay(
  ComputerStatus? computer,
  ScreenPhase phase, {
  String? problem,
}) => problem != null
    ? UnreachableOverlay(problem)
    : switch (computer?.state) {
        ComputerState.provisioning ||
        ComputerState.booting => const WakingOverlay(),
        ComputerState.failed => FailedOverlay(computer!.failure!.fix),
        ComputerState.ready => switch (phase) {
          ScreenPhase.waiting => const WaitingForScreenOverlay(retry: false),
          ScreenPhase.unavailable => const WaitingForScreenOverlay(retry: true),
          ScreenPhase.closed => const ScreenLostOverlay(),
          ScreenPhase.idle || ScreenPhase.showing => null,
        },
        null => null,
        _ => const AsleepOverlay(),
      };

/// What one event does to the device's notifications, while the bot's
/// chat is not in front.
sealed class NoticeChange {
  const NoticeChange();
}

final class ShowNotice extends NoticeChange {
  const ShowNotice(this.notice);

  final Notice notice;
}

final class DismissNotice extends NoticeChange {
  const DismissNotice(this.id);

  final String id;
}

String cardNoticeId(String approvalId) => 'card:$approvalId';
String formNoticeId(String formId) => 'form:$formId';
String unreadNoticeId(String botId) => 'unread:$botId';
String taskNoticeId(String taskId) => 'task:$taskId';
const computerNoticeId = 'computer';

/// noticeFor is what payload, from bot, does to the notifications.
NoticeChange? noticeFor(Bot bot, EventPayload payload) => switch (payload) {
  ApprovalRequested(:final approvalId, :final action) => ShowNotice(
    Notice(cardNoticeId(approvalId), '${bot.name} needs your approval', action),
  ),
  ApprovalDecided(:final approvalId) => DismissNotice(cardNoticeId(approvalId)),
  SecureFormRequested(:final formId, :final name, :final reason) => ShowNotice(
    Notice(formNoticeId(formId), '${bot.name} asks for $name', reason),
  ),
  SecureFormClosed(:final formId) => DismissNotice(formNoticeId(formId)),
  TaskStateChanged(:final taskId, to: TaskState.failed, :final problem) =>
    ShowNotice(
      Notice(
        taskNoticeId(taskId),
        problem == TaskProblem.budget
            ? '${bot.name} stopped: the monthly budget is used up'
            : '${bot.name} could not finish',
        '',
      ),
    ),
  MessagePosted(from: Speaker.assistant, :final text) => ShowNotice(
    Notice(unreadNoticeId(bot.id), bot.name, text.split('\n').first),
  ),
  _ => null,
};

/// The time left on a card or form that lapses at expiresAt.
Duration? timeLeft(DateTime? expiresAt) => expiresAt?.difference(clock.now());

/// clockText writes d as m:ss, or h:mm:ss from an hour on.
String clockText(Duration d) {
  final seconds = (d.inMilliseconds / 1000).ceil();
  String two(int n) => n.toString().padLeft(2, '0');
  final (h, m, s) = (seconds ~/ 3600, seconds ~/ 60 % 60, seconds % 60);
  return h > 0 ? '$h:${two(m)}:${two(s)}' : '$m:${two(s)}';
}
