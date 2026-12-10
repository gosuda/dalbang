import 'dart:async';

import 'package:material_ui/material_ui.dart';

import '../api/api.dart';
import '../state/workspace.dart';
import 'loaded.dart';
import 'sso_provider.dart';
import 'team_bots.dart';

/// TeamListScreen is how the instance admin finds a team it is not in: each
/// team's name and whether it has a sign-in provider, and the way to that
/// provider's screen. The server shows the admin nothing else of a team.
class TeamListScreen extends StatefulWidget {
  const TeamListScreen({super.key, required this.workspace});

  final Workspace workspace;

  @override
  State<TeamListScreen> createState() => _TeamListScreenState();
}

class _TeamListScreenState extends State<TeamListScreen> {
  final _teams = Loaded<List<TeamSummary>>();

  @override
  void initState() {
    super.initState();
    unawaited(_read());
  }

  Future<void> _read() => _teams.read(
    widget.workspace.api.teams,
    () => mounted ? setState(() {}) : null,
  );

  /// Opens a team's provider, then reads the list again, since the screen
  /// may have set or removed the provider.
  Future<void> _open(TeamSummary team) async {
    await pushPage(
      context,
      widget.workspace,
      SsoProviderScreen(teams: widget.workspace.api, teamId: team.id),
    );
    if (mounted) {
      await _read();
    }
  }

  @override
  Widget build(BuildContext context) => Scaffold(
    appBar: AppBar(title: const Text('Teams')),
    body: LoadedView(
      loaded: _teams,
      retry: _read,
      builder: (teams) => ListView(
        padding: const EdgeInsets.all(16),
        children: [
          if (teams.isEmpty) const Text('No team exists yet.'),
          for (final team in teams)
            ListTile(
              title: Text(team.name),
              subtitle: Text(
                team.hasSsoProvider
                    ? 'Its members sign in at a provider.'
                    : 'No sign-in provider.',
              ),
              trailing: const Icon(Icons.key_outlined),
              onTap: () => unawaited(_open(team)),
            ),
        ],
      ),
    ),
  );
}
