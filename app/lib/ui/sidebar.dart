import 'package:material_ui/material_ui.dart';

import '../api/api.dart';
import '../state/surfaces.dart';
import '../state/workspace.dart';

/// The places the sidebar opens besides a bot's chat.
enum Place {
  files('Files', Icons.folder_outlined),
  vault('Vault', Icons.lock_outline),
  skills('Skills', Icons.menu_book_outlined),
  mcp('MCP servers', Icons.hub_outlined),
  pages('Pages', Icons.article_outlined),
  team('Team', Icons.groups_outlined),
  settings('Settings', Icons.settings_outlined);

  const Place(this.label, this.icon);

  final String label;
  final IconData icon;
}

/// Sidebar lists the bots with their badges under the computer chip, and
/// opens the files, the vault and the settings.
class Sidebar extends StatelessWidget {
  const Sidebar({
    super.key,
    required this.workspace,
    required this.openBot,
    required this.open,
  });

  final Workspace workspace;
  final void Function(Bot bot) openBot;
  final void Function(Place place) open;

  @override
  Widget build(BuildContext context) => ListenableBuilder(
    listenable: workspace,
    builder: (context, _) {
      final bots = workspace.bots;
      final selected = workspace.selected?.bot.id;
      return Column(
        crossAxisAlignment: CrossAxisAlignment.stretch,
        children: [
          ComputerChipView(workspace: workspace),
          const Divider(height: 1),
          Expanded(
            child: switch ((bots, workspace.botsError)) {
              (_, final Object error) => Center(
                child: Column(
                  mainAxisSize: MainAxisSize.min,
                  children: [
                    Padding(
                      padding: const EdgeInsets.all(12),
                      child: Text('Cannot load the bots: $error'),
                    ),
                    TextButton(
                      onPressed: workspace.loadBots,
                      child: const Text('Retry'),
                    ),
                  ],
                ),
              ),
              (null, _) => const Center(child: CircularProgressIndicator()),
              (final List<Bot> bots, _) when bots.isEmpty => const Padding(
                padding: EdgeInsets.all(16),
                child: Text('No bots yet. Create one to start.'),
              ),
              (final List<Bot> bots, _) => ListView(
                children: [
                  for (final bot in bots)
                    _BotTile(
                      bot: bot,
                      badge: botBadge(
                        workspace.feeds[bot.id]!,
                        unshared: workspace.chatUnshared(bot),
                      ),
                      selected: bot.id == selected,
                      onTap: () => openBot(bot),
                    ),
                ],
              ),
            },
          ),
          Padding(
            padding: const EdgeInsets.all(8),
            child: FilledButton.tonalIcon(
              onPressed: bots == null ? null : () => _create(context),
              icon: const Icon(Icons.add),
              label: const Text('New bot'),
            ),
          ),
          const Divider(height: 1),
          for (final place in Place.values)
            ListTile(
              dense: true,
              leading: Icon(place.icon),
              title: Text(place.label),
              onTap: () => open(place),
            ),
        ],
      );
    },
  );

  Future<void> _create(BuildContext context) async {
    final bot = await showDialog<Bot>(
      context: context,
      builder: (_) => _CreateBotDialog(workspace: workspace),
    );
    if (bot != null) {
      openBot(bot);
    }
  }
}

class _BotTile extends StatelessWidget {
  const _BotTile({
    required this.bot,
    required this.badge,
    required this.selected,
    required this.onTap,
  });

  final Bot bot;
  final BotBadge? badge;
  final bool selected;
  final VoidCallback onTap;

  @override
  Widget build(BuildContext context) {
    final scheme = Theme.of(context).colorScheme;
    final badge = this.badge;
    // The badge sits under the name, not beside it, so a long name or a
    // large text size never squeezes either into the sidebar's width.
    return ListTile(
      selected: selected,
      title: Text(bot.name),
      subtitle: Column(
        crossAxisAlignment: CrossAxisAlignment.start,
        children: [
          Text(
            bot.status == BotStatus.archived
                ? '${bot.model} · Archived'
                : bot.model.toString(),
          ),
          if (badge != null)
            Padding(
              padding: const EdgeInsets.only(top: 4),
              child: Chip(
                label: Text(badge.label),
                visualDensity: VisualDensity.compact,
                backgroundColor: switch (badge) {
                  BotBadge.needsAttention => scheme.tertiaryContainer,
                  BotBadge.failed ||
                  BotBadge.channelFailed => scheme.errorContainer,
                  BotBadge.blocked ||
                  BotBadge.routinePaused => scheme.secondaryContainer,
                  BotBadge.unread => scheme.primaryContainer,
                  BotBadge.archived => scheme.surfaceContainerHighest,
                },
              ),
            ),
        ],
      ),
      onTap: onTap,
    );
  }
}

/// ComputerChipView is the chip of the account's computer, which every bot
/// shares: waking, failed, a warning mark while the server's disk is
/// nearly full, and a policy mark while the team's policy limits it.
class ComputerChipView extends StatelessWidget {
  const ComputerChipView({super.key, required this.workspace});

  final Workspace workspace;

  @override
  Widget build(BuildContext context) {
    final chip = computerChip(
      workspace.computer,
      workspace.server,
      policy: workspace.team?.team.policy,
    );
    final label = chip.label;
    return Padding(
      padding: const EdgeInsets.all(12),
      child: Row(
        children: [
          const Icon(Icons.computer_outlined),
          const SizedBox(width: 8),
          const Expanded(child: Text('Computer')),
          if (label != null)
            Chip(
              label: Text(label),
              avatar: label == 'Waking'
                  ? const SizedBox.square(
                      dimension: 14,
                      child: CircularProgressIndicator(strokeWidth: 2),
                    )
                  : const Icon(Icons.error_outline),
            ),
          if (chip.diskWarning)
            Tooltip(
              message: 'The server disk is nearly full',
              child: Icon(
                Icons.warning_amber,
                semanticLabel: 'The server disk is nearly full',
                color: Theme.of(context).colorScheme.error,
              ),
            ),
          if (chip.policyMark)
            const Tooltip(
              message: "Your team's policy limits this computer",
              child: Icon(
                Icons.policy_outlined,
                semanticLabel: "Your team's policy limits this computer",
              ),
            ),
        ],
      ),
    );
  }
}

class _CreateBotDialog extends StatefulWidget {
  const _CreateBotDialog({required this.workspace});

  final Workspace workspace;

  @override
  State<_CreateBotDialog> createState() => _CreateBotDialogState();
}

class _CreateBotDialogState extends State<_CreateBotDialog> {
  final _name = TextEditingController();
  final _instructions = TextEditingController();
  late final Future<List<ModelRef>> _models = widget.workspace.api.models();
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
      final bot = await widget.workspace.createBot(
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
