import 'dart:async';
import 'dart:convert';

import 'package:dalbang/api/api.dart';
import 'package:dalbang/api/http_api.dart';
import 'package:dalbang/native/native_sign_in.dart';
import 'package:dalbang/ui/sign_in.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:http/http.dart' as http;
import 'package:http/testing.dart';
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
    Gateway? through,
  }) async {
    tester.view.physicalSize = const Size(800, 1400);
    tester.view.devicePixelRatio = 1;
    addTearDown(tester.view.reset);
    await tester.pumpWidget(
      MaterialApp(
        home: SignInScreen(
          gateway: through ?? gateway,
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

  // The person gives a native sign-in up, or its screen goes away, while the
  // code the browser brought is exchanged at the server. The device keeps a
  // session exactly when the screen took the sign-in up, whichever way it
  // ended, and a session given up is ended at the server too.
  final givenUp = <(String, Future<void> Function(WidgetTester), bool)>[
    (
      'the person cancels',
      (tester) => tester.tap(find.text('Cancel the browser sign-in')),
      false,
    ),
    (
      'the screen goes away',
      (tester) =>
          tester.pumpWidget(const MaterialApp(home: Text('Another sign-in'))),
      false,
    ),
    ('nobody gives it up', (tester) async {}, true),
  ];
  for (final (name, giveUp, taken) in givenUp) {
    testWidgets('a sign-in whose code is being exchanged keeps a session '
        'only when the screen takes it up: $name', (tester) async {
      final keep = MemoryKeep();
      final exchanged = Completer<void>();
      final requests = <String>[];
      final server = MockClient((request) async {
        requests.add(
          '${request.method} ${request.url.path} '
          '${request.headers['authorization'] ?? '-'}',
        );
        final answer = switch ((request.method, request.url.path)) {
          ('GET', '/v1/server') => (200, {'setup_claimed': true}),
          ('POST', '/v1/app-sign-in/token') => await exchanged.future.then(
            (_) => (
              200,
              {
                'access_token': 'access-1',
                'access_expires_at': '2026-12-08T10:30:00Z',
                'refresh_token': 'refresh-1',
                'refresh_expires_at': '2027-01-07T09:30:00Z',
              },
            ),
          ),
          ('DELETE', '/v1/sessions/current') => (204, null),
          _ => (404, {'code': 'not_found', 'message': 'no'}),
        };
        return http.Response(
          answer.$2 == null ? '' : jsonEncode(answer.$2),
          answer.$1,
        );
      });

      await http.runWithClient(() async {
        await open(
          tester,
          server: 'https://dalbang.test',
          appSignIn: FakeNativeSignIn(),
          through: HttpGateway(keep: keep),
        );
        await tester.tap(find.text('Sign in with your browser'));
        await tester.pump();
        await giveUp(tester);
        await tester.pump();
        exchanged.complete();
        await tester.pumpAndSettle();
      }, () => server);

      expect(signedIn.isNotEmpty, taken);
      expect(keep.kept != null, signedIn.isNotEmpty);
      expect(
        requests.contains('DELETE /v1/sessions/current Bearer access-1'),
        !taken,
      );
    });
  }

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
