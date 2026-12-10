import 'package:dalbang/api/api.dart';
import 'package:dalbang/ui/settings.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:material_ui/material_ui.dart';

import '../fakes.dart';
import '../team_fakes.dart';

void main() {
  late FakeApi api;
  late FakeNotifier notifier;
  late int signedOut;

  setUp(() {
    api = FakeApi()
      ..usageAnswer = Usage(
        from: DateTime.utc(2026, 12),
        to: DateTime.utc(2027),
        input: 120450,
        cachedInput: 110000,
        output: 8120,
        budget: 5000000,
        reached: false,
      )
      ..ruleList = const [
        Rule(
          id: 'b1',
          kind: RuleKind.askFirst,
          scope: RuleScope(effect: Effect.gated),
          builtin: true,
        ),
        Rule(
          id: 'r1',
          kind: RuleKind.allow,
          scope: RuleScope(
            tool: 'browser',
            target: TargetPattern(TargetKind.domain, 'example.com'),
          ),
        ),
      ];
    notifier = FakeNotifier();
    signedOut = 0;
  });

  Future<void> open(WidgetTester tester, {bool withNotifier = true}) async {
    tester.view.physicalSize = const Size(1000, 2000);
    tester.view.devicePixelRatio = 1;
    addTearDown(tester.view.reset);
    await tester.pumpWidget(
      MaterialApp(
        home: SettingsScreen(
          api: api,
          notifier: withNotifier ? notifier : null,
          signOut: () async => signedOut++,
          browser: FakeBrowser(),
          ssoReturns: FakeSsoReturns(),
          inTeam: false,
        ),
      ),
    );
    await tester.pumpAndSettle();
  }

  testWidgets("shows this month's usage against the budget", (tester) async {
    await open(tester);
    expect(
      find.text(
        '120450 input tokens, 110000 of them cached; 8120 output tokens.',
      ),
      findsOneWidget,
    );
    expect(find.text('128570 of the 5000000 token budget.'), findsOneWidget);
    expect(find.textContaining('used up'), findsNothing);
  });

  testWidgets('a usage that cannot load says so, the rules still load, and '
      'Retry loads it', (tester) async {
    api.usageFailure = const ApiException(
      ErrorCode.unavailable,
      'storage down',
    );
    await open(tester);
    expect(find.text('Cannot load the usage: storage down'), findsOneWidget);
    expect(find.text('any tool · gated effect · any target'), findsOneWidget);

    api.usageFailure = null;
    await tester.tap(find.text('Retry'));
    await tester.pumpAndSettle();
    expect(find.textContaining('Cannot load the usage'), findsNothing);
    expect(find.text('128570 of the 5000000 token budget.'), findsOneWidget);
  });

  testWidgets('a built-in rule is locked; an own rule edits and deletes', (
    tester,
  ) async {
    await open(tester);
    expect(find.text('Built in'), findsOneWidget);
    expect(find.text('Allow: 1 of 20 of your own'), findsOneWidget);
    expect(find.text('Ask first: 0 of 20 of your own'), findsOneWidget);
    await tester.tap(find.text('any tool · gated effect · any target'));
    await tester.pumpAndSettle();
    expect(find.byType(AlertDialog), findsNothing);
    expect(find.byTooltip('Delete the rule'), findsOneWidget);

    await tester.tap(find.text('browser · any effect · domain example.com'));
    await tester.pumpAndSettle();
    await tester.enterText(
      find.widgetWithText(TextField, 'example.com'),
      'shop.example.com',
    );
    await tester.tap(find.text('Save'));
    await tester.pumpAndSettle();
    expect(api.ruleCalls, [
      'update r1 allow {tool: browser, target: {kind: domain, value: shop.example.com}}',
    ]);
    expect(
      find.text('browser · any effect · domain shop.example.com'),
      findsOneWidget,
    );

    await tester.tap(find.byTooltip('Delete the rule'));
    await tester.pumpAndSettle();
    expect(api.ruleCalls.last, 'delete r1');
    expect(find.byTooltip('Delete the rule'), findsNothing);
  });

  testWidgets('creates an Ask-first rule', (tester) async {
    await open(tester);
    await tester.tap(find.text('New rule'));
    await tester.pumpAndSettle();
    await tester.enterText(find.widgetWithText(TextField, 'Tool'), 'shell');
    await tester.pump();
    await tester.tap(find.text('Save'));
    await tester.pumpAndSettle();
    expect(api.ruleCalls, ['create ask_first {tool: shell}']);
    expect(find.text('Ask first: 1 of 20 of your own'), findsOneWidget);
  });

  testWidgets('a refused rule says why', (tester) async {
    api.ruleFailure = const ApiException(ErrorCode.unavailable, 'storage down');
    await open(tester);
    expect(find.text('Cannot load the rules: storage down'), findsOneWidget);
  });

  testWidgets('turns notifications on, and signs out', (tester) async {
    await open(tester);
    await tester.tap(find.text('Notifications'));
    await tester.pumpAndSettle();
    expect(
      tester.widget<SwitchListTile>(find.byType(SwitchListTile)).value,
      isTrue,
    );
    await tester.tap(find.text('Sign out'));
    await tester.pumpAndSettle();
    expect(signedOut, 1);
  });

  testWidgets('a device that cannot notify offers no switch', (tester) async {
    await open(tester, withNotifier: false);
    expect(find.text('Notifications'), findsNothing);
  });
}
