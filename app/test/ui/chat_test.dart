import 'package:clock/clock.dart';
import 'package:dalbang/api/api.dart';
import 'package:dalbang/ui/chat.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:material_ui/material_ui.dart';

import '../fakes.dart';

const scout = Bot(
  id: 'bot-1',
  name: 'Scout',
  model: ModelRef('xai', 'grok-5'),
  status: BotStatus.active,
);

void main() {
  late FakeApi api;
  late int liveViews;
  var seq = 0;

  setUp(() {
    api = FakeApi();
    liveViews = 0;
  });

  Future<void> pump(WidgetTester tester) => tester.pumpWidget(
    MaterialApp(
      home: ChatScreen(chat: api, bot: scout, openLiveView: () => liveViews++),
    ),
  );

  Future<void> emit(WidgetTester tester, EventPayload payload) async {
    api.events.add(BotEvent(++seq, payload));
    await tester.pump();
  }

  ApprovalRequested card(Duration left) => ApprovalRequested(
    approvalId: 'ap-1',
    taskId: 'task-1',
    tool: 'browser',
    action: 'Submit the order form',
    target: 'shop.example',
    expiresAt: clock.now().add(left),
  );

  testWidgets(
    "renders the bot's answers as Markdown as they arrive, and never fetches an image",
    (tester) async {
      await pump(tester);
      expect(api.watched, ['bot-1']);

      await emit(
        tester,
        const MessagePosted(
          taskId: 'task-1',
          from: Speaker.user,
          text: '**not markdown**',
        ),
      );
      await emit(
        tester,
        const MessagePosted(
          taskId: 'task-1',
          from: Speaker.assistant,
          text: 'Found **two** flights.\n\n![pixel](https://tracker.example/p.png)',
        ),
      );

      expect(find.text('**not markdown**'), findsOneWidget);
      // Markdown drops the asterisks; the person's own text keeps them.
      expect(
        find.text('Found two flights.', findRichText: true),
        findsOneWidget,
      );
      expect(find.text('[image: pixel]'), findsOneWidget);
      expect(find.byType(Image), findsNothing);
    },
  );

  testWidgets("shows the task's state, and stops a task that has not ended", (
    tester,
  ) async {
    await pump(tester);
    await emit(
      tester,
      const TaskStateChanged(taskId: 'task-1', to: TaskState.working),
    );
    expect(find.text('Working'), findsOneWidget);

    await tester.tap(find.text('Stop'));
    await tester.pump();
    expect(api.stopped, ['task-1']);

    await emit(
      tester,
      const TaskStateChanged(
        taskId: 'task-1',
        to: TaskState.done,
        stopped: true,
      ),
    );
    expect(find.text('Stopped'), findsOneWidget);
    expect(find.text('Stop'), findsNothing);

    await emit(
      tester,
      const TaskStateChanged(
        taskId: 'task-2',
        to: TaskState.failed,
        problem: 'budget',
      ),
    );
    expect(find.text('Failed: budget'), findsOneWidget);
  });

  testWidgets('sends a message and clears the field', (tester) async {
    await pump(tester);
    await tester.enterText(
      find.widgetWithText(TextField, 'Message'),
      '서울 날씨 알려줘',
    );
    await tester.tap(find.byTooltip('Send'));
    await tester.pump();

    expect(api.posted, ['bot-1 서울 날씨 알려줘']);
    expect(find.text('서울 날씨 알려줘'), findsNothing);
  });

  testWidgets(
    'an approval card counts down, sends Allow once, and shows the decision',
    (tester) async {
      await pump(tester);
      await emit(tester, card(const Duration(minutes: 5)));

      expect(find.text('Action: Submit the order form'), findsOneWidget);
      expect(find.text('Target: shop.example'), findsOneWidget);
      expect(find.text('5:00 left'), findsOneWidget);
      await tester.pump(const Duration(seconds: 61));
      expect(find.text('3:59 left'), findsOneWidget);

      await tester.tap(find.text('Allow once'));
      await tester.pump();
      expect(api.decisions, ['ap-1 allow_once']);

      await emit(
        tester,
        const ApprovalDecided(
          approvalId: 'ap-1',
          verdict: Verdict.allowOnce,
          source: DecisionSource.person,
        ),
      );
      // Only the first decision of a card counts.
      await emit(
        tester,
        const ApprovalDecided(
          approvalId: 'ap-1',
          verdict: Verdict.deny,
          source: DecisionSource.stop,
        ),
      );
      expect(find.text('Allowed once'), findsOneWidget);
      expect(find.text('Allow once'), findsNothing);
      expect(find.text('Deny'), findsNothing);
    },
  );

  testWidgets('a card that lapses closes, and the lapse it reports denies', (
    tester,
  ) async {
    await pump(tester);
    await emit(tester, card(const Duration(seconds: 3)));
    await tester.pump(const Duration(seconds: 3));

    expect(find.text('Expired, so the call was denied'), findsOneWidget);
    expect(find.text('Allow once'), findsNothing);

    await emit(
      tester,
      const ApprovalDecided(
        approvalId: 'ap-1',
        verdict: Verdict.deny,
        source: DecisionSource.expiry,
      ),
    );
    expect(find.text('Expired, so the call was denied'), findsOneWidget);
  });

  testWidgets(
    'a card without an expiry waits for a decision, and shows an always allow',
    (tester) async {
      await pump(tester);
      await emit(
        tester,
        const ApprovalRequested(
          approvalId: 'ap-1',
          taskId: 'task-1',
          tool: 'browser',
          action: 'Submit the order form',
          target: 'shop.example',
        ),
      );
      await tester.pump(const Duration(hours: 2));

      expect(find.text('Waiting for your decision'), findsOneWidget);
      expect(find.text('Allow once'), findsOneWidget);

      await emit(
        tester,
        const ApprovalDecided(
          approvalId: 'ap-1',
          verdict: Verdict.alwaysAllow,
          source: DecisionSource.person,
        ),
      );
      expect(find.text('Always allowed'), findsOneWidget);
      expect(find.text('Allow once'), findsNothing);
    },
  );

  testWidgets('a card whose call can no longer run closes as denied', (
    tester,
  ) async {
    await pump(tester);
    await emit(tester, card(const Duration(minutes: 5)));
    await emit(
      tester,
      const ApprovalDecided(
        approvalId: 'ap-1',
        verdict: Verdict.deny,
        source: DecisionSource.abandoned,
      ),
    );

    expect(find.text('Denied: the call can no longer run'), findsOneWidget);
    expect(find.text('Allow once'), findsNothing);
  });

  testWidgets('a card decided on another device says so', (tester) async {
    api.decideFailure = const ApiException(ErrorCode.conflict, 'conflict');
    await pump(tester);
    await emit(tester, card(const Duration(minutes: 5)));
    await tester.tap(find.text('Deny'));
    await tester.pump();

    expect(api.decisions, ['ap-1 deny']);
    expect(find.text('Decided on another device'), findsOneWidget);
    expect(find.text('Deny'), findsNothing);
  });

  testWidgets(
    'a decision that fails for a passing reason leaves the card open',
    (tester) async {
      api.decideFailure = const ApiException(
        ErrorCode.unavailable,
        'try again later',
      );
      await pump(tester);
      await emit(tester, card(const Duration(minutes: 5)));
      await tester.tap(find.text('Allow once'));
      await tester.pump();

      expect(find.text('try again later'), findsOneWidget);
      expect(
        tester
            .widget<FilledButton>(
              find.widgetWithText(FilledButton, 'Allow once'),
            )
            .onPressed,
        isNotNull,
      );
    },
  );

  testWidgets('says why the chat stopped when the stream ends', (tester) async {
    await pump(tester);
    api.events.addError(const ApiException(ErrorCode.notFound, 'not found'));
    await tester.pump();
    expect(find.text('This bot is gone.'), findsOneWidget);

    await tester.tap(find.byTooltip('Live view'));
    expect(liveViews, 1);
  });
}
