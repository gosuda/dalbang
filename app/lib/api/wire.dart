// The wire types of docs/api.md, decoded strictly: a field of the wrong
// type or a value outside the documented set is a ProtocolException, so a
// client and server out of step fail loudly instead of rendering guesses.
library;

import 'dart:convert';

/// The error codes of the API's error contract.
enum ErrorCode {
  invalid,
  unauthenticated,
  forbidden,
  notFound,
  conflict,
  setupClaimed,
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
  });

  factory Bot.decode(JsonObject o) => Bot(
    id: o.string('id'),
    name: o.string('name'),
    model: ModelRef.decode(o.object('model')),
    status: o.oneOf('status', BotStatus.values, (s) => s.name),
  );

  final String id;
  final String name;
  final ModelRef model;
  final BotStatus status;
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

enum Verdict {
  allowOnce('allow_once'),
  alwaysAllow('always_allow'),
  deny('deny');

  const Verdict(this.wire);

  final String wire;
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

/// One event of a bot's stream.
final class BotEvent {
  const BotEvent(this.seq, this.payload);

  final int seq;
  final EventPayload payload;
}

/// The payload of each event kind the client renders, at version 1, and
/// approval.requested and approval.decided at version 2 too, whose fields
/// the client reads are those of version 1, with expires_at optional and
/// the verdict always_allow added.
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

  /// Why the task is blocked or failed, as the wire names it.
  final String? problem;
  final bool stopped;
}

final class ApprovalRequested extends EventPayload {
  const ApprovalRequested({
    required this.approvalId,
    required this.taskId,
    required this.tool,
    required this.action,
    required this.target,
    this.expiresAt,
  });

  final String approvalId;
  final String taskId;
  final String tool;
  final String action;
  final String target;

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
    ('task.state_changed', 1) => TaskStateChanged(
      taskId: p.string('task_id'),
      to: p.oneOf('to', TaskState.values, (s) => s.name),
      problem: p.optString('problem'),
      stopped: p.flag('stopped'),
    ),
    ('approval.requested', 1 || 2) => ApprovalRequested(
      approvalId: p.string('approval_id'),
      taskId: p.string('task_id'),
      tool: p.string('tool'),
      action: p.string('action'),
      target: p.string('target'),
      expiresAt: p.optTime('expires_at'),
    ),
    ('approval.decided', 1 || 2) => ApprovalDecided(
      approvalId: p.string('approval_id'),
      verdict: p.oneOf('verdict', Verdict.values, (v) => v.wire),
      source: p.oneOf('source', DecisionSource.values, (s) => s.name),
    ),
    _ => null,
  };
}
