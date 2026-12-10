// The wire types of teams, Team Bots and single sign-on, as the Teams
// section of docs/api.md defines them.
library;

import 'wire.dart';

/// The signed-in account, from GET /v1/me.
final class Account {
  const Account({
    required this.id,
    required this.email,
    required this.name,
    required this.admin,
  });

  factory Account.decode(JsonObject o) => Account(
    id: o.string('id'),
    email: o.string('email'),
    name: o.string('name'),
    admin: switch (o.string('role')) {
      'admin' => true,
      'member' => false,
      final other => throw ProtocolException('account role $other'),
    },
  );

  final String id;
  final String email;
  final String name;

  /// Whether the account is the instance admin, who creates teams and sets
  /// their sign-in providers.
  final bool admin;
}

/// An account's role in its team, from the most to the least trusted.
enum TeamRole { owner, manager, member }

/// Which destinations a team's computers reach.
enum NetworkMode {
  allowAll('allow_all'),
  denyListed('deny_listed'),
  defaultsAndAllowlist('defaults_and_allowlist'),
  allowlistOnly('allowlist_only');

  const NetworkMode(this.wire);

  final String wire;
}

/// The policy fields an invalid answer names.
abstract final class PolicyField {
  static const mode = 'network.mode';
  static const rules = 'network.rules';
  static const messagesDays = 'retention.messages_days';
  static const computersDays = 'retention.computers_days';
}

final class NetworkPolicy {
  const NetworkPolicy(this.mode, [this.rules = const []]);

  factory NetworkPolicy.decode(JsonObject o) => NetworkPolicy(
    o.oneOf('mode', NetworkMode.values, (m) => m.wire),
    o.has('rules') ? o.strings('rules') : const [],
  );

  final NetworkMode mode;
  final List<String> rules;

  Map<String, Object?> toJson() => {'mode': mode.wire, 'rules': rules};

  @override
  bool operator ==(Object other) =>
      other is NetworkPolicy &&
      other.mode == mode &&
      _sameRules(other.rules, rules);

  static bool _sameRules(List<String> a, List<String> b) {
    if (a.length != b.length) {
      return false;
    }
    for (var i = 0; i < a.length; i++) {
      if (a[i] != b[i]) {
        return false;
      }
    }
    return true;
  }

  @override
  int get hashCode => Object.hash(mode, Object.hashAll(rules));
}

/// How many days a team keeps messages and idle computers; 0 keeps them.
final class Retention {
  const Retention({this.messagesDays = 0, this.computersDays = 0});

  factory Retention.decode(JsonObject o) => Retention(
    messagesDays: o.integer('messages_days'),
    computersDays: o.integer('computers_days'),
  );

  final int messagesDays;
  final int computersDays;

  Map<String, Object?> toJson() => {
    'messages_days': messagesDays,
    'computers_days': computersDays,
  };

  @override
  bool operator ==(Object other) =>
      other is Retention &&
      other.messagesDays == messagesDays &&
      other.computersDays == computersDays;

  @override
  int get hashCode => Object.hash(messagesDays, computersDays);
}

final class TeamPolicy {
  const TeamPolicy({
    this.network = const NetworkPolicy(NetworkMode.allowAll),
    this.rootCommands = false,
    this.retention = const Retention(),
    this.actionRecording = false,
  });

  factory TeamPolicy.decode(JsonObject o) => TeamPolicy(
    network: NetworkPolicy.decode(o.object('network')),
    rootCommands: o.flag('root_commands'),
    retention: Retention.decode(o.object('retention')),
    actionRecording: o.flag('action_recording'),
  );

  final NetworkPolicy network;

  /// Whether the team's bots may ask to run shell commands as root.
  final bool rootCommands;
  final Retention retention;

  /// Whether a record of every tool call goes to the operator's collector.
  final bool actionRecording;

  Map<String, Object?> toJson() => {
    'network': network.toJson(),
    'root_commands': rootCommands,
    'retention': retention.toJson(),
    'action_recording': actionRecording,
  };
}

final class Team {
  const Team({
    required this.id,
    required this.name,
    required this.policy,
    required this.createdAt,
  });

  factory Team.decode(JsonObject o) => Team(
    id: o.string('id'),
    name: o.string('name'),
    policy: TeamPolicy.decode(o.object('policy')),
    createdAt: o.time('created_at'),
  );

  final String id;
  final String name;
  final TeamPolicy policy;
  final DateTime createdAt;
}

/// A team as GET /v1/teams lists it for the instance admin: who it is and
/// whether it has a sign-in provider, and nothing of its members or data.
final class TeamSummary {
  const TeamSummary({
    required this.id,
    required this.name,
    required this.hasSsoProvider,
  });

  factory TeamSummary.decode(JsonObject o) => TeamSummary(
    id: o.string('id'),
    name: o.string('name'),
    hasSsoProvider: o.flag('has_sso_provider'),
  );

  final String id;
  final String name;
  final bool hasSsoProvider;
}

final class Member {
  const Member({
    required this.accountId,
    required this.email,
    required this.name,
    required this.role,
    required this.since,
  });

  factory Member.decode(JsonObject o) => Member(
    accountId: o.string('account_id'),
    email: o.string('email'),
    name: o.string('name'),
    role: o.oneOf('role', TeamRole.values, (r) => r.name),
    since: o.time('since'),
  );

  final String accountId;
  final String email;
  final String name;
  final TeamRole role;
  final DateTime since;
}

/// The caller's team and its place there, from GET /v1/team.
final class TeamView {
  const TeamView(this.team, this.membership);

  factory TeamView.decode(JsonObject o) => TeamView(
    Team.decode(o.object('team')),
    Member.decode(o.object('membership')),
  );

  final Team team;
  final Member membership;
}

/// An invite to make: onto the server, or into the caller's team with
/// teamRole, which only places an instance member.
final class InviteInput {
  const InviteInput({this.email = '', this.teamRole});

  final String email;
  final TeamRole? teamRole;

  Map<String, Object?> toJson() => {
    if (email.isNotEmpty) 'email': email,
    'role': 'member',
    'team_role': ?teamRole?.name,
  };
}

/// An invite as POST /v1/invites answers it, the only answer that holds
/// its code.
final class Invite {
  const Invite({
    required this.id,
    required this.code,
    required this.expiresAt,
    this.email,
    this.teamRole,
  });

  factory Invite.decode(JsonObject o) => Invite(
    id: o.string('id'),
    code: o.string('code'),
    expiresAt: o.time('expires_at'),
    email: o.optString('email'),
    teamRole: o.has('team_role')
        ? o.oneOf('team_role', TeamRole.values, (r) => r.name)
        : null,
  );

  final String id;
  final String code;
  final DateTime expiresAt;
  final String? email;
  final TeamRole? teamRole;
}

/// A team's OpenID Connect provider as PUT /v1/teams/{id}/sso answers it;
/// the client secret never comes back.
final class SsoProvider {
  const SsoProvider({
    required this.teamId,
    required this.issuer,
    required this.clientId,
    required this.emailDomain,
  });

  factory SsoProvider.decode(JsonObject o) => SsoProvider(
    teamId: o.string('team_id'),
    issuer: o.string('issuer'),
    clientId: o.string('client_id'),
    emailDomain: o.string('email_domain'),
  );

  final String teamId;
  final String issuer;
  final String clientId;
  final String emailDomain;
}

/// What the instance admin sets of a team's provider. An empty
/// clientSecret keeps the one stored.
final class SsoProviderInput {
  const SsoProviderInput({
    required this.issuer,
    required this.clientId,
    required this.clientSecret,
    required this.emailDomain,
  });

  final String issuer;
  final String clientId;
  final String clientSecret;
  final String emailDomain;

  Map<String, Object?> toJson() => {
    'issuer': issuer,
    'client_id': clientId,
    'client_secret': clientSecret,
    'email_domain': emailDomain,
  };

  // The secret is a credential: nothing that prints the input shows it.
  @override
  String toString() => 'SsoProviderInput($issuer, $clientId, $emailDomain)';
}

/// Where the provider sends the browser back: the web client, or the
/// native app's dalbang://sso link.
enum SsoReturnTo { web, app }

/// AuditEvent is one entry of a team's audit log. Its payload stays raw:
/// the screen shows what happened, by whom and when.
final class AuditEvent {
  const AuditEvent({
    required this.seq,
    required this.kind,
    required this.time,
    required this.actor,
  });

  factory AuditEvent.decode(JsonObject o) => AuditEvent(
    seq: o.integer('seq'),
    kind: o.string('kind'),
    time: o.time('time'),
    actor: o.string('actor'),
  );

  final int seq;
  final String kind;
  final DateTime time;

  /// Who did it, as `account/<id>` or `instance`.
  final String actor;
}
