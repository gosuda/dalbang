import 'package:dalbang/api/api.dart';
import 'package:dalbang/ui/skills.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:material_ui/material_ui.dart';

import '../fakes.dart';

const report = Skill(
  id: 'skill-1',
  name: 'weekly-report',
  description: 'Use when asked for the weekly report.',
  instructions: '# Weekly report',
  files: [
    SkillFile('templates/report.md', bytes: 9, content: '# Report\n'),
    SkillFile('templates/footer.md', bytes: 4, content: 'Bye\n'),
  ],
);

void main() {
  late FakeApi api;

  setUp(() => api = FakeApi());

  Future<void> open(WidgetTester tester) async {
    tester.view.physicalSize = const Size(1000, 2400);
    tester.view.devicePixelRatio = 1;
    addTearDown(tester.view.reset);
    await tester.pumpWidget(MaterialApp(home: SkillsScreen(skills: api)));
    await tester.pumpAndSettle();
  }

  testWidgets('an edit reads the skill with its files and sends every file '
      'back, since an update replaces them all', (tester) async {
    api.skillList = [report];
    await open(tester);
    expect(find.text('weekly-report'), findsOneWidget);
    await tester.tap(find.text('weekly-report'));
    await tester.pumpAndSettle();
    await tester.enterText(
      find.widgetWithText(TextField, 'Instructions'),
      '# Weekly report, in Korean',
    );
    await tester.tap(find.widgetWithText(TextButton, 'Save'));
    await tester.pumpAndSettle();

    expect(api.skillCalls, ['update skill-1']);
    final sent = api.skillInputs.single.toJson();
    expect(sent['instructions'], '# Weekly report, in Korean');
    expect(sent['files'], [
      {'path': 'templates/report.md', 'content': '# Report\n'},
      {'path': 'templates/footer.md', 'content': 'Bye\n'},
    ]);
  });

  testWidgets('makes a skill with a file, and removes a file', (tester) async {
    await open(tester);
    await tester.tap(find.text('New skill'));
    await tester.pumpAndSettle();
    await tester.enterText(find.widgetWithText(TextField, 'Name'), 'triage');
    await tester.enterText(
      find.widgetWithText(TextField, 'Description'),
      'Use for new issues.',
    );
    await tester.enterText(
      find.widgetWithText(TextField, 'Instructions'),
      'Label each issue.',
    );
    for (var i = 0; i < 2; i++) {
      await tester.tap(find.text('Add file'));
      await tester.pump();
    }
    await tester.enterText(
      find.widgetWithText(TextField, 'Path').first,
      'a.md',
    );
    await tester.enterText(
      find.widgetWithText(TextField, 'Content').first,
      'A',
    );
    await tester.tap(find.byTooltip('Remove file 2'));
    await tester.pump();
    await tester.tap(find.widgetWithText(TextButton, 'Save'));
    await tester.pumpAndSettle();

    expect(api.skillInputs.single.toJson(), {
      'name': 'triage',
      'description': 'Use for new issues.',
      'instructions': 'Label each issue.',
      'files': [
        {'path': 'a.md', 'content': 'A'},
      ],
    });
    expect(find.text('triage'), findsOneWidget);
  });

  testWidgets('a skill read without its files cannot be saved over them', (
    tester,
  ) async {
    api.skillList = const [
      Skill(
        id: 'skill-1',
        name: 'weekly-report',
        description: 'd',
        instructions: 'i',
        files: [SkillFile('a.md', bytes: 1)],
      ),
    ];
    await open(tester);
    await tester.tap(find.text('weekly-report'));
    await tester.pumpAndSettle();
    expect(find.textContaining('lacks content'), findsOneWidget);
    await tester.tap(find.widgetWithText(TextButton, 'Save'));
    await tester.pumpAndSettle();
    expect(api.skillCalls, isEmpty);
  });

  testWidgets('deletes a skill after asking', (tester) async {
    api.skillList = [report];
    await open(tester);
    await tester.tap(find.byTooltip('Delete weekly-report'));
    await tester.pumpAndSettle();
    await tester.tap(find.widgetWithText(FilledButton, 'Delete'));
    await tester.pumpAndSettle();
    expect(api.skillCalls, ['delete skill-1']);
    expect(find.text('No skills yet.'), findsOneWidget);
  });
}
