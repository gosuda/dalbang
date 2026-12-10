import 'package:dalbang/main.dart';
import 'package:dalbang/ui/mcp_sign_in.dart';
import 'package:dalbang/ui/shell.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:material_ui/material_ui.dart';

import '../fakes.dart';
import 'mcp_test.dart' show github;

void main() {
  late FakeApi api;
  late FakeGateway gateway;

  setUp(() {
    useMemoryPrefs();
    api = FakeApi()..mcpList = [github];
    gateway = FakeGateway(api);
  });

  /// open starts the app at page, as the browser that a sign-in's redirect
  /// sent there does, and signs in as ada.
  Future<void> open(WidgetTester tester, String page) async {
    tester.view.physicalSize = const Size(1000, 2000);
    tester.view.devicePixelRatio = 1;
    addTearDown(tester.view.reset);
    await tester.pumpWidget(
      DalbangApp(
        gateway: gateway,
        notifier: FakeNotifier(),
        marks: (_) => memoryMarks(),
        local: FakeLocalFiles(),
        browser: FakeBrowser(),
        signInReturn: mcpSignInReturnOf(Uri.parse(page)),
      ),
    );
    await tester.enterText(
      find.widgetWithText(TextField, 'Server address'),
      'https://dalbang.test',
    );
    await tester.tap(find.text('Continue'));
    await tester.pumpAndSettle();
    await tester.enterText(find.widgetWithText(TextField, 'Email'), 'ada@x.y');
    await tester.enterText(
      find.widgetWithText(TextField, 'Password'),
      'correct horse battery',
    );
    await tester.tap(find.widgetWithText(FilledButton, 'Sign in'));
    await tester.pumpAndSettle();
  }

  testWidgets('a sign-in that returned here is finished by the session '
      'signed in, then the app opens', (tester) async {
    await open(tester, 'https://dalbang.test/mcp-sign-in?state=s1&code=c1');

    expect(api.mcpCalls, ['finish s1 c1']);
    expect(
      find.text(
        'The MCP server github is signed in, and your bots can use its tools.',
      ),
      findsOneWidget,
    );

    await tester.tap(find.text('Continue'));
    await tester.pumpAndSettle();
    expect(find.byType(Shell), findsOneWidget);
  });

  testWidgets('a sign-in of another account is refused and named so', (
    tester,
  ) async {
    api.mcpFailure = notServed;
    await open(tester, 'https://dalbang.test/mcp-sign-in?state=s1&code=c1');

    expect(api.mcpCalls, ['finish s1 c1']);
    expect(find.textContaining('not one this account started'), findsOneWidget);
  });

  testWidgets('a sign-in the authorization server refused is never posted', (
    tester,
  ) async {
    await open(
      tester,
      'https://dalbang.test/mcp-sign-in?state=s1&code=c1&error=access_denied',
    );

    expect(api.mcpCalls, isEmpty);
    expect(find.text('Sign-in failed'), findsOneWidget);
  });

  testWidgets('any other page opens the app after signing in', (tester) async {
    await open(tester, 'https://dalbang.test/?state=s1&code=c1');

    expect(api.mcpCalls, isEmpty);
    expect(find.byType(Shell), findsOneWidget);
  });
}
