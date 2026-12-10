import 'package:clock/clock.dart';
import 'package:dalbang/api/api.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:material_ui/material_ui.dart';

import '../fakes.dart';
import '../harness.dart';

void main() {
  late FakeApi api;
  late ShellHarness h;

  setUp(() {
    useMemoryPrefs();
    api = FakeApi()..botList = [scout, other];
  });

  /// Opens the shell with Scout's chat in front.
  Future<void> openScout(WidgetTester tester) async {
    h = ShellHarness(tester, api, FakeNotifier());
    await h.open();
    await h.select('Scout');
  }

  ApprovalRequested card({Duration? left, RuleScope? scope}) =>
      ApprovalRequested(
        approvalId: 'ap-1',
        taskId: 'task-1',
        tool: 'browser',
        action: 'Submit the order form',
        target: 'shop.example',
        scope: scope,
        expiresAt: left == null ? null : clock.now().add(left),
      );

  FilledButton allowOnce(WidgetTester tester) => tester.widget<FilledButton>(
    find.widgetWithText(FilledButton, 'Allow once'),
  );

  testWidgets(
    "renders the bot's answers as Markdown as they arrive, and never fetches an image",
    (tester) async {
      await openScout(tester);
      expect(api.watched, containsAll(['bot-1', 'bot-2']));

      await h.emit(
        const MessagePosted(
          taskId: 'task-1',
          from: Speaker.user,
          text: '**not markdown**',
        ),
      );
      await h.emit(
        const MessagePosted(
          taskId: 'task-1',
          from: Speaker.assistant,
          text: 'Found **two** flights.\n\n![pixel](https://tracker.example/p.png)',
        ),
      );

      expect(find.text('**not markdown**'), findsOneWidget);
      expect(
        find.text('Found two flights.', findRichText: true),
        findsOneWidget,
      );
      expect(find.text('[image: pixel]'), findsOneWidget);
      expect(find.byType(Image), findsNothing);
      await h.close();
    },
  );

  testWidgets("shows the task's state, and stops a task that has not ended", (
    tester,
  ) async {
    await openScout(tester);
    await h.emit(
      const TaskStateChanged(taskId: 'task-1', to: TaskState.working),
    );
    expect(find.text('Working'), findsOneWidget);

    await tester.tap(find.text('Stop'));
    await tester.pump();
    expect(api.stopped, ['task-1']);

    await h.emit(
      const TaskStateChanged(
        taskId: 'task-1',
        to: TaskState.done,
        stopped: true,
      ),
    );
    expect(find.text('Stopped'), findsOneWidget);
    expect(find.text('Stop'), findsNothing);
    await h.close();
  });

  testWidgets(
    'shows a call Auto Review denied, with its reason, and offers no decision',
    (tester) async {
      await openScout(tester);
      await h.emit(
        const ReviewDenied(
          taskId: 'task-1',
          tool: 'shell',
          action: 'Run a command',
          target: 'rm -rf ~',
          reason: 'It deletes the home folder.',
        ),
      );

      expect(find.text('Auto Review stopped: shell'), findsOneWidget);
      expect(find.text('Target: rm -rf ~'), findsOneWidget);
      expect(
        find.text('Auto Review: It deletes the home folder.'),
        findsOneWidget,
      );
      expect(find.text('The action did not run'), findsOneWidget);
      expect(find.text('Allow once'), findsNothing);
      await h.close();
    },
  );

  testWidgets('sends a message and clears the field', (tester) async {
    await openScout(tester);
    await tester.enterText(
      find.widgetWithText(TextField, 'Message'),
      '서울 날씨 알려줘',
    );
    await tester.tap(find.byTooltip('Send'));
    await tester.pump();

    expect(api.posted, ['bot-1 서울 날씨 알려줘']);
    expect(find.text('서울 날씨 알려줘'), findsNothing);
    await h.close();
  });

  testWidgets('the chat follows its newest entry', (tester) async {
    await openScout(tester);
    for (var i = 0; i < 60; i++) {
      api.emit(
        'bot-1',
        MessagePosted(taskId: 'task-1', from: Speaker.user, text: 'message $i'),
      );
    }
    await tester.pump();
    await h.emit(card());
    expect(find.text('Allow once').hitTestable(), findsOneWidget);
    expect(find.text('message 0').hitTestable(), findsNothing);
    await h.close();
  });

  testWidgets('each chat shows only its own bot', (tester) async {
    await openScout(tester);
    await h.emit(
      const MessagePosted(taskId: 't', from: Speaker.user, text: 'to Other'),
      botId: 'bot-2',
    );
    expect(find.text('to Other'), findsNothing);
    await h.select('Other');
    expect(find.text('to Other'), findsOneWidget);
    await h.close();
  });

  testWidgets('says why the chat stopped when the stream ends', (tester) async {
    await openScout(tester);
    api
        .stream('bot-1')
        .addError(const ApiException(ErrorCode.notFound, 'gone'));
    await tester.pump();
    expect(find.text('This bot is gone.'), findsOneWidget);
    await h.close();
  });

  testWidgets(
    'a card counts down, sends Allow once, and shows this device decided',
    (tester) async {
      await openScout(tester);
      await h.emit(card(left: const Duration(minutes: 5)));

      expect(find.text('5:00 left to decide'), findsOneWidget);
      await tester.pump(const Duration(seconds: 61));
      expect(find.text('3:59 left to decide'), findsOneWidget);

      await tester.tap(find.text('Allow once'));
      await tester.pump();
      expect(api.decisions, ['ap-1 allow_once']);

      await h.emit(
        const ApprovalDecided(
          approvalId: 'ap-1',
          verdict: Verdict.allowOnce,
          source: DecisionSource.person,
        ),
      );
      // Only a card's first decision counts.
      await h.emit(
        const ApprovalDecided(
          approvalId: 'ap-1',
          verdict: Verdict.deny,
          source: DecisionSource.stop,
        ),
      );
      expect(find.text('Allowed once'), findsOneWidget);
      expect(find.text('Allow once'), findsNothing);
      expect(find.text('Deny'), findsNothing);
      await h.close();
    },
  );

  testWidgets(
    'a card this device decided stays closed until the server confirms it',
    (tester) async {
      await openScout(tester);
      await h.emit(card());
      await tester.tap(find.text('Allow once'));
      await tester.pump();

      expect(find.text('Your decision was sent'), findsOneWidget);
      expect(find.text('Allow once'), findsNothing);
      expect(find.text('Deny'), findsNothing);
      expect(h.badge('Scout'), isNull);

      await h.emit(
        const ApprovalDecided(
          approvalId: 'ap-1',
          verdict: Verdict.allowOnce,
          source: DecisionSource.person,
        ),
      );
      expect(find.text('Allowed once'), findsOneWidget);
      expect(api.decisions, ['ap-1 allow_once']);
      await h.close();
    },
  );

  testWidgets('Always allow sends the scope the person edited', (tester) async {
    await openScout(tester);
    await h.emit(
      card(
        scope: const RuleScope(
          tool: 'browser',
          target: TargetPattern(TargetKind.domain, 'shop.example.com'),
        ),
      ),
    );

    await tester.tap(find.text('Always allow…'));
    await tester.pumpAndSettle();
    expect(find.widgetWithText(TextField, 'browser'), findsOneWidget);
    await tester.enterText(
      find.widgetWithText(TextField, 'shop.example.com'),
      'example.com',
    );
    await tester.pump();
    await tester.tap(find.widgetWithText(FilledButton, 'Always allow'));
    await tester.pumpAndSettle();

    expect(api.decided.single, isA<AlwaysAllow>());
    expect((api.decided.single as AlwaysAllow).scope.toJson(), {
      'tool': 'browser',
      'target': {'kind': 'domain', 'value': 'example.com'},
    });
    await h.emit(
      const ApprovalDecided(
        approvalId: 'ap-1',
        verdict: Verdict.alwaysAllow,
        source: DecisionSource.person,
      ),
    );
    expect(find.text('Always allowed'), findsOneWidget);
    await h.close();
  });

  testWidgets('a scope with nothing named cannot be saved', (tester) async {
    await openScout(tester);
    await h.emit(card(scope: const RuleScope(tool: 'browser')));
    await tester.tap(find.text('Always allow…'));
    await tester.pumpAndSettle();
    await tester.enterText(find.widgetWithText(TextField, 'browser'), '');
    await tester.pump();

    expect(find.text('Name a tool, an effect or a target.'), findsOneWidget);
    expect(
      tester
          .widget<FilledButton>(
            find.widgetWithText(FilledButton, 'Always allow'),
          )
          .onPressed,
      isNull,
    );
    await tester.tap(find.text('Cancel'));
    await tester.pumpAndSettle();
    expect(api.decisions, isEmpty);
    await h.close();
  });

  testWidgets('a target kind without a value cannot be saved', (tester) async {
    await openScout(tester);
    await h.emit(
      card(
        scope: const RuleScope(
          tool: 'browser',
          target: TargetPattern(TargetKind.domain, 'shop.example.com'),
        ),
      ),
    );
    await tester.tap(find.text('Always allow…'));
    await tester.pumpAndSettle();
    await tester.enterText(
      find.widgetWithText(TextField, 'shop.example.com'),
      ' ',
    );
    await tester.pump();

    expect(find.text('Enter a domain, or choose Any target.'), findsOneWidget);
    expect(
      tester
          .widget<FilledButton>(
            find.widgetWithText(FilledButton, 'Always allow'),
          )
          .onPressed,
      isNull,
    );
    await tester.tap(find.text('Cancel'));
    await tester.pumpAndSettle();
    expect(api.decisions, isEmpty);
    await h.close();
  });

  testWidgets('Deny sends deny and shows the card denied here', (tester) async {
    await openScout(tester);
    await h.emit(card());
    await tester.tap(find.text('Deny'));
    await tester.pump();
    await h.emit(
      const ApprovalDecided(
        approvalId: 'ap-1',
        verdict: Verdict.deny,
        source: DecisionSource.person,
      ),
    );
    expect(api.decisions, ['ap-1 deny']);
    expect(find.text('Denied'), findsOneWidget);
    await h.close();
  });

  testWidgets('a chat card, which lapses in 30 days, counts days and hours', (
    tester,
  ) async {
    await openScout(tester);
    await h.emit(card(left: const Duration(days: 30)));

    expect(find.text('30 d 0 h left to decide'), findsOneWidget);
    await tester.pump(const Duration(hours: 1, seconds: 1));
    expect(find.text('29 d 22 h left to decide'), findsOneWidget);
    await h.close();
  });

  testWidgets(
    'a card past its expiry on this clock stays open until the server lapses it',
    (tester) async {
      await openScout(tester);
      await h.emit(card(left: const Duration(seconds: 3)));
      await tester.pump(const Duration(seconds: 4));

      expect(find.text('Expiring…'), findsOneWidget);
      expect(allowOnce(tester).onPressed, isNotNull);
      expect(h.badge('Scout'), 'Needs attention');

      await h.emit(
        const ApprovalDecided(
          approvalId: 'ap-1',
          verdict: Verdict.deny,
          source: DecisionSource.expiry,
        ),
      );
      expect(find.text('Expired: the action did not run'), findsOneWidget);
      expect(find.text('Allow once'), findsNothing);
      expect(h.badge('Scout'), isNull);
      await h.close();
    },
  );

  testWidgets('a card the server refuses as decided or expired closes', (
    tester,
  ) async {
    await openScout(tester);
    api.decideFailure = const ApiException(ErrorCode.conflict, 'conflict');
    await h.emit(card());
    await tester.tap(find.text('Deny'));
    await tester.pump();
    expect(find.text('Decided on another device'), findsOneWidget);
    expect(find.text('Deny'), findsNothing);

    api.decideFailure = const ApiException(ErrorCode.expired, 'expired');
    await h.emit(
      const ApprovalRequested(
        approvalId: 'ap-2',
        taskId: 'task-1',
        tool: 'shell',
        action: 'Run a command',
        target: '/workspace',
      ),
    );
    await tester.tap(find.text('Allow once'));
    await tester.pump();
    expect(find.text('Expired: the action did not run'), findsOneWidget);
    await h.close();
  });

  testWidgets(
    'a decision that fails for a passing reason leaves the card open',
    (tester) async {
      await openScout(tester);
      api.decideFailure = const ApiException(
        ErrorCode.unavailable,
        'try again later',
      );
      await h.emit(card(left: const Duration(minutes: 5)));
      await tester.tap(find.text('Allow once'));
      await tester.pump();

      expect(find.text('try again later'), findsOneWidget);
      expect(allowOnce(tester).onPressed, isNotNull);
      await h.close();
    },
  );

  testWidgets(
    'a stopped task or a call that can no longer run closes its card',
    (tester) async {
      await openScout(tester);
      await h.emit(card());
      await h.emit(
        const ApprovalDecided(
          approvalId: 'ap-1',
          verdict: Verdict.deny,
          source: DecisionSource.abandoned,
        ),
      );
      expect(find.text('Denied: the call can no longer run'), findsOneWidget);
      expect(find.text('Allow once'), findsNothing);
      await h.close();
    },
  );
}
