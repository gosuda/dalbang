import 'package:dalbang/api/api.dart';
import 'package:dalbang/ui/sign_in.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:material_ui/material_ui.dart';

import '../fakes.dart';

void main() {
  late FakeGateway gateway;
  late List<(Api, Uri)> signedIn;

  setUp(() {
    gateway = FakeGateway(FakeApi());
    signedIn = [];
  });

  Future<void> open(WidgetTester tester, {String server = ''}) async {
    tester.view.physicalSize = const Size(800, 1400);
    tester.view.devicePixelRatio = 1;
    addTearDown(tester.view.reset);
    await tester.pumpWidget(
      MaterialApp(
        home: SignInScreen(
          gateway: gateway,
          initialServer: server,
          onSignedIn: (api, uri) => signedIn.add((api, uri)),
        ),
      ),
    );
    await tester.pumpAndSettle();
  }

  Future<void> fill(WidgetTester tester, String label, String text) =>
      tester.enterText(find.widgetWithText(TextField, label), text);

  testWidgets('refuses an address that is not http or https', (tester) async {
    await open(tester);
    await fill(tester, 'Server address', 'ftp://dalbang.test');
    await tester.tap(find.text('Continue'));
    await tester.pumpAndSettle();
    expect(
      find.text('Enter an address that starts with http:// or https://'),
      findsOneWidget,
    );
    expect(gateway.calls, isEmpty);
  });

  testWidgets('a set-up server offers sign-in and invites, and signs in', (
    tester,
  ) async {
    await open(tester, server: 'https://dalbang.test');
    expect(gateway.calls, ['setupClaimed https://dalbang.test/']);
    expect(find.text('Set up'), findsNothing);

    await fill(tester, 'Email', 'ada@example.com');
    await fill(tester, 'Password', 'correct horse battery');
    await tester.tap(find.widgetWithText(FilledButton, 'Sign in'));
    await tester.pumpAndSettle();
    expect(
      gateway.calls.last,
      'signIn https://dalbang.test/ ada@example.com correct horse battery',
    );
    expect(signedIn.single.$2, Uri.parse('https://dalbang.test/'));
  });

  testWidgets('accepts an invite', (tester) async {
    await open(tester, server: 'https://dalbang.test');
    await tester.tap(find.text('Invite'));
    await tester.pumpAndSettle();
    await fill(tester, 'Invite code', 'code-1');
    await fill(tester, 'Name', 'Bo');
    await fill(tester, 'Email', 'bo@example.com');
    await fill(tester, 'Password', 'a long enough secret');
    await tester.tap(find.text('Join'));
    await tester.pumpAndSettle();
    expect(
      gateway.calls.last,
      'acceptInvite https://dalbang.test/ code-1 bo@example.com Bo a long enough secret',
    );
  });

  testWidgets('a new server shows only the first-run setup', (tester) async {
    gateway.claimed = false;
    await open(tester, server: 'https://dalbang.test');
    expect(find.text('Sign in'), findsNothing);
    expect(find.text('Invite'), findsNothing);
    await fill(tester, 'Setup token', 'token-1');
    await fill(tester, 'Name', 'Ada');
    await fill(tester, 'Email', 'ada@example.com');
    await fill(tester, 'Password', 'a long enough secret');
    await tester.tap(find.widgetWithText(FilledButton, 'Set up this server'));
    await tester.pumpAndSettle();
    expect(
      gateway.calls.last,
      'setUp https://dalbang.test/ token-1 ada@example.com Ada a long enough secret',
    );
  });

  testWidgets(
    'a server that does not say offers setting up beside signing in',
    (tester) async {
      gateway.claimed = null;
      await open(tester, server: 'https://dalbang.test');
      expect(find.text('Sign in'), findsWidgets);
      expect(find.text('Set up'), findsOneWidget);
    },
  );

  testWidgets("shows the server's refusal and stays", (tester) async {
    gateway.failure = const ApiException(
      ErrorCode.unauthenticated,
      'wrong password',
    );
    await open(tester, server: 'https://dalbang.test');
    await tester.tap(find.widgetWithText(FilledButton, 'Sign in'));
    await tester.pumpAndSettle();
    expect(find.text('wrong password'), findsOneWidget);
    expect(signedIn, isEmpty);
  });

  testWidgets('Change server goes back to the address', (tester) async {
    await open(tester, server: 'https://dalbang.test');
    await tester.tap(find.text('Change server'));
    await tester.pumpAndSettle();
    expect(find.widgetWithText(TextField, 'Server address'), findsOneWidget);
  });
}
