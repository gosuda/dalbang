import 'package:dalbang/main.dart';
import 'package:dalbang/state/last_server.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:material_ui/material_ui.dart';

import '../fakes.dart';
import '../harness.dart';
import '../team_fakes.dart' show FakeSsoReturns;

void main() {
  late FakeApi api;

  setUp(() {
    useMemoryPrefs();
    api = FakeApi()..botList = [scout];
  });

  Future<void> launch(WidgetTester tester, LastServer last) async {
    await tester.pumpWidget(
      DalbangApp(
        gateway: FakeGateway(api),
        notifier: FakeNotifier(),
        marks: (_) => memoryMarks(),
        local: FakeLocalFiles(),
        browser: FakeBrowser(),
        voice: FakeVoice().devices,
        returns: null,
        ssoReturns: FakeSsoReturns(),
        lastServer: last,
      ),
    );
    await tester.pumpAndSettle();
  }

  testWidgets('a native build asks for the address on its first run only', (
    tester,
  ) async {
    await launch(tester, await LastServer.load());
    await tester.enterText(
      find.widgetWithText(TextField, 'Server address'),
      'https://dalbang.test',
    );
    await tester.tap(find.text('Continue'));
    await tester.pumpAndSettle();
    await tester.enterText(find.widgetWithText(TextField, 'Email'), 'a@b.c');
    await tester.enterText(
      find.widgetWithText(TextField, 'Password'),
      'correct horse battery',
    );
    await tester.tap(find.widgetWithText(FilledButton, 'Sign in'));
    await tester.pumpAndSettle();

    // The next launch, as after the system ended the app.
    await tester.pumpWidget(const SizedBox());
    await launch(tester, await LastServer.load());
    expect(find.widgetWithText(TextField, 'Server address'), findsNothing);
    expect(find.text('https://dalbang.test/'), findsOneWidget);
    expect(find.widgetWithText(FilledButton, 'Sign in'), findsOneWidget);
  });
}
