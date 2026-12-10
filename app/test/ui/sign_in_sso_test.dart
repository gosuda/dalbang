import 'package:dalbang/api/api.dart';
import 'package:dalbang/state/sso.dart';
import 'package:dalbang/ui/sign_in.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:material_ui/material_ui.dart';
import 'package:shared_preferences/shared_preferences.dart';

import '../fakes.dart';
import '../secrets.dart';
import '../team_fakes.dart';

void main() {
  late FakeGateway gateway;
  late FakeBrowser browser;
  late FakeSsoReturns returns;
  late List<(Api, Uri)> signedIn;
  late List<String> logs;

  setUp(() {
    useMemoryPrefs();
    gateway = FakeGateway(FakeApi());
    browser = FakeBrowser();
    returns = FakeSsoReturns();
    signedIn = [];
    logs = [];
  });

  Future<void> start(WidgetTester tester) async {
    tester.view.physicalSize = const Size(800, 1400);
    tester.view.devicePixelRatio = 1;
    addTearDown(tester.view.reset);
    await tester.pumpWidget(
      MaterialApp(
        home: SignInScreen(
          gateway: gateway,
          browser: browser,
          ssoReturns: returns,
          initialServer: 'https://dalbang.test',
          onSignedIn: (api, uri) => signedIn.add((api, uri)),
        ),
      ),
    );
    await tester.pumpAndSettle();
    await tester.tap(find.text('Organisation'));
    await tester.pumpAndSettle();
    await tester.enterText(
      find.widgetWithText(TextField, 'Email'),
      'bo@example.com',
    );
    await tester.tap(find.text('Continue with your organisation'));
    await tester.pumpAndSettle();
  }

  testWidgets('an organisation sign-in asks no password, opens the '
      "provider's page and finishes with the verifier of its challenge", (
    tester,
  ) async {
    // Every log line of the flow is kept; the binding wants its printer
    // back before the test ends.
    final print = debugPrint;
    debugPrint = (message, {wrapWidth}) => logs.add('$message');
    try {
      await start(tester);
      expect(find.widgetWithText(TextField, 'Password'), findsNothing);
      expect(gateway.calls, [
        'setupClaimed https://dalbang.test/',
        'startSso https://dalbang.test/ bo@example.com web',
      ]);
      expect(browser.shown, [gateway.ssoPage]);
      expect(signedIn, isEmpty);

      returns.arrive(const SsoGranted('grant-1'));
      await tester.pumpAndSettle();
    } finally {
      debugPrint = print;
    }

    expect(gateway.calls.last, 'exchangeSso https://dalbang.test/ grant-1');
    final verifier = gateway.verifiers.single;
    expect(s256(verifier), gateway.challenges.single);
    expect(signedIn.single.$2, Uri.parse('https://dalbang.test/'));

    // The verifier went into the exchange alone: not to storage, a log,
    // the screen, the browser, or any other call.
    final stored = await SharedPreferencesAsync().getAll();
    expect(stored.values.join(), isNot(contains(verifier)));
    expect(logs.join(), isNot(contains(verifier)));
    expectNotShown(tester, [verifier]);
    expect(browser.shown.join(), isNot(contains(verifier)));
    expect(gateway.calls.join(), isNot(contains(verifier)));
  });

  testWidgets('a refused return says why, as row 33 does, and exchanges '
      'nothing', (tester) async {
    await start(tester);
    returns.arrive(const SsoRefused(SsoError.expired));
    await tester.pumpAndSettle();

    expect(
      find.text('The sign-in took too long. Start it again.'),
      findsOneWidget,
    );
    expect(gateway.verifiers, isEmpty);
    expect(signedIn, isEmpty);
  });

  testWidgets('a return the screen did not start, or a second one, is not '
      'its to finish', (tester) async {
    await tester.pumpWidget(
      MaterialApp(
        home: SignInScreen(
          gateway: gateway,
          browser: browser,
          ssoReturns: returns,
          initialServer: 'https://dalbang.test',
          onSignedIn: (api, uri) => signedIn.add((api, uri)),
        ),
      ),
    );
    await tester.pumpAndSettle();
    returns.arrive(const SsoGranted('someone-elses'));
    await tester.pumpAndSettle();
    expect(gateway.verifiers, isEmpty);

    await tester.tap(find.text('Organisation'));
    await tester.pumpAndSettle();
    await tester.enterText(
      find.widgetWithText(TextField, 'Email'),
      'bo@example.com',
    );
    await tester.tap(find.text('Continue with your organisation'));
    await tester.pumpAndSettle();
    returns
      ..arrive(const SsoGranted('first'))
      ..arrive(const SsoGranted('second'));
    await tester.pumpAndSettle();
    expect(gateway.calls.where((c) => c.startsWith('exchangeSso')), [
      'exchangeSso https://dalbang.test/ first',
    ]);
  });

  testWidgets('a start the server refuses closes the window it opened and '
      'says why', (tester) async {
    gateway.failure = const ApiException(ErrorCode.notFound, 'no such domain');
    await start(tester);

    expect(browser.windows.single.closed, isTrue);
    expect(find.text('no such domain'), findsOneWidget);
    returns.arrive(const SsoGranted('late'));
    await tester.pumpAndSettle();
    expect(gateway.verifiers, isEmpty);
  });

  testWidgets('the page a web sign-in returned to says where it goes on', (
    tester,
  ) async {
    await tester.pumpWidget(
      MaterialApp(
        home: SignInScreen(
          gateway: gateway,
          browser: browser,
          ssoReturns: returns,
          opened: const SsoGranted('handed-over'),
          onSignedIn: (api, uri) => signedIn.add((api, uri)),
        ),
      ),
    );
    await tester.pumpAndSettle();
    expect(
      find.textContaining('goes on in the window you started it from'),
      findsOneWidget,
    );
    expect(find.textContaining('handed-over'), findsNothing);
    expect(gateway.verifiers, isEmpty);
  });
}
