import 'dart:async';

import 'package:flutter/services.dart';
import 'package:material_ui/material_ui.dart';

import '../api/api.dart';
import '../state/surfaces.dart';
import '../state/workspace.dart';
import 'act.dart';
import 'loaded.dart';

/// The origins a Slack token and a Teams client secret are used at, which
/// their vault items must list.
const slackOrigin = 'https://slack.com';
const teamsOrigin = 'https://login.microsoftonline.com';

/// itemsFor lists the vault items of kind whose origins hold every one of
/// origins: the only items a channel's field can name.
List<VaultItem> itemsFor(
  List<VaultItem> items,
  VaultKind kind,
  Iterable<String> origins,
) => [
  for (final item in items)
    if (item.kind == kind && origins.every(item.origins.contains)) item,
];

/// The heading of each kind's settings.
String _heading(ChannelKind kind) => switch (kind) {
  ChannelKind.slack => 'Slack',
  ChannelKind.teams => 'Microsoft Teams',
  ChannelKind.mailbox => 'Mailbox',
  ChannelKind.x => 'X',
};

/// channelStateText says whether a channel works, with the problem words
/// of a failed one.
String channelStateText(Channel channel) => switch (channel.problem) {
  null => 'Ready',
  final problem => 'Stopped: ${problemWords(problem)}',
};

/// ChannelsScreen shows a bot's channels: Slack, Teams and a mailbox, each
/// added, edited, enabled, tested and deleted here, and the person's X
/// account, which only a link in the browser makes.
class ChannelsScreen extends StatelessWidget {
  const ChannelsScreen({super.key, required this.workspace, required this.bot});

  /// The workspace, which holds the account's channels and opens the X
  /// sign-in.
  final Workspace workspace;
  final Bot bot;

  Api get _api => workspace.api;

  @override
  Widget build(BuildContext context) => ListenableBuilder(
    listenable: workspace,
    builder: (context, _) => Scaffold(
      appBar: AppBar(title: Text('Channels of ${bot.name}')),
      body: switch ((workspace.channels, workspace.channelsError)) {
        (null, final String error) => Center(
          child: Column(
            mainAxisSize: MainAxisSize.min,
            children: [
              Padding(padding: const EdgeInsets.all(12), child: Text(error)),
              TextButton(
                onPressed: workspace.readChannels,
                child: const Text('Retry'),
              ),
            ],
          ),
        ),
        (null, _) => const Center(child: CircularProgressIndicator()),
        (final List<Channel> channels, _) => ListView(
          padding: const EdgeInsets.all(12),
          children: [
            const Padding(
              padding: EdgeInsets.all(4),
              child: Text(
                'A message that reaches a channel starts a task, and what it '
                'carries is outside content: the task asks before it reaches '
                'the network. Replies wait for you as drafts on a card.',
              ),
            ),
            for (final kind in [
              ChannelKind.slack,
              ChannelKind.teams,
              ChannelKind.mailbox,
            ])
              switch (channels
                  .where((c) => c.botId == bot.id && c.kind == kind)
                  .firstOrNull) {
                final channel? && Channel(spec: final ChannelSettings spec) =>
                  _settingsCard(context, channel, spec),
                _ => _addCard(context, kind),
              },
            _xCard(
              context,
              channels.where((c) => c.kind == ChannelKind.x).firstOrNull,
            ),
          ],
        ),
      },
    ),
  );

  Widget _addCard(BuildContext context, ChannelKind kind) => Card(
    child: ListTile(
      title: Text(_heading(kind)),
      subtitle: const Text('Not set up'),
      trailing: Tooltip(
        message: 'Add ${_heading(kind)}',
        child: TextButton(
          onPressed: () => _edit(context, kind),
          child: const Text('Add'),
        ),
      ),
    ),
  );

  Widget _settingsCard(
    BuildContext context,
    Channel channel,
    ChannelSettings spec,
  ) {
    final kind = channel.kind;
    final heading = _heading(kind);
    return Card(
      child: Padding(
        padding: const EdgeInsets.all(12),
        child: Column(
          crossAxisAlignment: CrossAxisAlignment.start,
          children: [
            SwitchListTile(
              contentPadding: EdgeInsets.zero,
              title: Text(heading),
              subtitle: const Text(
                'Enabled: a disabled channel receives nothing',
              ),
              value: channel.enabled,
              onChanged: (enabled) => _save(
                context,
                () => _api.updateChannel(
                  channel.id,
                  ChannelInput(spec, enabled: enabled),
                ),
                'Could not change the $heading channel',
              ),
            ),
            _StateLine(channel),
            if (kind == ChannelKind.teams)
              _EndpointRow(_api.teamsEndpoint(channel.id)),
            _buttons(context, channel, heading, settings: spec),
          ],
        ),
      ),
    );
  }

  Widget _xCard(BuildContext context, Channel? channel) {
    final linkedHere = channel != null && channel.botId == bot.id;
    final spec = channel?.spec;
    final username = spec is XAccount ? spec.username : null;
    final elsewhere = workspace.bots
        ?.where((b) => b.id == channel?.botId)
        .firstOrNull
        ?.name;
    return Card(
      child: Padding(
        padding: const EdgeInsets.all(12),
        child: Column(
          crossAxisAlignment: CrossAxisAlignment.start,
          children: [
            Text('X', style: Theme.of(context).textTheme.titleMedium),
            Text(switch ((channel, linkedHere)) {
              (null, _) =>
                "Link your X account, and your posts that mention this "
                    "server's X account reach ${bot.name}.",
              (_, true) => 'Linked as @$username',
              (_, false) =>
                'Your posts from @$username reach ${elsewhere ?? 'another bot'}. '
                    'Linking here makes ${bot.name} the bot they reach.',
            }),
            if (channel != null && linkedHere) ...[
              _StateLine(channel),
              _buttons(context, channel, 'X'),
            ] else
              Padding(
                padding: const EdgeInsets.only(top: 8),
                child: FilledButton(
                  onPressed: () => act(
                    context,
                    () => workspace.linkX(bot.id),
                    'Could not start the X link',
                  ),
                  child: const Text('Link X account'),
                ),
              ),
          ],
        ),
      ),
    );
  }

  /// _buttons are a channel's Test, then Edit and Delete for one with
  /// settings, or Unlink for the X account, which no edit can change.
  Widget _buttons(
    BuildContext context,
    Channel channel,
    String heading, {
    ChannelSettings? settings,
  }) => Wrap(
    spacing: 8,
    children: [
      Tooltip(
        message: 'Test the $heading channel',
        child: TextButton(
          onPressed: () => _save(
            context,
            () => _api.testChannel(channel.id),
            'Could not test the $heading channel',
          ),
          child: const Text('Test'),
        ),
      ),
      if (settings != null)
        Tooltip(
          message: 'Edit the $heading channel',
          child: TextButton(
            onPressed: () => _edit(context, channel.kind, channel, settings),
            child: const Text('Edit'),
          ),
        ),
      Tooltip(
        message: settings != null
            ? 'Delete the $heading channel'
            : 'Unlink the X account',
        child: TextButton(
          onPressed: () => _delete(context, channel, heading),
          child: Text(settings != null ? 'Delete' : 'Unlink'),
        ),
      ),
    ],
  );

  /// _save runs call, a change or a Test, and keeps the channel it answers.
  Future<void> _save(
    BuildContext context,
    Future<Channel> Function() call,
    String failure,
  ) => act(context, () async => workspace.putChannel(await call()), failure);

  Future<void> _edit(
    BuildContext context,
    ChannelKind kind, [
    Channel? channel,
    ChannelSettings? initial,
  ]) async {
    final spec = await showDialog<ChannelSettings>(
      context: context,
      builder: (_) => ChannelDialog(kind: kind, vault: _api, initial: initial),
    );
    if (spec == null || !context.mounted) {
      return;
    }
    await _save(
      context,
      () => channel == null
          ? _api.createChannel(bot.id, ChannelInput(spec, enabled: true))
          : _api.updateChannel(
              channel.id,
              ChannelInput(spec, enabled: channel.enabled),
            ),
      'Could not save the ${_heading(kind)} channel',
    );
  }

  Future<void> _delete(
    BuildContext context,
    Channel channel,
    String heading,
  ) async {
    final what = channel.spec is XAccount
        ? 'the link of your X account'
        : 'the $heading channel';
    if (await confirmDelete(context, what) && context.mounted) {
      await act(
        context,
        () => _api.deleteChannel(channel.id),
        'Could not delete $what',
      );
      await workspace.readChannels();
    }
  }
}

/// _StateLine says whether the channel works, in the error colour when it
/// does not.
class _StateLine extends StatelessWidget {
  const _StateLine(this.channel);

  final Channel channel;

  @override
  Widget build(BuildContext context) => Text(
    channelStateText(channel),
    style: channel.state == ChannelState.ready
        ? null
        : TextStyle(color: Theme.of(context).colorScheme.error),
  );
}

/// _EndpointRow shows a Teams channel's messaging endpoint, to copy into
/// its Bot Framework registration.
class _EndpointRow extends StatelessWidget {
  const _EndpointRow(this.endpoint);

  final Uri endpoint;

  @override
  Widget build(BuildContext context) => Row(
    children: [
      Expanded(child: SelectableText('Messaging endpoint: $endpoint')),
      IconButton(
        tooltip: 'Copy the messaging endpoint',
        icon: const Icon(Icons.copy),
        onPressed: () => unawaited(
          Clipboard.setData(ClipboardData(text: endpoint.toString())),
        ),
      ),
    ],
  );
}

/// ChannelDialog writes the settings of a Slack, Teams or mailbox channel,
/// and answers them. Its vault pickers list only the items of the kind and
/// origins each field needs, by name.
class ChannelDialog extends StatefulWidget {
  const ChannelDialog({
    super.key,
    required this.kind,
    required this.vault,
    this.initial,
  });

  final ChannelKind kind;
  final VaultApi vault;
  final ChannelSettings? initial;

  @override
  State<ChannelDialog> createState() => _ChannelDialogState();
}

class _ChannelDialogState extends State<ChannelDialog> {
  final _items = Loaded<List<VaultItem>>();
  late final _slack = switch (widget.initial) {
    final SlackSettings s => s,
    _ => null,
  };
  late final _teams = switch (widget.initial) {
    final TeamsSettings s => s,
    _ => null,
  };
  late final _mailbox = switch (widget.initial) {
    final MailboxSettings s => s,
    _ => null,
  };
  late String? _appToken = _slack?.appTokenItem;
  late String? _botToken = _slack?.botTokenItem;
  late String? _secret = _teams?.clientSecretItem;
  late String? _login = _mailbox?.loginItem;
  late final _appId = TextEditingController(text: _teams?.appId);
  late final _tenantId = TextEditingController(text: _teams?.tenantId);
  late final _address = TextEditingController(text: _mailbox?.address);
  late final _imapHost = TextEditingController(text: _mailbox?.imapHost);
  late final _imapPort = TextEditingController(
    text: '${_mailbox?.imapPort ?? 993}',
  );
  late final _smtpHost = TextEditingController(text: _mailbox?.smtpHost);
  late final _smtpPort = TextEditingController(
    text: '${_mailbox?.smtpPort ?? 465}',
  );
  late final _folder = TextEditingController(text: _mailbox?.folder ?? 'INBOX');

  @override
  void initState() {
    super.initState();
    unawaited(
      _items.read(
        widget.vault.vaultItems,
        () => mounted ? setState(() {}) : null,
      ),
    );
  }

  @override
  void dispose() {
    for (final c in [
      _appId,
      _tenantId,
      _address,
      _imapHost,
      _imapPort,
      _smtpHost,
      _smtpPort,
      _folder,
    ]) {
      c.dispose();
    }
    super.dispose();
  }

  /// What c holds as the server keeps it: hosts, addresses and GUIDs are
  /// lowercase, and a value in another case is refused.
  static String _lower(TextEditingController c) => c.text.trim().toLowerCase();

  /// The origins the mailbox's login must list, from the hosts typed; null
  /// while a host is empty.
  List<String>? get _mailOrigins {
    final hosts = [
      for (final c in [_imapHost, _smtpHost]) _lower(c),
    ];
    return hosts.any((h) => h.isEmpty)
        ? null
        : [for (final h in hosts) 'https://$h'];
  }

  /// id when it is one of items, else null.
  static String? _among(List<VaultItem> items, String? id) =>
      items.any((i) => i.id == id) ? id : null;

  /// The settings the dialog holds, or null while a field it needs is
  /// missing.
  ChannelSettings? _settings(List<VaultItem> items) {
    switch (widget.kind) {
      case ChannelKind.slack:
        final usable = itemsFor(items, VaultKind.secureValue, [slackOrigin]);
        final (app, bot) = (
          _among(usable, _appToken),
          _among(usable, _botToken),
        );
        return app == null || bot == null || app == bot
            ? null
            : SlackSettings(appTokenItem: app, botTokenItem: bot);
      case ChannelKind.teams:
        final secret = _among(
          itemsFor(items, VaultKind.secureValue, [teamsOrigin]),
          _secret,
        );
        return secret == null
            ? null
            : TeamsSettings(
                appId: _lower(_appId),
                tenantId: _lower(_tenantId),
                clientSecretItem: secret,
              );
      case ChannelKind.mailbox:
        final origins = _mailOrigins;
        final login = origins == null
            ? null
            : _among(itemsFor(items, VaultKind.login, origins), _login);
        final imapPort = int.tryParse(_imapPort.text.trim());
        final smtpPort = int.tryParse(_smtpPort.text.trim());
        return login == null || imapPort == null || smtpPort == null
            ? null
            : MailboxSettings(
                loginItem: login,
                address: _lower(_address),
                imapHost: _lower(_imapHost),
                imapPort: imapPort,
                smtpHost: _lower(_smtpHost),
                smtpPort: smtpPort,
                folder: _folder.text.trim(),
              );
      case ChannelKind.x:
        return null;
    }
  }

  @override
  Widget build(BuildContext context) {
    final items = _items.data;
    final settings = items == null ? null : _settings(items);
    return AlertDialog(
      title: Text(
        widget.initial == null
            ? 'Add ${_heading(widget.kind)}'
            : 'Edit ${_heading(widget.kind)}',
      ),
      content: SizedBox(
        width: 460,
        child: SingleChildScrollView(
          child: Column(
            mainAxisSize: MainAxisSize.min,
            crossAxisAlignment: CrossAxisAlignment.stretch,
            children: switch ((items, _items.error)) {
              (_, final String error) => [
                Text('Cannot load the vault: $error'),
              ],
              (null, _) => const [LinearProgressIndicator()],
              (final List<VaultItem> items, _) => _fields(items),
            },
          ),
        ),
      ),
      actions: [
        TextButton(
          onPressed: () => Navigator.of(context).pop(),
          child: const Text('Cancel'),
        ),
        FilledButton(
          onPressed: settings == null
              ? null
              : () => Navigator.of(context).pop(settings),
          child: const Text('Save'),
        ),
      ],
    );
  }

  List<Widget> _fields(List<VaultItem> items) => switch (widget.kind) {
    ChannelKind.slack => [
      ..._picker(
        label: 'App-level token',
        helper: 'Opens the Socket Mode connection',
        items: itemsFor(items, VaultKind.secureValue, [slackOrigin]),
        value: _appToken,
        missing:
            'Save the app-level token as a secure value in the vault first, '
            'with $slackOrigin among its origins.',
        onChanged: (id) => setState(() => _appToken = id),
      ),
      ..._picker(
        label: 'Bot token',
        helper: 'Posts the replies you allow',
        items: itemsFor(items, VaultKind.secureValue, [slackOrigin]),
        value: _botToken,
        missing: null,
        onChanged: (id) => setState(() => _botToken = id),
      ),
      if (_appToken != null && _appToken == _botToken)
        const Text('The app-level token and the bot token are two items.'),
    ],
    ChannelKind.teams => [
      _text(_appId, 'App ID', 'The lowercase GUID of the registration'),
      _text(_tenantId, 'Tenant ID', 'The lowercase GUID of your tenant'),
      ..._picker(
        label: 'Client secret',
        helper: 'Traded for a token; no bot sees it',
        items: itemsFor(items, VaultKind.secureValue, [teamsOrigin]),
        value: _secret,
        missing:
            'Save the client secret as a secure value in the vault first, '
            'with $teamsOrigin among its origins.',
        onChanged: (id) => setState(() => _secret = id),
      ),
    ],
    ChannelKind.mailbox => [
      _text(_address, 'Address', "The mailbox's own address"),
      _text(_imapHost, 'IMAP host', 'Read over TLS'),
      _text(_imapPort, 'IMAP port', null, number: true),
      _text(_smtpHost, 'SMTP host', 'Sent over TLS'),
      _text(_smtpPort, 'SMTP port', null, number: true),
      _text(_folder, 'Folder', 'Read for new mail'),
      if (_mailOrigins case final origins?)
        ..._picker(
          label: 'Login',
          helper: 'Signs in to both hosts; no bot sees it',
          items: itemsFor(items, VaultKind.login, origins),
          value: _login,
          missing:
              'Save the mailbox login in the vault first, with '
              '${origins.join(' and ')} among its origins.',
          onChanged: (id) => setState(() => _login = id),
        )
      else
        const Text('Type both hosts to choose the login.'),
    ],
    ChannelKind.x => const [],
  };

  Widget _text(
    TextEditingController controller,
    String label,
    String? helper, {
    bool number = false,
  }) => TextField(
    controller: controller,
    autocorrect: false,
    keyboardType: number ? TextInputType.number : null,
    decoration: InputDecoration(labelText: label, helperText: helper),
    onChanged: (_) => setState(() {}),
  );

  /// _picker chooses a vault item among items by name, or says what to save
  /// first when there is none.
  List<Widget> _picker({
    required String label,
    required String helper,
    required List<VaultItem> items,
    required String? value,
    required String? missing,
    required ValueChanged<String?> onChanged,
  }) {
    if (items.isEmpty) {
      return [if (missing != null) Text(missing)];
    }
    final chosen = _among(items, value);
    return [
      DropdownButtonFormField<String>(
        // A new list of items starts a new field, so a choice the hosts no
        // longer allow is not kept.
        key: ValueKey((label, [for (final i in items) i.id].join(' '))),
        initialValue: chosen,
        isExpanded: true,
        decoration: InputDecoration(labelText: label, helperText: helper),
        items: [
          for (final item in items)
            DropdownMenuItem(value: item.id, child: Text(item.name)),
        ],
        onChanged: onChanged,
      ),
    ];
  }
}
