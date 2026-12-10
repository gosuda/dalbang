import 'dart:async';

import 'package:material_ui/material_ui.dart';

import '../api/api.dart';
import '../state/workspace.dart';
import 'act.dart';
import 'loaded.dart';

/// McpScreen lists the account's MCP servers with their tools, adds,
/// edits, enables and deletes them, and signs in to those that need it.
class McpScreen extends StatefulWidget {
  const McpScreen({super.key, required this.workspace});

  /// The workspace, which opens sign-ins and shows every chat's sign-in
  /// banner.
  final Workspace workspace;

  @override
  State<McpScreen> createState() => _McpScreenState();
}

class _McpScreenState extends State<McpScreen> {
  final _list = Loaded<List<McpServer>>();

  Api get _api => widget.workspace.api;

  @override
  void initState() {
    super.initState();
    unawaited(_load());
  }

  Future<void> _load() =>
      _list.read(_api.mcpServers, () => mounted ? setState(() {}) : null);

  Future<void> _connect(
    Future<McpConnection> Function() call, {
    required bool signIn,
    required String failure,
  }) async {
    await act(
      context,
      () => widget.workspace.connectMcp(call, signIn: signIn),
      failure,
    );
    await _load();
  }

  Future<void> _edit([McpServer? server]) async {
    final input = await showDialog<McpServerInput>(
      context: context,
      builder: (_) => McpServerDialog(vault: _api, server: server),
    );
    if (input == null) {
      return;
    }
    final signIn = input.auth is OAuthAuth;
    await _connect(
      () => server == null
          ? _api.createMcpServer(input)
          : _api.updateMcpServer(server.id, input),
      signIn: signIn,
      failure: 'Could not save ${input.name}',
    );
  }

  Future<void> _delete(McpServer server) async {
    if (await confirmDelete(context, server.name) && mounted) {
      await act(
        context,
        () => _api.deleteMcpServer(server.id),
        'Could not delete ${server.name}',
      );
      await _load();
      await widget.workspace.readMcpServers();
    }
  }

  @override
  Widget build(BuildContext context) => Scaffold(
    appBar: AppBar(title: const Text('MCP servers')),
    floatingActionButton: FloatingActionButton.extended(
      onPressed: _list.data == null ? null : _edit,
      icon: const Icon(Icons.add),
      label: const Text('Add server'),
    ),
    body: LoadedView(
      loaded: _list,
      retry: _load,
      builder: (servers) => ListView(
        padding: const EdgeInsets.fromLTRB(12, 12, 12, 88),
        children: [
          const Padding(
            padding: EdgeInsets.all(4),
            child: Text(
              'Every call to a tool goes through your approval rules. What '
              'a server answers is outside content: a turn that reads it '
              'asks before reaching the network.',
            ),
          ),
          if (servers.isEmpty)
            const Padding(
              padding: EdgeInsets.all(16),
              child: Text('No MCP servers yet.'),
            ),
          for (final server in servers) _card(server),
        ],
      ),
    ),
  );

  Widget _card(McpServer server) {
    final theme = Theme.of(context);
    return Card(
      child: Padding(
        padding: const EdgeInsets.all(12),
        child: Column(
          crossAxisAlignment: CrossAxisAlignment.start,
          children: [
            SwitchListTile(
              contentPadding: EdgeInsets.zero,
              title: Text(server.name),
              subtitle: Text(transportText(server.transport)),
              value: server.enabled,
              onChanged: (enabled) => _connect(
                () => _api.updateMcpServer(
                  server.id,
                  server.withEnabled(enabled),
                ),
                signIn: false,
                failure: 'Could not change ${server.name}',
              ),
            ),
            Text(
              switch (server.state) {
                McpState.ready => 'Ready',
                McpState.needsSignIn => 'Needs you to sign in',
                McpState.failed => 'Failed: ${server.problem ?? ''}',
              },
              style: server.state == McpState.ready
                  ? null
                  : TextStyle(color: theme.colorScheme.error),
            ),
            ExpansionTile(
              tilePadding: EdgeInsets.zero,
              title: Text('Tools (${server.tools.length})'),
              children: [
                for (final tool in server.tools)
                  ListTile(
                    title: Text(tool.name),
                    subtitle: Text(
                      [
                        effectText(tool.effect),
                        if (tool.description.isNotEmpty) tool.description,
                      ].join('\n'),
                    ),
                  ),
              ],
            ),
            Wrap(
              spacing: 8,
              children: [
                TextButton(
                  onPressed: () => _connect(
                    () => _api.connectMcpServer(server.id),
                    signIn: server.auth is OAuthAuth,
                    failure: 'Could not connect ${server.name}',
                  ),
                  child: Text(
                    server.state == McpState.needsSignIn
                        ? 'Sign in'
                        : 'Connect again',
                  ),
                ),
                Tooltip(
                  message: 'Edit ${server.name}',
                  child: TextButton(
                    onPressed: () => _edit(server),
                    child: const Text('Edit'),
                  ),
                ),
                Tooltip(
                  message: 'Delete ${server.name}',
                  child: TextButton(
                    onPressed: () => _delete(server),
                    child: const Text('Delete'),
                  ),
                ),
              ],
            ),
          ],
        ),
      ),
    );
  }
}

String transportText(McpTransport transport) => switch (transport) {
  RemoteTransport(kind: RemoteKind.streamableHttp, :final url) =>
    'Streamable HTTP: $url',
  RemoteTransport(kind: RemoteKind.sse, :final url) => 'SSE: $url',
  StdioTransport(:final command) => 'On your computer: ${command.join(' ')}',
};

/// effectText says what a tool's effect class means for its calls.
String effectText(Effect effect) => switch (effect) {
  Effect.read => 'Read: it only reads',
  Effect.write => 'Write: it changes only its own world',
  Effect.external =>
    'External: it reaches outside the server, and a tainted turn asks first',
  Effect.gated => 'Gated: every call asks first',
};

enum _TransportChoice {
  streamableHttp('Streamable HTTP'),
  sse('SSE'),
  stdio('Program on your computer (stdio)');

  const _TransportChoice(this.label);

  final String label;
}

enum _AuthChoice {
  none('None'),
  bearer('Bearer token from the vault'),
  oauth('OAuth sign-in');

  const _AuthChoice(this.label);

  final String label;
}

/// McpServerDialog writes a server's settings, and answers them.
class McpServerDialog extends StatefulWidget {
  const McpServerDialog({super.key, required this.vault, this.server});

  /// The vault, whose secure values a bearer token comes from.
  final VaultApi vault;
  final McpServer? server;

  @override
  State<McpServerDialog> createState() => _McpServerDialogState();
}

class _McpServerDialogState extends State<McpServerDialog> {
  late final _name = TextEditingController(text: widget.server?.name);
  late final _url = TextEditingController(
    text: switch (widget.server?.transport) {
      RemoteTransport(:final url) => url,
      _ => '',
    },
  );
  late final _command = TextEditingController(
    text: switch (widget.server?.transport) {
      StdioTransport(:final command) => command.join('\n'),
      _ => '',
    },
  );
  late final _scopes = TextEditingController(
    text: switch (widget.server?.auth) {
      OAuthAuth(:final scopes) => scopes.join(' '),
      _ => '',
    },
  );
  late var _transport = switch (widget.server?.transport) {
    RemoteTransport(kind: RemoteKind.sse) => _TransportChoice.sse,
    StdioTransport() => _TransportChoice.stdio,
    _ => _TransportChoice.streamableHttp,
  };
  late var _auth = switch (widget.server?.auth) {
    BearerAuth() => _AuthChoice.bearer,
    OAuthAuth() => _AuthChoice.oauth,
    _ => _AuthChoice.none,
  };
  late String? _tokenItem = switch (widget.server?.auth) {
    BearerAuth(:final tokenItem) => tokenItem,
    _ => null,
  };
  late var _enabled = widget.server?.enabled ?? true;
  final _tokens = Loaded<List<VaultItem>>();

  @override
  void initState() {
    super.initState();
    unawaited(
      _tokens.read(
        () async => [
          for (final item in await widget.vault.vaultItems())
            if (item.kind == VaultKind.secureValue) item,
        ],
        () => mounted ? setState(() {}) : null,
      ),
    );
  }

  @override
  void dispose() {
    for (final c in [_name, _url, _command, _scopes]) {
      c.dispose();
    }
    super.dispose();
  }

  static List<String> _words(String text, Pattern by) => [
    for (final w in text.split(by))
      if (w.trim().isNotEmpty) w.trim(),
  ];

  McpServerInput _input() {
    final stdio = _transport == _TransportChoice.stdio;
    return McpServerInput(
      name: _name.text.trim(),
      transport: switch (_transport) {
        _TransportChoice.streamableHttp => RemoteTransport(
          RemoteKind.streamableHttp,
          _url.text.trim(),
        ),
        _TransportChoice.sse => RemoteTransport(
          RemoteKind.sse,
          _url.text.trim(),
        ),
        _TransportChoice.stdio => StdioTransport(_words(_command.text, '\n')),
      },
      // A stdio server takes no auth.
      auth: switch (stdio ? _AuthChoice.none : _auth) {
        _AuthChoice.none => const NoAuth(),
        _AuthChoice.bearer => BearerAuth(_tokenItem ?? ''),
        _AuthChoice.oauth => OAuthAuth(_words(_scopes.text, RegExp(r'\s'))),
      },
      enabled: _enabled,
    );
  }

  @override
  Widget build(BuildContext context) {
    final stdio = _transport == _TransportChoice.stdio;
    return AlertDialog(
      title: Text(
        widget.server == null
            ? 'Add MCP server'
            : 'Edit ${widget.server!.name}',
      ),
      content: SizedBox(
        width: 460,
        child: SingleChildScrollView(
          child: Column(
            mainAxisSize: MainAxisSize.min,
            crossAxisAlignment: CrossAxisAlignment.stretch,
            children: [
              TextField(
                controller: _name,
                autocorrect: false,
                decoration: const InputDecoration(
                  labelText: 'Name',
                  helperText: '1 to 16 lowercase letters and digits',
                ),
              ),
              DropdownButtonFormField<_TransportChoice>(
                initialValue: _transport,
                isExpanded: true,
                decoration: const InputDecoration(labelText: 'Transport'),
                items: [
                  for (final t in _TransportChoice.values)
                    DropdownMenuItem(value: t, child: Text(t.label)),
                ],
                onChanged: (t) => setState(() => _transport = t ?? _transport),
              ),
              if (stdio)
                TextField(
                  controller: _command,
                  minLines: 2,
                  maxLines: 8,
                  autocorrect: false,
                  decoration: const InputDecoration(
                    labelText: 'Command, one argument per line',
                    helperText: 'Run on your computer without a shell',
                  ),
                )
              else ...[
                TextField(
                  controller: _url,
                  autocorrect: false,
                  keyboardType: TextInputType.url,
                  decoration: const InputDecoration(
                    labelText: 'Server address (https)',
                  ),
                ),
                DropdownButtonFormField<_AuthChoice>(
                  initialValue: _auth,
                  isExpanded: true,
                  decoration: const InputDecoration(labelText: 'Sign-in'),
                  items: [
                    for (final a in _AuthChoice.values)
                      DropdownMenuItem(value: a, child: Text(a.label)),
                  ],
                  onChanged: (a) => setState(() => _auth = a ?? _auth),
                ),
                if (_auth == _AuthChoice.bearer) _tokenField(),
                if (_auth == _AuthChoice.oauth)
                  TextField(
                    controller: _scopes,
                    autocorrect: false,
                    decoration: const InputDecoration(
                      labelText: 'Scopes (optional), separated by spaces',
                    ),
                  ),
              ],
              SwitchListTile(
                contentPadding: EdgeInsets.zero,
                title: const Text('Enabled'),
                value: _enabled,
                onChanged: (v) => setState(() => _enabled = v),
              ),
            ],
          ),
        ),
      ),
      actions: [
        TextButton(
          onPressed: () => Navigator.of(context).pop(),
          child: const Text('Cancel'),
        ),
        FilledButton(
          onPressed: () => Navigator.of(context).pop(_input()),
          child: const Text('Save'),
        ),
      ],
    );
  }

  Widget _tokenField() => switch ((_tokens.data, _tokens.error)) {
    (_, final String error) => Text('Cannot load the vault: $error'),
    (null, _) => const LinearProgressIndicator(),
    (final List<VaultItem> items, _) when items.isEmpty => const Text(
      "Save the token as a secure value in the vault first, with the server's "
      'origin among its origins.',
    ),
    (final List<VaultItem> items, _) => DropdownButtonFormField<String>(
      initialValue: items.any((i) => i.id == _tokenItem) ? _tokenItem : null,
      isExpanded: true,
      decoration: const InputDecoration(
        labelText: 'Token',
        helperText: "Sent only to the server's origin; no bot sees it.",
      ),
      items: [
        for (final item in items)
          DropdownMenuItem(value: item.id, child: Text(item.name)),
      ],
      onChanged: (id) => setState(() => _tokenItem = id),
    ),
  };
}
