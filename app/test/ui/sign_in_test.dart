import 'dart:async';

import 'package:dalbang/api/api.dart';
import 'package:dalbang/native/native_sign_in.dart';
import 'package:dalbang/ui/sign_in.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:material_ui/material_ui.dart';

import '../fakes.dart';
import '../team_fakes.dart';

void main() {
  late FakeGateway gateway;
  late List<(Api, Uri)> signedIn;

  setUp(() {
    gateway = FakeGateway(FakeApi());
    signedIn = [];
  });

  Future<void> open(
    WidgetTester tester, {
    String server = '',
    NativeSignIn? appSignIn,
  }) async {
    tester.view.physicalSize = const Size(800, 1400);
    tester.view.devicePixelRatio = 1;
    addTearDown(tester.view.reset);
    await tester.pumpWidget(
      MaterialApp(
        home: SignInScreen(
          gateway: gateway,
          initialServer: server,
          appSignIn: appSignIn,
          onSignedIn: (api, uri) => signedIn.add((api, uri)),
          browser: FakeBrowser(),
          ssoReturns: FakeSsoReturns(),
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

  testWidgets('a native build signs in through the browser, and the '
      'password never reaches the app', (tester) async {
    final browser = FakeNativeSignIn();
    await open(tester, server: 'https://dalbang.test', appSignIn: browser);
    expect(find.widgetWithText(TextField, 'Password'), findsNothing);
    await tester.tap(find.text('Sign in with your browser'));
    await tester.pumpAndSettle();
    expect(browser.servers, [Uri.parse('https://dalbang.test/')]);
    expect(
      gateway.calls.last,
      'exchangeAppCode https://dalbang.test/ c-1 v-1 '
      'org.gosuda.dalbang:/oauth/callback',
    );
    expect(signedIn.single.$2, Uri.parse('https://dalbang.test/'));
  });

  testWidgets('a browser sign-in the person cancelled says so', (tester) async {
    final browser = FakeNativeSignIn()
      ..failure = const AppSignInFailed('access_denied');
    await open(tester, server: 'https://dalbang.test', appSignIn: browser);
    await tester.tap(find.text('Sign in with your browser'));
    await tester.pumpAndSettle();
    expect(
      find.text('The sign-in was cancelled in the browser.'),
      findsOneWidget,
    );
    expect(signedIn, isEmpty);
  });

  testWidgets('a browser sign-in the person cancels in the app exchanges '
      'no code that comes later', (tester) async {
    final browser = FakeNativeSignIn()..pending = Completer();
    await open(tester, server: 'https://dalbang.test', appSignIn: browser);
    await tester.tap(find.text('Sign in with your browser'));
    await tester.pump();
    await tester.tap(find.text('Cancel the browser sign-in'));
    await tester.pump();
    expect(
      tester
          .widget<FilledButton>(
            find.widgetWithText(FilledButton, 'Sign in with your browser'),
          )
          .onPressed,
      isNotNull,
    );
    expect(browser.cancelled, isTrue);
    browser.pending!.complete();
    await tester.pumpAndSettle();
    expect(gateway.calls.where((c) => c.startsWith('exchange')), isEmpty);
    expect(signedIn, isEmpty);
    expect(find.textContaining('cancelled'), findsNothing);
  });

  testWidgets('a browser sign-in of a screen that went away exchanges no '
      'code and signs nothing in', (tester) async {
    final browser = FakeNativeSignIn()..pending = Completer();
    await open(tester, server: 'https://dalbang.test', appSignIn: browser);
    await tester.tap(find.text('Sign in with your browser'));
    await tester.pump();

    // A link to another server replaces the screen, as main.dart does.
    await tester.pumpWidget(const MaterialApp(home: Text('Another sign-in')));
    expect(browser.cancelled, isTrue);

    browser.pending!.complete();
    await tester.pumpAndSettle();
    expect(gateway.calls.where((c) => c.startsWith('exchange')), isEmpty);
    expect(signedIn, isEmpty);
    expect(tester.takeException(), isNull);
  });

  testWidgets('a native build still sets up a new server in the app', (
    tester,
  ) async {
    gateway.claimed = false;
    await open(
      tester,
      server: 'https://dalbang.test',
      appSignIn: FakeNativeSignIn(),
    );
    expect(find.widgetWithText(TextField, 'Setup token'), findsOneWidget);
    expect(find.text('Sign in with your browser'), findsNothing);
  });
}

/// FakeNativeSignIn is the system browser: the person signs in there and
/// it comes back with a code, or fails.
final class FakeNativeSignIn implements NativeSignIn {
  final servers = <Uri>[];
  Exception? failure;

  /// While set, the browser comes back only once it completes.
  Completer<void>? pending;

  /// Whether the screen gave up the sign-in it asked for last.
  var cancelled = false;

  @override
  Future<AppCode> authorize(Uri server, {required Future<void> cancel}) async {
    servers.add(server);
    cancelled = false;
    unawaited(cancel.then((_) => cancelled = true));
    await pending?.future;
    if (failure case final failure?) {
      throw failure;
    }
    return const AppCode(
      code: 'c-1',
      verifier: 'v-1',
      redirect: AppRedirect.scheme,
    );
  }
}
