// The wire types of docs/api.md, decoded strictly: a field of the wrong
// type or a value outside the documented set is a ProtocolException, so a
// client and server out of step fail loudly instead of rendering guesses.
library;

import 'dart:convert';

import 'automation_wire.dart';
import 'channel_wire.dart';
import 'safety_wire.dart';

/// The error codes of the API's error contract.
enum ErrorCode {
  invalid,
  unauthenticated,
  forbidden,
  notFound,
  conflict,
  setupClaimed,
  ssoDomain,
  expired,
  rateLimited,
  unavailable,
  internal;

  /// The code named on the wire. docs/api.md asks a client to treat an
  /// unknown code like internal.
  static ErrorCode parse(String? wire) => switch (wire) {
    'invalid' => invalid,
    'unauthenticated' => unauthenticated,
    'forbidden' => forbidden,
    'not_found' => notFound,
    'conflict' => conflict,
    'setup_claimed' => setupClaimed,
    'sso_domain' => ssoDomain,
    'expired' => expired,
    'rate_limited' => rateLimited,
    'unavailable' => unavailable,
    _ => internal,
  };
}

/// A failure the server reported through its error contract.
final class ApiException implements Exception {
  const ApiException(this.code, this.message, {this.field});

  /// decode reads an error body or an error frame.
  factory ApiException.decode(JsonObject o) => ApiException(
    ErrorCode.parse(o.optString('code')),
    o.optString('message') ?? '',
    field: o.optString('field'),
  );

  final ErrorCode code;

  /// Text to show a person.
  final String message;

  /// The request field to fix, for code invalid.
  final String? field;

  @override
  String toString() => field == null ? message : '$field: $message';
}

/// Data from the server that breaks docs/api.md.
final class ProtocolException implements Exception {
  const ProtocolException(this.message);

  final String message;

  @override
  String toString() => 'protocol error: $message';
}

/// A JSON object with typed reads that throw ProtocolException.
extension type const JsonObject(Map<String, Object?> _fields) {
  /// decode parses text that must hold one JSON object.
  static JsonObject decode(String text) {
    final Object? value;
    try {
      value = jsonDecode(text);
    } on FormatException catch (e) {
      throw ProtocolException('not JSON: ${e.message}');
    }
    if (value is! Map<String, Object?>) {
      throw const ProtocolException('not a JSON object');
    }
    return JsonObject(value);
  }

  T _read<T>(String key) {
    final value = _fields[key];
    if (value is! T) {
      throw ProtocolException('field $key is ${value.runtimeType}, not $T');
    }
    return value;
  }

  /// has reports whether key is present and not null.
  bool has(String key) => _fields[key] != null;

  /// The keys of the object, in the order the server sent them.
  Iterable<String> get keys => _fields.keys;

  String string(String key) => _read<String>(key);
  String? optString(String key) => _read<String?>(key);
  int integer(String key) => _read<int>(key);
  bool flag(String key) => _read<bool?>(key) ?? false;
  JsonObject object(String key) => JsonObject(_read<Map<String, Object?>>(key));

  List<JsonObject> objects(String key) => [
    for (final item in _read<List<Object?>>(key))
      if (item is Map<String, Object?>)
        JsonObject(item)
      else
        throw ProtocolException('$key holds a ${item.runtimeType}'),
  ];

  List<String> strings(String key) => [
    for (final item in _read<List<Object?>>(key))
      if (item is String)
        item
      else
        throw ProtocolException('$key holds a ${item.runtimeType}'),
  ];

  /// optTime reads a time as time does, or null when key is absent.
  DateTime? optTime(String key) => _fields[key] == null ? null : time(key);

  DateTime time(String key) {
    final text = string(key);
    final parsed = DateTime.tryParse(text);
    if (parsed == null || !parsed.isUtc) {
      throw ProtocolException('field $key is not an RFC 3339 UTC time: $text');
    }
    return parsed;
  }

  /// oneOf reads a string that must name one of values.
  T oneOf<T extends Enum>(String key, List<T> values, String Function(T) wire) {
    final text = string(key);
    for (final v in values) {
      if (wire(v) == text) {
        return v;
      }
    }
    throw ProtocolException('field $key has the unknown value $text');
  }
}

/// The tokens of a signed-in session.
final class Session {
  const Session({required this.accessToken, required this.refreshToken});

  factory Session.decode(JsonObject o) => Session(
    accessToken: o.string('access_token'),
    refreshToken: o.string('refresh_token'),
  );

  final String accessToken;
  final String refreshToken;
}

/// A model of one provider.
final class ModelRef {
  const ModelRef(this.provider, this.id);

  factory ModelRef.decode(JsonObject o) =>
      ModelRef(o.string('provider'), o.string('id'));

  final String provider;
  final String id;

  Map<String, Object?> toJson() => {'provider': provider, 'id': id};

  @override
  bool operator ==(Object other) =>
      other is ModelRef && other.provider == provider && other.id == id;

  @override
  int get hashCode => Object.hash(provider, id);

  @override
  String toString() => '$provider/$id';
}

enum BotStatus { active, archived }

/// A bot as GET /v1/bots lists it.
final class Bot {
  const Bot({
    required this.id,
    required this.name,
    required this.model,
    required this.status,
    this.teamId,
    this.teamBotId,
  });

  factory Bot.decode(JsonObject o) {
    final bot = Bot(
      id: o.string('id'),
      name: o.string('name'),
      model: ModelRef.decode(o.object('model')),
      status: o.oneOf('status', BotStatus.values, (s) => s.name),
      teamId: o.optString('team_id'),
      teamBotId: o.optString('team_bot_id'),
    );
    if (bot.teamId != null && bot.teamBotId != null) {
      throw const ProtocolException('a chat with a Team Bot is shared');
    }
    return bot;
  }

  final String id;
  final String name;
  final ModelRef model;
  final BotStatus status;

  /// The team the bot is shared with, which makes it a Team Bot.
  final String? teamId;

  /// The Team Bot this bot is the caller's chat with. A chat's settings are
  /// the Team Bot's, so the client offers no change of them.
  final String? teamBotId;
}

/// The settings of a new bot. No route uploads an image yet, so a bot is
/// created without an avatar.
final class BotSettings {
  const BotSettings({
    required this.name,
    required this.model,
    required this.instructions,
  });

  final String name;
  final ModelRef model;
  final String instructions;

  Map<String, Object?> toJson() => {
    'name': name,
    'model': model.toJson(),
    'instructions': instructions,
  };
}

enum DecisionSource { person, expiry, stop, abandoned }

enum Speaker { user, assistant }

enum TaskState {
  idle,
  thinking,
  working,
  waiting,
  blocked,
  done,
  failed;

  bool get ended => this == done || this == failed;
}

/// Why a task is blocked or failed.
enum TaskProblem {
  model('model'),
  computer('computer'),
  stepLimit('step_limit'),
  budget('budget'),
  internal('internal');

  const TaskProblem(this.wire);

  final String wire;
}

/// One event of a bot's stream.
final class BotEvent {
  const BotEvent(this.seq, this.time, this.payload);

  final int seq;

  /// When the event committed, by the server's clock.
  final DateTime time;
  final EventPayload payload;
}

/// The payload of each event kind the client renders: the kinds at version
/// 1, and approval.requested and approval.decided at versions 1 and 2. A
/// version 1 card has no vault item, review, taint or scope, so it decodes
/// as a version 2 card without them.
sealed class EventPayload {
  const EventPayload();
}

final class MessagePosted extends EventPayload {
  const MessagePosted({
    required this.taskId,
    required this.from,
    required this.text,
  });

  final String taskId;
  final Speaker from;
  final String text;
}

final class TaskStateChanged extends EventPayload {
  const TaskStateChanged({
    required this.taskId,
    required this.to,
    this.problem,
    this.stopped = false,
  });

  final String taskId;
  final TaskState to;

  /// Why the task is blocked or failed; null in every other state.
  final TaskProblem? problem;
  final bool stopped;
}

final class ApprovalRequested extends EventPayload {
  const ApprovalRequested({
    required this.approvalId,
    required this.taskId,
    required this.tool,
    required this.action,
    required this.target,
    this.vaultItem,
    this.review,
    this.taint,
    this.scope,
    this.expiresAt,
  });

  final String approvalId;
  final String taskId;
  final String tool;
  final String action;
  final String target;

  /// The name of the vault item the call would use.
  final String? vaultItem;
  final AutoReview? review;

  /// Why the turn that planned the call is tainted.
  final String? taint;

  /// The scope an always allow would save; null when the card offers none.
  final RuleScope? scope;

  /// When the card lapses; null for a card that waits until it is decided.
  final DateTime? expiresAt;
}

final class ApprovalDecided extends EventPayload {
  const ApprovalDecided({
    required this.approvalId,
    required this.verdict,
    required this.source,
  });

  final String approvalId;
  final Verdict verdict;
  final DecisionSource source;
}

/// A call Auto Review denied: it did not run and raised no card.
final class ReviewDenied extends EventPayload {
  const ReviewDenied({
    required this.taskId,
    required this.tool,
    required this.action,
    required this.target,
    required this.reason,
  });

  final String taskId;
  final String tool;
  final String action;
  final String target;

  /// The review model's words on why the call must not run.
  final String reason;
}

final class SecureFormRequested extends EventPayload {
  const SecureFormRequested({
    required this.formId,
    required this.taskId,
    required this.kind,
    required this.name,
    required this.reason,
    this.origins = const [],
    this.envName,
    this.expiresAt,
  });

  final String formId;
  final String taskId;
  final VaultKind kind;

  /// The name the values are saved under.
  final String name;

  /// The bot's words on why it asks.
  final String reason;

  /// Where the values will be filled.
  final List<String> origins;
  final String? envName;
  final DateTime? expiresAt;
}

enum FormOutcome { submitted, declined, expired, stopped }

final class SecureFormClosed extends EventPayload {
  const SecureFormClosed({
    required this.formId,
    required this.taskId,
    required this.outcome,
  });

  final String formId;
  final String taskId;
  final FormOutcome outcome;
}

/// A tool call ended; its task's next tool.finished also closes a question
/// of an MCP server that stopped before it could close it.
final class ToolFinished extends EventPayload {
  const ToolFinished({required this.taskId, required this.callId});

  final String taskId;
  final String callId;
}

/// How an MCP server asks: in a form the app shows, or on a page of its own
/// in the browser, for anything secret.
enum McpQuestionMode { form, url }

/// The type of one field of an MCP server's form.
enum McpFieldType { string, number, integer, boolean, array }

/// One field of an MCP server's form, as its JSON schema says it.
final class McpField {
  const McpField({
    required this.name,
    required this.type,
    this.title,
    this.description,
    this.required = false,
    this.choices = const [],
  });

  /// decode reads the schema of field name. A string field's enum, or an
  /// array field's items' enum, gives its choices.
  factory McpField.decode(String name, JsonObject o, {required bool required}) {
    final type = o.oneOf('type', McpFieldType.values, (t) => t.name);
    final choices = switch (type) {
      McpFieldType.string when o.has('enum') => o.strings('enum'),
      McpFieldType.array when o.has('items') && o.object('items').has('enum') =>
        o.object('items').strings('enum'),
      _ => const <String>[],
    };
    return McpField(
      name: name,
      type: type,
      title: o.optString('title'),
      description: o.optString('description'),
      required: required,
      choices: choices,
    );
  }

  final String name;
  final McpFieldType type;
  final String? title;
  final String? description;
  final bool required;
  final List<String> choices;
}

/// mcpFields reads the fields of a form's JSON schema, in its order.
List<McpField> mcpFields(JsonObject schema) {
  final required = schema.has('required')
      ? schema.strings('required')
      : const <String>[];
  final properties = schema.has('properties')
      ? schema.object('properties')
      : const JsonObject({});
  return [
    for (final name in properties.keys)
      McpField.decode(
        name,
        properties.object(name),
        required: required.contains(name),
      ),
  ];
}

/// An MCP server asks the bot's owner a question during a tool call, which
/// waits for the answer. Every word of it is the server's.
final class McpElicitationRequested extends EventPayload {
  const McpElicitationRequested({
    required this.elicitationId,
    required this.taskId,
    required this.server,
    required this.mode,
    required this.message,
    required this.expiresAt,
    this.fields = const [],
    this.url,
  });

  final String elicitationId;
  final String taskId;
  final String server;
  final McpQuestionMode mode;
  final String message;

  /// The fields of a form question.
  final List<McpField> fields;

  /// The https page a URL question asks the person to open.
  final Uri? url;
  final DateTime expiresAt;
}

enum McpQuestionOutcome { accepted, declined, cancelled, expired, stopped }

final class McpElicitationClosed extends EventPayload {
  const McpElicitationClosed({
    required this.elicitationId,
    required this.taskId,
    required this.outcome,
  });

  final String elicitationId;
  final String taskId;
  final McpQuestionOutcome outcome;
}

/// How the person answers an MCP server's question.
enum McpAnswerAction { accept, decline, cancel }

/// A routine's run ended, once for each run.
final class RoutineRunFinished extends EventPayload {
  const RoutineRunFinished({
    required this.routineId,
    required this.runId,
    required this.outcome,
  });

  final String routineId;
  final String runId;
  final RunOutcome outcome;
}

final class RoutinePauseChanged extends EventPayload {
  const RoutinePauseChanged({required this.routineId, this.pausedBy});

  final String routineId;

  /// Why the routine is paused now; null when it runs again.
  final PauseCause? pausedBy;
}

/// A memory entry waits for the owner's decision. It carries no text: the
/// entry is read from the bot's memory.
final class MemoryProposed extends EventPayload {
  const MemoryProposed({
    required this.entryId,
    required this.kind,
    required this.proposedBy,
  });

  final String entryId;
  final MemoryKind kind;
  final String proposedBy;
}

final class MemoryDecided extends EventPayload {
  const MemoryDecided({required this.entryId, required this.approved});

  final String entryId;

  /// Whether the owner approved the entry, which is active; else rejected.
  final bool approved;
}

/// A check or a connection moved a channel to state.
final class ChannelStateChanged extends EventPayload {
  const ChannelStateChanged({
    required this.channelId,
    required this.kind,
    required this.state,
    this.problem,
  });

  final String channelId;
  final ChannelKind kind;
  final ChannelState state;

  /// Why the channel failed; null when it is ready.
  final ChannelProblem? problem;
}

/// A message a channel received started a task.
final class ChannelTaskStarted extends EventPayload {
  const ChannelTaskStarted({
    required this.channelId,
    required this.kind,
    required this.messageId,
    required this.taskId,
    required this.from,
  });

  final String channelId;
  final ChannelKind kind;
  final String messageId;
  final String taskId;

  /// The sender as the service names them: outside content, never the
  /// person's or the bot's words.
  final String from;
}

/// The kinds of attention, as docs/api.md's Attention table lists them.
enum AttentionKind {
  approval('approval'),
  secureForm('secure_form'),
  mcpQuestion('mcp_question'),
  memoryEntry('memory_entry'),
  taskFailed('task_failed'),
  routinePaused('routine_paused'),
  routineFailed('routine_failed'),
  message('message');

  const AttentionKind(this.wire);

  final String wire;
}

/// The server asks the account's devices to notice subjectId, and escalates
/// until a device acknowledges it or it ends.
final class AttentionRaised extends EventPayload {
  const AttentionRaised({
    required this.attentionId,
    required this.kind,
    required this.subjectId,
  });

  final String attentionId;
  final AttentionKind kind;

  /// The card, form, question, entry, task, routine or run it is about.
  final String subjectId;
}

/// An attention ended: a device acknowledged it, or what it was about
/// ended. Only the first end counts.
final class AttentionEnded extends EventPayload {
  const AttentionEnded({required this.attentionId, required this.subjectId});

  final String attentionId;
  final String subjectId;
}

/// One line of a realtime voice conversation: what the person said (user)
/// or the realtime model spoke (assistant). A cut line is one the person
/// interrupted, whose text holds only what they heard.
final class VoiceTranscript extends EventPayload {
  const VoiceTranscript({
    required this.sessionId,
    required this.from,
    required this.text,
    this.cut = false,
  });

  final String sessionId;
  final Speaker from;
  final String text;
  final bool cut;
}

/// decodeEventPayload decodes the payload of kind at version, or returns
/// null for a kind or version the client does not render, which docs/api.md
/// asks it to skip.
EventPayload? decodeEventPayload(String kind, int version, JsonObject p) {
  return switch ((kind, version)) {
    ('message.posted', 1) => MessagePosted(
      taskId: p.string('task_id'),
      from: p.oneOf('from', Speaker.values, (s) => s.name),
      text: p.string('text'),
    ),
    ('task.state_changed', 1) => _taskState(p),
    ('approval.requested', 1 || 2) => ApprovalRequested(
      approvalId: p.string('approval_id'),
      taskId: p.string('task_id'),
      tool: p.string('tool'),
      action: p.string('action'),
      target: p.string('target'),
      vaultItem: p.optString('vault_item'),
      review: p.has('review') ? AutoReview.decode(p.object('review')) : null,
      taint: p.optString('taint'),
      scope: p.has('scope') ? RuleScope.decode(p.object('scope')) : null,
      expiresAt: p.optTime('expires_at'),
    ),
    ('approval.decided', 1 || 2) => ApprovalDecided(
      approvalId: p.string('approval_id'),
      verdict: p.oneOf('verdict', Verdict.values, (v) => v.wire),
      source: p.oneOf('source', DecisionSource.values, (s) => s.name),
    ),
    ('review.denied', 1) => ReviewDenied(
      taskId: p.string('task_id'),
      tool: p.string('tool'),
      action: p.string('action'),
      target: p.string('target'),
      reason: p.string('reason'),
    ),
    ('secure_form.requested', 1) => SecureFormRequested(
      formId: p.string('form_id'),
      taskId: p.string('task_id'),
      kind: p.oneOf('kind', VaultKind.values, (k) => k.wire),
      name: p.string('name'),
      reason: p.string('reason'),
      origins: p.has('origins') ? p.strings('origins') : const [],
      envName: p.optString('env_name'),
      expiresAt: p.optTime('expires_at'),
    ),
    ('secure_form.closed', 1) => SecureFormClosed(
      formId: p.string('form_id'),
      taskId: p.string('task_id'),
      outcome: p.oneOf('outcome', FormOutcome.values, (o) => o.name),
    ),
    ('tool.finished', 1) => ToolFinished(
      taskId: p.string('task_id'),
      callId: p.string('call_id'),
    ),
    ('mcp.elicitation_requested', 1) => _mcpQuestion(p),
    ('mcp.elicitation_closed', 1) => McpElicitationClosed(
      elicitationId: p.string('elicitation_id'),
      taskId: p.string('task_id'),
      outcome: p.oneOf('outcome', McpQuestionOutcome.values, (o) => o.name),
    ),
    ('routine.run_finished', 1) => RoutineRunFinished(
      routineId: p.string('routine_id'),
      runId: p.string('run_id'),
      outcome: RunOutcome.decode(p),
    ),
    ('routine.pause_changed', 1) => RoutinePauseChanged(
      routineId: p.string('routine_id'),
      pausedBy: PauseCause.decode(p, 'paused_by'),
    ),
    ('memory.proposed', 1) => MemoryProposed(
      entryId: p.string('entry_id'),
      kind: MemoryKind.decode(p, 'kind'),
      proposedBy: p.string('proposed_by'),
    ),
    ('memory.decided', 1) => MemoryDecided(
      entryId: p.string('entry_id'),
      approved: switch (p.string('state')) {
        'active' => true,
        'rejected' => false,
        final other => throw ProtocolException('memory.decided state $other'),
      },
    ),
    ('channel.state_changed', 1) => _channelState(p),
    ('channel.task_started', 1) => ChannelTaskStarted(
      channelId: p.string('channel_id'),
      kind: ChannelKind.decode(p, 'kind'),
      messageId: p.string('message_id'),
      taskId: p.string('task_id'),
      from: p.string('from'),
    ),
    ('attention.raised', 1) => AttentionRaised(
      attentionId: p.string('attention_id'),
      kind: p.oneOf('kind', AttentionKind.values, (k) => k.wire),
      subjectId: p.string('subject_id'),
    ),
    ('attention.ended', 1) => switch (p.string('outcome')) {
      'acknowledged' || 'resolved' => AttentionEnded(
        attentionId: p.string('attention_id'),
        subjectId: p.string('subject_id'),
      ),
      final other => throw ProtocolException('attention.ended outcome $other'),
    },
    ('voice.transcript', 1) => VoiceTranscript(
      sessionId: p.string('session_id'),
      from: p.oneOf('from', Speaker.values, (s) => s.name),
      text: p.string('text'),
      cut: p.flag('cut'),
    ),
    _ => null,
  };
}

ChannelStateChanged _channelState(JsonObject p) {
  final (state, problem) = decodeChannelState(p);
  return ChannelStateChanged(
    channelId: p.string('channel_id'),
    kind: ChannelKind.decode(p, 'kind'),
    state: state,
    problem: problem,
  );
}

/// _mcpQuestion reads mcp.elicitation_requested: a form question carries
/// its fields, and a URL question an https page.
McpElicitationRequested _mcpQuestion(JsonObject p) {
  final mode = p.oneOf('mode', McpQuestionMode.values, (m) => m.name);
  final url = mode == McpQuestionMode.url
      ? Uri.tryParse(p.string('url'))
      : null;
  if (mode == McpQuestionMode.url &&
      (url == null || !url.isScheme('https') || url.host.isEmpty)) {
    throw ProtocolException(
      'the page of an MCP question is not https: ${p.string('url')}',
    );
  }
  return McpElicitationRequested(
    elicitationId: p.string('elicitation_id'),
    taskId: p.string('task_id'),
    server: p.string('server'),
    mode: mode,
    message: p.string('message'),
    fields: mode == McpQuestionMode.form
        ? mcpFields(p.object('fields'))
        : const [],
    url: url,
    expiresAt: p.time('expires_at'),
  );
}

/// _taskState reads task.state_changed, whose problem is present exactly
/// when the task is blocked or failed.
TaskStateChanged _taskState(JsonObject p) {
  final to = p.oneOf('to', TaskState.values, (s) => s.name);
  final needsProblem = to == TaskState.blocked || to == TaskState.failed;
  if (needsProblem != p.has('problem')) {
    throw ProtocolException('task.state_changed to ${to.name} and problem');
  }
  return TaskStateChanged(
    taskId: p.string('task_id'),
    to: to,
    problem: needsProblem
        ? p.oneOf('problem', TaskProblem.values, (v) => v.wire)
        : null,
    stopped: p.flag('stopped'),
  );
}
