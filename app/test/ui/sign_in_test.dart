import 'package:dalbang/api/api.dart';
import 'package:dalbang/ui/sign_in.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:material_ui/material_ui.dart';

import '../fakes.dart';

void main() {
  late FakeGateway gateway;
  late List<Api> signedIn;

  setUp(() {
    gateway = FakeGateway(FakeApi());
    signedIn = [];
  });

  Future<void> pump(WidgetTester tester) => tester.pumpWidget(
    MaterialApp(
      home: SignInScreen(gateway: gateway, onSignedIn: signedIn.add),
    ),
  );

  Future<void> fill(WidgetTester tester, String label, String text) =>
      tester.enterText(find.widgetWithText(TextField, label), text);

  testWidgets('signs in with the typed address and credentials', (
    tester,
  ) async {
    await pump(tester);
    await fill(tester, 'Server address', 'https://dalbang.example');
    await fill(tester, 'Email', 'ada@example.com');
    await fill(tester, 'Password', 'correct horse battery');
    await tester.tap(find.widgetWithText(FilledButton, 'Sign in'));
    await tester.pumpAndSettle();

    expect(gateway.calls, [
      'signIn https://dalbang.example/ ada@example.com correct horse battery',
    ]);
    expect(signedIn, [gateway.api]);
  });

  testWidgets('claims a new server with its setup token', (tester) async {
    await pump(tester);
    await tester.tap(find.text('Set up'));
    await tester.pumpAndSettle();
    await fill(tester, 'Server address', 'http://10.0.0.2:8080');
    await fill(tester, 'Setup token', 'tok');
    await fill(tester, 'Name', 'Ada');
    await fill(tester, 'Email', 'ada@example.com');
    await fill(tester, 'Password', 'pw');
    await tester.tap(find.widgetWithText(FilledButton, 'Set up this server'));
    await tester.pumpAndSettle();

    expect(gateway.calls, [
      'setUp http://10.0.0.2:8080/ tok ada@example.com Ada pw',
    ]);
    expect(signedIn, [gateway.api]);
  });

  testWidgets('accepts an invite with its code', (tester) async {
    await pump(tester);
    await tester.tap(find.text('Invite'));
    await tester.pumpAndSettle();
    await fill(tester, 'Server address', 'https://dalbang.example/team/');
    await fill(tester, 'Invite code', 'code-1');
    await fill(tester, 'Name', 'Bo');
    await fill(tester, 'Email', 'bo@example.com');
    await fill(tester, 'Password', 'pw');
    await tester.tap(find.widgetWithText(FilledButton, 'Join'));
    await tester.pumpAndSettle();

    expect(gateway.calls, [
      'acceptInvite https://dalbang.example/team/ code-1 bo@example.com Bo pw',
    ]);
  });

  testWidgets('refuses an address that is not http or https', (tester) async {
    await pump(tester);
    for (final address in [
      'dalbang.example',
      'ftp://dalbang.example',
      'https://dalbang.example/?x=1',
    ]) {
      await fill(tester, 'Server address', address);
      await tester.tap(find.widgetWithText(FilledButton, 'Sign in'));
      await tester.pumpAndSettle();
      expect(
        find.text('Enter an address that starts with http:// or https://'),
        findsOneWidget,
        reason: address,
      );
    }
    expect(gateway.calls, isEmpty);
  });

  testWidgets("shows the server's refusal and stays", (tester) async {
    gateway.failure = const ApiException(
      ErrorCode.unauthenticated,
      'wrong email or password',
    );
    await pump(tester);
    await fill(tester, 'Server address', 'https://dalbang.example');
    await tester.tap(find.widgetWithText(FilledButton, 'Sign in'));
    await tester.pumpAndSettle();

    expect(find.text('wrong email or password'), findsOneWidget);
    expect(signedIn, isEmpty);
  });
}
