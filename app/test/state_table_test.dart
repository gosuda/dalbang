// One test per row of docs/state-table.md. Each feeds the row's server
// signal through the fake API into the real shell, and checks the four
// surfaces: the sidebar badge, the chat banner, the live-view overlay at all
// three sizes, and the notification.
import 'dart:async';

import 'package:clock/clock.dart';
import 'package:dalbang/api/api.dart';
import 'package:dalbang/main.dart';
import 'package:dalbang/ui/live_view.dart';
import 'package:dalbang/ui/sidebar.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:material_ui/material_ui.dart';

import 'fakes.dart';
import 'harness.dart';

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
    api.status = const ServerStatus(voice: true, diskNearlyFull: true);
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
    api.status = const ServerStatus(voice: false, diskNearlyFull: false);
    await h.open();

    final mic = find.byTooltip('Voice is not set up on this server');
    expect(mic, findsOneWidget);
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
}
