import 'package:material_ui/material_ui.dart';

import '../api/api.dart';
import '../state/workspace.dart';
import 'act.dart';
import 'live_view.dart';

/// pushPage pushes screen as the shell pushes its pages, under the live
/// view's control bar, so "I'm done" stays while the person holds the
/// screen.
Future<void> pushPage(
  BuildContext context,
  Workspace workspace,
  Widget screen,
) => Navigator.of(context).push(
  MaterialPageRoute<void>(
    builder: (_) => ControlBar(screen: workspace.screen, child: screen),
  ),
);

/// TeamBotsScreen lists the team's Team Bots, each with a way to chat with
/// it, and the account's own bots, each shared with the team or not.
class TeamBotsScreen extends StatelessWidget {
  const TeamBotsScreen({super.key, required this.workspace});

  final Workspace workspace;

  Future<void> _open(BuildContext context, Bot teamBot) async {
    final navigator = Navigator.of(context);
    await act(context, () async {
      await workspace.openTeamBot(teamBot);
      navigator.popUntil((route) => route.isFirst);
    }, 'Could not open ${teamBot.name}');
  }

  Future<void> _share(BuildContext context, Bot bot, bool shared) => act(
    context,
    () => workspace.shareBot(bot, shared: shared),
    shared
        ? 'Could not share ${bot.name}'
        : 'Could not stop sharing ${bot.name}',
  );

  @override
  Widget build(BuildContext context) => Scaffold(
    appBar: AppBar(title: const Text('Team Bots')),
    body: ListenableBuilder(
      listenable: workspace,
      builder: (context, _) {
        final teamBots = workspace.teamBots;
        final mine = [
          for (final bot in workspace.bots ?? const <Bot>[])
            if (bot.teamBotId == null && bot.status == BotStatus.active) bot,
        ];
        final textTheme = Theme.of(context).textTheme;
        return ListView(
          padding: const EdgeInsets.all(16),
          children: [
            const Text(
              'A chat with a Team Bot runs on your own computer, with your '
              'vault and your approvals. Only you read it.',
            ),
            if (teamBots == null)
              const LinearProgressIndicator()
            else if (teamBots.isEmpty)
              const Padding(
                padding: EdgeInsets.symmetric(vertical: 12),
                child: Text('No one in your team shares a bot yet.'),
              )
            else
              for (final bot in teamBots)
                ListTile(
                  title: Text(bot.name),
                  subtitle: Text(bot.model.toString()),
                  trailing: TextButton(
                    onPressed: () => _open(context, bot),
                    child: const Text('Chat'),
                  ),
                ),
            const SizedBox(height: 24),
            Text('Your bots', style: textTheme.titleLarge),
            for (final bot in mine)
              SwitchListTile(
                title: Text(bot.name),
                subtitle: const Text('Shared with your team'),
                value: bot.teamId != null,
                onChanged: (shared) => _share(context, bot, shared),
              ),
          ],
        );
      },
    ),
  );
}

/// BotSettingsScreen shows a bot's settings. A chat with a Team Bot takes
/// its Team Bot's, which only that bot's owner changes, so it shows them
/// read-only, with the way to the team's Team Bots.
class BotSettingsScreen extends StatelessWidget {
  const BotSettingsScreen({
    super.key,
    required this.workspace,
    required this.bot,
  });

  final Workspace workspace;
  final Bot bot;

  @override
  Widget build(BuildContext context) => Scaffold(
    appBar: AppBar(title: Text('Settings of ${bot.name}')),
    body: ListView(
      padding: const EdgeInsets.all(16),
      children: [
        ListTile(title: const Text('Name'), subtitle: Text(bot.name)),
        ListTile(
          title: const Text('Model'),
          subtitle: Text(bot.model.toString()),
        ),
        if (bot.teamBotId != null) ...[
          const Text(
            "This is your chat with a Team Bot. Its settings are the Team "
            "Bot's and follow each change its owner makes; your messages stay "
            'yours.',
          ),
          const SizedBox(height: 8),
          Align(
            alignment: Alignment.centerLeft,
            child: TextButton.icon(
              icon: const Icon(Icons.smart_toy_outlined),
              label: const Text('Team Bots'),
              onPressed: () => pushPage(
                context,
                workspace,
                TeamBotsScreen(workspace: workspace),
              ),
            ),
          ),
        ] else if (bot.teamId != null)
          const Text('This bot is a Team Bot: your team chats with it.'),
      ],
    ),
  );
}
