// Every control has a label and a finger-sized target, text keeps its
// contrast, and the keyboard reaches what a pointer can. The screen-reader
// passes run on devices; these checks hold the floor they start from.
import 'package:clock/clock.dart';
import 'package:dalbang/api/api.dart';
import 'package:dalbang/ui/files.dart';
import 'package:dalbang/ui/settings.dart';
import 'package:dalbang/ui/sign_in.dart';
import 'package:dalbang/ui/vault.dart';
import 'package:flutter/services.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:material_ui/material_ui.dart';

import 'fakes.dart';
import 'harness.dart';

Future<void> meetsGuidelines(WidgetTester tester) async {
  // Buttons fade from their disabled look as their data loads; the check
  // reads the screen once the fade is over.
  await tester.pump(const Duration(seconds: 1));
  await expectLater(tester, meetsGuideline(labeledTapTargetGuideline));
  await expectLater(tester, meetsGuideline(androidTapTargetGuideline));
  await expectLater(tester, meetsGuideline(textContrastGuideline));
}

void main() {
  late FakeApi api;

  setUp(() {
    useMemoryPrefs();
    api = FakeApi()
      ..botList = [scout, other]
      ..status = const ServerStatus(voice: false, diskNearlyFull: true)
      ..usageAnswer = Usage(
        from: DateTime.utc(2026, 12),
        to: DateTime.utc(2027),
        input: 10,
        cachedInput: 0,
        output: 5,
        budget: 100,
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
          scope: RuleScope(tool: 'fetch'),
        ),
      ]
      ..items = const [
        VaultItem(id: 'i1', name: 'Token', kind: VaultKind.secureValue),
      ]
      ..dirs = {
        '/home/ubuntu': [
          FileEntry(
            path: '/home/ubuntu/a.txt',
            kind: FileKind.file,
            size: 1,
            modTime: DateTime.utc(2026, 12, 9),
          ),
        ],
      };
  });

  testWidgets('the shell with a card, a form and every banner', (tester) async {
    final semantics = tester.ensureSemantics();
    final h = ShellHarness(tester, api, FakeNotifier());
    await h.open();
    await h.select('Scout');
    await h.emit(
      ApprovalRequested(
        approvalId: 'ap-1',
        taskId: 'task-1',
        tool: 'browser',
        action: 'Submit the order form',
        target: 'shop.example.com',
        scope: const RuleScope(tool: 'browser'),
        expiresAt: clock.now().add(const Duration(minutes: 5)),
      ),
    );
    await h.emit(
      const SecureFormRequested(
        formId: 'f1',
        taskId: 'task-1',
        kind: VaultKind.login,
        name: 'Shop login',
        reason: 'The shop asks me to sign in.',
      ),
    );
    await h.emit(
      const TaskStateChanged(
        taskId: 'task-1',
        to: TaskState.blocked,
        problem: TaskProblem.computer,
      ),
    );
    await h.openPanel();
    await meetsGuidelines(tester);
    await h.close();
    semantics.dispose();
  });

  testWidgets('the full-screen live view under control', (tester) async {
    final semantics = tester.ensureSemantics();
    final h = ShellHarness(tester, api, FakeNotifier());
    await h.open();
    await h.openPanel();
    await tester.tap(find.byTooltip('Full screen'));
    await tester.pumpAndSettle();
    api.links.single.server.add(const ScreenResize(4, 3));
    await tester.pump();
    await tester.tap(find.text('Take control'));
    api.links.single.server.add(
      LeaseFrame(
        held: true,
        expiresAt: clock.now().add(const Duration(seconds: 15)),
      ),
    );
    await tester.pump();
    expect(
      tester.getSemantics(
        find
            .descendant(
              of: find.byType(Focus),
              matching: find.byType(FittedBox),
            )
            .first,
      ),
      isSemantics(
        label: 'Computer screen',
        hint: 'Your keys go to the computer. Press F8 to leave the screen.',
      ),
    );
    await meetsGuidelines(tester);
    await h.close();
    semantics.dispose();
  });

  for (final (name, screen) in <(String, Widget Function(FakeApi))>[
    (
      'settings',
      (api) => SettingsScreen(
        api: api,
        notifier: FakeNotifier(),
        signOut: () async {},
      ),
    ),
    ('vault', (api) => VaultScreen(vault: api)),
    ('files', (api) => FilesScreen(files: api, local: FakeLocalFiles())),
    (
      'sign-in',
      (api) => SignInScreen(gateway: FakeGateway(api), onSignedIn: (_, _) {}),
    ),
  ]) {
    testWidgets('the $name screen', (tester) async {
      final semantics = tester.ensureSemantics();
      await tester.pumpWidget(MaterialApp(home: screen(api)));
      await tester.pumpAndSettle();
      await meetsGuidelines(tester);
      semantics.dispose();
    });
  }

  testWidgets('the keyboard alone signs in', (tester) async {
    final gateway = FakeGateway(api);
    final signedIn = <Uri>[];
    await tester.pumpWidget(
      MaterialApp(
        home: SignInScreen(
          gateway: gateway,
          onSignedIn: (_, server) => signedIn.add(server),
        ),
      ),
    );
    await tester.sendKeyEvent(LogicalKeyboardKey.tab);
    await tester.pump();
    tester.testTextInput.enterText('https://dalbang.test');
    await tester.testTextInput.receiveAction(TextInputAction.done);
    await tester.pumpAndSettle();
    await tester.sendKeyEvent(LogicalKeyboardKey.tab);
    await tester.sendKeyEvent(LogicalKeyboardKey.tab);
    await tester.sendKeyEvent(LogicalKeyboardKey.tab);
    await tester.sendKeyEvent(LogicalKeyboardKey.tab);
    await tester.pump();
    tester.testTextInput.enterText('ada@example.com');
    await tester.sendKeyEvent(LogicalKeyboardKey.tab);
    await tester.pump();
    tester.testTextInput.enterText('a long enough secret');
    await tester.testTextInput.receiveAction(TextInputAction.done);
    await tester.pumpAndSettle();
    expect(
      gateway.calls.last,
      'signIn https://dalbang.test/ ada@example.com a long enough secret',
    );
    expect(signedIn, [Uri.parse('https://dalbang.test/')]);
  });

  testWidgets('the keyboard alone opens a bot and allows a card', (
    tester,
  ) async {
    final h = ShellHarness(tester, api, FakeNotifier());
    await h.open();
    final scoutTile = find.widgetWithText(ListTile, 'Scout');
    for (
      var i = 0;
      i < 30 &&
          !Focus.of(
            tester.element(
              find.descendant(of: scoutTile, matching: find.text('Scout')),
            ),
          ).hasFocus;
      i++
    ) {
      await tester.sendKeyEvent(LogicalKeyboardKey.tab);
      await tester.pump();
    }
    await tester.sendKeyEvent(LogicalKeyboardKey.enter);
    await tester.pump();
    expect(find.widgetWithText(AppBar, 'Scout'), findsOneWidget);

    await h.emit(
      const ApprovalRequested(
        approvalId: 'ap-1',
        taskId: 'task-1',
        tool: 'browser',
        action: 'Submit',
        target: 'shop.example.com',
      ),
    );
    final allow = find.widgetWithText(FilledButton, 'Allow once');
    for (
      var i = 0;
      i < 40 &&
          !Focus.of(
            tester.element(
              find.descendant(of: allow, matching: find.text('Allow once')),
            ),
          ).hasFocus;
      i++
    ) {
      await tester.sendKeyEvent(LogicalKeyboardKey.tab);
      await tester.pump();
    }
    await tester.sendKeyEvent(LogicalKeyboardKey.enter);
    await tester.pump();
    expect(api.decisions, ['ap-1 allow_once']);
    await h.close();
  });
}
