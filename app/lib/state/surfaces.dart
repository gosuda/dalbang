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
  channelFailed('Channel failed'),
  routinePaused('Routine paused'),
  unread('Unread'),
  archived('Archived');

  const BotBadge(this.label);

  final String label;
}

/// botBadge picks the badge of the most pressing of the bot's states: a
/// card, form, MCP question or memory entry that waits for the person, then a failed task
/// or routine run, then a stuck task, then a failed channel, then a routine
/// a limit paused, then an unread answer, then a chat whose Team Bot its team
/// no longer shares (unshared, row 30).
BotBadge? botBadge(BotFeed feed, {bool unshared = false}) => switch (feed) {
  _
      when feed.openCards.isNotEmpty ||
          feed.openForms.isNotEmpty ||
          feed.openQuestions.isNotEmpty ||
          feed.pendingMemory.isNotEmpty =>
    BotBadge.needsAttention,
  BotFeed(task: TaskStateChanged(to: TaskState.failed)) => BotBadge.failed,
  _ when feed.failedRuns.isNotEmpty => BotBadge.failed,
  BotFeed(task: TaskStateChanged(to: TaskState.blocked)) => BotBadge.blocked,
  _ when feed.channels.any((c) => c.state == ChannelState.failed) =>
    BotBadge.channelFailed,
  _ when feed.limitPaused.isNotEmpty => BotBadge.routinePaused,
  _ when feed.unread => BotBadge.unread,
  _ when unshared => BotBadge.archived,
  _ => null,
};

/// The computer chip at the top of the sidebar.
final class ComputerChip {
  const ComputerChip(
    this.label, {
    required this.diskWarning,
    this.policyMark = false,
  });

  /// "Waking" or "Failed", or null when the computer's state needs no word.
  final String? label;

  /// The server's disk is nearly full.
  final bool diskWarning;

  /// The team's policy limits the computer (row 31).
  final bool policyMark;
}

ComputerChip computerChip(
  ComputerStatus? computer,
  ServerStatus? server, {
  TeamPolicy? policy,
}) => ComputerChip(
  switch (computer?.state) {
    ComputerState.provisioning || ComputerState.booting => 'Waking',
    ComputerState.failed => 'Failed',
    _ => null,
  },
  diskWarning: server?.diskNearlyFull ?? false,
  policyMark: policy != null && limitsComputer(policy),
);

/// limitsComputer says whether policy keeps a computer from what an account
/// in no team has: every public site, and no root commands.
bool limitsComputer(TeamPolicy policy) =>
    policy.network.mode != NetworkMode.allowAll || policy.rootCommands;

/// What a banner's buttons do.
sealed class BannerAction {
  const BannerAction();
}

final class WakeComputer extends BannerAction {
  const WakeComputer();
}

final class RecoverComputer extends BannerAction {
  const RecoverComputer();
}

/// A banner whose one button closes it.
sealed class DismissBanner extends BannerAction {
  const DismissBanner();
}

final class DismissColdBoot extends DismissBanner {
  const DismissColdBoot();
}

/// Close row 29's banner.
final class DismissLostTeam extends DismissBanner {
  const DismissLostTeam();
}

/// Close row 31's banner until the policy's limits change.
final class DismissLimits extends DismissBanner {
  const DismissLimits();
}

/// Close row 32's banner until the retention changes.
final class DismissRetention extends DismissBanner {
  const DismissRetention();
}

/// Sign in to the MCP server serverId.
final class SignInMcp extends BannerAction {
  const SignInMcp(this.serverId);

  final String serverId;
}

/// Approve or reject a pending memory entry.
final class DecideMemory extends BannerAction {
  const DecideMemory(this.entry);

  final MemoryEntry entry;
}

/// Open the bot's channel settings.
final class OpenChannels extends BannerAction {
  const OpenChannels();
}

final class ChatBanner {
  const ChatBanner(this.text, {this.detail, this.action, this.error = false});

  final String text;

  /// A second line, such as when a failed run started.
  final String? detail;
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
      action: DismissColdBoot(),
    ),
  if (computer?.failure case final failure?)
    ChatBanner(
      'Your computer failed while ${causeWords(failure.cause)}. '
      'Fix: ${failure.fix}',
      action: const RecoverComputer(),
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
      action: WakeComputer(),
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

/// mcpBanners are the banners every bot's chat shows for the account's MCP
/// servers that need a person to sign in.
List<ChatBanner> mcpBanners(List<McpServer>? servers) => [
  for (final server in servers ?? const <McpServer>[])
    if (server.state == McpState.needsSignIn)
      ChatBanner(
        '${server.name} needs you to sign in before your bots can use its '
        'tools.',
        action: SignInMcp(server.id),
      ),
];

/// routineBanners are the banners of a bot's chat for its routines: each
/// one a limit paused, and each whose last run failed.
List<ChatBanner> routineBanners(BotFeed feed) => [
  for (final (routine, cause) in feed.limitPaused)
    ChatBanner(switch (cause) {
      PauseCause.budget =>
        "${routine.name} is paused: this month's token budget is used up. "
            'It runs again when the month turns in UTC, or when the operator '
            'raises the budget.',
      _ =>
        '${routine.name} is paused: your routines started $maxRunsPerHour '
            "runs in the last hour. It runs again by itself when the hour's "
            'runs fall below that.',
    }),
  for (final (routine, failure, started) in feed.failedRuns)
    ChatBanner(
      '${routine.name} failed: ${runCauseWords(failure.cause)}. '
      'Fix: ${failure.fix}',
      detail: started == null ? null : 'The run started ${timeText(started)}.',
      error: true,
    ),
];

/// lostTeamBanner is row 29's: the account is no longer in team.
ChatBanner lostTeamBanner(String team) => ChatBanner(
  'You are no longer in $team. Your shared bots and skills are private '
  'again, and your chats with its Team Bots are archived.',
  action: const DismissLostTeam(),
);

/// limitsBanner is row 31's, or null for a policy that limits nothing.
ChatBanner? limitsBanner(TeamPolicy policy) {
  final network = switch (policy.network.mode) {
    NetworkMode.allowAll => null,
    NetworkMode.allowlistOnly =>
      "Your team's computers reach only the sites your team lists.",
    NetworkMode.defaultsAndAllowlist =>
      "Your team's computers reach only common package and code sites and "
          'the sites your team lists.',
    NetworkMode.denyListed =>
      "Your team's computers reach every site but those your team blocks.",
  };
  final lines = [
    ?network,
    if (policy.rootCommands) 'Bots may ask to run commands as root.',
  ];
  return lines.isEmpty
      ? null
      : ChatBanner(lines.join(' '), action: const DismissLimits());
}

/// retentionBanner is row 32's, or null for a team that keeps everything.
ChatBanner? retentionBanner(Retention retention) {
  final lines = [
    if (retention.messagesDays > 0)
      'Your team deletes messages older than ${retention.messagesDays} days.',
    if (retention.computersDays > 0)
      'Your team deletes a computer unused for ${retention.computersDays} '
          'days, with its files.',
  ];
  return lines.isEmpty
      ? null
      : ChatBanner(lines.join(' '), action: const DismissRetention());
}

/// unsharedBanner is row 30's, on a chat whose Team Bot its team no longer
/// shares; a chat bears its Team Bot's name.
ChatBanner unsharedBanner(Bot chat) => ChatBanner(
  '${chat.name} is no longer shared with your team, so this chat is '
  'archived. Its history stays.',
);

/// The words of row 23 for each cause of a failed run.
String runCauseWords(RunCause cause) => switch (cause) {
  RunCause.model => 'the model refused or kept cutting its answer short',
  RunCause.computer => 'the computer was not there',
  RunCause.stepLimit => 'it used every step a task may take',
  RunCause.budget => "this month's token budget is used up",
  RunCause.internal => 'something went wrong on the server',
  RunCause.source => 'the watched page or mailbox could not be read',
  RunCause.credentials => 'the mailbox would not sign in',
};

/// memoryBanners are the banners of a bot's chat for its memory entries
/// that wait for the owner's decision. name gives each proposer's name: a
/// Team Bot's entries come from the members of its team.
List<ChatBanner> memoryBanners(
  BotFeed feed, {
  String Function(String accountId)? name,
}) => [
  for (final entry in feed.pendingMemory)
    ChatBanner(
      "${name?.call(entry.proposedBy) ?? entry.proposedBy} proposed a "
      "${memoryKindWords(entry.kind)} for "
      "${feed.bot.name}'s memory: ${entry.text}",
      action: DecideMemory(entry),
    ),
];

String memoryKindWords(MemoryKind kind) => switch (kind) {
  MemoryKind.preference => 'preference',
  MemoryKind.rule => 'rule',
  MemoryKind.fact => 'fact',
  MemoryKind.workLog => 'work log',
};

/// The service words of rows 44 to 46 for each kind of channel.
String serviceWords(ChannelKind kind) => switch (kind) {
  ChannelKind.slack => 'Slack',
  ChannelKind.teams => 'Teams',
  ChannelKind.mailbox => 'mailbox',
  ChannelKind.x => 'X',
};

/// The problem words of row 44, which a Test press shows too.
String problemWords(ChannelProblem problem) => switch (problem) {
  ChannelProblem.credentials => 'the service refused its credentials',
  ChannelProblem.vaultItem => 'a vault item it uses is gone or changed',
  ChannelProblem.unreachable => 'the service could not be reached',
};

/// channelBanners are the banners of a bot's chat for its failed channels.
List<ChatBanner> channelBanners(BotFeed feed) => [
  for (final channel in feed.channels)
    if (channel.problem case final problem?)
      ChatBanner(
        "${feed.bot.name}'s ${serviceWords(channel.kind)} channel stopped: "
        "${problemWords(problem)}. Fix: open the channel's settings, correct "
        'it and press Test.',
        action: const OpenChannels(),
        error: true,
      ),
];

/// channelTaskText is the note of row 46 above a task a channel's message
/// started.
String channelTaskText(ChannelTaskStarted started) {
  final service = serviceWords(started.kind);
  final article = started.kind == ChannelKind.x ? 'an' : 'a';
  return 'This task answers $article $service message from ${started.from}. '
      'Replies wait for you as drafts on a card.';
}

/// timeText writes t in the device's time zone, to the minute.
String timeText(DateTime t) {
  final l = t.toLocal();
  String two(int n) => n.toString().padLeft(2, '0');
  return '${l.year}-${two(l.month)}-${two(l.day)} ${two(l.hour)}:${two(l.minute)}';
}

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
String pauseNoticeId(String routineId) => 'routine:$routineId';
String runNoticeId(String runId) => 'run:$runId';
String memoryNoticeId(String entryId) => 'memory:$entryId';
String questionNoticeId(String elicitationId) => 'question:$elicitationId';
String channelNoticeId(String channelId) => 'channel:$channelId';
String channelTaskNoticeId(String taskId) => 'channel-task:$taskId';
const teamNoticeId = 'team';
const computerNoticeId = 'computer';

/// attentionNoticeId is the notice of the row an attention is about, keyed
/// by its subject. A message's is its bot's unread notice, which the next
/// answer replaces.
String attentionNoticeId(AttentionKind kind, String subjectId, String botId) =>
    switch (kind) {
      AttentionKind.approval => cardNoticeId(subjectId),
      AttentionKind.secureForm => formNoticeId(subjectId),
      AttentionKind.mcpQuestion => questionNoticeId(subjectId),
      AttentionKind.memoryEntry => memoryNoticeId(subjectId),
      AttentionKind.taskFailed => taskNoticeId(subjectId),
      AttentionKind.routinePaused => pauseNoticeId(subjectId),
      AttentionKind.routineFailed => runNoticeId(subjectId),
      AttentionKind.message => unreadNoticeId(botId),
    };

/// noticeFor is what payload, from feed's bot, does to the notifications.
/// A routine the bot no longer has gets no notice.
NoticeChange? noticeFor(BotFeed feed, EventPayload payload) {
  final bot = feed.bot;
  Notice notice(String id, String title, String body) =>
      Notice(id, title, body, botId: bot.id);
  return switch (payload) {
    ApprovalRequested(:final approvalId, :final action) => ShowNotice(
      notice(
        cardNoticeId(approvalId),
        '${bot.name} needs your approval',
        action,
      ),
    ),
    ApprovalDecided(:final approvalId) => DismissNotice(
      cardNoticeId(approvalId),
    ),
    SecureFormRequested(:final formId, :final name, :final reason) =>
      ShowNotice(
        notice(formNoticeId(formId), '${bot.name} asks for $name', reason),
      ),
    SecureFormClosed(:final formId) => DismissNotice(formNoticeId(formId)),
    TaskStateChanged(:final taskId, to: TaskState.failed, :final problem) =>
      ShowNotice(
        notice(
          taskNoticeId(taskId),
          problem == TaskProblem.budget
              ? '${bot.name} stopped: the monthly budget is used up'
              : '${bot.name} could not finish',
          '',
        ),
      ),
    MessagePosted(from: Speaker.assistant, :final text) => ShowNotice(
      notice(unreadNoticeId(bot.id), bot.name, text.split('\n').first),
    ),
    RoutinePauseChanged(
      :final routineId,
      pausedBy: PauseCause.runLimit || PauseCause.budget,
    ) =>
      switch (feed.routineName(routineId)) {
        final name? => ShowNotice(
          notice(pauseNoticeId(routineId), bot.name, '$name is paused'),
        ),
        null => null,
      },
    RoutinePauseChanged(:final routineId) => DismissNotice(
      pauseNoticeId(routineId),
    ),
    RoutineRunFinished(:final routineId, :final runId, outcome: RunFailed()) =>
      switch (feed.routineName(routineId)) {
        final name? => ShowNotice(
          notice(runNoticeId(runId), bot.name, '$name failed'),
        ),
        null => null,
      },
    MemoryProposed(:final entryId) => ShowNotice(
      notice(
        memoryNoticeId(entryId),
        '${bot.name} has a memory entry to approve',
        '',
      ),
    ),
    MemoryDecided(:final entryId) => DismissNotice(memoryNoticeId(entryId)),
    McpElicitationRequested(:final elicitationId, :final server) => ShowNotice(
      notice(
        questionNoticeId(elicitationId),
        bot.name,
        '$server needs your answer',
      ),
    ),
    McpElicitationClosed(:final elicitationId) => DismissNotice(
      questionNoticeId(elicitationId),
    ),
    ChannelStateChanged(
      :final channelId,
      :final kind,
      state: ChannelState.failed,
    ) =>
      ShowNotice(
        Notice(
          channelNoticeId(channelId),
          bot.name,
          'the ${serviceWords(kind)} channel stopped',
        ),
      ),
    ChannelStateChanged(:final channelId) => DismissNotice(
      channelNoticeId(channelId),
    ),
    ChannelTaskStarted(:final taskId, :final kind, :final from) => ShowNotice(
      Notice(
        channelTaskNoticeId(taskId),
        bot.name,
        'new ${serviceWords(kind)} message from $from',
      ),
    ),
    ToolFinished(:final callId) => switch (feed.endedQuestion(callId)) {
      final question? => DismissNotice(
        questionNoticeId(question.request.elicitationId),
      ),
      null => null,
    },
    _ => null,
  };
}

/// The time left on a card or form that lapses at expiresAt.
Duration? timeLeft(DateTime? expiresAt) => expiresAt?.difference(clock.now());

/// clockText writes d as m:ss, h:mm:ss from an hour on, and as days and
/// hours from a day on, which a chat card that lapses in 30 days needs.
String clockText(Duration d) {
  final seconds = (d.inMilliseconds / 1000).ceil();
  String two(int n) => n.toString().padLeft(2, '0');
  final (h, m, s) = (seconds ~/ 3600, seconds ~/ 60 % 60, seconds % 60);
  return switch (h) {
    >= 24 => '${h ~/ 24} d ${h % 24} h',
    > 0 => '$h:${two(m)}:${two(s)}',
    _ => '$m:${two(s)}',
  };
}
