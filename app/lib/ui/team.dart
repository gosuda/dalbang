import 'dart:async';

import 'package:flutter/services.dart';
import 'package:material_ui/material_ui.dart';

import '../api/api.dart';
import '../state/surfaces.dart';
import '../state/team_access.dart';
import '../state/workspace.dart';
import 'act.dart';
import 'loaded.dart';
import 'policy.dart';
import 'sso_provider.dart';
import 'team_bots.dart';
import 'team_library.dart';
import 'team_list.dart';

/// TeamScreen is the account's organisation: its team, members and roles,
/// invites, and the ways to its Team Bots, policy and sign-in provider. An
/// account in no team joins one by an invite code; the instance admin
/// creates teams. It offers only what the role table allows the account.
class TeamScreen extends StatelessWidget {
  const TeamScreen({super.key, required this.workspace});

  final Workspace workspace;

  @override
  Widget build(BuildContext context) => Scaffold(
    appBar: AppBar(title: const Text('Team')),
    body: ListenableBuilder(
      listenable: workspace,
      builder: (context, _) => ListView(
        padding: const EdgeInsets.all(16),
        children: [
          ...switch (workspace.team) {
            final view? => [_TeamView(workspace: workspace, view: view)],
            null => [
              const Text('You are in no team.'),
              const SizedBox(height: 16),
              _JoinForm(workspace: workspace),
            ],
          },
          // The admin creates teams whether or not it is in one; an account
          // in a team owns no second one, so then the owner is another's.
          if (workspace.account case Account(admin: true, :final id)) ...[
            const SizedBox(height: 32),
            ListTile(
              leading: const Icon(Icons.groups_outlined),
              title: const Text('All teams'),
              subtitle: const Text('Find a team to set its sign-in provider.'),
              onTap: () => unawaited(
                pushPage(
                  context,
                  workspace,
                  TeamListScreen(workspace: workspace),
                ),
              ),
            ),
            const SizedBox(height: 16),
            _CreateTeamForm(
              workspace: workspace,
              me: id,
              owner: workspace.team == null ? id : '',
            ),
          ],
        ],
      ),
    ),
  );
}

class _TeamView extends StatelessWidget {
  const _TeamView({required this.workspace, required this.view});

  final Workspace workspace;
  final TeamView view;

  Future<void> _push(BuildContext context, Widget screen) =>
      pushPage(context, workspace, screen);

  @override
  Widget build(BuildContext context) {
    final role = view.membership.role;
    final textTheme = Theme.of(context).textTheme;
    return Column(
      crossAxisAlignment: CrossAxisAlignment.stretch,
      children: [
        Text(view.team.name, style: textTheme.headlineSmall),
        Text('You are ${roleWords(role)} of this team.'),
        const SizedBox(height: 8),
        ListTile(
          leading: const Icon(Icons.smart_toy_outlined),
          title: const Text('Team Bots'),
          onTap: () => _push(context, TeamBotsScreen(workspace: workspace)),
        ),
        ListTile(
          leading: const Icon(Icons.menu_book_outlined),
          title: const Text('Team skills'),
          onTap: () => _push(
            context,
            TeamSkillsScreen(api: workspace.api, teamId: view.team.id),
          ),
        ),
        if (mayReadAudit(role))
          ListTile(
            leading: const Icon(Icons.history_outlined),
            title: const Text('Audit log'),
            onTap: () => _push(
              context,
              AuditLogScreen(teams: workspace.api, teamId: view.team.id),
            ),
          ),
        if (maySetPolicy(role))
          ListTile(
            leading: const Icon(Icons.policy_outlined),
            title: const Text('Policy'),
            onTap: () => _push(
              context,
              PolicyScreen(workspace: workspace, team: view.team),
            ),
          ),
        if (workspace.account?.admin ?? false)
          ListTile(
            leading: const Icon(Icons.key_outlined),
            title: const Text('Sign-in provider'),
            onTap: () => _push(
              context,
              SsoProviderScreen(teams: workspace.api, teamId: view.team.id),
            ),
          ),
        const SizedBox(height: 16),
        Text('Members', style: textTheme.titleLarge),
        _MembersView(workspace: workspace, view: view),
        if (invitableRoles(role).isNotEmpty) ...[
          const SizedBox(height: 24),
          Text('Invite', style: textTheme.titleLarge),
          _InviteForm(api: workspace.api, roles: invitableRoles(role)),
        ],
      ],
    );
  }
}

String roleWords(TeamRole role) => switch (role) {
  TeamRole.owner => 'an owner',
  TeamRole.manager => 'a manager',
  TeamRole.member => 'a member',
};

String roleName(TeamRole role) => switch (role) {
  TeamRole.owner => 'Owner',
  TeamRole.manager => 'Manager',
  TeamRole.member => 'Member',
};

/// _MembersView lists the members with what the account may do to each:
/// change a role and remove, or leave for itself. After each change, or
/// the server's refusal of it, the team is read again.
class _MembersView extends StatelessWidget {
  const _MembersView({required this.workspace, required this.view});

  final Workspace workspace;
  final TeamView view;

  Future<void> _change(
    BuildContext context,
    Future<void> Function() call,
    String failure,
  ) async {
    await act(context, call, failure);
    await workspace.readTeam();
  }

  Future<void> _remove(BuildContext context, Member member, bool self) async {
    final ok = await showDialog<bool>(
      context: context,
      builder: (context) => AlertDialog(
        title: Text(
          self ? 'Leave ${view.team.name}?' : 'Remove ${member.name}?',
        ),
        content: const Text(
          'Their shared bots and skills become private again, and their '
          "chats with the team's Team Bots are archived.",
        ),
        actions: [
          TextButton(
            onPressed: () => Navigator.of(context).pop(false),
            child: const Text('Cancel'),
          ),
          FilledButton(
            onPressed: () => Navigator.of(context).pop(true),
            child: Text(self ? 'Leave' : 'Remove'),
          ),
        ],
      ),
    );
    if ((ok ?? false) && context.mounted) {
      await _change(
        context,
        () => workspace.api.removeMember(view.team.id, member.accountId),
        self ? 'Could not leave the team' : 'Could not remove ${member.name}',
      );
    }
  }

  @override
  Widget build(BuildContext context) {
    final members = workspace.members;
    if (members == null) {
      return const LinearProgressIndicator();
    }
    final actor = view.membership.role;
    return Column(
      children: [
        for (final member in members) _memberTile(context, member, actor),
      ],
    );
  }

  Widget _memberTile(BuildContext context, Member member, TeamRole actor) {
    final self = member.accountId == view.membership.accountId;
    final roles = assignableRoles(actor, member.role);
    return ListTile(
      title: Text(self ? '${member.name} (you)' : member.name),
      subtitle: Text('${member.email} · ${roleName(member.role)}'),
      trailing: Wrap(
        children: [
          if (roles.isNotEmpty)
            PopupMenuButton<TeamRole>(
              tooltip: 'Change the role of ${member.name}',
              icon: const Icon(Icons.manage_accounts_outlined),
              itemBuilder: (_) => [
                for (final role in roles)
                  PopupMenuItem(
                    value: role,
                    child: Text('Make ${roleName(role)}'),
                  ),
              ],
              onSelected: (role) => _change(
                context,
                () =>
                    workspace.api.setRole(view.team.id, member.accountId, role),
                'Could not change the role of ${member.name}',
              ),
            ),
          if (mayRemove(actor, member.role, self: self))
            IconButton(
              tooltip: self ? 'Leave the team' : 'Remove ${member.name}',
              icon: Icon(self ? Icons.logout : Icons.person_remove_outlined),
              onPressed: () => _remove(context, member, self),
            ),
        ],
      ),
    );
  }
}

/// _InviteForm makes an invite into the team with one of roles, and shows
/// its code, which no later answer repeats.
class _InviteForm extends StatefulWidget {
  const _InviteForm({required this.api, required this.roles});

  final TeamsApi api;
  final List<TeamRole> roles;

  @override
  State<_InviteForm> createState() => _InviteFormState();
}

class _InviteFormState extends State<_InviteForm> {
  final _email = TextEditingController();
  late TeamRole _role = widget.roles.last;
  String? _error;

  @override
  void dispose() {
    _email.dispose();
    super.dispose();
  }

  Future<void> _invite() async {
    setState(() => _error = null);
    try {
      final invite = await widget.api.createInvite(
        InviteInput(email: _email.text.trim(), teamRole: _role),
      );
      _email.clear();
      if (mounted) {
        await showDialog<void>(
          context: context,
          builder: (_) => _InviteCodeDialog(invite),
        );
      }
    } on Exception catch (e) {
      if (mounted) {
        setState(() => _error = e.toString());
      }
    }
  }

  @override
  Widget build(BuildContext context) => Column(
    crossAxisAlignment: CrossAxisAlignment.stretch,
    children: [
      TextField(
        controller: _email,
        autocorrect: false,
        keyboardType: TextInputType.emailAddress,
        decoration: const InputDecoration(
          labelText: 'Email',
          helperText: 'Leave empty to let whoever holds the code join.',
        ),
      ),
      const SizedBox(height: 8),
      if (widget.roles.length > 1)
        SegmentedButton<TeamRole>(
          segments: [
            for (final role in widget.roles)
              ButtonSegment(value: role, label: Text(roleName(role))),
          ],
          selected: {_role},
          onSelectionChanged: (roles) => setState(() => _role = roles.single),
        ),
      if (_error case final error?) ErrorText(error),
      const SizedBox(height: 8),
      FilledButton.tonal(
        onPressed: _invite,
        child: Text('Invite as ${roleName(_role).toLowerCase()}'),
      ),
    ],
  );
}

class _InviteCodeDialog extends StatelessWidget {
  const _InviteCodeDialog(this.invite);

  final Invite invite;

  @override
  Widget build(BuildContext context) => AlertDialog(
    title: const Text('Invite code'),
    content: Column(
      mainAxisSize: MainAxisSize.min,
      crossAxisAlignment: CrossAxisAlignment.start,
      children: [
        Text(
          'Copy this code now; it is shown only once. Someone new joins with '
          'it on the sign-in screen, someone with an account on Team. It '
          'works until ${timeText(invite.expiresAt)}.',
        ),
        const SizedBox(height: 12),
        SelectableText(invite.code),
      ],
    ),
    actions: [
      TextButton(
        onPressed: () => Clipboard.setData(ClipboardData(text: invite.code)),
        child: const Text('Copy'),
      ),
      FilledButton(
        onPressed: () => Navigator.of(context).pop(),
        child: const Text('Done'),
      ),
    ],
  );
}

class _JoinForm extends StatefulWidget {
  const _JoinForm({required this.workspace});

  final Workspace workspace;

  @override
  State<_JoinForm> createState() => _JoinFormState();
}

class _JoinFormState extends State<_JoinForm> {
  final _code = TextEditingController();
  var _busy = false;
  String? _error;

  @override
  void dispose() {
    _code.dispose();
    super.dispose();
  }

  Future<void> _join() async {
    setState(() {
      _busy = true;
      _error = null;
    });
    try {
      await widget.workspace.joinTeam(_code.text.trim());
      _code.clear();
    } on Exception catch (e) {
      if (mounted) {
        setState(() => _error = e.toString());
      }
    } finally {
      if (mounted) {
        setState(() => _busy = false);
      }
    }
  }

  @override
  Widget build(BuildContext context) => Column(
    crossAxisAlignment: CrossAxisAlignment.stretch,
    children: [
      TextField(
        controller: _code,
        autocorrect: false,
        decoration: const InputDecoration(labelText: 'Invite code'),
      ),
      if (_error case final error?) ErrorText(error),
      const SizedBox(height: 8),
      FilledButton(
        onPressed: _busy ? null : _join,
        child: const Text('Join the team'),
      ),
    ],
  );
}

/// _CreateTeamForm creates a team for the instance admin, with an account
/// as its owner: the admin itself unless another account's ID is given.
/// The admin reads none of a team it is not in, so the new team's sign-in
/// provider is set here, while its ID is known.
class _CreateTeamForm extends StatefulWidget {
  const _CreateTeamForm({
    required this.workspace,
    required this.me,
    required this.owner,
  });

  final Workspace workspace;

  /// The admin's own account ID, and the owner the form starts with.
  final String me;
  final String owner;

  @override
  State<_CreateTeamForm> createState() => _CreateTeamFormState();
}

class _CreateTeamFormState extends State<_CreateTeamForm> {
  final _name = TextEditingController();
  late final _owner = TextEditingController(text: widget.owner);
  final _created = Loaded<Team>();

  @override
  void dispose() {
    _name.dispose();
    _owner.dispose();
    super.dispose();
  }

  Future<void> _create() async {
    final owner = _owner.text.trim();
    await _created.read(
      () => widget.workspace.api.createTeam(_name.text.trim(), owner),
      () => mounted ? setState(() {}) : null,
    );
    if (_created.error == null && owner == widget.me) {
      await widget.workspace.readTeam();
    }
  }

  @override
  Widget build(BuildContext context) {
    final created = _created.data;
    return Column(
      crossAxisAlignment: CrossAxisAlignment.stretch,
      children: [
        Text('Create a team', style: Theme.of(context).textTheme.titleLarge),
        TextField(
          controller: _name,
          decoration: const InputDecoration(labelText: 'Team name'),
        ),
        TextField(
          controller: _owner,
          autocorrect: false,
          decoration: const InputDecoration(
            labelText: 'Owner account ID',
            helperText: 'Your own ID makes you its owner.',
          ),
        ),
        if (_created.error case final error?) ErrorText(error),
        const SizedBox(height: 8),
        FilledButton(onPressed: _create, child: const Text('Create the team')),
        if (created != null) ...[
          const SizedBox(height: 16),
          ListTile(
            title: Text('Created ${created.name}'),
            subtitle: const Text('Set the sign-in provider its members use.'),
            trailing: const Icon(Icons.key_outlined),
            onTap: () => unawaited(
              pushPage(
                context,
                widget.workspace,
                SsoProviderScreen(
                  teams: widget.workspace.api,
                  teamId: created.id,
                ),
              ),
            ),
          ),
        ],
      ],
    );
  }
}
