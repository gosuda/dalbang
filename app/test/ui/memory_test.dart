import 'package:dalbang/api/api.dart';
import 'package:dalbang/ui/memory.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:material_ui/material_ui.dart';

import '../fakes.dart';
import '../harness.dart';

MemoryEntry entry(
  String id,
  MemoryState state, {
  MemoryKind kind = MemoryKind.fact,
  String text = 'The office closes at 6.',
  bool untrusted = false,
}) => MemoryEntry(
  id: id,
  botId: scout.id,
  kind: kind,
  text: text,
  source: const ToolCallSource('task-1', 'call-1'),
  proposedBy: 'acc-1',
  state: state,
  untrusted: untrusted,
);

void main() {
  late FakeApi api;

  setUp(() => api = FakeApi());

  Future<void> open(WidgetTester tester) async {
    await tester.pumpWidget(
      MaterialApp(
        home: MemoryScreen(memory: api, bot: scout),
      ),
    );
    await tester.pumpAndSettle();
  }

  Finder inCard(String text, Finder f) => find.descendant(
    of: find.ancestor(of: find.text(text), matching: find.byType(Card)),
    matching: f,
  );

  testWidgets('lists every entry with its kind, state and source, and marks '
      'what a tainted turn wrote', (tester) async {
    api.memoryEntries = {
      scout.id: [
        entry('e1', MemoryState.active, kind: MemoryKind.preference),
        entry(
          'e2',
          MemoryState.rejected,
          kind: MemoryKind.workLog,
          text: 'Read the page.',
          untrusted: true,
        ),
      ],
    };
    await open(tester);

    expect(find.text('Preference · Active'), findsOneWidget);
    expect(find.text('Work log · Rejected'), findsOneWidget);
    expect(find.text('From a tool result'), findsNWidgets(2));
    expect(
      inCard('Read the page.', find.textContaining('read outside content')),
      findsOneWidget,
    );
    expect(
      inCard(
        'The office closes at 6.',
        find.textContaining('read outside content'),
      ),
      findsNothing,
    );
    expect(find.text('Approve'), findsNothing);
  });

  testWidgets('approves and rejects only a pending entry', (tester) async {
    api.memoryEntries = {
      scout.id: [
        entry('e1', MemoryState.pending, text: 'First'),
        entry('e2', MemoryState.pending, text: 'Second'),
        entry('e3', MemoryState.active, text: 'Third'),
      ],
    };
    await open(tester);
    expect(inCard('Third', find.text('Approve')), findsNothing);

    await tester.tap(inCard('First', find.text('Approve')));
    await tester.pumpAndSettle();
    await tester.tap(inCard('Second', find.text('Reject')));
    await tester.pumpAndSettle();

    expect(api.memoryCalls, ['decide e1 approve', 'decide e2 reject']);
    expect(find.text('Fact · Active'), findsNWidgets(2));
    expect(find.text('Fact · Rejected'), findsOneWidget);
  });

  testWidgets('a decision another device made first says so and shows the '
      'entry as it stands', (tester) async {
    api.memoryEntries = {
      scout.id: [entry('e1', MemoryState.pending)],
    };
    await open(tester);
    api.memoryEntries = {
      scout.id: [entry('e1', MemoryState.rejected)],
    };
    await tester.tap(find.text('Approve'));
    await tester.pumpAndSettle();

    expect(find.textContaining('decided already'), findsOneWidget);
    expect(find.text('Fact · Rejected'), findsOneWidget);
    expect(find.text('Approve'), findsNothing);
  });

  testWidgets('edits the kind and text, and deletes after asking', (
    tester,
  ) async {
    api.memoryEntries = {
      scout.id: [entry('e1', MemoryState.active, untrusted: true)],
    };
    await open(tester);
    await tester.tap(find.text('Edit'));
    await tester.pumpAndSettle();
    await tester.tap(find.text('Fact').last);
    await tester.pumpAndSettle();
    await tester.tap(find.text('Rule').last);
    await tester.pumpAndSettle();
    await tester.enterText(
      find.widgetWithText(TextField, 'Text'),
      'Close at 7.',
    );
    await tester.tap(find.text('Save'));
    await tester.pumpAndSettle();

    expect(api.memoryCalls, ['update e1 rule Close at 7.']);
    expect(find.text('Rule · Active'), findsOneWidget);
    expect(find.textContaining('read outside content'), findsNothing);

    await tester.tap(find.text('Delete'));
    await tester.pumpAndSettle();
    await tester.tap(find.widgetWithText(FilledButton, 'Delete'));
    await tester.pumpAndSettle();
    expect(api.memoryCalls.last, 'delete e1');
    expect(find.text('The memory is empty.'), findsOneWidget);
  });
}
