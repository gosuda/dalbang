import 'package:dalbang/api/api.dart';
import 'package:dalbang/ui/sidebar.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:material_ui/material_ui.dart';

import '../fakes.dart';
import '../harness.dart';

const opus = ModelRef('anthropic', 'claude-opus-5-5');

void main() {
  late FakeApi api;
  late ShellHarness h;

  setUp(() {
    useMemoryPrefs();
    api = FakeApi()..modelList = [scout.model, opus];
  });

  testWidgets('lists the bots, marks the archived ones, and opens one', (
    tester,
  ) async {
    api.botList = [
      scout,
      const Bot(
        id: 'bot-3',
        name: 'Old',
        model: opus,
        status: BotStatus.archived,
      ),
    ];
    h = ShellHarness(tester, api, FakeNotifier());
    await h.open();

    expect(find.text('xai/grok-5'), findsOneWidget);
    expect(find.text('anthropic/claude-opus-5-5 · Archived'), findsOneWidget);
    expect(find.text('Choose a bot to chat with.'), findsOneWidget);
    await h.select('Scout');
    expect(find.widgetWithText(AppBar, 'Scout'), findsOneWidget);
    expect(find.widgetWithText(TextField, 'Message'), findsOneWidget);
    await h.close();
  });

  testWidgets('says so when there are no bots', (tester) async {
    h = ShellHarness(tester, api, FakeNotifier());
    await h.open();
    expect(find.text('No bots yet. Create one to start.'), findsOneWidget);
    await h.close();
  });

  testWidgets('creates a bot with a model the server offers, and opens it', (
    tester,
  ) async {
    h = ShellHarness(tester, api, FakeNotifier());
    await h.open();
    await tester.tap(find.text('New bot'));
    await tester.pumpAndSettle();
    await tester.enterText(find.widgetWithText(TextField, 'Name'), 'Scout');
    await tester.enterText(
      find.widgetWithText(TextField, 'Instructions'),
      'Answer in Korean.',
    );
    await tester.tap(find.text('xai/grok-5').last);
    await tester.pumpAndSettle();
    await tester.tap(find.text('anthropic/claude-opus-5-5').last);
    await tester.pumpAndSettle();
    await tester.tap(find.text('Create'));
    await tester.pumpAndSettle();

    expect(api.created.map((s) => (s.name, s.model, s.instructions)), [
      ('Scout', opus, 'Answer in Korean.'),
    ]);
    expect(find.byType(AlertDialog), findsNothing);
    expect(find.widgetWithText(AppBar, 'Scout'), findsOneWidget);
    expect(api.watched, contains('bot-new'));
    await h.close();
  });

  testWidgets(
    "keeps the dialog open with the server's reason when it refuses",
    (tester) async {
      api.createFailure = const ApiException(
        ErrorCode.invalid,
        'must not be blank',
        field: 'name',
      );
      h = ShellHarness(tester, api, FakeNotifier());
      await h.open();
      await tester.tap(find.text('New bot'));
      await tester.pumpAndSettle();
      await tester.tap(find.text('Create'));
      await tester.pumpAndSettle();

      expect(find.byType(AlertDialog), findsOneWidget);
      expect(find.text('name: must not be blank'), findsOneWidget);
      await h.close();
    },
  );

  testWidgets('a narrow window keeps the sidebar in a drawer', (tester) async {
    api.botList = [scout];
    h = ShellHarness(tester, api, FakeNotifier());
    await h.open(width: 600);
    expect(find.byType(Sidebar), findsNothing);
    await tester.tap(find.byTooltip('Open navigation menu'));
    await tester.pumpAndSettle();
    await h.select('Scout');
    await tester.pumpAndSettle();
    expect(find.byType(Sidebar), findsNothing);
    expect(find.widgetWithText(AppBar, 'Scout'), findsOneWidget);
    await h.close();
  });
}
