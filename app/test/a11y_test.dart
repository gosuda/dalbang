// Every control has a label and a finger-sized target, text keeps its
// contrast, and the keyboard reaches what a pointer can. The screen-reader
// passes run on devices; these checks hold the floor they start from.
import 'package:clock/clock.dart';
import 'package:dalbang/api/api.dart';
import 'package:dalbang/state/workspace.dart';
import 'package:dalbang/ui/channels.dart';
import 'package:dalbang/ui/files.dart';
import 'package:dalbang/ui/live_view.dart';
import 'package:dalbang/ui/mcp.dart';
import 'package:dalbang/ui/memory.dart';
import 'package:dalbang/ui/pages.dart';
import 'package:dalbang/ui/policy.dart';
import 'package:dalbang/ui/routine_editor.dart';
import 'package:dalbang/ui/routines.dart';
import 'package:dalbang/ui/skills.dart';
import 'package:dalbang/ui/settings.dart';
import 'package:dalbang/ui/sign_in.dart';
import 'package:dalbang/ui/sso_provider.dart';
import 'package:dalbang/ui/team.dart';
import 'package:dalbang/ui/team_bots.dart';
import 'package:dalbang/ui/team_list.dart';
import 'package:dalbang/ui/vault.dart';
import 'package:flutter/services.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:material_ui/material_ui.dart';

import 'fakes.dart';
import 'team_fakes.dart';
import 'harness.dart';

Future<void> meetsGuidelines(WidgetTester tester) async {
  // Buttons fade from their disabled look as their data loads; the check
  // reads the screen once the fade is over.
  await tester.pump(const Duration(seconds: 1));
  await expectLater(tester, meetsGuideline(labeledTapTargetGuideline));
  await expectLater(tester, meetsGuideline(androidTapTargetGuideline));
  await expectLater(tester, meetsGuideline(textContrastGuideline));
}

void main() {
  late FakeApi api;

  setUp(() {
    useMemoryPrefs();
    api = FakeApi()
      ..botList = [scout, other]
      ..teamList = const [
        TeamSummary(id: 'team-1', name: 'Research', hasSsoProvider: true),
        TeamSummary(id: 'team-2', name: 'Lab', hasSsoProvider: false),
      ]
      ..status = const ServerStatus(
        voice: VoiceSupport.none,
        diskNearlyFull: true,
      )
      ..usageAnswer = Usage(
        from: DateTime.utc(2026, 12),
        to: DateTime.utc(2027),
        input: 10,
        cachedInput: 0,
        output: 5,
        budget: 100,
        reached: false,
      )
      ..ruleList = const [
        Rule(
          id: 'b1',
          kind: RuleKind.askFirst,
          scope: RuleScope(effect: Effect.gated),
          builtin: true,
        ),
        Rule(
          id: 'r1',
          kind: RuleKind.allow,
          scope: RuleScope(tool: 'fetch'),
        ),
      ]
      ..items = const [
        VaultItem(id: 'i1', name: 'Token', kind: VaultKind.secureValue),
      ]
      ..memoryEntries = {
        scout.id: const [
          MemoryEntry(
            id: 'e1',
            botId: 'bot-1',
            kind: MemoryKind.fact,
            text: 'The office closes at 6.',
            source: ChatSource('task-1'),
            proposedBy: 'acc-2',
            state: MemoryState.pending,
            untrusted: true,
          ),
        ],
      }
      ..routineList = {
        scout.id: const [
          Routine(
            id: 'r1',
            botId: 'bot-1',
            name: 'Status',
            instructions: 'Watch it.',
            triggers: [
              Trigger(id: 't1', spec: WebhookSpec(), endpoint: '/v1/hooks/t1'),
              Trigger(
                id: 't2',
                spec: PageWatchSpec(
                  url: 'https://status.example.com',
                  everyMinutes: 15,
                  change: WatchChange.appears,
                  text: 'outage',
                ),
              ),
              Trigger(
                id: 't3',
                spec: EmailSpec(
                  mailboxItem: 'i1',
                  host: 'imap.example.com',
                  port: 993,
                  folder: 'INBOX',
                ),
              ),
              Trigger(
                id: 't4',
                spec: ScheduleSpec(
                  syntax: ScheduleSyntax.cron,
                  rule: '0 9 * * *',
                  timeZone: 'UTC',
                ),
              ),
            ],
            pausedBy: PauseCause.budget,
          ),
        ],
      }
      ..skillList = const [
        Skill(
          id: 's1',
          name: 'weekly-report',
          description: 'Use for the weekly report.',
          instructions: 'Write it.',
          files: [],
        ),
      ]
      ..mcpList = const [
        McpServer(
          id: 'm1',
          name: 'github',
          transport: RemoteTransport(RemoteKind.sse, 'https://mcp.example.com'),
          auth: OAuthAuth([]),
          enabled: true,
          state: McpState.needsSignIn,
          tools: [McpTool('search', 'Finds.', Effect.external)],
        ),
      ]
      ..pageList = const [
        PublishedPage(
          id: 'P1',
          botId: 'bot-1',
          title: 'Report',
          format: PageFormat.html,
          access: PageAccess.link,
        ),
      ]
      ..dirs = {
        '/home/ubuntu': [
          FileEntry(
            path: '/home/ubuntu/a.txt',
            kind: FileKind.file,
            size: 1,
            modTime: DateTime.utc(2026, 12, 9),
          ),
        ],
      };
  });

  testWidgets('the shell with a card, a form and every banner', (tester) async {
    final semantics = tester.ensureSemantics();
    final h = ShellHarness(tester, api, FakeNotifier());
    await h.open();
    await h.select('Scout');
    await h.emit(
      ApprovalRequested(
        approvalId: 'ap-1',
        taskId: 'task-1',
        tool: 'browser',
        action: 'Submit the order form',
        target: 'shop.example.com',
        scope: const RuleScope(tool: 'browser'),
        expiresAt: clock.now().add(const Duration(minutes: 5)),
      ),
    );
    await h.emit(
      const SecureFormRequested(
        formId: 'f1',
        taskId: 'task-1',
        kind: VaultKind.login,
        name: 'Shop login',
        reason: 'The shop asks me to sign in.',
      ),
    );
    await h.emit(
      const TaskStateChanged(
        taskId: 'task-1',
        to: TaskState.blocked,
        problem: TaskProblem.computer,
      ),
    );
    await h.openPanel();
    await meetsGuidelines(tester);
    await h.close();
    semantics.dispose();
  });

  testWidgets('a voice conversation with a card and a spoken line', (
    tester,
  ) async {
    final semantics = tester.ensureSemantics();
    api.status = const ServerStatus(
      voice: VoiceSupport.realtime,
      diskNearlyFull: false,
    );
    final h = ShellHarness(tester, api, FakeNotifier());
    await h.open();
    await h.select('Scout');
    await tester.tap(find.byTooltip('Talk with Scout'));
    await tester.pump();
    await h.say(api.voiceLinks.last, {
      'type': 'state',
      'state': 'speaking',
      'task_id': 'task-1',
    });
    await h.emit(
      const ApprovalRequested(
        approvalId: 'ap-1',
        taskId: 'task-1',
        tool: 'browser',
        action: 'Submit the order form',
        target: 'shop.example.com',
      ),
    );
    await h.emit(
      const VoiceTranscript(
        sessionId: 'vs-1',
        from: Speaker.assistant,
        text: 'It leaves at nine',
        cut: true,
      ),
    );
    await meetsGuidelines(tester);
    await h.close();
    semantics.dispose();
  });

  testWidgets('the full-screen live view under control', (tester) async {
    final semantics = tester.ensureSemantics();
    final h = ShellHarness(tester, api, FakeNotifier());
    await h.open();
    await h.openPanel();
    await tester.tap(find.byTooltip('Full screen'));
    await tester.pumpAndSettle();
    api.links.single.server.add(const ScreenResize(4, 3));
    await tester.pump();
    await tester.tap(find.text('Take control'));
    api.links.single.server.add(
      LeaseFrame(
        held: true,
        expiresAt: clock.now().add(const Duration(seconds: 15)),
      ),
    );
    await tester.pump();
    expect(
      tester.getSemantics(
        find.descendant(
          of: find.byType(LiveViewScreen),
          matching: find.bySemanticsLabel('Computer screen'),
        ),
      ),
      isSemantics(
        label: 'Computer screen',
        hint: 'Your keys go to the computer. Press F8 to leave the screen.',
      ),
    );
    await meetsGuidelines(tester);
    await h.close();
    semantics.dispose();
  });

  testWidgets('the phone: the chip bar and the sheet, with a card waiting', (
    tester,
  ) async {
    final semantics = tester.ensureSemantics();
    final h = ShellHarness(tester, api, FakeNotifier());
    await h.open(width: 390, height: 844);
    await h.openPanel();
    api.links.single.server.add(const ScreenResize(1280, 800));
    await tester.pump();
    await h.emit(
      const ApprovalRequested(
        approvalId: 'ap-1',
        taskId: 'task-1',
        tool: 'browser',
        action: 'Submit the order form',
        target: 'shop.example.com',
        review: AutoReview(ReviewVerdict.ask, 'It spends money.'),
      ),
    );
    expect(
      find.descendant(
        of: find.byType(LiveViewChip),
        matching: find.bySemanticsLabel('Watching'),
      ),
      findsOneWidget,
    );
    expect(find.bySemanticsLabel(RegExp('^Live view')), findsOneWidget);
    for (final control in ['Full screen', 'Close the live view']) {
      expect(find.byTooltip(control), findsOneWidget, reason: control);
    }
    await meetsGuidelines(tester);
    await h.close();
    semantics.dispose();
  });

  testWidgets('the phone held sideways: the takeover under control', (
    tester,
  ) async {
    final semantics = tester.ensureSemantics();
    final h = ShellHarness(tester, api, FakeNotifier());
    await h.open(width: 844, height: 390);
    await h.openPanel();
    await tester.tap(find.byTooltip('Full screen'));
    await h.settleRoute();
    final link = api.links.single;
    link.server.add(const ScreenResize(1280, 800));
    await tester.pump();
    await tester.tap(find.text('Take control'));
    link.server.add(
      LeaseFrame(
        held: true,
        expiresAt: clock.now().add(const Duration(seconds: 15)),
      ),
    );
    await tester.pump();
    await tester.tap(find.byTooltip('Type text'));
    await tester.pump();

    expect(find.byType(AppBar), findsNothing);
    for (final tooltip in ['Back', 'Type text', 'Type']) {
      expect(find.byTooltip(tooltip), findsOneWidget, reason: tooltip);
    }
    for (final label in ["I'm done", 'Type text into the computer']) {
      expect(
        find.descendant(
          of: find.byType(LiveViewScreen),
          matching: find.bySemanticsLabel(label),
        ),
        findsOneWidget,
        reason: label,
      );
    }
    await meetsGuidelines(tester);
    await h.close();
    semantics.dispose();
  });

  for (final (name, screen) in <(String, Widget Function(FakeApi))>[
    (
      'settings',
      (api) => SettingsScreen(
        api: api,
        notifier: FakeNotifier(),
        signOut: () async {},
        browser: FakeBrowser(),
        ssoReturns: FakeSsoReturns(),
        inTeam: true,
      ),
    ),
    ('vault', (api) => VaultScreen(vault: api)),
    ('memory', (api) => MemoryScreen(memory: api, bot: scout)),
    (
      'routines',
      (api) => RoutinesScreen(routines: api, vault: api, bot: scout),
    ),
    (
      'routine editor',
      (api) => RoutineEditor(
        routines: api,
        vault: api,
        botId: scout.id,
        routine: api.routineList[scout.id]!.single,
      ),
    ),
    ('skills', (api) => SkillsScreen(skills: api)),
    ('skill editor', (api) => SkillEditor(skills: api, skillId: 's1')),
    (
      'MCP servers',
      (api) => McpScreen(
        workspace: Workspace(
          api: api,
          marks: memoryMarks(),
          browser: FakeBrowser(),
        ),
      ),
    ),
    (
      'pages',
      (api) =>
          PagesScreen(pages: api, bots: const [scout], browser: FakeBrowser()),
    ),
    ('files', (api) => FilesScreen(files: api, local: FakeLocalFiles())),
    (
      'team, in no team',
      (api) => TeamScreen(
        workspace: Workspace(
          api: api,
          marks: memoryMarks(),
          browser: FakeBrowser(),
        )..account = api.account,
      ),
    ),
    (
      'Team Bots',
      (api) => TeamBotsScreen(
        workspace: Workspace(
          api: api,
          marks: memoryMarks(),
          browser: FakeBrowser(),
        )..teamBots = const [],
      ),
    ),
    (
      'policy',
      (api) => PolicyScreen(
        workspace: Workspace(
          api: api,
          marks: memoryMarks(),
          browser: FakeBrowser(),
        ),
        team: research,
      ),
    ),
    (
      'teams',
      (api) => TeamListScreen(
        workspace: Workspace(
          api: api,
          marks: memoryMarks(),
          browser: FakeBrowser(),
        ),
      ),
    ),
    (
      'sign-in provider',
      (api) => SsoProviderScreen(teams: api, teamId: research.id),
    ),
    (
      'sign-in',
      (api) => SignInScreen(
        gateway: FakeGateway(api),
        onSignedIn: (_, _) {},
        browser: FakeBrowser(),
        ssoReturns: FakeSsoReturns(),
      ),
    ),
  ]) {
    testWidgets('the $name screen', (tester) async {
      final semantics = tester.ensureSemantics();
      await tester.pumpWidget(MaterialApp(home: screen(api)));
      await tester.pumpAndSettle();
      await meetsGuidelines(tester);
      semantics.dispose();
    });
  }

  testWidgets('the channels screen', (tester) async {
    final semantics = tester.ensureSemantics();
    api.channelList = const [
      Channel(
        id: 'ch-1',
        botId: 'bot-1',
        spec: TeamsSettings(
          appId: '00000000-0000-0000-0000-000000000001',
          tenantId: '00000000-0000-0000-0000-000000000002',
          clientSecretItem: 'i1',
        ),
        enabled: true,
        state: ChannelState.failed,
        problem: ChannelProblem.credentials,
      ),
      Channel(
        id: 'ch-x',
        botId: 'bot-1',
        spec: XAccount(userId: '2244994945', username: 'ada'),
        enabled: true,
        state: ChannelState.ready,
      ),
    ];
    final workspace = Workspace(
      api: api,
      marks: memoryMarks(),
      browser: FakeBrowser(),
    );
    addTearDown(workspace.dispose);
    await workspace.readChannels();
    await tester.pumpWidget(
      MaterialApp(
        home: ChannelsScreen(workspace: workspace, bot: scout),
      ),
    );
    await tester.pumpAndSettle();
    await meetsGuidelines(tester);
    semantics.dispose();
  });

  testWidgets('the keyboard alone signs in', (tester) async {
    final gateway = FakeGateway(api);
    final signedIn = <Uri>[];
    await tester.pumpWidget(
      MaterialApp(
        home: SignInScreen(
          gateway: gateway,
          onSignedIn: (_, server) => signedIn.add(server),
          browser: FakeBrowser(),
          ssoReturns: FakeSsoReturns(),
        ),
      ),
    );
    await tester.sendKeyEvent(LogicalKeyboardKey.tab);
    await tester.pump();
    tester.testTextInput.enterText('https://dalbang.test');
    await tester.testTextInput.receiveAction(TextInputAction.done);
    await tester.pumpAndSettle();
    // Change server, then the Sign in, Invite and Organisation segments,
    // then the email.
    for (var i = 0; i < 5; i++) {
      await tester.sendKeyEvent(LogicalKeyboardKey.tab);
    }
    await tester.pump();
    tester.testTextInput.enterText('ada@example.com');
    await tester.sendKeyEvent(LogicalKeyboardKey.tab);
    await tester.pump();
    tester.testTextInput.enterText('a long enough secret');
    await tester.testTextInput.receiveAction(TextInputAction.done);
    await tester.pumpAndSettle();
    expect(
      gateway.calls.last,
      'signIn https://dalbang.test/ ada@example.com a long enough secret',
    );
    expect(signedIn, [Uri.parse('https://dalbang.test/')]);
  });

  testWidgets('the keyboard alone opens a bot and allows a card', (
    tester,
  ) async {
    final h = ShellHarness(tester, api, FakeNotifier());
    await h.open();
    final scoutTile = find.widgetWithText(ListTile, 'Scout');
    for (
      var i = 0;
      i < 30 &&
          !Focus.of(
            tester.element(
              find.descendant(of: scoutTile, matching: find.text('Scout')),
            ),
          ).hasFocus;
      i++
    ) {
      await tester.sendKeyEvent(LogicalKeyboardKey.tab);
      await tester.pump();
    }
    await tester.sendKeyEvent(LogicalKeyboardKey.enter);
    await tester.pump();
    expect(find.widgetWithText(AppBar, 'Scout'), findsOneWidget);

    await h.emit(
      const ApprovalRequested(
        approvalId: 'ap-1',
        taskId: 'task-1',
        tool: 'browser',
        action: 'Submit',
        target: 'shop.example.com',
      ),
    );
    final allow = find.widgetWithText(FilledButton, 'Allow once');
    for (
      var i = 0;
      i < 40 &&
          !Focus.of(
            tester.element(
              find.descendant(of: allow, matching: find.text('Allow once')),
            ),
          ).hasFocus;
      i++
    ) {
      await tester.sendKeyEvent(LogicalKeyboardKey.tab);
      await tester.pump();
    }
    await tester.sendKeyEvent(LogicalKeyboardKey.enter);
    await tester.pump();
    expect(api.decisions, ['ap-1 allow_once']);
    await h.close();
  });

  /// tabTo moves the keyboard focus onto target, as a person pressing Tab.
  Future<void> tabTo(WidgetTester tester, Finder target) async {
    for (var i = 0; i < 60 && !Focus.of(tester.element(target)).hasFocus; i++) {
      await tester.sendKeyEvent(LogicalKeyboardKey.tab);
      await tester.pump();
    }
    expect(Focus.of(tester.element(target)).hasFocus, isTrue);
  }

  testWidgets('the keyboard alone approves a memory entry', (tester) async {
    await tester.pumpWidget(
      MaterialApp(
        home: MemoryScreen(memory: api, bot: scout),
      ),
    );
    await tester.pumpAndSettle();
    await tabTo(
      tester,
      find.descendant(
        of: find.widgetWithText(TextButton, 'Approve'),
        matching: find.text('Approve'),
      ),
    );
    await tester.sendKeyEvent(LogicalKeyboardKey.enter);
    await tester.pumpAndSettle();
    expect(api.memoryCalls, ['decide e1 approve']);
  });

  testWidgets('the keyboard alone makes a routine and closes its webhook key '
      'dialog', (tester) async {
    api.nextKeys = const [WebhookKey('trigger-new-0', 'shown-once')];
    await tester.pumpWidget(
      MaterialApp(
        home: RoutineEditor(routines: api, vault: api, botId: scout.id),
      ),
    );
    await tester.pumpAndSettle();
    await tabTo(tester, find.text('Add webhook'));
    await tester.sendKeyEvent(LogicalKeyboardKey.enter);
    await tester.pumpAndSettle();
    await tabTo(tester, find.text('Save'));
    await tester.sendKeyEvent(LogicalKeyboardKey.enter);
    await tester.pumpAndSettle();
    expect(find.text('shown-once'), findsOneWidget);
    await tabTo(tester, find.text('Done'));
    await tester.sendKeyEvent(LogicalKeyboardKey.enter);
    await tester.pumpAndSettle();
    expect(find.text('shown-once'), findsNothing);
  });

  testWidgets('the keyboard alone turns an MCP server off', (tester) async {
    final workspace = Workspace(
      api: api,
      marks: memoryMarks(),
      browser: FakeBrowser(),
    );
    addTearDown(workspace.dispose);
    await tester.pumpWidget(MaterialApp(home: McpScreen(workspace: workspace)));
    await tester.pumpAndSettle();
    await tabTo(tester, find.text('github'));
    await tester.sendKeyEvent(LogicalKeyboardKey.space);
    await tester.pumpAndSettle();
    expect(api.mcpInputs.single.enabled, isFalse);
  });
}
