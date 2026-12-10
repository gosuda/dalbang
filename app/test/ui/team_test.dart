import 'package:dalbang/api/api.dart';
import 'package:dalbang/state/sso.dart';
import 'package:dalbang/state/workspace.dart';
import 'package:dalbang/ui/policy.dart';
import 'package:dalbang/ui/settings.dart';
import 'package:dalbang/ui/sso_provider.dart';
import 'package:dalbang/ui/team.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:material_ui/material_ui.dart';

import '../fakes.dart';
import '../harness.dart';
import '../secrets.dart';
import '../state/team_access_test.dart'
    show inviteColumn, policyColumn, removeTable, roleTable;
import '../team_fakes.dart';

/// One member of each role besides the account itself, Ada.
final others = {
  TeamRole.owner: member('acc-o', 'Oona', TeamRole.owner),
  TeamRole.manager: member('acc-m', 'Mia', TeamRole.manager),
  TeamRole.member: member('acc-x', 'Mel', TeamRole.member),
};

void main() {
  late FakeApi api;

  setUp(() {
    useMemoryPrefs();
    api = FakeApi()..botList = [scout];
  });

  void inTeam(TeamRole role) {
    final me = member('acc-1', 'Ada', role);
    api
      ..teamView = TeamView(research, me)
      ..memberList = [me, ...others.values];
  }

  Future<Workspace> openTeam(WidgetTester tester) async {
    tester.view.physicalSize = const Size(900, 2400);
    tester.view.devicePixelRatio = 1;
    addTearDown(tester.view.reset);
    final workspace = Workspace(
      api: api,
      marks: memoryMarks(),
      browser: FakeBrowser(),
    )..account = api.account;
    addTearDown(workspace.dispose);
    await workspace.readTeam();
    await tester.pumpWidget(
      MaterialApp(home: TeamScreen(workspace: workspace)),
    );
    await tester.pumpAndSettle();
    return workspace;
  }

  bool offered(String tooltip) => find.byTooltip(tooltip).evaluate().isNotEmpty;

  testWidgets('each role is offered the role changes, removals, policy and '
      'invites the role table allows, and no more', (tester) async {
    for (final actor in TeamRole.values) {
      inTeam(actor);
      await openTeam(tester);
      for (final MapEntry(key: role, value: other) in others.entries) {
        expect(
          offered('Change the role of ${other.name}'),
          roleTable[(actor, role)]!.isNotEmpty,
          reason: '${actor.name} changing a ${role.name}',
        );
        expect(
          offered('Remove ${other.name}'),
          removeTable[(actor, role, false)],
          reason: '${actor.name} removing a ${role.name}',
        );
      }
      expect(
        offered('Change the role of Ada'),
        roleTable[(actor, actor)]!.isNotEmpty,
      );
      expect(offered('Leave the team'), removeTable[(actor, actor, true)]);
      expect(
        find.text('Policy').evaluate().isNotEmpty,
        policyColumn[actor],
        reason: '${actor.name} and the policy',
      );
      expect(
        find.textContaining('Invite as').evaluate().isNotEmpty,
        inviteColumn[actor]!.isNotEmpty,
        reason: '${actor.name} and invites',
      );
      await tester.pumpWidget(const SizedBox());
    }
  });

  testWidgets('an owner moves a manager to any other role', (tester) async {
    inTeam(TeamRole.owner);
    await openTeam(tester);
    await tester.tap(find.byTooltip('Change the role of Mia'));
    await tester.pumpAndSettle();
    expect(find.text('Make Owner'), findsOneWidget);
    expect(find.text('Make Member'), findsOneWidget);
    expect(find.text('Make Manager'), findsNothing);
    await tester.tap(find.text('Make Member'));
    await tester.pumpAndSettle();

    expect(api.teamCalls, ['role acc-m member']);
    expect(find.text('mia@example.com · Member'), findsOneWidget);
  });

  testWidgets('a change the server still refuses is shown, and the team is '
      'read again', (tester) async {
    inTeam(TeamRole.owner);
    await openTeam(tester);
    api
      ..teamRefusal = const ApiException(ErrorCode.forbidden, 'not any more')
      ..memberList = [
        for (final m in api.memberList)
          if (m.accountId != 'acc-o') m,
      ];
    await tester.tap(find.byTooltip('Change the role of Mia'));
    await tester.pumpAndSettle();
    await tester.tap(find.text('Make Owner'));
    await tester.pumpAndSettle();

    expect(
      find.text('Could not change the role of Mia: not any more'),
      findsOneWidget,
    );
    expect(find.text('Oona'), findsNothing, reason: 'the team was read again');

    tester
        .state<ScaffoldMessengerState>(find.byType(ScaffoldMessenger))
        .removeCurrentSnackBar();
    api.teamRefusal = const ApiException(ErrorCode.notFound, 'not found');
    await tester.tap(find.byTooltip('Remove Mel'));
    await tester.pumpAndSettle();
    await tester.tap(find.widgetWithText(FilledButton, 'Remove'));
    await tester.pumpAndSettle();
    expect(find.text('Could not remove Mel: not found'), findsOneWidget);
  });

  testWidgets('leaving asks first, then the account is in no team', (
    tester,
  ) async {
    inTeam(TeamRole.member);
    await openTeam(tester);
    await tester.tap(find.byTooltip('Leave the team'));
    await tester.pumpAndSettle();
    expect(find.text('Leave Research?'), findsOneWidget);
    await tester.tap(find.widgetWithText(FilledButton, 'Leave'));
    await tester.pumpAndSettle();

    expect(api.teamCalls, ['remove acc-1']);
    expect(find.text('You are in no team.'), findsOneWidget);
  });

  testWidgets('an owner invites with a team role and sees the code once', (
    tester,
  ) async {
    inTeam(TeamRole.owner);
    await openTeam(tester);
    await tester.enterText(
      find.widgetWithText(TextField, 'Email'),
      'bo@example.com',
    );
    await tester.tap(find.text('Manager'));
    await tester.pumpAndSettle();
    await tester.tap(find.text('Invite as manager'));
    await tester.pumpAndSettle();

    expect(api.teamCalls, [
      'invite {email: bo@example.com, role: member, team_role: manager}',
    ]);
    expect(find.text('code-1'), findsOneWidget);
    await tester.tap(find.text('Done'));
    await tester.pumpAndSettle();
    expect(find.text('code-1'), findsNothing);
  });

  testWidgets('a manager invites members only', (tester) async {
    inTeam(TeamRole.manager);
    await openTeam(tester);
    expect(find.byType(SegmentedButton<TeamRole>), findsNothing);
    await tester.tap(find.text('Invite as member'));
    await tester.pumpAndSettle();
    expect(api.teamCalls, ['invite {role: member, team_role: member}']);
  });

  testWidgets('an account in no team joins by a code; only the admin is '
      'offered to create a team', (tester) async {
    await openTeam(tester);
    expect(find.text('Create a team'), findsNothing);
    expect(find.text('All teams'), findsNothing);
    await tester.enterText(
      find.widgetWithText(TextField, 'Invite code'),
      ' c-9 ',
    );
    await tester.tap(find.text('Join the team'));
    await tester.pumpAndSettle();

    expect(api.teamCalls, ['join c-9']);
    expect(find.text('Research'), findsOneWidget);
    expect(find.text('You are a member of this team.'), findsOneWidget);
  });

  testWidgets('the admin creates a team it owns, and then sets its sign-in '
      'provider', (tester) async {
    api.account = const Account(
      id: 'acc-1',
      email: 'ada@example.com',
      name: 'Ada',
      admin: true,
    );
    await openTeam(tester);
    await tester.enterText(find.widgetWithText(TextField, 'Team name'), 'Lab');
    await tester.tap(find.text('Create the team'));
    await tester.pumpAndSettle();

    expect(api.teamCalls, ['create Lab acc-1']);
    expect(find.text('Lab'), findsOneWidget);
    expect(find.text('Sign-in provider'), findsOneWidget);
  });

  group("the admin's list of teams", () {
    const admin = Account(
      id: 'acc-1',
      email: 'ada@example.com',
      name: 'Ada',
      admin: true,
    );
    const unset = TeamSummary(
      id: 'team-1',
      name: 'Research',
      hasSsoProvider: false,
    );
    const set = TeamSummary(id: 'team-2', name: 'Lab', hasSsoProvider: true);

    Future<void> openList(WidgetTester tester) async {
      api.account = admin;
      await openTeam(tester);
      await tester.tap(find.text('All teams'));
      await tester.pumpAndSettle();
    }

    testWidgets('an admin in no team finds each team with its provider '
        'state, and a team it is in is offered the list too', (tester) async {
      api.teamList = const [unset, set];
      await openList(tester);

      expect(find.text('Research'), findsOneWidget);
      expect(find.text('No sign-in provider.'), findsOneWidget);
      expect(find.text('Lab'), findsOneWidget);
      expect(find.text('Its members sign in at a provider.'), findsOneWidget);

      await tester.pageBack();
      await tester.pumpAndSettle();
      inTeam(TeamRole.owner);
      await openTeam(tester);
      expect(find.text('All teams'), findsOneWidget);
    });

    testWidgets('a team is opened to set its provider, and the list shows '
        'it once the admin is back', (tester) async {
      api.teamList = const [unset, set];
      await openList(tester);
      await tester.tap(find.text('Research'));
      await tester.pumpAndSettle();
      await tester.enterText(
        find.widgetWithText(TextField, 'Issuer'),
        'https://accounts.example.com',
      );
      await tester.enterText(
        find.widgetWithText(TextField, 'Client ID'),
        'cid',
      );
      await tester.enterText(
        find.widgetWithText(TextField, 'Client secret'),
        randomSecret(),
      );
      await tester.enterText(
        find.widgetWithText(TextField, 'Email domain'),
        'example.com',
      );
      await tester.tap(find.text('Save'));
      await tester.pumpAndSettle();
      expect(api.teamCalls, ['teams', 'sso team-1']);

      await tester.pageBack();
      await tester.pumpAndSettle();

      expect(api.teamCalls, ['teams', 'sso team-1', 'teams']);
      expect(find.text('No sign-in provider.'), findsNothing);
      expect(find.text('Its members sign in at a provider.'), findsNWidgets(2));
    });

    testWidgets('removing a provider shows once the admin is back', (
      tester,
    ) async {
      api.teamList = const [unset, set];
      await openList(tester);
      await tester.tap(find.text('Lab'));
      await tester.pumpAndSettle();
      await tester.tap(find.text('Remove the provider'));
      await tester.pumpAndSettle();
      await tester.pageBack();
      await tester.pumpAndSettle();

      expect(api.teamCalls, ['teams', 'sso removed team-2', 'teams']);
      expect(find.text('Its members sign in at a provider.'), findsNothing);
      expect(find.text('No sign-in provider.'), findsNWidgets(2));
    });

    testWidgets('a list that fails to read says why and reads again on '
        'Retry; an empty one says so', (tester) async {
      api.teamRefusal = const ApiException(
        ErrorCode.unavailable,
        'the server is busy',
      );
      await openList(tester);
      expect(find.textContaining('the server is busy'), findsOneWidget);

      await tester.tap(find.text('Retry'));
      await tester.pumpAndSettle();
      expect(find.text('No team exists yet.'), findsOneWidget);
      expect(api.teamCalls, ['teams', 'teams']);
    });
  });

  testWidgets('an admin in a team still creates teams, each for another '
      'owner', (tester) async {
    inTeam(TeamRole.owner);
    api.account = const Account(
      id: 'acc-1',
      email: 'ada@example.com',
      name: 'Ada',
      admin: true,
    );
    await openTeam(tester);
    final owner = find.widgetWithText(TextField, 'Owner account ID');
    expect(tester.widget<TextField>(owner).controller!.text, isEmpty);
    await tester.enterText(find.widgetWithText(TextField, 'Team name'), 'Lab');
    await tester.enterText(owner, 'acc-z');
    await tester.tap(find.text('Create the team'));
    await tester.pumpAndSettle();

    expect(api.teamCalls, ['create Lab acc-z']);
    expect(find.text('Created Lab'), findsOneWidget);
  });

  group('policy', () {
    Future<void> openPolicy(WidgetTester tester, {TeamPolicy? policy}) async {
      inTeam(TeamRole.owner);
      if (policy != null) {
        api.teamView = TeamView(
          Team(
            id: research.id,
            name: research.name,
            policy: policy,
            createdAt: research.createdAt,
          ),
          api.teamView!.membership,
        );
      }
      tester.view.physicalSize = const Size(900, 3000);
      tester.view.devicePixelRatio = 1;
      addTearDown(tester.view.reset);
      final workspace = Workspace(
        api: api,
        marks: memoryMarks(),
        browser: FakeBrowser(),
      );
      addTearDown(workspace.dispose);
      await workspace.readTeam();
      await tester.pumpWidget(
        MaterialApp(
          home: PolicyScreen(workspace: workspace, team: workspace.team!.team),
        ),
      );
      await tester.pumpAndSettle();
    }

    Future<void> save(WidgetTester tester) async {
      await tester.tap(find.widgetWithText(FilledButton, 'Save'));
      await tester.pumpAndSettle();
    }

    testWidgets('a problem shows under the field the API names, and nothing '
        'is sent', (tester) async {
      await openPolicy(tester);
      await tester.enterText(
        find.widgetWithText(TextField, 'Rules'),
        'example.com\n203.0.113.1/24',
      );
      await tester.enterText(
        find.widgetWithText(TextField, 'Delete messages older than (days)'),
        '10',
      );
      await save(tester);

      expect(find.text('must be empty under allow_all'), findsOneWidget);
      expect(find.text('must be 0 or 30 to 365 days'), findsOneWidget);
      expect(api.teamCalls, isEmpty);

      await tester.tap(find.text('Only the rules'));
      await tester.pumpAndSettle();
      await save(tester);
      expect(
        find.textContaining('203.0.113.1/24 must be a CIDR prefix'),
        findsOneWidget,
      );
      expect(api.teamCalls, isEmpty);
    });

    testWidgets("the server's refusal shows under the field it names", (
      tester,
    ) async {
      await openPolicy(tester);
      api.teamRefusal = const ApiException(
        ErrorCode.invalid,
        'must name each rule once',
        field: 'network.rules',
      );
      await tester.tap(find.text('Every site but the rules'));
      await tester.enterText(
        find.widgetWithText(TextField, 'Rules'),
        'example.com',
      );
      await save(tester);

      final rules = tester.widget<TextField>(
        find.widgetWithText(TextField, 'Rules'),
      );
      expect(rules.decoration!.errorText, 'must name each rule once');
    });

    testWidgets('a period that deletes more asks first, as deleted data '
        'cannot come back', (tester) async {
      await openPolicy(tester);
      await tester.enterText(
        find.widgetWithText(TextField, 'Delete a computer unused for (days)'),
        '60',
      );
      await save(tester);
      expect(find.text('Delete old data?'), findsOneWidget);
      expect(
        find.textContaining('Deleted data cannot come back'),
        findsWidgets,
      );
      await tester.tap(find.text('Cancel'));
      await tester.pumpAndSettle();
      expect(api.teamCalls, isEmpty);

      await save(tester);
      await tester.tap(find.text('Save and delete'));
      await tester.pumpAndSettle();
      expect(api.teamCalls.single, contains('computers_days: 60'));
    });

    testWidgets('a change that deletes nothing more saves at once, with root '
        'commands and Action Recording', (tester) async {
      await openPolicy(
        tester,
        policy: const TeamPolicy(retention: Retention(messagesDays: 30)),
      );
      await tester.enterText(
        find.widgetWithText(TextField, 'Delete messages older than (days)'),
        '90',
      );
      await tester.tap(find.text('Root commands'));
      await tester.tap(find.text('Action Recording'));
      await save(tester);

      expect(find.text('Delete old data?'), findsNothing);
      expect(api.teamCalls, [
        'policy team-1 Research {network: {mode: allow_all, rules: []}, '
            'root_commands: true, retention: {messages_days: 90, '
            'computers_days: 0}, action_recording: true}',
      ]);
    });
  });

  testWidgets('the provider form sends the secret once, and never shows it '
      'back', (tester) async {
    final secret = randomSecret();
    await tester.pumpWidget(
      MaterialApp(
        home: SsoProviderScreen(teams: api, teamId: 'team-1'),
      ),
    );
    await tester.enterText(
      find.widgetWithText(TextField, 'Issuer'),
      'https://accounts.example.com',
    );
    await tester.enterText(find.widgetWithText(TextField, 'Client ID'), 'cid');
    await tester.enterText(
      find.widgetWithText(TextField, 'Client secret'),
      secret,
    );
    await tester.enterText(
      find.widgetWithText(TextField, 'Email domain'),
      'example.com',
    );
    await tester.tap(find.text('Save'));
    await tester.pumpAndSettle();

    expect(api.ssoInputs.single.clientSecret, secret);
    expect(find.text('Saved: https://accounts.example.com'), findsOneWidget);
    expectNotShown(tester, [secret]);

    api.teamRefusal = const ApiException(
      ErrorCode.invalid,
      'must be a lowercase domain such as example.com',
      field: 'email_domain',
    );
    await tester.tap(find.text('Save'));
    await tester.pumpAndSettle();
    final domain = tester.widget<TextField>(
      find.widgetWithText(TextField, 'Email domain'),
    );
    expect(domain.decoration!.errorText, contains('lowercase domain'));
  });

  testWidgets('Team Bots: share one of the account\'s bots, and chat with a '
      'Team Bot; the chat\'s settings are read-only, with the way back', (
    tester,
  ) async {
    inTeam(TeamRole.member);
    api.teamBotList = [
      const Bot(
        id: 'tb-1',
        name: 'Helper',
        model: ModelRef('xai', 'grok-5'),
        status: BotStatus.active,
        teamId: 'team-1',
      ),
    ];
    final h = ShellHarness(tester, api, FakeNotifier());
    await h.open();
    await tester.tap(find.widgetWithText(ListTile, 'Team'));
    await h.settleRoute();
    await tester.tap(find.text('Team Bots'));
    await h.settleRoute();

    await tester.tap(find.widgetWithText(SwitchListTile, 'Scout'));
    await tester.pump();
    expect(api.teamCalls, ['share bot-1 true']);
    expect(find.text('Scout'), findsNWidgets(2), reason: 'shared, and yours');

    await tester.tap(
      find.descendant(
        of: find.widgetWithText(ListTile, 'Helper'),
        matching: find.text('Chat'),
      ),
    );
    await h.settleRoute();
    expect(api.teamCalls.last, 'chat tb-1');
    expect(
      find.descendant(of: find.byType(AppBar), matching: find.text('Helper')),
      findsOneWidget,
    );

    await tester.tap(find.byTooltip('Settings of Helper'));
    await h.settleRoute();
    expect(
      find.textContaining("Its settings are the Team Bot's"),
      findsOneWidget,
    );
    expect(find.byType(TextField), findsNothing, reason: 'read-only');
    await tester.tap(find.widgetWithText(TextButton, 'Team Bots'));
    await h.settleRoute();
    expect(find.widgetWithText(ListTile, 'Helper'), findsOneWidget);
    expect(find.text('Chat'), findsNWidgets(2), reason: 'Helper and Scout');
    await h.close();
  });

  testWidgets("Settings links the account to its team's provider", (
    tester,
  ) async {
    final returns = FakeSsoReturns(returnTo: SsoReturnTo.app);
    final browser = FakeBrowser();
    tester.view.physicalSize = const Size(900, 2400);
    tester.view.devicePixelRatio = 1;
    addTearDown(tester.view.reset);
    await tester.pumpWidget(
      MaterialApp(
        home: SettingsScreen(
          api: api,
          notifier: null,
          signOut: () async {},
          browser: browser,
          ssoReturns: returns,
          inTeam: true,
        ),
      ),
    );
    await tester.pumpAndSettle();
    returns.arrive(SsoGranted('not started here', s256('another verifier')));
    await tester.pumpAndSettle();
    expect(find.textContaining('is linked'), findsNothing);

    await tester.tap(find.text("Link your organisation's sign-in"));
    await tester.pumpAndSettle();
    expect(api.teamCalls, ['link app']);
    expect(api.linkChallenges.single, hasLength(43));
    expect(browser.shown, [api.ssoPage]);

    returns.arrive(SsoGranted('g-of-another-tab', s256('another verifier')));
    await tester.pumpAndSettle();
    expect(find.textContaining('is linked'), findsNothing);

    returns.arrive(SsoGranted('g', api.linkChallenges.single));
    await tester.pumpAndSettle();
    expect(
      find.text("Your account is linked to your organisation's sign-in."),
      findsOneWidget,
    );
  });

  for (final (error, text) in [
    (
      SsoError.unauthenticated,
      "The link did not complete: your organisation's sign-in must answer "
          'with your own email, verified.',
    ),
    (SsoError.expired, 'The sign-in took too long. Start it again.'),
    (
      SsoError.unavailable,
      "Your organisation's sign-in could not be reached. Try again later.",
    ),
  ]) {
    testWidgets('Settings says why a link failed: ${error.name}', (
      tester,
    ) async {
      final returns = FakeSsoReturns(returnTo: SsoReturnTo.app);
      tester.view.physicalSize = const Size(900, 2400);
      tester.view.devicePixelRatio = 1;
      addTearDown(tester.view.reset);
      await tester.pumpWidget(
        MaterialApp(
          home: SettingsScreen(
            api: api,
            notifier: null,
            signOut: () async {},
            browser: FakeBrowser(),
            ssoReturns: returns,
            inTeam: true,
          ),
        ),
      );
      await tester.pumpAndSettle();
      await tester.tap(find.text("Link your organisation's sign-in"));
      await tester.pumpAndSettle();

      returns.arrive(SsoRefused(error, challenge: api.linkChallenges.single));
      await tester.pumpAndSettle();
      expect(find.text(text), findsOneWidget);
    });
  }

  testWidgets('Team skills: a member sees what others published and '
      'publishes its own, then makes it private again', (tester) async {
    inTeam(TeamRole.member);
    api
      ..teamSkillList = const [
        Skill(
          id: 'sk-team',
          name: 'weekly-report',
          description: "Bo's weekly report",
          instructions: 'Count the tasks.',
          files: [],
          teamId: 'team-1',
        ),
      ]
      ..skillList = const [
        Skill(
          id: 'sk-mine',
          name: 'notes',
          description: 'Take notes.',
          instructions: 'Write them down.',
          files: [],
        ),
      ];
    await openTeam(tester);
    await tester.tap(find.text('Team skills'));
    await tester.pumpAndSettle();
    expect(find.text('weekly-report'), findsOneWidget);
    expect(find.text("Bo's weekly report"), findsOneWidget);

    await tester.tap(find.widgetWithText(SwitchListTile, 'notes'));
    await tester.pumpAndSettle();
    expect(api.teamCalls.last, 'publish sk-mine to "team-1"');
    expect(
      tester
          .widget<SwitchListTile>(find.widgetWithText(SwitchListTile, 'notes'))
          .value,
      isTrue,
    );

    await tester.tap(find.widgetWithText(SwitchListTile, 'notes'));
    await tester.pumpAndSettle();
    expect(api.teamCalls.last, 'publish sk-mine to ""');
  });

  testWidgets('the audit log is offered to owners and managers only, and '
      'reads on a page at a time', (tester) async {
    AuditEvent event(int seq) => AuditEvent(
      seq: seq,
      kind: seq == 1 ? 'team.created' : 'team.member_added',
      time: DateTime.utc(2026, 12, 10, 9),
      actor: 'account/acc-1',
    );
    api.auditLog = [for (var seq = 1; seq <= auditPage + 1; seq++) event(seq)];

    inTeam(TeamRole.member);
    await openTeam(tester);
    expect(find.text('Audit log'), findsNothing);

    inTeam(TeamRole.manager);
    await openTeam(tester);
    await tester.tap(find.text('Audit log'));
    await tester.pumpAndSettle();
    expect(find.text('Team created'), findsOneWidget);
    expect(api.teamCalls, ['audit after 0']);

    await tester.scrollUntilVisible(find.text('Show more'), 200);
    await tester.tap(find.text('Show more'));
    await tester.pumpAndSettle();
    expect(api.teamCalls, ['audit after 0', 'audit after $auditPage']);
    expect(find.text('Show more'), findsNothing);
  });
}
