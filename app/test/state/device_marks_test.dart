import 'package:clock/clock.dart';
import 'package:dalbang/api/api.dart';
import 'package:flutter_test/flutter_test.dart';

import '../fakes.dart';
import '../harness.dart';

void main() {
  setUp(useMemoryPrefs);

  const reply = MessagePosted(
    taskId: 'task-1',
    from: Speaker.assistant,
    text: 'Done.',
  );

  testWidgets('a reply shown before a restart is not unread after it', (
    tester,
  ) async {
    final api = FakeApi()..botList = [scout, other];
    final first = ShellHarness(tester, api, FakeNotifier());
    await first.open();
    await first.select('Scout');
    api.emit('bot-1', reply, seq: 1);
    await tester.pump();
    await first.close();

    // The stream replays the whole history to the new session.
    final notifier = FakeNotifier();
    final second = ShellHarness(tester, api, notifier);
    await second.open();
    api.emit('bot-1', reply, seq: 1);
    await tester.pump();
    expect(second.badge('Scout'), isNull);
    expect(notifier.shown, isEmpty);

    api.emit('bot-1', reply, seq: 2);
    await tester.pump();
    expect(second.badge('Scout'), 'Unread');
    expect(notifier.texts, ['Scout: Done.']);
    await second.close();
  });

  testWidgets('a card and a form decided here read so after a restart', (
    tester,
  ) async {
    final api = FakeApi()..botList = [scout, other];
    const card = ApprovalRequested(
      approvalId: 'ap-1',
      taskId: 'task-1',
      tool: 'browser',
      action: 'Submit',
      target: 'shop.example.com',
    );
    const decided = ApprovalDecided(
      approvalId: 'ap-1',
      verdict: Verdict.allowOnce,
      source: DecisionSource.person,
    );
    const form = SecureFormRequested(
      formId: 'f1',
      taskId: 'task-1',
      kind: VaultKind.secureValue,
      name: 'Token',
      reason: 'Needed.',
    );
    const closed = SecureFormClosed(
      formId: 'f1',
      taskId: 'task-1',
      outcome: FormOutcome.declined,
    );
    final first = ShellHarness(tester, api, FakeNotifier());
    await first.open();
    await first.select('Scout');
    await first.emit(card);
    await first.emit(form);
    await tester.tap(find.text('Allow once'));
    await tester.pump();
    await tester.tap(find.text('Decline'));
    await tester.pump();
    await first.emit(decided);
    await first.emit(closed);
    expect(find.text('Allowed once'), findsOneWidget);
    await first.close();

    final second = ShellHarness(tester, api, FakeNotifier());
    await second.open();
    await second.select('Scout');
    for (final (seq, event) in [
      (1, card),
      (2, form),
      (3, decided),
      (4, closed),
    ]) {
      api.emit('bot-1', event, seq: seq);
    }
    await tester.pump();
    expect(find.text('Allowed once'), findsOneWidget);
    expect(find.text('Allowed on another device'), findsNothing);
    expect(find.text('Declined'), findsOneWidget);
    await second.close();
  });

  testWidgets('history older than a notice notifies nothing, yet badges', (
    tester,
  ) async {
    final api = FakeApi()..botList = [scout, other];
    final notifier = FakeNotifier();
    final h = ShellHarness(tester, api, notifier);
    await h.open();
    api.emit(
      'bot-1',
      const TaskStateChanged(
        taskId: 'task-1',
        to: TaskState.failed,
        problem: TaskProblem.internal,
      ),
      time: clock.now().subtract(const Duration(hours: 1)),
    );
    await tester.pump();
    expect(h.badge('Scout'), 'Failed');
    expect(notifier.shown, isEmpty);
    await h.close();
  });

  testWidgets("opening a chat removes its task's failure notice", (
    tester,
  ) async {
    final api = FakeApi()..botList = [scout, other];
    final notifier = FakeNotifier();
    final h = ShellHarness(tester, api, notifier);
    await h.open();
    await h.emit(
      const TaskStateChanged(
        taskId: 'task-1',
        to: TaskState.failed,
        problem: TaskProblem.internal,
      ),
    );
    expect(notifier.texts, ['Scout could not finish']);
    await h.select('Scout');
    expect(notifier.shown, isEmpty);
    expect(notifier.dismissed, ['task:task-1']);
    await h.close();
  });

  testWidgets('marks are kept per server', (tester) async {
    final shown = memoryMarks();
    await shown.setShown('bot-1', 7);
    expect(await shown.shown('bot-1'), 7);
    expect(await shown.shown('bot-2'), 0);
  });
}
