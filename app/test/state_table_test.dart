// One test per row of docs/state-table.md. Each feeds the row's server
// signal through the fake API into the real shell, and checks the four
// surfaces: the sidebar badge, the chat banner, the live-view overlay at all
// three sizes, and the notification.
import 'dart:async';

import 'package:clock/clock.dart';
import 'package:dalbang/api/api.dart';
import 'package:dalbang/main.dart';
import 'package:dalbang/native/device.dart';
import 'package:dalbang/ui/shell.dart';
import 'package:dalbang/ui/live_view.dart';
import 'package:dalbang/ui/routine_editor.dart';
import 'package:dalbang/ui/sidebar.dart';
import 'package:flutter/services.dart';
import 'package:flutter_markdown_plus/flutter_markdown_plus.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:material_ui/material_ui.dart';

import 'fakes.dart';
import 'team_fakes.dart';
import 'harness.dart';
import 'secrets.dart';

void main() {
  late FakeApi api;
  late FakeNotifier notifier;

  setUp(() {
    useMemoryPrefs();
    api = FakeApi()..botList = [scout, other];
    notifier = FakeNotifier();
  });

  /// The label on the computer chip at the top of the sidebar.
  Finder computerChip(String text) => find.descendant(
    of: find.byType(ComputerChipView),
    matching: find.text(text),
  );

  testWidgets('1 first run: the first-run screen replaces the app', (
    tester,
  ) async {
    final gateway = FakeGateway(api)..claimed = false;
    await tester.pumpWidget(
      DalbangApp(
        gateway: gateway,
        notifier: notifier,
        marks: (_) => memoryMarks(),
        local: FakeLocalFiles(),
        browser: FakeBrowser(),
        voice: FakeVoice().devices,
        returns: null,
        ssoReturns: FakeSsoReturns(),
      ),
    );
    await tester.enterText(
      find.widgetWithText(TextField, 'Server address'),
      'https://dalbang.test',
    );
    await tester.tap(find.text('Continue'));
    await tester.pumpAndSettle();

    expect(gateway.calls, ['setupClaimed https://dalbang.test/']);
    expect(find.text('Set up this server'), findsWidgets);
    expect(find.widgetWithText(TextField, 'Setup token'), findsOneWidget);
    expect(find.text('Sign in'), findsNothing);
    expect(find.byType(Sidebar), findsNothing);
    expect(find.byType(LiveViewChip), findsNothing);
    expect(notifier.shown, isEmpty);
  });

  testWidgets('2 waking: chip, banner and spinner; no notification', (
    tester,
  ) async {
    final h = ShellHarness(tester, api, notifier);
    api.computerStatus = ComputerStatus(
      ComputerState.booting,
      since: DateTime.utc(2026, 12, 9),
    );
    await h.open();

    expect(computerChip('Waking'), findsOneWidget);
    expect(h.badge('Scout'), isNull);
    expect(
      find.textContaining('Waking your computer. A first wake downloads'),
      findsOneWidget,
    );
    await h.atAllSizes((within, size) {
      expect(
        within(find.text('Waking your computer')),
        findsWidgets,
        reason: size,
      );
      if (size != 'chip') {
        expect(
          within(find.byType(CircularProgressIndicator)),
          findsOneWidget,
          reason: size,
        );
      }
    });
    expect(notifier.shown, isEmpty);
    await h.close();
  });

  testWidgets('3 cold-boot fallback: a dismissible banner only', (
    tester,
  ) async {
    final h = ShellHarness(tester, api, notifier);
    api.computerStatus = ComputerStatus(
      ComputerState.ready,
      since: DateTime.utc(2026, 12, 9),
      coldBootFallback: true,
    );
    await h.open();
    const text =
        'Your computer restarted instead of resuming. Your files are safe; '
        'windows that were open are closed.';

    expect(find.byType(Chip), findsNothing);
    expect(find.text(text), findsOneWidget);
    await h.select('Scout');
    expect(find.text(text), findsOneWidget);
    await h.noOverlay();
    expect(notifier.shown, isEmpty);

    await tester.tap(find.byTooltip('Dismiss'));
    await tester.pump();
    expect(find.text(text), findsNothing);
    await h.close();
  });

  testWidgets('4 waiting for the screen: the overlay, with Retry once closed', (
    tester,
  ) async {
    final h = ShellHarness(tester, api, notifier);
    await h.open();
    expect(h.badge('Scout'), isNull);
    expect(find.byType(Chip), findsNothing);
    await h.openPanel();
    final link = api.links.single;
    expect(
      find.descendant(
        of: find.byType(LiveViewPanel),
        matching: find.text('Waiting for the screen'),
      ),
      findsWidgets,
    );
    expect(find.text('Retry'), findsNothing);
    await h.closePanel();
    await h.overlayShows('Waiting for the screen');

    await h.openPanel();
    api.links.last.server.add(
      const ErrorFrame(
        ApiException(ErrorCode.unavailable, 'the screen is not up'),
        null,
      ),
    );
    unawaited(api.links.last.server.close());
    await tester.pump();
    expect(find.text('Waiting for the screen'), findsWidgets);
    await tester.tap(find.text('Retry'));
    await tester.pump();
    expect(api.links.length, greaterThan(1));
    expect(link.closed, isTrue);
    expect(notifier.shown, isEmpty);
    await h.close();
  });

  ApprovalRequested card({RuleScope? scope, Duration? left}) =>
      ApprovalRequested(
        approvalId: 'ap-1',
        taskId: 'task-1',
        tool: 'browser',
        action: 'Submit the order form',
        target: 'shop.example.com',
        vaultItem: 'Shop login',
        review: const AutoReview(ReviewVerdict.ask, 'It spends money.'),
        taint: 'The page shop.example.com',
        scope: scope,
        expiresAt: left == null ? null : clock.now().add(left),
      );

  testWidgets('5 card waiting: needs attention, the card, the strip and a '
      'notice', (tester) async {
    final h = ShellHarness(tester, api, notifier);
    await h.open();
    await h.emit(
      card(
        scope: const RuleScope(
          tool: 'browser',
          target: TargetPattern(TargetKind.domain, 'shop.example.com'),
        ),
        left: const Duration(minutes: 30),
      ),
    );

    expect(h.badge('Scout'), 'Needs attention');
    expect(notifier.texts, [
      'Scout needs your approval: Submit the order form',
    ]);
    await h.overlayShows('Needs your approval');

    await h.select('Scout');
    expect(
      find.textContaining(RegExp(r'^\d+:\d\d left to decide$')),
      findsOneWidget,
    );
    for (final text in [
      'Action: Submit the order form',
      'Target: shop.example.com',
      'Vault item: Shop login',
      'Auto Review: asks you to check. It spends money.',
      'Read outside content: The page shop.example.com',
      'Allow once',
      'Always allow…',
      'Deny',
    ]) {
      expect(find.text(text), findsOneWidget, reason: text);
    }
    await h.close();
  });

  testWidgets('5 card waiting: no Always allow without a scope, and no time '
      'left without an expiry', (tester) async {
    final h = ShellHarness(tester, api, notifier);
    await h.open();
    await h.emit(card());
    await h.select('Scout');
    expect(find.text('Always allow…'), findsNothing);
    expect(find.textContaining('left to decide'), findsNothing);
    expect(find.text('Waiting for your decision'), findsOneWidget);
    await h.close();
  });

  testWidgets('6 card expired: clears attention, says the action did not run, '
      'the strip goes, the notice goes', (tester) async {
    final h = ShellHarness(tester, api, notifier);
    await h.open();
    await h.emit(card(left: const Duration(minutes: 30)));
    await h.emit(
      const ApprovalDecided(
        approvalId: 'ap-1',
        verdict: Verdict.deny,
        source: DecisionSource.expiry,
      ),
    );

    expect(h.badge('Scout'), isNull);
    expect(notifier.dismissed, ['card:ap-1']);
    expect(notifier.shown, isEmpty);
    await h.noOverlay();
    await h.select('Scout');
    expect(find.text('Expired: the action did not run'), findsOneWidget);
    expect(find.text('Allow once'), findsNothing);
    await h.close();
  });

  testWidgets('7 card decided elsewhere: each verdict says another device', (
    tester,
  ) async {
    final h = ShellHarness(tester, api, notifier);
    await h.open();
    final verdicts = {
      Verdict.allowOnce: 'Allowed on another device',
      Verdict.alwaysAllow: 'Always allowed on another device',
      Verdict.deny: 'Denied on another device',
    };
    for (final MapEntry(key: verdict, value: _) in verdicts.entries) {
      await h.emit(
        ApprovalRequested(
          approvalId: 'ap-${verdict.wire}',
          taskId: 'task-1',
          tool: 'browser',
          action: 'Act ${verdict.wire}',
          target: 'example.com',
        ),
      );
      await h.emit(
        ApprovalDecided(
          approvalId: 'ap-${verdict.wire}',
          verdict: verdict,
          source: DecisionSource.person,
        ),
      );
    }

    expect(h.badge('Scout'), isNull);
    expect(notifier.shown, isEmpty);
    expect(notifier.dismissed, [
      for (final v in verdicts.keys) 'card:ap-${v.wire}',
    ]);
    await h.noOverlay();
    await h.select('Scout');
    for (final text in verdicts.values) {
      expect(find.text(text), findsOneWidget, reason: text);
    }
    expect(find.text('Allow once'), findsNothing);
    await h.close();
  });

  const form = SecureFormRequested(
    formId: 'form-1',
    taskId: 'task-1',
    kind: VaultKind.login,
    name: 'Shop login',
    reason: 'The shop asks me to sign in.',
    origins: ['https://shop.example.com'],
  );

  testWidgets('8 Secure Form waiting: attention, the prompt and a notice', (
    tester,
  ) async {
    final h = ShellHarness(tester, api, notifier);
    await h.open();
    await h.emit(form);

    expect(h.badge('Scout'), 'Needs attention');
    expect(notifier.texts, [
      'Scout asks for Shop login: The shop asks me to sign in.',
    ]);
    await h.noOverlay();
    await h.select('Scout');
    expect(find.text('Scout asks for Shop login'), findsOneWidget);
    expect(find.text('The shop asks me to sign in.'), findsOneWidget);
    expect(
      find.text('Filled only at: https://shop.example.com'),
      findsOneWidget,
    );
    expect(find.text('Open form'), findsOneWidget);
    expect(find.text('Decline'), findsOneWidget);
    await h.close();
  });

  testWidgets('9 Secure Form closed elsewhere: each outcome, attention clears, '
      'the notice goes', (tester) async {
    final h = ShellHarness(tester, api, notifier);
    await h.open();
    final outcomes = {
      FormOutcome.submitted: 'Answered on another device',
      FormOutcome.declined: 'Declined',
      FormOutcome.expired: 'Expired',
      FormOutcome.stopped: 'Stopped',
    };
    for (final outcome in outcomes.keys) {
      await h.emit(
        SecureFormRequested(
          formId: 'form-${outcome.name}',
          taskId: 'task-1',
          kind: VaultKind.secureValue,
          name: 'Value ${outcome.name}',
          reason: 'Needed.',
        ),
      );
      await h.emit(
        SecureFormClosed(
          formId: 'form-${outcome.name}',
          taskId: 'task-1',
          outcome: outcome,
        ),
      );
    }

    expect(h.badge('Scout'), isNull);
    expect(notifier.shown, isEmpty);
    expect(notifier.dismissed, [
      for (final o in outcomes.keys) 'form:form-${o.name}',
    ]);
    await h.select('Scout');
    for (final text in outcomes.values) {
      expect(find.text(text), findsOneWidget, reason: text);
    }
    expect(find.text('Open form'), findsNothing);
    await h.close();
  });

  testWidgets('6, 7 and 9 with the chat in front: deciding or closing still '
      'takes the notice away', (tester) async {
    final h = ShellHarness(tester, api, notifier);
    await h.open();
    await h.emit(card());
    await h.emit(form);
    expect(notifier.shown.keys, ['card:ap-1', 'form:form-1']);

    await h.select('Scout');
    await h.emit(
      const ApprovalDecided(
        approvalId: 'ap-1',
        verdict: Verdict.allowOnce,
        source: DecisionSource.person,
      ),
    );
    await h.emit(
      const SecureFormClosed(
        formId: 'form-1',
        taskId: 'task-1',
        outcome: FormOutcome.expired,
      ),
    );

    expect(notifier.dismissed, ['card:ap-1', 'form:form-1']);
    expect(notifier.shown, isEmpty);
    await h.close();
  });

  /// A task row: the task's state, its badge, its banner and its notice.
  Future<void> taskRow(
    WidgetTester tester, {
    required TaskState to,
    required TaskProblem problem,
    required String badgeText,
    required String banner,
    String? notice,
    String? action,
  }) async {
    final h = ShellHarness(tester, api, notifier);
    await h.open();
    await h.emit(TaskStateChanged(taskId: 'task-1', to: to, problem: problem));

    expect(h.badge('Scout'), badgeText);
    expect(notifier.texts, [?notice]);
    await h.noOverlay();
    expect(find.text(banner), findsNothing, reason: "Other's chat");
    await h.select('Scout');
    expect(find.text(banner), findsOneWidget);
    if (action != null) {
      await tester.tap(find.widgetWithText(TextButton, action));
      await tester.pump();
      expect(api.computerCalls, contains(action.toLowerCase()));
    }
    await h.close();
  }

  testWidgets('10 provider down', (tester) async {
    await taskRow(
      tester,
      to: TaskState.blocked,
      problem: TaskProblem.model,
      badgeText: 'Blocked',
      banner:
          'The model provider is not answering. The task goes on by itself '
          'when it does.',
    );
  });

  testWidgets('11 model failed', (tester) async {
    await taskRow(
      tester,
      to: TaskState.failed,
      problem: TaskProblem.model,
      badgeText: 'Failed',
      banner:
          'The model refused or kept cutting its answer short. Fix: rephrase '
          "the request, or choose another model in the bot's settings.",
      notice: 'Scout could not finish',
    );
  });

  testWidgets('12 waiting for the computer, with Wake', (tester) async {
    await taskRow(
      tester,
      to: TaskState.blocked,
      problem: TaskProblem.computer,
      badgeText: 'Blocked',
      banner:
          'The task waits for your computer. Fix: wake it, or recover it if '
          'it failed.',
      action: 'Wake',
    );
  });

  testWidgets('13 computer lost mid-task', (tester) async {
    await taskRow(
      tester,
      to: TaskState.failed,
      problem: TaskProblem.computer,
      badgeText: 'Failed',
      banner:
          'The task could not go on without your computer. Fix: recover or '
          'wake the computer, then ask again.',
      notice: 'Scout could not finish',
    );
  });

  testWidgets('14 step limit', (tester) async {
    await taskRow(
      tester,
      to: TaskState.failed,
      problem: TaskProblem.stepLimit,
      badgeText: 'Failed',
      banner:
          'The task used every step a task may take. Fix: ask again with a '
          'narrower request.',
      notice: 'Scout could not finish',
    );
  });

  testWidgets('15 budget reached', (tester) async {
    final h = ShellHarness(tester, api, notifier);
    api.usageAnswer = Usage(
      from: DateTime.utc(2026, 12),
      to: DateTime.utc(2027),
      input: 4000000,
      cachedInput: 100,
      output: 1000000,
      budget: 5000000,
      reached: true,
    );
    await taskRow(
      tester,
      to: TaskState.failed,
      problem: TaskProblem.budget,
      badgeText: 'Failed',
      banner:
          "This month's token budget is used up. Fix: tasks run again when the "
          'month turns in UTC, or when the operator raises the budget.',
      notice: 'Scout stopped: the monthly budget is used up',
    );

    // The usage in the settings says the same.
    await h.open();
    await tester.tap(find.text('Settings'));
    await h.settleRoute();
    expect(
      find.textContaining("This month's token budget is used up."),
      findsOneWidget,
    );
    await h.close();
  });

  testWidgets('16 internal failure', (tester) async {
    await taskRow(
      tester,
      to: TaskState.failed,
      problem: TaskProblem.internal,
      badgeText: 'Failed',
      banner:
          'Something went wrong on the server. Fix: ask again; if it repeats, '
          'give the operator the time it happened.',
      notice: 'Scout could not finish',
    );
  });

  testWidgets(
    '17 computer failed: chip, banner with Recover, overlay, notice',
    (tester) async {
      final h = ShellHarness(tester, api, notifier);
      await h.open();
      tester.binding.handleAppLifecycleStateChanged(AppLifecycleState.inactive);
      tester.binding.handleAppLifecycleStateChanged(AppLifecycleState.hidden);
      api.computerStatus = ComputerStatus(
        ComputerState.failed,
        since: DateTime.utc(2026, 12, 9),
        failure: const ComputerFailure(FailureCause.booting, 'free memory'),
      );
      await tester.pump(const Duration(seconds: 30));
      expect(notifier.texts, ['Your computer failed']);
      tester.binding.handleAppLifecycleStateChanged(AppLifecycleState.inactive);
      tester.binding.handleAppLifecycleStateChanged(AppLifecycleState.resumed);
      await tester.pump();

      expect(computerChip('Failed'), findsOneWidget);
      const banner = 'Your computer failed while starting. Fix: free memory';
      expect(find.text(banner), findsOneWidget);
      await h.atAllSizes((within, size) {
        expect(
          within(find.text('Computer failed')),
          findsWidgets,
          reason: size,
        );
        if (size != 'chip') {
          expect(within(find.text('Fix: free memory')), findsOneWidget);
          expect(within(find.text('Recover')), findsOneWidget);
        }
      });
      await tester.tap(find.widgetWithText(TextButton, 'Recover'));
      await tester.pump();
      expect(api.computerCalls, contains('recover'));
      await h.close();
    },
  );

  testWidgets('17 the cause words of each step', (tester) async {
    final h = ShellHarness(tester, api, notifier);
    const words = {
      FailureCause.provisioning: 'being set up',
      FailureCause.booting: 'starting',
      FailureCause.resetting: 'resetting',
      FailureCause.running: 'running',
    };
    for (final MapEntry(key: cause, value: word) in words.entries) {
      api.computerStatus = ComputerStatus(
        ComputerState.failed,
        since: DateTime.utc(2026, 12, 9),
        failure: ComputerFailure(cause, 'fix it'),
      );
      await h.open();
      expect(
        find.text('Your computer failed while $word. Fix: fix it'),
        findsOneWidget,
      );
      await h.close();
    }
  });

  testWidgets('18 disk nearly full: a warning mark and a banner', (
    tester,
  ) async {
    final h = ShellHarness(tester, api, notifier);
    api.status = const ServerStatus(
      voice: VoiceSupport.pipeline,
      diskNearlyFull: true,
    );
    await h.open();

    expect(
      find.descendant(
        of: find.byType(ComputerChipView),
        matching: find.byTooltip('The server disk is nearly full'),
      ),
      findsOneWidget,
    );
    expect(
      find.text(
        "The server's disk is nearly full, so hibernating or waking a "
        'computer may fail. Fix: tell the operator.',
      ),
      findsOneWidget,
    );
    await h.noOverlay();
    expect(notifier.shown, isEmpty);
    await h.close();
  });

  testWidgets('19 voice unavailable: the microphone is disabled and says so', (
    tester,
  ) async {
    final h = ShellHarness(tester, api, notifier);
    api.status = const ServerStatus(
      voice: VoiceSupport.none,
      diskNearlyFull: false,
    );
    await h.open();

    final mic = find.byTooltip('Voice is not set up on this server');
    expect(mic, findsOneWidget);
    for (final control in [
      'Dictate',
      'Record a voice memo',
      'Talk with Other',
    ]) {
      expect(find.byTooltip(control), findsNothing, reason: control);
    }
    expect(
      tester
          .widget<IconButton>(
            find.ancestor(of: mic, matching: find.byType(IconButton)),
          )
          .onPressed,
      isNull,
    );
    expect(find.byType(Chip), findsNothing);
    await h.noOverlay();
    expect(notifier.shown, isEmpty);
    await h.close();
  });

  testWidgets('19 a server with voice shows no disabled microphone', (
    tester,
  ) async {
    final h = ShellHarness(tester, api, notifier);
    await h.open();
    expect(find.byTooltip('Voice is not set up on this server'), findsNothing);
    await h.close();
  });

  testWidgets('20 unread under Settings: a screen over the chat is not the '
      'chat in front', (tester) async {
    final h = ShellHarness(tester, api, notifier);
    await h.open();
    await h.select('Scout');
    await tester.tap(find.text('Settings'));
    await h.settleRoute();
    await h.emit(
      const MessagePosted(
        taskId: 'task-1',
        from: Speaker.assistant,
        text: 'Found two flights.',
      ),
    );
    expect(notifier.texts, ['Scout: Found two flights.']);

    await tester.pageBack();
    await h.settleRoute();
    expect(notifier.shown, isEmpty);
    expect(h.badge('Scout'), isNull);
    await h.close();
  });

  testWidgets('20 unread: the badge and a notice, both gone once shown', (
    tester,
  ) async {
    final h = ShellHarness(tester, api, notifier);
    await h.open();
    await h.emit(
      const MessagePosted(
        taskId: 'task-1',
        from: Speaker.assistant,
        text: 'Found two flights.\nThe cheaper one leaves at 9.',
      ),
    );

    expect(h.badge('Scout'), 'Unread');
    expect(notifier.texts, ['Scout: Found two flights.']);
    await h.noOverlay();
    await h.select('Scout');
    expect(
      find.textContaining('Found two flights.', findRichText: true),
      findsWidgets,
    );
    expect(h.badge('Scout'), isNull);
    expect(notifier.shown, isEmpty);

    // The person's own message is never unread.
    await h.select('Other');
    await h.emit(
      const MessagePosted(taskId: 'task-1', from: Speaker.user, text: 'ok'),
    );
    expect(h.badge('Scout'), isNull);
    await h.close();
  });

  testWidgets('21 screen lost: the live view says so and offers Reconnect, '
      'in place of the last picture', (tester) async {
    final h = ShellHarness(tester, api, notifier);
    await h.open();
    await h.openPanel();
    api.links.single.server.add(const ScreenResize(4, 3));
    await tester.pump();
    final picture = find.descendant(
      of: find.byType(FittedBox),
      matching: find.byType(CustomPaint),
    );
    expect(picture, findsOneWidget);
    unawaited(api.links.single.server.close());
    await tester.pump();

    expect(h.badge('Scout'), isNull);
    expect(find.byType(Chip), findsNothing);
    expect(
      find.descendant(
        of: find.byType(LiveViewChip),
        matching: find.text('Screen disconnected'),
      ),
      findsOneWidget,
    );
    Future<void> lost(Type size) async {
      Finder within(Finder f) =>
          find.descendant(of: find.byType(size), matching: f);
      expect(within(find.text('Screen disconnected')), findsOneWidget);
      expect(within(find.text('Disconnected.')), findsOneWidget);
      expect(within(find.text('Watching')), findsNothing);
      expect(within(picture), findsNothing);
      await tester.tap(within(find.text('Reconnect')));
      await tester.pump();
    }

    await lost(LiveViewPanel);
    expect(api.links, hasLength(2));

    await tester.tap(find.byTooltip('Full screen'));
    await h.settleRoute();
    unawaited(api.links.last.server.close());
    await tester.pump();
    await lost(LiveViewScreen);
    expect(api.links, hasLength(3));
    expect(notifier.shown, isEmpty);
    await h.close();
  });

  const brief = Routine(
    id: 'routine-1',
    botId: 'bot-1',
    name: 'Morning brief',
    instructions: 'Summarize what changed overnight.',
    triggers: [
      Trigger(
        id: 'trigger-1',
        spec: ScheduleSpec(
          syntax: ScheduleSyntax.cron,
          rule: '0 9 * * 1-5',
          timeZone: 'Asia/Seoul',
        ),
      ),
    ],
  );

  Routine pausedBrief(PauseCause cause) => Routine(
    id: brief.id,
    botId: brief.botId,
    name: brief.name,
    instructions: brief.instructions,
    triggers: brief.triggers,
    pausedBy: cause,
  );

  for (final (cause, banner) in [
    (
      PauseCause.runLimit,
      'Morning brief is paused: your routines started 300 runs in the last '
          "hour. It runs again by itself when the hour's runs fall below "
          'that.',
    ),
    (
      PauseCause.budget,
      "Morning brief is paused: this month's token budget is used up. It "
          'runs again when the month turns in UTC, or when the operator '
          'raises the budget.',
    ),
  ]) {
    testWidgets('22 routine paused by ${cause.wire}: the badge, the banner '
        'and a notice; all gone when it runs again', (tester) async {
      final h = ShellHarness(tester, api, notifier);
      api.routineList = {
        'bot-1': [pausedBrief(cause)],
      };
      await h.open();
      await h.emit(RoutinePauseChanged(routineId: brief.id, pausedBy: cause));

      expect(h.badge('Scout'), 'Routine paused');
      expect(notifier.texts, ['Scout: Morning brief is paused']);
      await h.noOverlay();
      expect(find.text(banner), findsNothing, reason: "Other's chat");
      await h.select('Scout');
      expect(find.text(banner), findsOneWidget);

      await h.emit(RoutinePauseChanged(routineId: brief.id));
      expect(find.text(banner), findsNothing);
      expect(h.badge('Scout'), isNull);
      expect(notifier.dismissed, ['routine:${brief.id}']);
      await h.close();
    });
  }

  testWidgets('22 a pause that moves from one limit to the other keeps its '
      'notice, in the order the server logs it', (tester) async {
    final h = ShellHarness(tester, api, notifier);
    api.routineList = {
      'bot-1': [pausedBrief(PauseCause.runLimit)],
    };
    await h.open();
    for (final event in [
      RoutinePauseChanged(routineId: brief.id, pausedBy: PauseCause.budget),
      AttentionRaised(
        attentionId: 'att-p1',
        kind: AttentionKind.routinePaused,
        subjectId: brief.id,
      ),
      // The budget's pause ends, so its attention does, before the run
      // limit's pause and its attention.
      AttentionEnded(attentionId: 'att-p1', subjectId: brief.id),
      RoutinePauseChanged(routineId: brief.id, pausedBy: PauseCause.runLimit),
      AttentionRaised(
        attentionId: 'att-p2',
        kind: AttentionKind.routinePaused,
        subjectId: brief.id,
      ),
    ]) {
      await h.emit(event);
    }
    expect(notifier.texts, ['Scout: Morning brief is paused']);
    await h.close();
  });

  testWidgets('22 a routine its owner paused is no limit: no badge, banner '
      'or notice', (tester) async {
    final h = ShellHarness(tester, api, notifier);
    api.routineList = {
      'bot-1': [pausedBrief(PauseCause.owner)],
    };
    await h.open();
    await h.emit(
      RoutinePauseChanged(routineId: brief.id, pausedBy: PauseCause.owner),
    );
    expect(h.badge('Scout'), isNull);
    expect(notifier.shown, isEmpty);
    await h.select('Scout');
    expect(find.textContaining('is paused'), findsNothing);
    await h.close();
  });

  RoutineRun failedRun(RunCause cause, DateTime startedAt) => RoutineRun(
    id: 'run-1',
    routineId: brief.id,
    triggerId: 'trigger-1',
    taskId: 'task-1',
    startedAt: startedAt,
    endedAt: startedAt.add(const Duration(minutes: 1)),
    outcome: RunFailed(RunFailure(cause, 'Save the mailbox password again.')),
  );

  testWidgets('23 routine run failed: failed, the cause, the fix and the '
      "run's start, and a notice", (tester) async {
    final h = ShellHarness(tester, api, notifier);
    final started = DateTime.utc(2026, 12, 9, 0, 30);
    final run = failedRun(RunCause.credentials, started);
    api
      ..routineList = {
        'bot-1': [brief],
      }
      ..runList = {
        brief.id: [run],
      };
    await h.open();
    await h.emit(
      RoutineRunFinished(
        routineId: brief.id,
        runId: run.id,
        outcome: run.outcome,
      ),
    );
    await tester.pump();

    expect(h.badge('Scout'), 'Failed');
    expect(notifier.texts, ['Scout: Morning brief failed']);
    await h.noOverlay();
    const banner =
        'Morning brief failed: the mailbox would not sign in. Fix: Save the '
        'mailbox password again.';
    expect(find.text(banner), findsNothing, reason: "Other's chat");
    await h.select('Scout');
    expect(find.text(banner), findsOneWidget);
    final local = started.toLocal();
    final minute = local.minute.toString().padLeft(2, '0');
    expect(
      find.textContaining(RegExp('started .*${local.hour}:$minute')),
      findsOneWidget,
    );

    // A skipped run did nothing, so the failure stands; one that succeeds
    // ends it.
    await h.emit(
      RoutineRunFinished(
        routineId: brief.id,
        runId: 'run-skipped',
        outcome: const RunSkipped(RunSkip.botBusy),
      ),
    );
    expect(find.text(banner), findsOneWidget);
    await h.emit(
      RoutineRunFinished(
        routineId: brief.id,
        runId: 'run-2',
        outcome: const RunSucceeded(),
      ),
    );
    expect(find.text(banner), findsNothing);
    expect(h.badge('Scout'), isNull);
    await h.close();
  });

  testWidgets('23 the cause words of each failure', (tester) async {
    const words = {
      RunCause.model: 'the model refused or kept cutting its answer short',
      RunCause.computer: 'the computer was not there',
      RunCause.stepLimit: 'it used every step a task may take',
      RunCause.budget: "this month's token budget is used up",
      RunCause.internal: 'something went wrong on the server',
      RunCause.source: 'the watched page or mailbox could not be read',
      RunCause.credentials: 'the mailbox would not sign in',
    };
    final h = ShellHarness(tester, api, notifier);
    api.routineList = {
      'bot-1': [brief],
    };
    await h.open();
    await h.select('Scout');
    for (final MapEntry(key: cause, value: word) in words.entries) {
      await h.emit(
        RoutineRunFinished(
          routineId: brief.id,
          runId: 'run-${cause.wire}',
          outcome: RunFailed(RunFailure(cause, 'Do this.')),
        ),
      );
      expect(
        find.text('Morning brief failed: $word. Fix: Do this.'),
        findsOneWidget,
        reason: cause.wire,
      );
    }
    await h.close();
  });

  testWidgets('24 MCP server needs sign-in: every chat says so, and Sign in '
      'connects it and opens its sign-in', (tester) async {
    final h = ShellHarness(tester, api, notifier);
    final signIn = Uri.parse('https://auth.example.com/authorize?state=x');
    api
      ..mcpList = const [
        McpServer(
          id: 'mcp-1',
          name: 'github',
          transport: RemoteTransport(
            RemoteKind.streamableHttp,
            'https://mcp.example.com/mcp',
          ),
          auth: OAuthAuth(['repo']),
          enabled: true,
          state: McpState.needsSignIn,
        ),
      ]
      ..signInUrl = signIn;
    await h.open();
    const banner =
        'github needs you to sign in before your bots can use its tools.';

    expect(find.text(banner), findsOneWidget, reason: "Other's chat");
    expect(h.badge('Scout'), isNull);
    expect(h.badge('Other'), isNull);
    expect(find.byType(Chip), findsNothing);
    await h.noOverlay();
    expect(notifier.shown, isEmpty);
    await h.select('Scout');
    expect(find.text(banner), findsOneWidget);

    await tester.tap(find.widgetWithText(TextButton, 'Sign in'));
    await tester.pump();
    expect(api.mcpCalls, ['connect mcp-1']);
    expect(h.browser.shown, [signIn]);
    expect(h.browser.windows.single.closed, isFalse);
    await h.close();
  });

  const proposal = MemoryEntry(
    id: 'entry-1',
    botId: 'bot-1',
    kind: MemoryKind.fact,
    text: 'The office closes at 6.',
    source: ChatSource('task-9'),
    proposedBy: 'acc-2',
    state: MemoryState.pending,
  );

  testWidgets('25 memory entry awaiting approval: attention, the entry with '
      'Approve and Reject, and a notice', (tester) async {
    final h = ShellHarness(tester, api, notifier);
    api.memoryEntries = {
      'bot-1': [proposal],
    };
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
    const banner =
        "acc-2 proposed a fact for Scout's memory: The office closes at 6.";
    expect(find.text(banner), findsNothing, reason: "Other's chat");
    await h.select('Scout');
    expect(find.text(banner), findsOneWidget);
    expect(find.widgetWithText(TextButton, 'Reject'), findsOneWidget);

    await tester.tap(find.widgetWithText(TextButton, 'Approve'));
    await tester.pump();
    expect(api.memoryCalls, ['decide entry-1 approve']);
    await h.emit(const MemoryDecided(entryId: 'entry-1', approved: true));
    expect(find.text(banner), findsNothing);
    expect(h.badge('Scout'), isNull);
    expect(notifier.dismissed, ['memory:entry-1']);
    await h.close();
  });

  testWidgets('25 a proposal the stream gives later is read from the memory', (
    tester,
  ) async {
    final h = ShellHarness(tester, api, notifier);
    await h.open();
    expect(h.badge('Scout'), isNull);
    api.memoryEntries = {
      'bot-1': [proposal],
    };
    await h.emit(
      const MemoryProposed(
        entryId: 'entry-1',
        kind: MemoryKind.fact,
        proposedBy: 'acc-2',
      ),
    );
    await tester.pump();
    expect(h.badge('Scout'), 'Needs attention');
    await h.close();
  });

  testWidgets('25 a decision the stream gives outlasts a read of the memory '
      'begun before it', (tester) async {
    final h = ShellHarness(tester, api, notifier);
    await h.open();
    await h.select('Scout');
    api
      ..memoryEntries = {
        'bot-1': [proposal],
      }
      ..memoryGate = Completer();
    await h.emit(
      const MemoryProposed(
        entryId: 'entry-1',
        kind: MemoryKind.fact,
        proposedBy: 'acc-2',
      ),
    );
    await h.emit(const MemoryDecided(entryId: 'entry-1', approved: true));
    api.memoryGate!.complete();
    await tester.pump();

    expect(find.textContaining('proposed a fact'), findsNothing);
    expect(h.badge('Scout'), isNull);
    await h.close();
  });

  testWidgets('26 webhook key shown once: the dialog over the editor, Copy, '
      'and nothing of the key once it closes', (tester) async {
    final semantics = tester.ensureSemantics();
    final copied = <String>[];
    tester.binding.defaultBinaryMessenger.setMockMethodCallHandler(
      SystemChannels.platform,
      (call) async {
        if (call.method == 'Clipboard.setData') {
          copied.add((call.arguments as Map)['text'] as String);
        }
        return null;
      },
    );
    addTearDown(
      () => tester.binding.defaultBinaryMessenger.setMockMethodCallHandler(
        SystemChannels.platform,
        null,
      ),
    );
    final key = randomSecret();
    api.nextKeys = [WebhookKey('trigger-new-0', key)];
    final h = ShellHarness(tester, api, notifier);
    await h.open();
    await h.select('Scout');
    await tester.tap(find.byTooltip('Routines of Scout'));
    await h.settleRoute();
    await tester.tap(find.text('New routine'));
    await h.settleRoute();
    await tester.enterText(find.widgetWithText(TextField, 'Name'), 'Deploys');
    await tester.enterText(
      find.widgetWithText(TextField, 'Instructions'),
      'Report the deploy.',
    );
    await tester.tap(find.text('Add webhook'));
    await tester.pump();
    await tester.tap(find.widgetWithText(TextButton, 'Save'));
    await h.settleRoute();

    expect(
      find.text(
        'Copy this key now. It is shown only once; requests to '
        '/v1/hooks/trigger-new-0 carry it as Authorization: Bearer <key>.',
      ),
      findsOneWidget,
    );
    expect(find.text(key), findsOneWidget);
    expect(find.byType(RoutineEditor), findsOneWidget);
    await tester.tap(find.text('Copy'));
    await tester.pump();
    expect(copied, [key]);
    await tester.tap(find.text('Done'));
    await h.settleRoute();

    expectNotShown(tester, [key]);
    expect(find.textContaining(key), findsNothing);
    expect(h.badge('Scout'), isNull);
    expect(notifier.shown, isEmpty);
    await h.close();
    semantics.dispose();
  });

  final formQuestion = McpElicitationRequested(
    elicitationId: 'el-1',
    taskId: 'task-1',
    server: 'github',
    mode: McpQuestionMode.form,
    message: 'Which repository?',
    fields: const [
      McpField(
        name: 'repo',
        type: McpFieldType.string,
        title: 'Repository',
        required: true,
      ),
      McpField(name: 'draft', type: McpFieldType.boolean, title: 'Draft'),
    ],
    expiresAt: DateTime.utc(2026, 12, 9, 10),
  );

  testWidgets('27 MCP question, form: attention, the server\'s form with '
      'Submit and Decline, a notice; Submit sends the fields', (tester) async {
    final h = ShellHarness(tester, api, notifier);
    await h.open();
    await h.emit(formQuestion);

    expect(h.badge('Scout'), 'Needs attention');
    expect(notifier.texts, ['Scout: github needs your answer']);
    await h.noOverlay();
    await h.select('Scout');
    expect(find.text('github asks: Which repository?'), findsOneWidget);
    expect(
      find.textContaining("MCP server github's, not your bot's"),
      findsOneWidget,
    );
    expect(
      tester
          .widget<FilledButton>(find.widgetWithText(FilledButton, 'Submit'))
          .onPressed,
      isNull,
      reason: 'a required field is empty',
    );
    await tester.enterText(
      find.widgetWithText(TextField, 'Repository (required)'),
      'gosuda/dalbang',
    );
    await tester.tap(find.text('Draft'));
    await tester.pump();
    await tester.tap(find.widgetWithText(FilledButton, 'Submit'));
    await tester.pump();

    expect(api.mcpAnswers, [
      'el-1 accept {"repo":"gosuda/dalbang","draft":true}',
    ]);
    expect(find.text('Sending…'), findsOneWidget);
    expect(h.badge('Scout'), isNull);
    await h.emit(
      const McpElicitationClosed(
        elicitationId: 'el-1',
        taskId: 'task-1',
        outcome: McpQuestionOutcome.accepted,
      ),
    );
    expect(find.text('Answered'), findsOneWidget);
    await h.close();
  });

  testWidgets('27 MCP question, url: the page\'s host, Open in the browser, '
      'Done and Decline', (tester) async {
    final h = ShellHarness(tester, api, notifier);
    await h.open();
    await h.emit(
      McpElicitationRequested(
        elicitationId: 'el-2',
        taskId: 'task-1',
        server: 'stripe',
        mode: McpQuestionMode.url,
        message: 'Sign in to connect your account.',
        url: Uri.parse('https://connect.stripe.example/authorize?x=1'),
        expiresAt: DateTime.utc(2026, 12, 9, 10),
      ),
    );

    expect(h.badge('Scout'), 'Needs attention');
    expect(notifier.texts, ['Scout: stripe needs your answer']);
    await h.noOverlay();
    await h.select('Scout');
    expect(
      find.text(
        'stripe asks you to open connect.stripe.example: Sign in to connect your account.',
      ),
      findsOneWidget,
    );
    expect(find.text('Decline'), findsOneWidget);
    await tester.tap(find.text('Open'));
    await tester.pump();
    expect(h.browser.shown, [
      Uri.parse('https://connect.stripe.example/authorize?x=1'),
    ]);
    expect(api.mcpAnswers, isEmpty);
    await tester.tap(find.text('Done'));
    await tester.pump();
    expect(api.mcpAnswers, ['el-2 accept']);
    await h.close();
  });

  testWidgets('28 MCP question closed elsewhere: each outcome, and the call\'s '
      'end; attention clears, the notice goes', (tester) async {
    final h = ShellHarness(tester, api, notifier);
    await h.open();
    final outcomes = {
      McpQuestionOutcome.accepted: 'Answered on another device',
      McpQuestionOutcome.declined: 'Declined',
      McpQuestionOutcome.expired: 'Expired',
      McpQuestionOutcome.stopped: 'Stopped',
    };
    McpElicitationRequested asked(String id, String task) =>
        McpElicitationRequested(
          elicitationId: id,
          taskId: task,
          server: 'github',
          mode: McpQuestionMode.url,
          message: 'Question $id',
          url: Uri.parse('https://github.example/q'),
          expiresAt: DateTime.utc(2026, 12, 9, 10),
        );
    for (final outcome in outcomes.keys) {
      await h.emit(asked('el-${outcome.name}', 'task-1'));
      await h.emit(
        McpElicitationClosed(
          elicitationId: 'el-${outcome.name}',
          taskId: 'task-1',
          outcome: outcome,
        ),
      );
    }
    await h.emit(asked('el-call', 'task-2'));
    await h.emit(const ToolFinished(taskId: 'task-2', callId: 'call-9'));

    expect(h.badge('Scout'), isNull);
    expect(notifier.shown, isEmpty);
    expect(notifier.dismissed, [
      for (final o in outcomes.keys) 'question:el-${o.name}',
      'question:el-call',
    ]);
    await h.select('Scout');
    for (final text in outcomes.values) {
      expect(find.text(text), findsWidgets, reason: text);
    }
    expect(find.text('Stopped'), findsNWidgets(2));
    expect(find.text('Done'), findsNothing);
    await h.close();
  });

  /// signIn signs in on the sign-in screen DalbangApp shows.
  Future<void> signIn(WidgetTester tester) async {
    await tester.enterText(find.widgetWithText(TextField, 'Email'), 'a@b.c');
    await tester.enterText(
      find.widgetWithText(TextField, 'Password'),
      'correct horse battery',
    );
    await tester.tap(find.widgetWithText(FilledButton, 'Sign in'));
    await tester.pumpAndSettle();
  }

  testWidgets('34 app sign-in to approve: after sign-in the approval '
      'replaces the app, naming the redirect; Allow sends the code back', (
    tester,
  ) async {
    tester.view.physicalSize = const Size(1600, 1000);
    tester.view.devicePixelRatio = 1;
    addTearDown(tester.view.reset);
    final left = <Uri>[];
    final page = Uri.parse('https://dalbang.test/app-sign-in').replace(
      queryParameters: {
        'response_type': 'code',
        'client_id': 'dalbang',
        'redirect_uri': 'http://127.0.0.1:5000/oauth/callback',
        'code_challenge': 'E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM',
        'code_challenge_method': 'S256',
        'state': 'st-1',
        'nonce': 'ignored',
      },
    );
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
        page: LaunchPage(page, left.add),
      ),
    );
    await tester.pumpAndSettle();
    expect(find.text('Sign in the dalbang app on this device?'), findsNothing);
    await signIn(tester);

    expect(
      find.text('Sign in the dalbang app on this device?'),
      findsOneWidget,
    );
    expect(
      find.textContaining('an app on this computer at port 5000'),
      findsOneWidget,
    );
    expect(find.byType(Sidebar), findsNothing);
    expect(find.byType(LiveViewChip), findsNothing);
    expect(notifier.shown, isEmpty);
    await tester.tap(find.text('Allow'));
    await tester.pumpAndSettle();
    expect(api.appCodes, [
      'http://127.0.0.1:5000/oauth/callback '
          'E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM',
    ]);
    expect(left, [
      Uri.parse('http://127.0.0.1:5000/oauth/callback?code=code-1&state=st-1'),
    ]);
  });

  testWidgets('35 attention ended elsewhere: the notice goes, and the card '
      'still waits', (tester) async {
    final h = ShellHarness(tester, api, notifier);
    await h.open();
    await h.emit(card());
    await h.emit(
      const AttentionRaised(
        attentionId: 'att-1',
        kind: AttentionKind.approval,
        subjectId: 'ap-1',
      ),
    );
    expect(notifier.shown.keys, ['card:ap-1']);
    await h.emit(const AttentionEnded(attentionId: 'att-1', subjectId: 'ap-1'));

    expect(notifier.shown, isEmpty);
    expect(notifier.dismissed, ['card:ap-1']);
    expect(api.acknowledged, isEmpty);
    expect(api.decisions, isEmpty);
    expect(h.badge('Scout'), 'Needs attention');
    await h.overlayShows('Needs your approval');
    await h.select('Scout');
    expect(find.text('Allow once'), findsOneWidget);
    await h.close();
  });

  testWidgets('36 link to another server: a dialog over the app, Cancel '
      'keeps it, Switch signs out and shows the other sign-in', (tester) async {
    tester.view.physicalSize = const Size(1600, 1000);
    tester.view.devicePixelRatio = 1;
    addTearDown(tester.view.reset);
    final links = StreamController<Uri>();
    addTearDown(links.close);
    final gateway = FakeGateway(api);
    await tester.pumpWidget(
      DalbangApp(
        gateway: gateway,
        notifier: notifier,
        marks: (_) => memoryMarks(),
        local: FakeLocalFiles(),
        browser: FakeBrowser(),
        voice: FakeVoice().devices,
        returns: null,
        ssoReturns: FakeSsoReturns(),
        links: links.stream,
      ),
    );
    await tester.enterText(
      find.widgetWithText(TextField, 'Server address'),
      'https://dalbang.test',
    );
    await tester.tap(find.text('Continue'));
    await tester.pumpAndSettle();
    await signIn(tester);
    expect(find.byType(Shell), findsOneWidget);

    final other = Uri.parse(
      'dalbang://open?server=https://other.test&bot=bot-1',
    );
    links.add(other);
    await tester.pumpAndSettle();
    expect(find.text('Open other.test?'), findsOneWidget);
    expect(find.text('This app is connected to dalbang.test.'), findsOneWidget);
    await tester.tap(find.text('Cancel'));
    await tester.pumpAndSettle();
    expect(find.byType(Shell), findsOneWidget);
    expect(api.signedOut, isFalse);
    expect(gateway.calls.where((c) => c.contains('other.test')), isEmpty);

    // A link to this server opens the bot's chat, and asks nothing.
    links.add(
      Uri.parse('dalbang://open?server=https://dalbang.test&bot=bot-1'),
    );
    await tester.pumpAndSettle();
    expect(find.byType(AlertDialog), findsNothing);
    expect(
      find.descendant(of: find.byType(AppBar), matching: find.text('Scout')),
      findsOneWidget,
    );

    links.add(other);
    await tester.pumpAndSettle();
    await tester.tap(find.text('Switch'));
    await tester.pumpAndSettle();
    expect(api.signedOut, isTrue);
    expect(find.byType(Shell), findsNothing);
    expect(gateway.calls.last, 'setupClaimed https://other.test/');
    expect(find.text('https://other.test/'), findsOneWidget);
    expect(gateway.calls.where((c) => c.startsWith('signIn')), hasLength(1));
  });

  testWidgets('36 a link without a session shows its server\'s sign-in, '
      'and opens the bot only once the person signs in', (tester) async {
    tester.view.physicalSize = const Size(1600, 1000);
    tester.view.devicePixelRatio = 1;
    addTearDown(tester.view.reset);
    final links = StreamController<Uri>();
    addTearDown(links.close);
    final gateway = FakeGateway(api);
    await tester.pumpWidget(
      DalbangApp(
        gateway: gateway,
        notifier: notifier,
        marks: (_) => memoryMarks(),
        local: FakeLocalFiles(),
        browser: FakeBrowser(),
        voice: FakeVoice().devices,
        returns: null,
        ssoReturns: FakeSsoReturns(),
        links: links.stream,
      ),
    );
    links.add(
      Uri.parse('dalbang://open?server=https://dalbang.test&bot=bot-1'),
    );
    await tester.pumpAndSettle();
    expect(gateway.calls, ['setupClaimed https://dalbang.test/']);
    expect(find.byType(Shell), findsNothing);
    await signIn(tester);
    expect(
      find.descendant(of: find.byType(AppBar), matching: find.text('Scout')),
      findsOneWidget,
    );
    await tester.pumpWidget(const SizedBox());
  });

  testWidgets('36 a link that is not one opens nothing', (tester) async {
    final links = StreamController<Uri>();
    addTearDown(links.close);
    final gateway = FakeGateway(api);
    await tester.pumpWidget(
      DalbangApp(
        gateway: gateway,
        notifier: notifier,
        marks: (_) => memoryMarks(),
        local: FakeLocalFiles(),
        browser: FakeBrowser(),
        voice: FakeVoice().devices,
        returns: null,
        ssoReturns: FakeSsoReturns(),
        links: links.stream,
      ),
    );
    links.add(Uri.parse('dalbang://open?server=http://evil.example'));
    await tester.pumpAndSettle();
    expect(gateway.calls, isEmpty);
    expect(find.widgetWithText(TextField, 'Server address'), findsOneWidget);
  });

  testWidgets('37 email address unconfirmed: Settings says so and offers the '
      'link; no other surface shows anything', (tester) async {
    final h = ShellHarness(tester, api, notifier);
    api.status = const ServerStatus(
      voice: VoiceSupport.pipeline,
      diskNearlyFull: false,
      email: EmailState.unconfirmed,
    );
    await h.open();

    expect(h.badge('Scout'), isNull);
    expect(h.badge('Other'), isNull);
    expect(find.textContaining('confirm'), findsNothing);
    await h.noOverlay();
    expect(notifier.shown, isEmpty);

    await tester.tap(find.text('Settings'));
    await h.settleRoute();

    expect(find.text('ada@example.com'), findsOneWidget);
    expect(
      find.text(
        'Not confirmed: dalbang sends no notification email to this address, '
        'so a notification ends at the push.',
      ),
      findsOneWidget,
    );
    expect(api.emailCalls, isEmpty);

    await tester.tap(find.text('Send confirmation'));
    await tester.pumpAndSettle();

    expect(api.emailCalls, ['sendEmailConfirmation']);
    expect(
      find.text('Sent to ada@example.com. Open the link in it within an hour.'),
      findsOneWidget,
    );
    await h.close();
  });

  testWidgets('37 an address that is confirmed shows no offer to confirm', (
    tester,
  ) async {
    final h = ShellHarness(tester, api, notifier);
    api.status = const ServerStatus(
      voice: VoiceSupport.pipeline,
      diskNearlyFull: false,
      email: EmailState.available,
    );
    await h.open();
    await tester.tap(find.text('Settings'));
    await h.settleRoute();

    expect(find.textContaining('Confirmed. dalbang emails'), findsOneWidget);
    expect(find.text('Send confirmation'), findsNothing);
    await h.close();
  });

  testWidgets('38 email confirmation link: the page asks, only Confirm '
      'confirms, and the refusals read by their code', (tester) async {
    DalbangApp appAt(Object key, FakeGateway gateway, List<Uri> left) =>
        DalbangApp(
          key: ValueKey(key),
          gateway: gateway,
          notifier: notifier,
          marks: (_) => memoryMarks(),
          local: FakeLocalFiles(),
          browser: FakeBrowser(),
          voice: FakeVoice().devices,
          returns: null,
          ssoReturns: FakeSsoReturns(),
          page: LaunchPage(
            Uri.parse('https://dalbang.test/confirm-email#tok-1'),
            left.add,
          ),
        );

    final gateway = FakeGateway(api);
    final left = <Uri>[];
    await tester.pumpWidget(appAt('confirmed', gateway, left));
    await tester.pumpAndSettle();

    expect(
      find.text('Confirm this email address for dalbang notifications?'),
      findsOneWidget,
    );
    expect(gateway.calls, isEmpty);
    expect(find.byType(Sidebar), findsNothing);
    expect(find.byType(LiveViewChip), findsNothing);
    expect(notifier.shown, isEmpty);

    await tester.tap(find.text('Confirm'));
    await tester.pumpAndSettle();

    expect(gateway.calls, ['confirmEmail https://dalbang.test/ tok-1']);
    expect(find.text('Confirmed ada@example.com.'), findsOneWidget);
    expect(
      find.textContaining('dalbang emails you when a bot needs you'),
      findsOneWidget,
    );

    for (final (code, said) in [
      (ErrorCode.notFound, 'This link was used already, or is not one.'),
      (
        ErrorCode.expired,
        'This link has lapsed. Ask for a new one in Settings.',
      ),
      (
        ErrorCode.conflict,
        'This link was for an address the account no longer has. Ask for a '
            'new one in Settings.',
      ),
    ]) {
      final refused = FakeGateway(api)..failure = ApiException(code, 'refused');
      await tester.pumpWidget(appAt(code, refused, left));
      await tester.pumpAndSettle();
      await tester.tap(find.text('Confirm'));
      await tester.pumpAndSettle();

      expect(find.text(said), findsOneWidget, reason: '$code');
    }
  });

  testWidgets('the page a push opens puts the bot in front after sign-in, '
      'which acknowledges', (tester) async {
    tester.view.physicalSize = const Size(1600, 1000);
    tester.view.devicePixelRatio = 1;
    addTearDown(tester.view.reset);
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
        page: LaunchPage(Uri.parse('https://dalbang.test/?bot=bot-1'), (_) {}),
      ),
    );
    await tester.pumpAndSettle();
    expect(api.acknowledged, isEmpty);
    await signIn(tester);
    api.emit(
      'bot-1',
      const AttentionRaised(
        attentionId: 'att-1',
        kind: AttentionKind.approval,
        subjectId: 'ap-1',
      ),
    );
    await tester.pump(const Duration(seconds: 1));
    expect(api.acknowledged, ['att-1']);
    await tester.pumpWidget(const SizedBox());
  });

  testWidgets('39 realtime unavailable: no realtime switch, and the '
      'conversation runs in pipeline', (tester) async {
    final h = ShellHarness(tester, api, notifier);
    await h.open();
    final link = await h.talk();

    expect(link.mode, VoiceMode.pipeline);
    expect(find.byType(Switch), findsNothing);
    expect(find.text('Realtime'), findsNothing);
    expect(find.text('Talk'), findsOneWidget);
    expect(find.byType(Chip), findsNothing);
    await h.noOverlay();
    expect(notifier.shown, isEmpty);
    await h.close();
  });

  const notAnswering =
      'The speech service is not answering. Typing still works.';

  testWidgets('40 voice not answering, in a conversation: the message and '
      'Retry, which opens it again', (tester) async {
    final h = ShellHarness(tester, api, notifier);
    await h.open();
    final link = await h.talk();
    await h.say(link, {
      'type': 'error',
      'code': 'unavailable',
      'message': notAnswering,
    });
    link.hangUp();
    await tester.pump();

    expect(find.text(notAnswering), findsOneWidget);
    expect(link.closed, isTrue);
    expect(find.byType(Chip), findsNothing);
    expect(notifier.shown, isEmpty);
    await tester.tap(find.text('Retry'));
    await tester.pump();
    expect(api.voiceLinks, hasLength(2));
    expect(find.text(notAnswering), findsNothing);
    await h.noOverlay();
    await h.close();
  });

  testWidgets('40 voice not answering, in the composer: the message and '
      'Retry, which sends the recording again', (tester) async {
    final h = ShellHarness(tester, api, notifier);
    api.speechFailure = const ApiException(ErrorCode.unavailable, notAnswering);
    api.transcript = 'at seven';
    await h.open();
    await h.select('Scout');
    await tester.tap(find.byTooltip('Dictate'));
    await tester.pump();
    h.voice.microphones.last.say(Uint8List(4800));
    await tester.tap(find.byTooltip('Stop dictating'));
    await tester.pump();

    expect(find.text(notAnswering), findsOneWidget);
    expect(find.byType(Chip), findsNothing);
    expect(notifier.shown, isEmpty);
    api.speechFailure = null;
    await tester.tap(find.text('Retry'));
    await tester.pump();
    expect(api.recordings, ['transcribe 4800', 'transcribe 4800']);
    expect(find.text(notAnswering), findsNothing);
    expect(
      tester.widget<TextField>(find.byType(TextField)).controller!.text,
      'at seven',
    );
    await h.noOverlay();
    await h.close();
  });

  testWidgets('41 voice conversation: the state, Stop speaking while a '
      'reply plays, Stop now while its task runs', (tester) async {
    final h = ShellHarness(tester, api, notifier);
    await h.open();
    final link = await h.talk();
    expect(find.text('Connecting…'), findsOneWidget);

    for (final (state, text) in [
      ('listening', 'Listening'),
      ('thinking', 'Thinking'),
      ('speaking', 'Speaking'),
    ]) {
      await h.say(link, {'type': 'state', 'state': state, 'task_id': 'task-1'});
      expect(find.text(text), findsOneWidget, reason: state);
      expect(find.text('Stop speaking'), findsNothing, reason: state);
      expect(find.text('Stop now'), findsOneWidget, reason: state);
    }
    await h.say(link, {'type': 'reply', 'reply_id': 'r-1'});
    expect(find.text('Stop speaking'), findsOneWidget);
    await tester.tap(find.text('Stop speaking'));
    await tester.pump();
    expect(link.sentTypes, ['barge_in']);
    await tester.tap(find.text('Stop now'));
    await tester.pump();
    expect(api.stopped, ['task-1']);
    await h.emit(const TaskStateChanged(taskId: 'task-1', to: TaskState.done));
    expect(find.text('Stop now'), findsNothing);
    // Another task starts before the conversation's state names it: the
    // task it names has still ended.
    await h.emit(
      const TaskStateChanged(taskId: 'task-2', to: TaskState.thinking),
    );
    expect(find.text('Stop now'), findsNothing);
    await h.say(link, {
      'type': 'state',
      'state': 'thinking',
      'task_id': 'task-2',
    });
    expect(find.text('Stop now'), findsOneWidget);

    expect(find.byType(Chip), findsNothing);
    expect(notifier.shown, isEmpty);
    await h.noOverlay();
    await h.close();
  });

  testWidgets('42 spoken line: in the chat as who said it, Interrupted when '
      'cut; no badge, no notice', (tester) async {
    final h = ShellHarness(tester, api, notifier);
    await h.open();
    await h.emit(
      const VoiceTranscript(
        sessionId: 'vs-1',
        from: Speaker.user,
        text: 'When does the flight leave?',
      ),
    );
    await h.emit(
      const VoiceTranscript(
        sessionId: 'vs-1',
        from: Speaker.assistant,
        text: 'It leaves at nine from',
        cut: true,
      ),
    );

    expect(h.badge('Scout'), isNull);
    expect(notifier.shown, isEmpty);
    await h.noOverlay();
    await h.select('Scout');
    expect(find.text('You said'), findsOneWidget);
    expect(find.text('When does the flight leave?'), findsOneWidget);
    expect(find.text('Scout said'), findsOneWidget);
    expect(find.text('It leaves at nine from'), findsOneWidget);
    expect(find.text('Interrupted'), findsOneWidget);
    await h.close();
  });

  testWidgets('43 card waiting in a conversation: attention, the card that '
      'voice cannot allow, the strip, no notice; Denied by voice', (
    tester,
  ) async {
    final h = ShellHarness(tester, api, notifier);
    await h.open();
    final link = await h.talk();
    await h.emit(card(scope: const RuleScope(tool: 'browser')));
    // While the socket connects, nothing listens yet.
    expect(
      find.text('Say deny, or tap to allow: voice cannot allow'),
      findsNothing,
    );
    await h.say(link, {'type': 'state', 'state': 'listening'});

    expect(h.badge('Scout'), 'Needs attention');
    expect(notifier.shown, isEmpty);
    for (final text in [
      'Allow once',
      'Always allow…',
      'Deny',
      'Say deny, or tap to allow: voice cannot allow',
    ]) {
      expect(find.text(text), findsOneWidget, reason: text);
    }
    await h.overlayShows('Needs your approval');

    await h.say(link, {'type': 'denied', 'approval_id': 'ap-1'});
    await h.emit(
      const ApprovalDecided(
        approvalId: 'ap-1',
        verdict: Verdict.deny,
        source: DecisionSource.person,
      ),
    );
    expect(find.text('Denied by voice'), findsOneWidget);
    expect(find.text('Allow once'), findsNothing);
    expect(h.badge('Scout'), isNull);
    expect(notifier.shown, isEmpty);
    expect(api.decided, isEmpty);
    await h.noOverlay();
    await h.close();
  });

  testWidgets('43 card waiting once the voice socket ended: no say deny, as '
      'nothing listens', (tester) async {
    final h = ShellHarness(tester, api, notifier);
    await h.open();
    final link = await h.talk();
    await h.say(link, {'type': 'state', 'state': 'listening'});
    await h.emit(card());
    const sayDeny = 'Say deny, or tap to allow: voice cannot allow';
    expect(find.text(sayDeny), findsOneWidget);

    await h.say(link, {
      'type': 'error',
      'code': 'unavailable',
      'message': notAnswering,
    });
    link.hangUp();
    await tester.pump();

    expect(find.text(notAnswering), findsOneWidget);
    expect(find.text(sayDeny), findsNothing);
    expect(find.text('Allow once'), findsOneWidget);
    await h.close();
  });

  Channel slackChannel({
    String id = 'ch-1',
    ChannelKind kind = ChannelKind.slack,
    ChannelProblem? problem,
  }) => Channel(
    id: id,
    botId: 'bot-1',
    spec: switch (kind) {
      ChannelKind.slack => const SlackSettings(
        appTokenItem: 'item-app',
        botTokenItem: 'item-bot',
      ),
      ChannelKind.teams => const TeamsSettings(
        appId: '00000000-0000-0000-0000-000000000001',
        tenantId: '00000000-0000-0000-0000-000000000002',
        clientSecretItem: 'item-secret',
      ),
      ChannelKind.mailbox => const MailboxSettings(
        loginItem: 'item-login',
        address: 'scout@example.com',
        imapHost: 'imap.example.com',
        imapPort: 993,
        smtpHost: 'smtp.example.com',
        smtpPort: 465,
        folder: 'INBOX',
      ),
      ChannelKind.x => const XAccount(userId: '2244994945', username: 'ada'),
    },
    enabled: true,
    state: problem == null ? ChannelState.ready : ChannelState.failed,
    problem: problem,
  );

  const slackStopped =
      "Scout's Slack channel stopped: the service refused its credentials. "
      "Fix: open the channel's settings, correct it and press Test.";

  testWidgets('44 channel failed, from the list: the badge, the banner with '
      'Open settings; no overlay, and no notice for old news', (tester) async {
    final h = ShellHarness(tester, api, notifier);
    api.channelList = [slackChannel(problem: ChannelProblem.credentials)];
    await h.open();

    expect(h.badge('Scout'), 'Channel failed');
    expect(h.badge('Other'), isNull);
    expect(notifier.shown, isEmpty);
    await h.noOverlay();
    expect(find.text(slackStopped), findsNothing, reason: "Other's chat");
    await h.select('Scout');
    expect(find.text(slackStopped), findsOneWidget);

    await tester.tap(find.widgetWithText(TextButton, 'Open settings'));
    await h.settleRoute();
    expect(find.text('Channels of Scout'), findsOneWidget);
    expect(
      find.text('Stopped: the service refused its credentials'),
      findsOneWidget,
    );
    await h.close();
  });

  testWidgets('44 channel failed, from the stream: the badge, the banner and '
      'a notice', (tester) async {
    final h = ShellHarness(tester, api, notifier);
    api.channelList = [slackChannel()];
    await h.open();
    expect(h.badge('Scout'), isNull);
    await h.emit(
      const ChannelStateChanged(
        channelId: 'ch-1',
        kind: ChannelKind.slack,
        state: ChannelState.failed,
        problem: ChannelProblem.credentials,
      ),
    );

    expect(h.badge('Scout'), 'Channel failed');
    expect(notifier.texts, ['Scout: the Slack channel stopped']);
    await h.noOverlay();
    await h.select('Scout');
    expect(find.text(slackStopped), findsOneWidget);
    await h.close();
  });

  testWidgets('44 the service and problem words of each kind and problem', (
    tester,
  ) async {
    const services = {
      ChannelKind.slack: 'Slack',
      ChannelKind.teams: 'Teams',
      ChannelKind.mailbox: 'mailbox',
      ChannelKind.x: 'X',
    };
    const problems = {
      ChannelProblem.credentials: 'the service refused its credentials',
      ChannelProblem.vaultItem: 'a vault item it uses is gone or changed',
      ChannelProblem.unreachable: 'the service could not be reached',
    };
    final h = ShellHarness(tester, api, notifier);
    api.channelList = [
      for (final kind in services.keys) slackChannel(id: kind.name, kind: kind),
    ];
    await h.open();
    await h.select('Scout');
    for (final MapEntry(key: kind, value: service) in services.entries) {
      for (final MapEntry(key: problem, value: words) in problems.entries) {
        await h.emit(
          ChannelStateChanged(
            channelId: kind.name,
            kind: kind,
            state: ChannelState.failed,
            problem: problem,
          ),
        );
        expect(
          find.text(
            "Scout's $service channel stopped: $words. Fix: open the "
            "channel's settings, correct it and press Test.",
          ),
          findsOneWidget,
          reason: '${kind.name} ${problem.wire}',
        );
      }
    }
    await h.close();
  });

  testWidgets('45 channel working again: the badge clears, the banner goes, '
      'the notice goes', (tester) async {
    final h = ShellHarness(tester, api, notifier);
    api.channelList = [slackChannel(problem: ChannelProblem.credentials)];
    await h.open();
    expect(h.badge('Scout'), 'Channel failed');
    await h.emit(
      const ChannelStateChanged(
        channelId: 'ch-1',
        kind: ChannelKind.slack,
        state: ChannelState.ready,
      ),
    );

    expect(h.badge('Scout'), isNull);
    expect(notifier.dismissed, ['channel:ch-1']);
    expect(notifier.shown, isEmpty);
    await h.noOverlay();
    await h.select('Scout');
    expect(find.text(slackStopped), findsNothing);
    await h.close();
  });

  testWidgets("45 a change from another bot's stream, an X channel's before "
      'a link moved it, does not count', (tester) async {
    final h = ShellHarness(tester, api, notifier);
    api.channelList = [slackChannel(id: 'ch-x', kind: ChannelKind.x)];
    await h.open();
    await h.emit(
      const ChannelStateChanged(
        channelId: 'ch-x',
        kind: ChannelKind.x,
        state: ChannelState.failed,
        problem: ChannelProblem.unreachable,
      ),
      botId: 'bot-2',
    );
    expect(h.badge('Scout'), isNull);
    expect(h.badge('Other'), isNull);
    await h.close();
  });

  testWidgets('44 Channels of a bot opens its channel settings', (
    tester,
  ) async {
    final h = ShellHarness(tester, api, notifier);
    await h.open();
    await h.select('Scout');
    await tester.tap(find.byTooltip('Channels of Scout'));
    await h.settleRoute();
    expect(find.text('Channels of Scout'), findsOneWidget);
    expect(find.text('Link X account'), findsOneWidget);
    await h.close();
  });

  testWidgets('45 a change the stream gives outlasts a read of the channels '
      'begun before it', (tester) async {
    final h = ShellHarness(tester, api, notifier);
    api.channelList = [slackChannel(problem: ChannelProblem.credentials)];
    await h.open();
    api
      ..channelList = [
        slackChannel(problem: ChannelProblem.credentials),
        slackChannel(id: 'ch-2', kind: ChannelKind.mailbox),
      ]
      ..channelGate = Completer();
    // A change of a channel the list does not hold reads the list again.
    await h.emit(
      const ChannelStateChanged(
        channelId: 'ch-2',
        kind: ChannelKind.mailbox,
        state: ChannelState.ready,
      ),
    );
    await h.emit(
      const ChannelStateChanged(
        channelId: 'ch-1',
        kind: ChannelKind.slack,
        state: ChannelState.ready,
      ),
    );
    api.channelGate!.complete();
    await tester.pump();

    expect(h.badge('Scout'), isNull);
    await h.select('Scout');
    expect(find.text(slackStopped), findsNothing);
    await h.close();
  });

  testWidgets('46 task from a channel: the note above the task, the sender as '
      "the service's words, a notice; the reply's draft shows whole on its "
      'card', (tester) async {
    const services = {
      ChannelKind.slack: 'a Slack',
      ChannelKind.teams: 'a Teams',
      ChannelKind.mailbox: 'a mailbox',
      ChannelKind.x: 'an X',
    };
    final h = ShellHarness(tester, api, notifier);
    await h.open();
    for (final MapEntry(key: kind, value: service) in services.entries) {
      await h.emit(
        ChannelTaskStarted(
          channelId: 'ch-${kind.name}',
          kind: kind,
          messageId: 'msg-${kind.name}',
          taskId: 'task-${kind.name}',
          from: '**Ada** from ${kind.name}',
        ),
      );
      expect(
        notifier.shown['channel-task:task-${kind.name}']?.body,
        'new ${service.split(' ').last} message from **Ada** from ${kind.name}',
      );
    }

    expect(notifier.shown.values.map((n) => n.title).toSet(), {'Scout'});
    expect(h.badge('Scout'), isNull);
    await h.noOverlay();
    await h.select('Scout');
    for (final MapEntry(key: kind, value: service) in services.entries) {
      expect(
        find.text(
          'This task answers $service message from **Ada** from ${kind.name}. '
          'Replies wait for you as drafts on a card.',
        ),
        findsOneWidget,
        reason: kind.name,
      );
    }
    // The sender is neither the person's message nor the bot's Markdown.
    expect(find.byType(MarkdownBody), findsNothing);
    expect(
      find.text("The sender's name is Slack's words, not your bot's or yours."),
      findsOneWidget,
    );

    const draft =
        'ada@example.com\nThanks for the report.\nThe fix ships on Friday.\n'
        'Your bot';
    await h.emit(
      const ApprovalRequested(
        approvalId: 'ap-reply',
        taskId: 'task-mailbox',
        tool: 'reply_message',
        action: 'Reply by mail',
        target: draft,
        taint: 'A mail from ada@example.com',
      ),
    );
    expect(find.text('Target: $draft'), findsOneWidget);
    await h.close();
  });
}
