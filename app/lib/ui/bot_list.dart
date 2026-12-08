import 'package:material_ui/material_ui.dart';

import '../api/api.dart';

/// BotListScreen lists the caller's bots and creates new ones.
class BotListScreen extends StatefulWidget {
  const BotListScreen({
    super.key,
    required this.bots,
    required this.openBot,
    required this.signOut,
  });

  final BotsApi bots;
  final void Function(Bot bot) openBot;
  final Future<void> Function() signOut;

  @override
  State<BotListScreen> createState() => _BotListScreenState();
}

class _BotListScreenState extends State<BotListScreen> {
  List<Bot>? _bots;
  String? _error;

  @override
  void initState() {
    super.initState();
    _load();
  }

  Future<void> _load() async {
    setState(() => _error = null);
    try {
      final bots = await widget.bots.bots();
      if (mounted) {
        setState(() => _bots = bots);
      }
    } on Exception catch (e) {
      if (mounted) {
        setState(() => _error = e.toString());
      }
    }
  }

  Future<void> _create() async {
    final bot = await showDialog<Bot>(
      context: context,
      builder: (_) => _CreateBotDialog(bots: widget.bots),
    );
    if (bot != null && mounted) {
      setState(() => _bots = [...?_bots, bot]);
    }
  }

  Future<void> _signOut() async {
    try {
      await widget.signOut();
    } on Exception catch (e) {
      if (mounted) {
        ScaffoldMessenger.of(context)
            .showSnackBar(SnackBar(content: Text('Could not sign out: $e')));
      }
    }
  }

  @override
  Widget build(BuildContext context) => Scaffold(
    appBar: AppBar(
      title: const Text('Bots'),
      actions: [
        IconButton(
          tooltip: 'Sign out',
          icon: const Icon(Icons.logout),
          onPressed: _signOut,
        ),
      ],
    ),
    floatingActionButton: FloatingActionButton.extended(
      onPressed: _bots == null ? null : _create,
      icon: const Icon(Icons.add),
      label: const Text('New bot'),
    ),
    body: switch ((_bots, _error)) {
      (_, final String error) => Center(
        child: Column(
          mainAxisSize: MainAxisSize.min,
          children: [
            Text(error),
            TextButton(onPressed: _load, child: const Text('Retry')),
          ],
        ),
      ),
      (null, _) => const Center(child: CircularProgressIndicator()),
      (final List<Bot> bots, _) when bots.isEmpty => const Center(
        child: Text('No bots yet. Create one to start.'),
      ),
      (final List<Bot> bots, _) => ListView(
        children: [
          for (final bot in bots)
            ListTile(
              title: Text(bot.name),
              subtitle: Text(bot.model.toString()),
              trailing: bot.status == BotStatus.archived
                  ? const Chip(label: Text('Archived'))
                  : null,
              onTap: () => widget.openBot(bot),
            ),
        ],
      ),
    },
  );
}

class _CreateBotDialog extends StatefulWidget {
  const _CreateBotDialog({required this.bots});

  final BotsApi bots;

  @override
  State<_CreateBotDialog> createState() => _CreateBotDialogState();
}

class _CreateBotDialogState extends State<_CreateBotDialog> {
  final _name = TextEditingController();
  final _instructions = TextEditingController();
  late final Future<List<ModelRef>> _models = widget.bots.models();
  ModelRef? _model;
  var _busy = false;
  String? _error;

  @override
  void dispose() {
    _name.dispose();
    _instructions.dispose();
    super.dispose();
  }

  Future<void> _create(ModelRef model) async {
    setState(() {
      _busy = true;
      _error = null;
    });
    try {
      final bot = await widget.bots.createBot(
        BotSettings(
          name: _name.text,
          model: model,
          instructions: _instructions.text,
        ),
      );
      if (mounted) {
        Navigator.of(context).pop(bot);
      }
    } on Exception catch (e) {
      if (mounted) {
        setState(() {
          _busy = false;
          _error = e.toString();
        });
      }
    }
  }

  @override
  Widget build(BuildContext context) => FutureBuilder(
    future: _models,
    builder: (context, snapshot) {
      final models = snapshot.data;
      final model = _model ?? models?.firstOrNull;
      return AlertDialog(
        title: const Text('New bot'),
        content: SizedBox(
          width: 400,
          child: Column(
            mainAxisSize: MainAxisSize.min,
            crossAxisAlignment: CrossAxisAlignment.stretch,
            children: [
              TextField(
                controller: _name,
                decoration: const InputDecoration(labelText: 'Name'),
              ),
              if (snapshot.error case final error?)
                Text('Cannot load the models: $error')
              else if (models == null)
                const LinearProgressIndicator()
              else if (models.isEmpty)
                const Text('This server offers no models.')
              else
                DropdownButtonFormField<ModelRef>(
                  initialValue: model,
                  isExpanded: true,
                  decoration: const InputDecoration(labelText: 'Model'),
                  items: [
                    for (final m in models)
                      DropdownMenuItem(value: m, child: Text(m.toString())),
                  ],
                  onChanged: (m) => setState(() => _model = m),
                ),
              TextField(
                controller: _instructions,
                minLines: 2,
                maxLines: 6,
                decoration: const InputDecoration(labelText: 'Instructions'),
              ),
              if (_error case final error?)
                Padding(
                  padding: const EdgeInsets.only(top: 12),
                  child: Text(
                    error,
                    style: TextStyle(
                      color: Theme.of(context).colorScheme.error,
                    ),
                  ),
                ),
            ],
          ),
        ),
        actions: [
          TextButton(
            onPressed: () => Navigator.of(context).pop(),
            child: const Text('Cancel'),
          ),
          FilledButton(
            onPressed: _busy || model == null ? null : () => _create(model),
            child: const Text('Create'),
          ),
        ],
      );
    },
  );
}
