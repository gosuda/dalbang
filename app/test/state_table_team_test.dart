// The team rows of docs/state-table.md, 25 for a Team Bot and 37 to 41,
// one test each. Each feeds the row's server signal through the fake API
// into the real client, and checks the four surfaces: the sidebar badge,
// the chat banner, the live-view overlay at all three sizes, and the
// notification.
import 'package:dalbang/api/api.dart';
import 'package:dalbang/main.dart';
import 'package:dalbang/state/sso.dart';
import 'package:dalbang/ui/live_view.dart';
import 'package:dalbang/ui/sidebar.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:material_ui/material_ui.dart';

import 'fakes.dart';
import 'harness.dart';
import 'team_fakes.dart';

/// How often the client reads the team, as the server's status.
const poll = Duration(minutes: 1);

void main() {
  late FakeApi api;
  late FakeNotifier notifier;

  setUp(() {
    useMemoryPrefs();
    api = FakeApi()
      ..botList = [scout, other]
      ..teamView = TeamView(research, member('acc-1', 'Ada', TeamRole.owner))
      ..memberList = [
        member('acc-1', 'Ada', TeamRole.owner),
        member('acc-2', 'Bo', TeamRole.member),
      ];
    notifier = FakeNotifier();
  });

  /// withPolicy makes the team's policy policy, as the next read finds it.
  void withPolicy(TeamPolicy policy) => api.teamView = TeamView(
    Team(
      id: research.id,
      name: research.name,
      policy: policy,
      createdAt: research.createdAt,
    ),
    api.teamView!.membership,
  );

  Finder policyMark() => find.descendant(
    of: find.byType(ComputerChipView),
    matching: find.byTooltip("Your team's policy limits this computer"),
  );

  /// shownOnEveryChat checks that text shows on Other's chat and Scout's.
  Future<void> shownOnEveryChat(ShellHarness h, String text) async {
    expect(find.text(text), findsOneWidget, reason: "Other's chat");
    await h.select('Scout');
    expect(find.text(text), findsOneWidget, reason: "Scout's chat");
    await h.select('Other');
  }

  testWidgets('25 a member\'s chat proposes memory to the Team Bot: its '
      'owner sees attention, the member by name, and a notice', (tester) async {
    const teamScout = Bot(
      id: 'bot-1',
      name: 'Scout',
      model: ModelRef('xai', 'grok-5'),
      status: BotStatus.active,
      teamId: 'team-1',
    );
    api
      ..botList = [teamScout, other]
      ..memoryEntries = {
        'bot-1': [
          const MemoryEntry(
            id: 'entry-1',
            botId: 'bot-1',
            kind: MemoryKind.fact,
            text: 'The office closes at 6.',
            source: ChatSource('task-9'),
            proposedBy: 'acc-2',
            state: MemoryState.pending,
          ),
        ],
      };
    final h = ShellHarness(tester, api, notifier);
    await h.open();
    await h.emit(
      const MemoryProposed(
        entryId: 'entry-1',
        kind: MemoryKind.fact,
        proposedBy: 'acc-2',
      ),
    );

    expect(h.badge('Scout'), 'Needs attention');
    expect(notifier.texts, ['Scout has a memory entry to approve']);
    await h.noOverlay();
    await h.select('Scout');
    expect(
      find.text(
        "Bo proposed a fact for Scout's memory: The office closes at 6.",
      ),
      findsOneWidget,
    );
    await tester.tap(find.widgetWithText(TextButton, 'Approve'));
    await tester.pump();
    expect(api.memoryCalls, ['decide entry-1 approve']);
    await h.close();
  });

  testWidgets('37 removed from the team: a dismissible banner on every chat '
      'and a notice; no badge or overlay', (tester) async {
    final h = ShellHarness(tester, api, notifier);
    await h.open();
    const banner =
        'You are no longer in Research. Your shared bots and skills are '
        'private again, and your chats with its Team Bots are archived.';
    expect(find.text(banner), findsNothing);

    tester.binding
      ..handleAppLifecycleStateChanged(AppLifecycleState.inactive)
      ..handleAppLifecycleStateChanged(AppLifecycleState.hidden);
    api.teamView = null;
    await tester.pump(poll);
    expect(notifier.texts, ['You were removed from Research']);
    tester.binding
      ..handleAppLifecycleStateChanged(AppLifecycleState.inactive)
      ..handleAppLifecycleStateChanged(AppLifecycleState.resumed);
    await tester.pump();

    await shownOnEveryChat(h, banner);
    expect(h.badge('Scout'), isNull);
    expect(h.badge('Other'), isNull);
    await h.noOverlay();
    await tester.tap(find.byTooltip('Dismiss'));
    await tester.pump();
    expect(find.text(banner), findsNothing);

    await tester.pump(poll);
    expect(find.text(banner), findsNothing, reason: 'still in no team');
    await h.close();
  });

  testWidgets('37 an account that was in no team was removed from none', (
    tester,
  ) async {
    api.teamView = null;
    final h = ShellHarness(tester, api, notifier);
    await h.open();
    await tester.pump(poll);
    expect(find.textContaining('no longer in'), findsNothing);
    expect(notifier.shown, isEmpty);
    await h.close();
  });

  testWidgets('38 Team Bot no longer shared: the chat its owner stops '
      'sharing is archived, says so, and keeps its history', (tester) async {
    const teamBot = Bot(
      id: 'tb-1',
      name: 'Helper',
      model: ModelRef('xai', 'grok-5'),
      status: BotStatus.active,
      teamId: 'team-1',
    );
    Bot chat(BotStatus status) => Bot(
      id: 'chat-1',
      name: 'Helper',
      model: const ModelRef('xai', 'grok-5'),
      status: status,
      teamBotId: 'tb-1',
    );
    api
      ..botList = [scout, other, chat(BotStatus.active)]
      ..teamBotList = [teamBot];
    final h = ShellHarness(tester, api, notifier);
    await h.open();
    api.emit(
      'chat-1',
      const MessagePosted(
        taskId: 't',
        from: Speaker.user,
        text: 'What did we decide?',
      ),
      time: DateTime.utc(2026, 12, 1),
    );
    await tester.pump();
    expect(h.badge('Helper'), isNull);

    api
      ..teamBotList = []
      ..botList = [scout, other, chat(BotStatus.archived)];
    await tester.pump(poll);

    expect(h.badge('Helper'), 'Archived');
    expect(h.badge('Scout'), isNull);
    const banner =
        'Helper is no longer shared with your team, so this chat is '
        'archived. Its history stays.';
    expect(find.text(banner), findsNothing, reason: "Other's chat");
    await h.select('Helper');
    expect(find.text(banner), findsOneWidget);
    expect(find.text('What did we decide?'), findsOneWidget);
    await h.noOverlay();
    expect(notifier.shown, isEmpty);
    await h.close();
  });

  testWidgets('38 an archived chat whose Team Bot is still shared is not '
      'row 38', (tester) async {
    const teamBot = Bot(
      id: 'tb-1',
      name: 'Helper',
      model: ModelRef('xai', 'grok-5'),
      status: BotStatus.active,
      teamId: 'team-1',
    );
    api
      ..botList = [
        scout,
        other,
        const Bot(
          id: 'chat-1',
          name: 'Helper',
          model: ModelRef('xai', 'grok-5'),
          status: BotStatus.archived,
          teamBotId: 'tb-1',
        ),
      ]
      ..teamBotList = [teamBot];
    final h = ShellHarness(tester, api, notifier);
    await h.open();
    expect(h.badge('Helper'), isNull);
    await h.select('Helper');
    expect(find.textContaining('no longer shared'), findsNothing);
    await h.close();
  });

  testWidgets('39 team policy limits the computer: the policy mark, the '
      'words of each mode and of root commands, dismissible until the '
      'policy changes', (tester) async {
    final texts = {
      NetworkMode.allowlistOnly:
          "Your team's computers reach only the sites your team lists.",
      NetworkMode.defaultsAndAllowlist:
          "Your team's computers reach only common package and code sites "
          'and the sites your team lists.',
      NetworkMode.denyListed:
          "Your team's computers reach every site but those your team "
          'blocks.',
    };
    withPolicy(
      const TeamPolicy(
        network: NetworkPolicy(NetworkMode.allowlistOnly, ['example.com']),
      ),
    );
    final h = ShellHarness(tester, api, notifier);
    await h.open();

    expect(policyMark(), findsOneWidget);
    await shownOnEveryChat(h, texts[NetworkMode.allowlistOnly]!);
    expect(h.badge('Scout'), isNull);
    await h.noOverlay();
    expect(notifier.shown, isEmpty);

    await tester.tap(find.byTooltip('Dismiss'));
    await tester.pump();
    expect(find.text(texts[NetworkMode.allowlistOnly]!), findsNothing);
    await tester.pump(poll);
    expect(
      find.text(texts[NetworkMode.allowlistOnly]!),
      findsNothing,
      reason: 'the same policy read again',
    );
    expect(policyMark(), findsOneWidget, reason: 'the mark stays');

    for (final mode in [
      NetworkMode.defaultsAndAllowlist,
      NetworkMode.denyListed,
    ]) {
      withPolicy(TeamPolicy(network: NetworkPolicy(mode)));
      await tester.pump(poll);
      expect(find.text(texts[mode]!), findsOneWidget, reason: mode.wire);
    }

    withPolicy(const TeamPolicy(rootCommands: true));
    await tester.pump(poll);
    expect(find.text('Bots may ask to run commands as root.'), findsOneWidget);
    expect(policyMark(), findsOneWidget);

    withPolicy(const TeamPolicy());
    await tester.pump(poll);
    expect(find.textContaining("Your team's computers"), findsNothing);
    expect(find.textContaining('as root'), findsNothing);
    expect(policyMark(), findsNothing);
    await h.close();
  });

  testWidgets('40 team deletes old data: each period on every chat, '
      'dismissible until the retention changes', (tester) async {
    withPolicy(
      const TeamPolicy(
        retention: Retention(messagesDays: 90, computersDays: 60),
      ),
    );
    final h = ShellHarness(tester, api, notifier);
    await h.open();
    const both =
        'Your team deletes messages older than 90 days. Your team deletes a '
        'computer unused for 60 days, with its files.';

    await shownOnEveryChat(h, both);
    expect(h.badge('Scout'), isNull);
    expect(find.byType(Chip), findsNothing);
    await h.noOverlay();
    expect(notifier.shown, isEmpty);

    await tester.tap(find.byTooltip('Dismiss'));
    await tester.pump();
    expect(find.text(both), findsNothing);

    withPolicy(const TeamPolicy(retention: Retention(messagesDays: 30)));
    await tester.pump(poll);
    expect(
      find.text('Your team deletes messages older than 30 days.'),
      findsOneWidget,
    );

    withPolicy(const TeamPolicy());
    await tester.pump(poll);
    expect(find.textContaining('Your team deletes'), findsNothing);
    await h.close();
  });

  for (final (error, text) in [
    (
      SsoError.unauthenticated,
      "Your organisation's sign-in did not let you in. Ask your team's owner "
          'to invite you, or sign in with your password and link your '
          'account.',
    ),
    (SsoError.expired, 'The sign-in took too long. Start it again.'),
    (
      SsoError.unavailable,
      "Your organisation's sign-in could not be reached. Try again later.",
    ),
  ]) {
    testWidgets('41 single sign-on failed, ${error.name}: the sign-in screen '
        'says why, in place of the app', (tester) async {
      await tester.pumpWidget(
        DalbangApp(
          gateway: FakeGateway(api),
          notifier: notifier,
          marks: (_) => memoryMarks(),
          local: FakeLocalFiles(),
          browser: FakeBrowser(),
          voice: FakeVoice().devices,
          returns: null,
          ssoReturns: FakeSsoReturns(),
          opened: SsoRefused(error),
        ),
      );
      await tester.pumpAndSettle();

      expect(find.text(text), findsOneWidget);
      expect(find.widgetWithText(TextField, 'Server address'), findsOneWidget);
      expect(find.byType(Sidebar), findsNothing);
      expect(find.byType(LiveViewChip), findsNothing);
      expect(notifier.shown, isEmpty);
    });
  }
}
