import 'dart:async';

import 'package:material_ui/material_ui.dart';

import '../api/api.dart';
import 'act.dart';
import 'loaded.dart';
import 'secret_fields.dart';

/// VaultScreen lists the vault's items and writes new values into them. No
/// answer carries a value, so the screen never shows one back.
class VaultScreen extends StatefulWidget {
  const VaultScreen({super.key, required this.vault});

  final VaultApi vault;

  @override
  State<VaultScreen> createState() => _VaultScreenState();
}

class _VaultScreenState extends State<VaultScreen> {
  final _items = Loaded<List<VaultItem>>();

  @override
  void initState() {
    super.initState();
    unawaited(_load());
  }

  Future<void> _load() => _items.read(
    widget.vault.vaultItems,
    () => mounted ? setState(() {}) : null,
  );

  Future<void> _edit([VaultItem? item]) async {
    final saved = await showDialog<bool>(
      context: context,
      builder: (_) => VaultItemDialog(vault: widget.vault, item: item),
    );
    if (saved ?? false) {
      await _load();
    }
  }

  Future<void> _delete(VaultItem item) async {
    if (await confirmDelete(context, item.name) && mounted) {
      await act(
        context,
        () => widget.vault.deleteVaultItem(item.id),
        'Could not delete ${item.name}',
      );
      await _load();
    }
  }

  @override
  Widget build(BuildContext context) => Scaffold(
    appBar: AppBar(title: const Text('Vault')),
    floatingActionButton: FloatingActionButton.extended(
      onPressed: _items.data == null ? null : _edit,
      icon: const Icon(Icons.add),
      label: const Text('New item'),
    ),
    body: LoadedView(
      loaded: _items,
      retry: _load,
      builder: (items) => items.isEmpty
          ? const Center(child: Text('The vault is empty.'))
          : ListView(
              children: [
                for (final item in items)
                  ListTile(
                    title: Text(item.name),
                    subtitle: Text(_describe(item)),
                    onTap: () => _edit(item),
                    trailing: IconButton(
                      tooltip: 'Delete ${item.name}',
                      icon: const Icon(Icons.delete_outline),
                      onPressed: () => _delete(item),
                    ),
                  ),
              ],
            ),
    ),
  );

  static String _describe(VaultItem item) => [
    kindLabel(item.kind),
    ?item.username,
    if (item.cardLast4 case final last4?) 'ending $last4',
    ?item.envName,
    ...item.origins,
  ].join(' · ');
}

String kindLabel(VaultKind kind) => switch (kind) {
  VaultKind.login => 'Login',
  VaultKind.card => 'Payment card',
  VaultKind.contact => 'Contact',
  VaultKind.secureValue => 'Secure value',
  VaultKind.commandVariable => 'Command variable',
};

/// VaultItemDialog creates an item, or updates one. Values are write-only:
/// on an update the value fields start empty, and an empty one keeps the
/// saved value. It answers true once the server has saved the item.
class VaultItemDialog extends StatefulWidget {
  const VaultItemDialog({super.key, required this.vault, this.item});

  final VaultApi vault;
  final VaultItem? item;

  @override
  State<VaultItemDialog> createState() => _VaultItemDialogState();
}

class _VaultItemDialogState extends State<VaultItemDialog> {
  late final _name = TextEditingController(text: widget.item?.name);
  late final _origins = TextEditingController(
    text: widget.item?.origins.join('\n'),
  );
  late final _username = TextEditingController(text: widget.item?.username);
  late final _envName = TextEditingController(text: widget.item?.envName);
  late VaultKind _kind = widget.item?.kind ?? VaultKind.login;
  late SecretFields _values = SecretFields(_kind);
  var _busy = false;
  String? _error;

  bool get _updating => widget.item != null;

  @override
  void dispose() {
    for (final c in [_name, _origins, _username, _envName]) {
      c.dispose();
    }
    _values.dispose();
    super.dispose();
  }

  void _setKind(VaultKind kind) {
    _values.dispose();
    setState(() {
      _kind = kind;
      _values = SecretFields(kind);
    });
  }

  Future<void> _save() async {
    final input = VaultItemInput(
      name: _name.text,
      kind: _kind,
      origins: [
        for (final line in _origins.text.split('\n'))
          if (line.trim().isNotEmpty) line.trim(),
      ],
      username: _username.text,
      envName: _envName.text,
      values: _values.take(),
    );
    setState(() {
      _busy = true;
      _error = null;
    });
    try {
      final item = widget.item;
      if (item == null) {
        await widget.vault.createVaultItem(input);
      } else {
        await widget.vault.updateVaultItem(item.id, input);
      }
      if (mounted) {
        Navigator.of(context).pop(true);
      }
    } on Exception catch (e) {
      // The server's messages never quote a value; the fields were emptied
      // when they were sent, so the person types them again.
      if (mounted) {
        setState(() {
          _busy = false;
          _error = e.toString();
        });
      }
    }
  }

  @override
  Widget build(BuildContext context) => AlertDialog(
    title: Text(_updating ? 'Edit ${widget.item!.name}' : 'New vault item'),
    content: SizedBox(
      width: 440,
      child: SingleChildScrollView(
        child: Column(
          mainAxisSize: MainAxisSize.min,
          crossAxisAlignment: CrossAxisAlignment.stretch,
          children: [
            DropdownButtonFormField<VaultKind>(
              initialValue: _kind,
              decoration: const InputDecoration(labelText: 'Kind'),
              items: [
                for (final k in VaultKind.values)
                  DropdownMenuItem(value: k, child: Text(kindLabel(k))),
              ],
              onChanged: _updating ? null : (k) => _setKind(k ?? _kind),
            ),
            TextField(
              controller: _name,
              decoration: const InputDecoration(labelText: 'Name'),
            ),
            if (_kind.filled)
              TextField(
                controller: _origins,
                minLines: 1,
                maxLines: 4,
                autocorrect: false,
                decoration: const InputDecoration(
                  labelText: 'Origins, one per line',
                  helperText: 'Such as https://shop.example.com',
                ),
              ),
            if (_kind == VaultKind.login)
              TextField(
                controller: _username,
                autocorrect: false,
                decoration: const InputDecoration(labelText: 'Username'),
              ),
            if (_kind == VaultKind.commandVariable)
              TextField(
                controller: _envName,
                autocorrect: false,
                decoration: const InputDecoration(
                  labelText: 'Environment variable, such as API_KEY',
                ),
              ),
            ..._values.fields(
              onChanged: () => setState(() {}),
              onUpdate: _updating,
            ),
            if (_error case final error?)
              Padding(
                padding: const EdgeInsets.only(top: 12),
                child: Text(
                  error,
                  style: TextStyle(color: Theme.of(context).colorScheme.error),
                ),
              ),
          ],
        ),
      ),
    ),
    actions: [
      TextButton(
        onPressed: () => Navigator.of(context).pop(false),
        child: const Text('Cancel'),
      ),
      FilledButton(
        onPressed: _busy || !(_updating || _values.complete) ? null : _save,
        child: const Text('Save'),
      ),
    ],
  );
}
