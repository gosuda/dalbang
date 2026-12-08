import 'package:dalbang/api/api.dart';
import 'package:dalbang/ui/bot_list.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:material_ui/material_ui.dart';

import '../fakes.dart';

const grok = ModelRef('xai', 'grok-5');
const opus = ModelRef('anthropic', 'claude-opus-5-5');

void main() {
  late FakeApi api;
  late List<Bot> opened;

  setUp(() {
    api = FakeApi()..modelList = [grok, opus];
    opened = [];
  });

  Future<void> pump(WidgetTester tester) async {
    await tester.pumpWidget(
      MaterialApp(
        home: BotListScreen(
          bots: api,
          openBot: opened.add,
          signOut: () async {},
        ),
      ),
    );
    await tester.pumpAndSettle();
  }

  testWidgets('lists the bots, marks the archived ones, and opens one', (
    tester,
  ) async {
    api.botList = [
      const Bot(
        id: 'bot-1',
        name: 'Scout',
        model: grok,
        status: BotStatus.active,
      ),
      const Bot(
        id: 'bot-2',
        name: 'Old',
        model: opus,
        status: BotStatus.archived,
      ),
    ];
    await pump(tester);

    expect(find.text('Scout'), findsOneWidget);
    expect(find.text('xai/grok-5'), findsOneWidget);
    expect(find.widgetWithText(ListTile, 'Old'), findsOneWidget);
    expect(
      find.descendant(
        of: find.widgetWithText(ListTile, 'Old'),
        matching: find.text('Archived'),
      ),
      findsOneWidget,
    );
    expect(
      find.descendant(
        of: find.widgetWithText(ListTile, 'Scout'),
        matching: find.text('Archived'),
      ),
      findsNothing,
    );

    await tester.tap(find.text('Scout'));
    expect(opened.map((b) => b.id), ['bot-1']);
  });

  testWidgets('says so when there are no bots', (tester) async {
    await pump(tester);
    expect(find.text('No bots yet. Create one to start.'), findsOneWidget);
  });

  testWidgets('creates a bot with a model the server offers', (tester) async {
    await pump(tester);
    await tester.tap(find.text('New bot'));
    await tester.pumpAndSettle();
    await tester.enterText(find.widgetWithText(TextField, 'Name'), 'Scout');
    await tester.enterText(
      find.widgetWithText(TextField, 'Instructions'),
      'Answer in Korean.',
    );
    await tester.tap(find.text('xai/grok-5'));
    await tester.pumpAndSettle();
    await tester.tap(find.text('anthropic/claude-opus-5-5').last);
    await tester.pumpAndSettle();
    await tester.tap(find.text('Create'));
    await tester.pumpAndSettle();

    expect(api.created.map((s) => (s.name, s.model, s.instructions)), [
      ('Scout', opus, 'Answer in Korean.'),
    ]);
    expect(find.byType(AlertDialog), findsNothing);
    expect(find.widgetWithText(ListTile, 'Scout'), findsOneWidget);
  });

  testWidgets(
    "keeps the dialog open with the server's reason when it refuses",
    (tester) async {
      api.createFailure = const ApiException(
        ErrorCode.invalid,
        'must not be blank',
        field: 'name',
      );
      await pump(tester);
      await tester.tap(find.text('New bot'));
      await tester.pumpAndSettle();
      await tester.tap(find.text('Create'));
      await tester.pumpAndSettle();

      expect(find.byType(AlertDialog), findsOneWidget);
      expect(find.text('name: must not be blank'), findsOneWidget);
    },
  );
}
