import 'package:material_ui/material_ui.dart';

import '../api/api.dart';
import 'act.dart';
import 'loaded.dart';

/// TeamSkillsScreen shows the skills other members published to the team,
/// which every member's bots may load, and the account's own skills, each
/// published to the team or not.
class TeamSkillsScreen extends StatefulWidget {
  const TeamSkillsScreen({super.key, required this.api, required this.teamId});

  final Api api;
  final String teamId;

  @override
  State<TeamSkillsScreen> createState() => _TeamSkillsScreenState();
}

class _TeamSkillsScreenState extends State<TeamSkillsScreen> {
  final _skills = Loaded<(List<Skill>, List<Skill>)>();

  @override
  void initState() {
    super.initState();
    _read();
  }

  Future<void> _read() => _skills.read(
    () async => (await widget.api.teamSkills(), await widget.api.skills()),
    () => setState(() {}),
  );

  Future<void> _publish(Skill skill, bool published) async {
    await act(
      context,
      () => widget.api.publishSkill(skill.id, published ? widget.teamId : ''),
      published
          ? 'Could not publish ${skill.name}'
          : 'Could not make ${skill.name} private',
    );
    if (mounted) await _read();
  }

  @override
  Widget build(BuildContext context) => Scaffold(
    appBar: AppBar(title: const Text('Team skills')),
    body: LoadedView(
      loaded: _skills,
      retry: _read,
      builder: (skills) {
        final (team, mine) = skills;
        final textTheme = Theme.of(context).textTheme;
        return ListView(
          padding: const EdgeInsets.all(16),
          children: [
            const Text(
              "Your bots may load a skill another member published. Its "
              "text is that member's, so a bot that reads it asks you before "
              'it reaches the network.',
            ),
            if (team.isEmpty)
              const Padding(
                padding: EdgeInsets.symmetric(vertical: 12),
                child: Text('No one in your team publishes a skill yet.'),
              )
            else
              for (final skill in team)
                ListTile(
                  title: Text(skill.name),
                  subtitle: Text(skill.description),
                ),
            const SizedBox(height: 24),
            Text('Your skills', style: textTheme.titleLarge),
            for (final skill in mine)
              SwitchListTile(
                title: Text(skill.name),
                subtitle: const Text('Published to your team'),
                value: skill.teamId == widget.teamId,
                onChanged: (published) => _publish(skill, published),
              ),
          ],
        );
      },
    ),
  );
}

/// AuditLogScreen shows the team's audit log, oldest first, a page at a
/// time.
class AuditLogScreen extends StatefulWidget {
  const AuditLogScreen({super.key, required this.teams, required this.teamId});

  final TeamsApi teams;
  final String teamId;

  @override
  State<AuditLogScreen> createState() => _AuditLogScreenState();
}

class _AuditLogScreenState extends State<AuditLogScreen> {
  final _events = Loaded<List<AuditEvent>>();

  /// Whether the last page was full, so the log may hold more.
  var _more = false;

  @override
  void initState() {
    super.initState();
    _next();
  }

  Future<void> _next() {
    final read = _events.data ?? const <AuditEvent>[];
    final after = read.isEmpty ? 0 : read.last.seq;
    return _events.read(() async {
      final page = await widget.teams.audit(widget.teamId, after: after);
      _more = page.length == auditPage;
      return [...read, ...page];
    }, () => setState(() {}));
  }

  @override
  Widget build(BuildContext context) => Scaffold(
    appBar: AppBar(title: const Text('Audit log')),
    body: LoadedView(
      loaded: _events,
      retry: _next,
      builder: (events) => ListView(
        padding: const EdgeInsets.all(16),
        children: [
          if (events.isEmpty) const Text('Nothing is logged yet.'),
          for (final e in events)
            ListTile(
              title: Text(auditWords(e.kind)),
              subtitle: Text(
                '${e.actor} · ${MaterialLocalizations.of(context).formatShortDate(e.time.toLocal())} '
                '${TimeOfDay.fromDateTime(e.time.toLocal()).format(context)}',
              ),
            ),
          if (_more)
            TextButton(onPressed: _next, child: const Text('Show more')),
        ],
      ),
    ),
  );
}

/// auditWords names what an audit event of kind records.
String auditWords(String kind) => switch (kind) {
  'team.created' => 'Team created',
  'team.member_added' => 'Member added',
  'team.member_role_changed' => 'Role changed',
  'team.member_removed' => 'Member removed or left',
  'team.policy_changed' => 'Policy changed',
  'team.sso_changed' => 'Sign-in provider changed',
  'bot.sharing_changed' => 'Bot shared or made private',
  'retention.swept' => 'Old data deleted',
  _ => kind,
};
