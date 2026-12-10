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

  SignInScreen screen(FakeGateway gateway, {Key? key}) => SignInScreen(
    key: key,
    gateway: gateway,
    browser: browser,
    ssoReturns: returns,
    initialServer: 'https://dalbang.test',
    onSignedIn: (api, uri) => signedIn.add((api, uri)),
  );

  /// organisation starts an organisation sign-in on the screen in page, or
  /// on the only one.
  Future<void> organisation(WidgetTester tester, [Finder? page]) async {
    Finder inPage(Finder f) =>
        page == null ? f : find.descendant(of: page, matching: f);
    await tester.tap(inPage(find.text('Organisation')));
    await tester.pumpAndSettle();
    await tester.enterText(
      inPage(find.widgetWithText(TextField, 'Email')),
      'bo@example.com',
    );
    await tester.tap(inPage(find.text('Continue with your organisation')));
    await tester.pumpAndSettle();
  }

  Future<void> start(WidgetTester tester) async {
    tester.view.physicalSize = const Size(800, 1400);
    tester.view.devicePixelRatio = 1;
    addTearDown(tester.view.reset);
    await tester.pumpWidget(MaterialApp(home: screen(gateway)));
    await tester.pumpAndSettle();
    await organisation(tester);
  }

  /// startTwo shows two pages of the client side by side, as two tabs that
  /// share the origin's returns, and starts a sign-in on each.
  Future<List<FakeGateway>> startTwo(WidgetTester tester) async {
    tester.view.physicalSize = const Size(1600, 1400);
    tester.view.devicePixelRatio = 1;
    addTearDown(tester.view.reset);
    final tabs = [FakeGateway(FakeApi()), FakeGateway(FakeApi())];
    await tester.pumpWidget(
      MaterialApp(
        home: Row(
          children: [
            for (final (i, tab) in tabs.indexed)
              Expanded(child: screen(tab, key: ValueKey(i))),
          ],
        ),
      ),
    );
    await tester.pumpAndSettle();
    for (var i = 0; i < tabs.length; i++) {
      await organisation(tester, find.byKey(ValueKey(i)));
    }
    return tabs;
  }

  List<String> exchanges(FakeGateway gateway) =>
      gateway.calls.where((c) => c.startsWith('exchangeSso')).toList();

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

      returns.arrive(SsoGranted('grant-1', gateway.challenges.single));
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

  testWidgets('a refused return says why, as row 41 does, and exchanges '
      'nothing', (tester) async {
    await start(tester);
    returns.arrive(
      SsoRefused(SsoError.expired, challenge: gateway.challenges.single),
    );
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
    returns.arrive(SsoGranted('someone-elses', s256('another verifier')));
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
    final challenge = gateway.challenges.single;
    returns
      ..arrive(SsoGranted('first', challenge))
      ..arrive(SsoGranted('second', challenge));
    await tester.pumpAndSettle();
    expect(gateway.calls.where((c) => c.startsWith('exchangeSso')), [
      'exchangeSso https://dalbang.test/ first',
    ]);
  });

  testWidgets('of two tabs with sign-ins under way, each exchanges only the '
      'return that names its challenge, and a return naming none ends '
      'neither', (tester) async {
    final tabs = await startTwo(tester);

    returns.arrive(SsoGranted('grant-1', tabs[1].challenges.single));
    await tester.pumpAndSettle();
    expect(exchanges(tabs[0]), isEmpty);
    expect(exchanges(tabs[1]), ['exchangeSso https://dalbang.test/ grant-1']);
    expect(s256(tabs[1].verifiers.single), tabs[1].challenges.single);

    returns.arrive(const SsoRefused(SsoError.unauthenticated));
    await tester.pumpAndSettle();
    expect(find.textContaining('did not let you in'), findsNothing);

    returns.arrive(SsoGranted('grant-0', tabs[0].challenges.single));
    await tester.pumpAndSettle();
    expect(exchanges(tabs[0]), ['exchangeSso https://dalbang.test/ grant-0']);
    expect(s256(tabs[0].verifiers.single), tabs[0].challenges.single);
    expect(exchanges(tabs[1]), hasLength(1));
  });

  testWidgets("one tab's refused return says why there alone, and the other "
      'tab still finishes its own', (tester) async {
    final tabs = await startTwo(tester);

    returns.arrive(
      SsoRefused(SsoError.expired, challenge: tabs[0].challenges.single),
    );
    await tester.pumpAndSettle();
    final expired = find.text('The sign-in took too long. Start it again.');
    expect(
      find.descendant(of: find.byKey(const ValueKey(0)), matching: expired),
      findsOneWidget,
    );
    expect(
      find.descendant(of: find.byKey(const ValueKey(1)), matching: expired),
      findsNothing,
    );

    returns.arrive(SsoGranted('grant-1', tabs[1].challenges.single));
    await tester.pumpAndSettle();
    expect(exchanges(tabs[1]), ['exchangeSso https://dalbang.test/ grant-1']);
    expect(exchanges(tabs[0]), isEmpty);
  });

  testWidgets('a start the server refuses closes the window it opened and '
      'says why', (tester) async {
    gateway.failure = const ApiException(ErrorCode.notFound, 'no such domain');
    await start(tester);

    expect(browser.windows.single.closed, isTrue);
    expect(find.text('no such domain'), findsOneWidget);
    returns.arrive(SsoGranted('late', gateway.challenges.single));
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
          opened: SsoGranted('handed-over', s256('a verifier')),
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
