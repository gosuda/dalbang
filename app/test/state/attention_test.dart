// N3, N4 and N5: how attentions tie the device's notices to the server's
// escalation. A notice shows once for its subject; only seeing the
// subject acknowledges; nothing outside the card decides it.
import 'package:dalbang/api/api.dart';
import 'package:dalbang/state/notifier.dart';
import 'package:dalbang/ui/live_view.dart';
import 'package:dalbang/ui/settings.dart';
import 'package:flutter/widgets.dart';
import 'package:flutter_test/flutter_test.dart';

import '../fakes.dart';
import '../harness.dart';

const card = ApprovalRequested(
  approvalId: 'ap-1',
  taskId: 'task-1',
  tool: 'browser',
  action: 'Submit the order form',
  target: 'shop.example.com',
);

const raised = AttentionRaised(
  attentionId: 'att-1',
  kind: AttentionKind.approval,
  subjectId: 'ap-1',
);

const ended = AttentionEnded(attentionId: 'att-1', subjectId: 'ap-1');

void main() {
  late FakeApi api;
  late FakeNotifier notifier;

  setUp(() {
    useMemoryPrefs();
    api = FakeApi()..botList = [scout, other];
    notifier = FakeNotifier();
  });

  for (final (name, first, second) in [
    ('the card, then its attention', card, raised),
    ('the attention, then its card', raised, card),
  ]) {
    testWidgets('N4 $name: one notice, keyed by the subject', (tester) async {
      final h = ShellHarness(tester, api, notifier);
      await h.open();
      await h.emit(first);
      await h.emit(second);
      expect(notifier.shownIds, ['card:ap-1']);
      expect(notifier.shown['card:ap-1']!.botId, 'bot-1');

      await h.emit(ended);
      expect(notifier.dismissed, ['card:ap-1']);
      await h.close();
    });
  }

  testWidgets('N4 a subject notifies once, though its signal comes again', (
    tester,
  ) async {
    final h = ShellHarness(tester, api, notifier);
    await h.open();
    await h.emit(card);
    await h.emit(card);
    for (final text in ['Found two flights.', 'The cheaper one leaves at 9.']) {
      await h.emit(
        MessagePosted(taskId: 'task-1', from: Speaker.assistant, text: text),
      );
    }
    await h.emit(
      const MessagePosted(
        taskId: 'task-2',
        from: Speaker.assistant,
        text: 'Booked.',
      ),
    );
    expect(notifier.shownIds, ['card:ap-1', 'unread:bot-1', 'unread:bot-1']);
    expect(notifier.texts, contains('Scout: Booked.'));
    await h.close();
  });

  testWidgets('N4 a subject whose notice went notifies again', (tester) async {
    final h = ShellHarness(tester, api, notifier);
    await h.open();
    const answer = MessagePosted(
      taskId: 'task-1',
      from: Speaker.assistant,
      text: 'Found two flights.',
    );
    await h.emit(answer);
    await h.select('Scout');
    expect(notifier.shown, isEmpty);
    await h.select('Other');
    await h.emit(answer);
    expect(notifier.shownIds, ['unread:bot-1', 'unread:bot-1']);
    await h.close();
  });

  testWidgets("N4 a message's end dismisses its notice only while it shows "
      'that message', (tester) async {
    final h = ShellHarness(tester, api, notifier);
    await h.open();
    await h.emit(
      const MessagePosted(taskId: 'task-1', from: Speaker.assistant, text: 'A'),
    );
    await h.emit(
      const AttentionRaised(
        attentionId: 'att-m1',
        kind: AttentionKind.message,
        subjectId: 'task-1',
      ),
    );
    await h.emit(
      const MessagePosted(taskId: 'task-2', from: Speaker.assistant, text: 'B'),
    );
    // The newer message resolved the older one's attention.
    await h.emit(
      const AttentionEnded(attentionId: 'att-m1', subjectId: 'task-1'),
    );
    expect(notifier.texts, ['Scout: B']);
    await h.emit(
      const AttentionRaised(
        attentionId: 'att-m2',
        kind: AttentionKind.message,
        subjectId: 'task-2',
      ),
    );
    await h.emit(
      const AttentionEnded(attentionId: 'att-m2', subjectId: 'task-2'),
    );
    expect(notifier.shown, isEmpty);
    await h.close();
  });

  testWidgets('N3 receiving a notice acknowledges nothing; the chat in '
      'front does', (tester) async {
    final h = ShellHarness(tester, api, notifier);
    await h.open();
    await h.emit(card);
    await h.emit(raised);
    await tester.pump(const Duration(seconds: 1));
    expect(notifier.shown.keys, ['card:ap-1']);
    expect(api.acknowledged, isEmpty);

    await h.select('Scout');
    await tester.pump(const Duration(seconds: 1));
    expect(api.acknowledged, ['att-1']);
    await h.close();
  });

  testWidgets('N3 an attention raised while its chat is in front is '
      'acknowledged; not while the app is in the background', (tester) async {
    final h = ShellHarness(tester, api, notifier);
    await h.open();
    await h.select('Scout');
    tester.binding.handleAppLifecycleStateChanged(AppLifecycleState.inactive);
    tester.binding.handleAppLifecycleStateChanged(AppLifecycleState.hidden);
    tester.binding.handleAppLifecycleStateChanged(AppLifecycleState.paused);
    await h.emit(card);
    await h.emit(raised);
    await tester.pump(const Duration(seconds: 1));
    expect(api.acknowledged, isEmpty);

    tester.binding.handleAppLifecycleStateChanged(AppLifecycleState.hidden);
    tester.binding.handleAppLifecycleStateChanged(AppLifecycleState.inactive);
    tester.binding.handleAppLifecycleStateChanged(AppLifecycleState.resumed);
    await tester.pump(const Duration(seconds: 1));
    expect(api.acknowledged, ['att-1']);

    await h.emit(
      const AttentionRaised(
        attentionId: 'att-2',
        kind: AttentionKind.secureForm,
        subjectId: 'form-2',
      ),
    );
    await tester.pump(const Duration(seconds: 1));
    expect(api.acknowledged, ['att-1', 'att-2']);
    await h.close();
  });

  testWidgets('N3 a replayed attention that ended already is not '
      'acknowledged', (tester) async {
    final h = ShellHarness(tester, api, notifier);
    await h.open();
    await h.select('Scout');
    api
      ..emit('bot-1', card)
      ..emit('bot-1', raised)
      ..emit('bot-1', ended);
    await tester.pump(const Duration(seconds: 1));
    expect(api.acknowledged, isEmpty);
    await h.close();
  });

  testWidgets('N3 and N5: a tapped notice opens the chat and acknowledges, '
      'and decides nothing', (tester) async {
    final h = ShellHarness(tester, api, notifier);
    await h.open();
    // Settings covers the chat, so only the tap counts as seeing it.
    await tester.tap(find.text('Settings'));
    await h.settleRoute();
    await h.emit(card);
    await h.emit(raised);
    notifier.openings.open(const Opening('bot-1', noticeId: 'card:ap-1'));
    await tester.pump(const Duration(seconds: 1));

    await h.settleRoute();

    expect(api.acknowledged, ['att-1']);
    expect(api.decisions, isEmpty);
    expect(find.text('Allow once').hitTestable(), findsOneWidget);
    expect(find.byType(SettingsScreen), findsNothing);
    expect(h.badge('Scout'), 'Needs attention');
    await h.close();
  });

  testWidgets('a tapped notice leaves the full-screen live view open', (
    tester,
  ) async {
    final h = ShellHarness(tester, api, notifier);
    await h.open();
    await h.openPanel();
    await tester.tap(find.byTooltip('Full screen'));
    await h.settleRoute();
    await h.emit(card);
    await h.emit(raised);
    notifier.openings.open(const Opening('bot-1', noticeId: 'card:ap-1'));
    await h.settleRoute();

    expect(find.byType(LiveViewScreen), findsOneWidget);
    expect(api.acknowledged, ['att-1']);
    expect(api.decisions, isEmpty);
    await h.close();
  });

  testWidgets('an opening that comes before the shell waits for it', (
    tester,
  ) async {
    notifier.openings.open(const Opening('bot-1'));
    final h = ShellHarness(tester, api, notifier);
    await h.open(width: 800);
    await h.emit(raised);
    await tester.pump(const Duration(seconds: 1));
    expect(api.acknowledged, ['att-1']);
    await h.close();
  });

  testWidgets("N4 a task's second answer keeps the unread notice, in the "
      "order the server logs it", (tester) async {
    final h = ShellHarness(tester, api, notifier);
    await h.open();
    for (final event in const <EventPayload>[
      MessagePosted(
        taskId: 'task-1',
        from: Speaker.assistant,
        text: 'Let me check the flights',
      ),
      AttentionRaised(
        attentionId: 'att-m1',
        kind: AttentionKind.message,
        subjectId: 'task-1',
      ),
      MessagePosted(
        taskId: 'task-1',
        from: Speaker.assistant,
        text: 'Booked the 9am flight',
      ),
      // The second answer resolves the first's attention, then raises
      // its own.
      AttentionEnded(attentionId: 'att-m1', subjectId: 'task-1'),
      AttentionRaised(
        attentionId: 'att-m2',
        kind: AttentionKind.message,
        subjectId: 'task-1',
      ),
    ]) {
      await h.emit(event);
    }
    expect(notifier.shown.keys, ['unread:bot-1']);

    await h.emit(
      const AttentionEnded(attentionId: 'att-m2', subjectId: 'task-1'),
    );
    expect(notifier.shown, isEmpty);
    await h.close();
  });

  testWidgets('N3 a notice tapped while the app is hidden is acknowledged '
      'only once the app comes in front', (tester) async {
    final h = ShellHarness(tester, api, notifier);
    await h.open();
    await h.emit(card);
    await h.emit(raised);
    tester.binding.handleAppLifecycleStateChanged(AppLifecycleState.inactive);
    tester.binding.handleAppLifecycleStateChanged(AppLifecycleState.hidden);
    notifier.openings.open(const Opening('bot-1', noticeId: 'card:ap-1'));
    await tester.pump(const Duration(seconds: 1));
    expect(api.acknowledged, isEmpty);

    tester.binding.handleAppLifecycleStateChanged(AppLifecycleState.inactive);
    tester.binding.handleAppLifecycleStateChanged(AppLifecycleState.resumed);
    await tester.pump(const Duration(seconds: 1));
    expect(api.acknowledged, ['att-1']);
    await h.close();
  });

  testWidgets('N3 an acknowledgement that failed is sent again when the '
      'chat comes in front again', (tester) async {
    final h = ShellHarness(tester, api, notifier);
    await h.open();
    await h.emit(card);
    await h.emit(raised);
    api.acknowledgeFailure = Exception('offline');
    await h.select('Scout');
    await tester.pump(const Duration(seconds: 1));
    expect(api.acknowledged, isEmpty);

    api.acknowledgeFailure = null;
    await h.select('Other');
    await h.select('Scout');
    await tester.pump(const Duration(seconds: 1));
    expect(api.acknowledged, ['att-1']);
    await h.close();
  });

  testWidgets('the notices a session showed go when it ends', (tester) async {
    final h = ShellHarness(tester, api, notifier);
    await h.open();
    await h.emit(card);
    await h.emit(
      const MessagePosted(
        taskId: 'task-1',
        from: Speaker.assistant,
        text: 'Found two flights.',
      ),
    );
    expect(notifier.shown.keys, ['card:ap-1', 'unread:bot-1']);

    await h.close();
    expect(notifier.shown, isEmpty);
  });

  testWidgets("a page's new session takes over the browser's subscription "
      'when the shell starts', (tester) async {
    final push = FakeWebPush()
      ..subscription = PushSubscriptionInput(
        endpoint: Uri.parse('https://push.example/kept'),
        p256dh: 'p256dh-kept',
        auth: 'auth-kept',
      );
    api.status = const ServerStatus(
      voice: VoiceSupport.none,
      diskNearlyFull: false,
      pushKey: 'BKey',
    );
    final h = ShellHarness(tester, api, FakeNotifier(webPush: push));
    await h.open();
    expect(api.pushSubscriptions, [
      {
        'endpoint': 'https://push.example/kept',
        'keys': {'p256dh': 'p256dh-kept', 'auth': 'auth-kept'},
      },
    ]);
    expect(push.keys, isEmpty);
    await h.close();
  });
}
