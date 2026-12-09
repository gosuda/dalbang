// The wire types of a bot's memory and routines, as docs/api.md defines
// them.
library;

import 'wire.dart';

/// The most characters a memory entry's text holds.
const maxMemoryText = 1000;

enum MemoryKind {
  preference('preference'),
  rule('rule'),
  fact('fact'),
  workLog('work_log');

  const MemoryKind(this.wire);

  final String wire;

  static MemoryKind decode(JsonObject o, String key) =>
      o.oneOf(key, values, (k) => k.wire);
}

enum MemoryState { pending, active, rejected }

/// The turn a memory entry's text came from: a person's message, or the
/// result of a tool call.
sealed class MemorySource {
  const MemorySource(this.taskId);

  factory MemorySource.decode(JsonObject o) => switch (o.string('kind')) {
    'chat' => ChatSource(o.string('task_id')),
    'tool_call' => ToolCallSource(o.string('task_id'), o.string('call_id')),
    final other => throw ProtocolException('memory source kind $other'),
  };

  final String taskId;
}

final class ChatSource extends MemorySource {
  const ChatSource(super.taskId);
}

final class ToolCallSource extends MemorySource {
  const ToolCallSource(super.taskId, this.callId);

  final String callId;
}

final class MemoryEntry {
  const MemoryEntry({
    required this.id,
    required this.botId,
    required this.kind,
    required this.text,
    required this.source,
    required this.proposedBy,
    required this.state,
    this.untrusted = false,
  });

  factory MemoryEntry.decode(JsonObject o) => MemoryEntry(
    id: o.string('id'),
    botId: o.string('bot_id'),
    kind: MemoryKind.decode(o, 'kind'),
    text: o.string('text'),
    source: MemorySource.decode(o.object('source')),
    proposedBy: o.string('proposed_by'),
    state: o.oneOf('state', MemoryState.values, (s) => s.name),
    untrusted: o.flag('untrusted'),
  );

  final String id;
  final String botId;
  final MemoryKind kind;
  final String text;
  final MemorySource source;

  /// The account that proposed the entry.
  final String proposedBy;
  final MemoryState state;

  /// A turn that read outside content wrote the entry, so its text may be
  /// a page's or a mail's.
  final bool untrusted;
}

/// The kind and text an edit gives an entry.
final class MemoryInput {
  const MemoryInput(this.kind, this.text);

  final MemoryKind kind;
  final String text;

  Map<String, Object?> toJson() => {'kind': kind.wire, 'text': text};
}

enum MemoryVerdict { approve, reject }

/// The limits of routines, which the editor shows and keeps.
const maxRoutinesPerBot = 50;
const maxTriggers = 8;
const minRunGapMinutes = 5;
const maxRunsPerHour = 300;
const minWatchMinutes = 15;

/// Why a routine is paused.
enum PauseCause {
  owner('owner'),
  runLimit('run_limit'),
  budget('budget');

  const PauseCause(this.wire);

  final String wire;

  static PauseCause? decode(JsonObject o, String key) =>
      o.has(key) ? o.oneOf(key, values, (c) => c.wire) : null;
}

enum ScheduleSyntax { cron, rrule }

enum WatchChange { text, appears, disappears }

/// What makes a routine run: the fields of one trigger kind.
sealed class TriggerSpec {
  const TriggerSpec();

  factory TriggerSpec.decode(JsonObject o) => switch (o.string('kind')) {
    'schedule' => ScheduleSpec(
      syntax: o.oneOf('syntax', ScheduleSyntax.values, (s) => s.name),
      rule: o.string('rule'),
      timeZone: o.string('time_zone'),
    ),
    'webhook' => const WebhookSpec(),
    'page_watch' => PageWatchSpec(
      url: o.string('url'),
      everyMinutes: o.integer('every_minutes'),
      change: o.oneOf('change', WatchChange.values, (c) => c.name),
      text: o.optString('text') ?? '',
    ),
    'email' => EmailSpec(
      mailboxItem: o.string('mailbox_item'),
      host: o.string('host'),
      port: o.integer('port'),
      folder: o.string('folder'),
      from: o.optString('from') ?? '',
      subjectContains: o.optString('subject_contains') ?? '',
    ),
    final other => throw ProtocolException('trigger kind $other'),
  };

  Map<String, Object?> toJson();
}

final class ScheduleSpec extends TriggerSpec {
  const ScheduleSpec({
    required this.syntax,
    required this.rule,
    required this.timeZone,
  });

  final ScheduleSyntax syntax;
  final String rule;

  /// The IANA zone the rule is read in.
  final String timeZone;

  @override
  Map<String, Object?> toJson() => {
    'kind': 'schedule',
    'syntax': syntax.name,
    'rule': rule,
    'time_zone': timeZone,
  };
}

final class WebhookSpec extends TriggerSpec {
  const WebhookSpec();

  @override
  Map<String, Object?> toJson() => {'kind': 'webhook'};
}

final class PageWatchSpec extends TriggerSpec {
  const PageWatchSpec({
    required this.url,
    required this.everyMinutes,
    required this.change,
    this.text = '',
  });

  final String url;
  final int everyMinutes;
  final WatchChange change;

  /// The phrase that appears or disappears; empty for a text change.
  final String text;

  @override
  Map<String, Object?> toJson() => {
    'kind': 'page_watch',
    'url': url,
    'every_minutes': everyMinutes,
    'change': change.name,
    if (change != WatchChange.text) 'text': text,
  };
}

final class EmailSpec extends TriggerSpec {
  const EmailSpec({
    required this.mailboxItem,
    required this.host,
    required this.port,
    required this.folder,
    this.from = '',
    this.subjectContains = '',
  });

  /// The id of the login vault item the server signs in with.
  final String mailboxItem;
  final String host;
  final int port;
  final String folder;
  final String from;
  final String subjectContains;

  @override
  Map<String, Object?> toJson() => {
    'kind': 'email',
    'mailbox_item': mailboxItem,
    'host': host,
    'port': port,
    'folder': folder,
    if (from.isNotEmpty) 'from': from,
    if (subjectContains.isNotEmpty) 'subject_contains': subjectContains,
  };
}

/// A trigger a routine has.
final class Trigger {
  const Trigger({
    required this.id,
    required this.spec,
    this.endpoint,
    this.checkedAt,
  });

  /// decode reads a trigger, whose endpoint is present exactly on a
  /// webhook.
  factory Trigger.decode(JsonObject o) {
    final spec = TriggerSpec.decode(o);
    if ((spec is WebhookSpec) != o.has('endpoint')) {
      throw ProtocolException('trigger ${o.string('kind')} and endpoint');
    }
    return Trigger(
      id: o.string('id'),
      spec: spec,
      endpoint: o.optString('endpoint'),
      checkedAt: o.optTime('checked_at'),
    );
  }

  final String id;
  final TriggerSpec spec;

  /// The path a webhook is fired at.
  final String? endpoint;

  /// When a page watch or email trigger last checked its source.
  final DateTime? checkedAt;
}

final class Routine {
  const Routine({
    required this.id,
    required this.botId,
    required this.name,
    required this.instructions,
    required this.triggers,
    this.pausedBy,
  });

  factory Routine.decode(JsonObject o) => Routine(
    id: o.string('id'),
    botId: o.string('bot_id'),
    name: o.string('name'),
    instructions: o.string('instructions'),
    triggers: [for (final t in o.objects('triggers')) Trigger.decode(t)],
    pausedBy: PauseCause.decode(o, 'paused_by'),
  );

  final String id;
  final String botId;
  final String name;
  final String instructions;
  final List<Trigger> triggers;

  /// Why the routine is paused; null while it runs.
  final PauseCause? pausedBy;
}

/// A trigger as the editor sends it: one the routine has, by its id, which
/// keeps its webhook key and what it last saw; or a new one, without.
final class TriggerInput {
  const TriggerInput(this.spec, {this.id});

  final String? id;
  final TriggerSpec spec;

  Map<String, Object?> toJson() => {'id': ?id, ...spec.toJson()};
}

final class RoutineInput {
  const RoutineInput({
    required this.name,
    required this.instructions,
    required this.paused,
    required this.triggers,
  });

  final String name;
  final String instructions;

  /// true pauses the routine as its owner; false resumes it from any pause.
  final bool paused;
  final List<TriggerInput> triggers;

  Map<String, Object?> toJson() => {
    'name': name,
    'instructions': instructions,
    'paused': paused,
    'triggers': [for (final t in triggers) t.toJson()],
  };
}

/// The key of a new webhook trigger, which the server shows only once. It
/// never prints: toString masks it, so only the dialog that shows it reads
/// value.
final class WebhookKey {
  const WebhookKey(this.triggerId, this.value);

  final String triggerId;
  final String value;

  @override
  String toString() => 'WebhookKey($triggerId, ****)';
}

/// The answer of a routine's create or update.
final class RoutineSaved {
  const RoutineSaved(this.routine, this.keys);

  factory RoutineSaved.decode(JsonObject o) => RoutineSaved(
    Routine.decode(o.object('routine')),
    o.has('webhook_keys')
        ? [
            for (final k in o.objects('webhook_keys'))
              WebhookKey(k.string('trigger_id'), k.string('key')),
          ]
        : const [],
  );

  final Routine routine;
  final List<WebhookKey> keys;
}

/// Why a run failed: a task problem, or one before its task.
enum RunCause {
  model('model'),
  computer('computer'),
  stepLimit('step_limit'),
  budget('budget'),
  internal('internal'),
  source('source'),
  credentials('credentials');

  const RunCause(this.wire);

  final String wire;
}

final class RunFailure {
  const RunFailure(this.cause, this.fix);

  factory RunFailure.decode(JsonObject o) => RunFailure(
    o.oneOf('cause', RunCause.values, (c) => c.wire),
    o.string('fix'),
  );

  final RunCause cause;

  /// What to do, for a person.
  final String fix;
}

/// Why a run started no task.
enum RunSkip {
  minGap('min_gap'),
  runLimit('run_limit'),
  budget('budget'),
  botBusy('bot_busy'),
  paused('paused');

  const RunSkip(this.wire);

  final String wire;
}

/// How a run went. A failure is present exactly on a failed run and a skip
/// exactly on a skipped one, so each outcome carries only its own detail.
sealed class RunOutcome {
  const RunOutcome();

  /// decode reads outcome, failure and skip from o, the run or the
  /// routine.run_finished payload.
  factory RunOutcome.decode(JsonObject o) {
    final outcome = o.string('outcome');
    if ((outcome == 'failed') != o.has('failure') ||
        (outcome == 'skipped') != o.has('skip')) {
      throw ProtocolException('run outcome $outcome with failure or skip');
    }
    return switch (outcome) {
      'running' => const RunRunning(),
      'succeeded' => const RunSucceeded(),
      'stopped' => const RunStopped(),
      'failed' => RunFailed(RunFailure.decode(o.object('failure'))),
      'skipped' => RunSkipped(o.oneOf('skip', RunSkip.values, (s) => s.wire)),
      _ => throw ProtocolException('run outcome $outcome'),
    };
  }
}

final class RunRunning extends RunOutcome {
  const RunRunning();
}

final class RunSucceeded extends RunOutcome {
  const RunSucceeded();
}

final class RunStopped extends RunOutcome {
  const RunStopped();
}

final class RunFailed extends RunOutcome {
  const RunFailed(this.failure);

  final RunFailure failure;
}

final class RunSkipped extends RunOutcome {
  const RunSkipped(this.skip);

  final RunSkip skip;
}

final class RoutineRun {
  const RoutineRun({
    required this.id,
    required this.routineId,
    required this.startedAt,
    required this.outcome,
    this.triggerId,
    this.taskId,
    this.endedAt,
  });

  /// decode reads a run: a Test has no trigger and every other run has
  /// one, and only a running run has no end.
  factory RoutineRun.decode(JsonObject o) {
    final outcome = RunOutcome.decode(o);
    if (o.flag('test') == o.has('trigger_id')) {
      throw const ProtocolException(
        'a run with both or neither of test and '
        'trigger_id',
      );
    }
    if ((outcome is RunRunning) == o.has('ended_at')) {
      throw const ProtocolException(
        'a run with an end while running, or '
        'none after it',
      );
    }
    return RoutineRun(
      id: o.string('id'),
      routineId: o.string('routine_id'),
      triggerId: o.optString('trigger_id'),
      taskId: o.optString('task_id'),
      startedAt: o.time('started_at'),
      endedAt: o.optTime('ended_at'),
      outcome: outcome,
    );
  }

  final String id;
  final String routineId;

  /// The trigger that fired the run; null for a Test.
  final String? triggerId;
  final String? taskId;
  final DateTime startedAt;
  final DateTime? endedAt;
  final RunOutcome outcome;

  bool get test => triggerId == null;
}
