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

  testWidgets('marks are kept per server', (tester) async {
    final shown = memoryMarks();
    await shown.setShown('bot-1', 7);
    expect(await shown.shown('bot-1'), 7);
    expect(await shown.shown('bot-2'), 0);
  });
}
