// The wire types of approvals, rules, the vault and Secure Forms, as
// docs/api.md defines them.
library;

import 'wire.dart';

/// What a tool call does, by how far its effects reach.
enum Effect { read, write, external, gated }

enum TargetKind { domain, recipient, path }

/// A canonical target a rule covers: a domain and the names under it, a
/// recipient address or `@domain`, or a path and everything beneath it.
final class TargetPattern {
  const TargetPattern(this.kind, this.value);

  factory TargetPattern.decode(JsonObject o) => TargetPattern(
    o.oneOf('kind', TargetKind.values, (k) => k.name),
    o.string('value'),
  );

  final TargetKind kind;
  final String value;

  Map<String, Object?> toJson() => {'kind': kind.name, 'value': value};

  @override
  bool operator ==(Object other) =>
      other is TargetPattern && other.kind == kind && other.value == value;

  @override
  int get hashCode => Object.hash(kind, value);
}

/// The calls a rule covers. A null field covers any value; the server
/// refuses a scope that sets none.
final class RuleScope {
  const RuleScope({this.tool, this.effect, this.target});

  factory RuleScope.decode(JsonObject o) => RuleScope(
    tool: o.optString('tool'),
    effect: o.has('effect')
        ? o.oneOf('effect', Effect.values, (e) => e.name)
        : null,
    target: o.has('target') ? TargetPattern.decode(o.object('target')) : null,
  );

  final String? tool;
  final Effect? effect;
  final TargetPattern? target;

  Map<String, Object?> toJson() => {
    'tool': ?tool,
    'effect': ?effect?.name,
    'target': ?target?.toJson(),
  };

  @override
  bool operator ==(Object other) =>
      other is RuleScope &&
      other.tool == tool &&
      other.effect == effect &&
      other.target == target;

  @override
  int get hashCode => Object.hash(tool, effect, target);
}

enum RuleKind {
  allow('allow'),
  askFirst('ask_first');

  const RuleKind(this.wire);

  final String wire;
}

/// An Allow or Ask-first rule. A built-in rule cannot change.
final class Rule {
  const Rule({
    required this.id,
    required this.kind,
    required this.scope,
    this.builtin = false,
  });

  factory Rule.decode(JsonObject o) => Rule(
    id: o.string('id'),
    kind: o.oneOf('kind', RuleKind.values, (k) => k.wire),
    scope: RuleScope.decode(o.object('scope')),
    builtin: o.flag('builtin'),
  );

  /// The most rules of each kind an account keeps of its own.
  static const maxOwnPerKind = 20;

  final String id;
  final RuleKind kind;
  final RuleScope scope;
  final bool builtin;
}

enum ReviewVerdict { allow, ask, deny }

/// Auto Review's verdict on a call, with the review model's words.
final class AutoReview {
  const AutoReview(this.verdict, this.reason);

  factory AutoReview.decode(JsonObject o) => AutoReview(
    o.oneOf('verdict', ReviewVerdict.values, (v) => v.name),
    o.string('reason'),
  );

  final ReviewVerdict verdict;
  final String reason;
}

enum Verdict {
  allowOnce('allow_once'),
  alwaysAllow('always_allow'),
  deny('deny');

  const Verdict(this.wire);

  final String wire;
}

/// A person's decision on a card. Always allow carries the scope it saves,
/// so it cannot be sent without one.
sealed class Decision {
  const Decision();

  Map<String, Object?> toJson();
}

final class AllowOnce extends Decision {
  const AllowOnce();

  @override
  Map<String, Object?> toJson() => {'verdict': Verdict.allowOnce.wire};
}

final class AlwaysAllow extends Decision {
  const AlwaysAllow(this.scope);

  final RuleScope scope;

  @override
  Map<String, Object?> toJson() => {
    'verdict': Verdict.alwaysAllow.wire,
    'scope': scope.toJson(),
  };
}

final class Deny extends Decision {
  const Deny();

  @override
  Map<String, Object?> toJson() => {'verdict': Verdict.deny.wire};
}

/// The kinds of vault item, each with its value fields and the fields a
/// new item needs. A contact needs any one of its fields.
enum VaultKind {
  login('login', ['password'], ['password']),
  card(
    'card',
    ['number', 'expiry', 'security_code', 'holder', 'billing_address'],
    ['number', 'expiry'],
  ),
  contact('contact', ['name', 'address', 'phone', 'email'], []),
  secureValue('secure_value', ['value'], ['value']),
  commandVariable('command_variable', ['value'], ['value']);

  const VaultKind(this.wire, this.fields, this.needed);

  final String wire;
  final List<String> fields;
  final List<String> needed;

  /// Whether a bot fills the item into pages, which needs origins.
  bool get filled => this != commandVariable;
}

/// A vault item as the server lists it: never with its values.
final class VaultItem {
  const VaultItem({
    required this.id,
    required this.name,
    required this.kind,
    this.origins = const [],
    this.username,
    this.cardLast4,
    this.envName,
  });

  factory VaultItem.decode(JsonObject o) => VaultItem(
    id: o.string('id'),
    name: o.string('name'),
    kind: o.oneOf('kind', VaultKind.values, (k) => k.wire),
    origins: o.has('origins') ? o.strings('origins') : const [],
    username: o.optString('username'),
    cardLast4: o.optString('card_last4'),
    envName: o.optString('env_name'),
  );

  final String id;
  final String name;
  final VaultKind kind;
  final List<String> origins;
  final String? username;
  final String? cardLast4;
  final String? envName;
}

/// A value a person typed for the vault. It never prints: toString masks
/// it, and it has no toJson, so jsonEncode refuses it. Only the encoders in
/// this library read it, to put it on the wire.
final class Secret {
  Secret(this._value);

  final String _value;

  bool get isEmpty => _value.isEmpty;

  @override
  String toString() => 'Secret(****)';
}

Map<String, String> _reveal(Map<String, Secret> values) => {
  for (final MapEntry(:key, :value) in values.entries)
    if (!value.isEmpty) key: value._value,
};

/// A vault item as a person writes it. On an update, a value left empty
/// stays as it was.
final class VaultItemInput {
  const VaultItemInput({
    required this.name,
    required this.kind,
    this.origins = const [],
    this.username = '',
    this.envName = '',
    this.values = const {},
  });

  final String name;
  final VaultKind kind;
  final List<String> origins;
  final String username;
  final String envName;
  final Map<String, Secret> values;

  Map<String, Object?> toJson() => {
    'name': name,
    'kind': kind.wire,
    if (kind.filled) 'origins': origins,
    if (kind == VaultKind.login) 'username': username,
    if (kind == VaultKind.commandVariable) 'env_name': envName,
    'values': _reveal(values),
  };

  @override
  String toString() => 'VaultItemInput($name, ${kind.wire})';
}

/// What a person types into a Secure Form.
final class FormAnswer {
  const FormAnswer({
    required this.values,
    required this.save,
    this.username = '',
  });

  final String username;
  final Map<String, Secret> values;

  /// Keep the item in the vault for later tasks.
  final bool save;

  Map<String, Object?> toJson() => {
    if (username.isNotEmpty) 'username': username,
    'values': _reveal(values),
    'save': save,
  };

  @override
  String toString() => 'FormAnswer(save: $save)';
}
