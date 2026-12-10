// The wire types of a bot's channels and the X link, as docs/api.md
// defines them.
library;

import 'wire.dart';

enum ChannelKind {
  slack,
  teams,
  mailbox,
  x;

  static ChannelKind decode(JsonObject o, String key) =>
      o.oneOf(key, values, (k) => k.name);
}

enum ChannelState { ready, failed }

/// Why a channel failed.
enum ChannelProblem {
  credentials('credentials'),
  vaultItem('vault_item'),
  unreachable('unreachable');

  const ChannelProblem(this.wire);

  final String wire;
}

/// decodeChannelState reads a channel's state and its problem, which is
/// present exactly when the state is failed.
(ChannelState, ChannelProblem?) decodeChannelState(JsonObject o) {
  final state = o.oneOf('state', ChannelState.values, (s) => s.name);
  final failed = state == ChannelState.failed;
  if (failed != o.has('problem')) {
    throw ProtocolException('channel state ${state.name} and problem');
  }
  return (
    state,
    failed ? o.oneOf('problem', ChannelProblem.values, (p) => p.wire) : null,
  );
}

/// What a channel connects to: a kind's settings, or a linked X account.
sealed class ChannelSpec {
  const ChannelSpec();

  factory ChannelSpec.decode(JsonObject o) =>
      switch (ChannelKind.decode(o, 'kind')) {
        ChannelKind.slack => SlackSettings(
          appTokenItem: o.string('app_token_item'),
          botTokenItem: o.string('bot_token_item'),
        ),
        ChannelKind.teams => TeamsSettings(
          appId: o.string('app_id'),
          tenantId: o.string('tenant_id'),
          clientSecretItem: o.string('client_secret_item'),
        ),
        ChannelKind.mailbox => MailboxSettings(
          loginItem: o.string('login_item'),
          address: o.string('address'),
          imapHost: o.string('imap_host'),
          imapPort: o.integer('imap_port'),
          smtpHost: o.string('smtp_host'),
          smtpPort: o.integer('smtp_port'),
          folder: o.string('folder'),
        ),
        ChannelKind.x => XAccount(
          userId: o.string('user_id'),
          username: o.string('username'),
        ),
      };

  ChannelKind get kind;
}

/// The settings a person writes. An X account is not one of them: only a
/// link makes or changes it, so no input can carry it.
sealed class ChannelSettings extends ChannelSpec {
  const ChannelSettings();

  Map<String, Object?> toJson();
}

/// A Slack app in Socket Mode: the ids of its app-level token and its bot
/// token, two secure value vault items.
final class SlackSettings extends ChannelSettings {
  const SlackSettings({required this.appTokenItem, required this.botTokenItem});

  final String appTokenItem;
  final String botTokenItem;

  @override
  ChannelKind get kind => ChannelKind.slack;

  @override
  Map<String, Object?> toJson() => {
    'kind': kind.name,
    'app_token_item': appTokenItem,
    'bot_token_item': botTokenItem,
  };
}

/// A single-tenant Bot Framework registration, its client secret a secure
/// value vault item.
final class TeamsSettings extends ChannelSettings {
  const TeamsSettings({
    required this.appId,
    required this.tenantId,
    required this.clientSecretItem,
  });

  final String appId;
  final String tenantId;
  final String clientSecretItem;

  @override
  ChannelKind get kind => ChannelKind.teams;

  @override
  Map<String, Object?> toJson() => {
    'kind': kind.name,
    'app_id': appId,
    'tenant_id': tenantId,
    'client_secret_item': clientSecretItem,
  };
}

/// The bot's own mailbox, signed in to with a login vault item.
final class MailboxSettings extends ChannelSettings {
  const MailboxSettings({
    required this.loginItem,
    required this.address,
    required this.imapHost,
    required this.imapPort,
    required this.smtpHost,
    required this.smtpPort,
    required this.folder,
  });

  final String loginItem;
  final String address;
  final String imapHost;
  final int imapPort;
  final String smtpHost;
  final int smtpPort;
  final String folder;

  @override
  ChannelKind get kind => ChannelKind.mailbox;

  @override
  Map<String, Object?> toJson() => {
    'kind': kind.name,
    'login_item': loginItem,
    'address': address,
    'imap_host': imapHost,
    'imap_port': imapPort,
    'smtp_host': smtpHost,
    'smtp_port': smtpPort,
    'folder': folder,
  };
}

/// The person's linked X account.
final class XAccount extends ChannelSpec {
  const XAccount({required this.userId, required this.username});

  final String userId;
  final String username;

  @override
  ChannelKind get kind => ChannelKind.x;
}

final class Channel {
  const Channel({
    required this.id,
    required this.botId,
    required this.spec,
    required this.enabled,
    required this.state,
    this.problem,
  });

  factory Channel.decode(JsonObject o) {
    final (state, problem) = decodeChannelState(o);
    return Channel(
      id: o.string('id'),
      botId: o.string('bot_id'),
      spec: ChannelSpec.decode(o.object('spec')),
      enabled: o.flag('enabled'),
      state: state,
      problem: problem,
    );
  }

  final String id;
  final String botId;
  final ChannelSpec spec;
  final bool enabled;
  final ChannelState state;

  /// Why the channel failed; null while it is ready.
  final ChannelProblem? problem;

  ChannelKind get kind => spec.kind;

  /// withState is the channel moved to state, with problem.
  Channel withState(ChannelState state, ChannelProblem? problem) => Channel(
    id: id,
    botId: botId,
    spec: spec,
    enabled: enabled,
    state: state,
    problem: problem,
  );
}

/// The body of a channel's create and update.
final class ChannelInput {
  const ChannelInput(this.spec, {required this.enabled});

  final ChannelSettings spec;
  final bool enabled;

  Map<String, Object?> toJson() => {'spec': spec.toJson(), 'enabled': enabled};
}
