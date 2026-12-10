import 'dart:async';
import 'dart:convert';
import 'dart:io';

import 'package:dalbang/api/api.dart';
import 'package:dalbang/api/http_api.dart';
import 'package:dalbang/native/loopback.dart';
import 'package:flutter_test/flutter_test.dart';

/// get sends one request to url, as a browser following a redirect would.
Future<(int, String)> get(Uri url) async {
  final client = HttpClient();
  try {
    final answer = await (await client.getUrl(url)).close();
    return (answer.statusCode, await utf8.decodeStream(answer));
  } finally {
    client.close(force: true);
  }
}

/// expectClosed checks that nothing listens on port any more: this test
/// can bind it again itself. Connecting instead could reach whatever other
/// process on the machine took the port meanwhile.
Future<void> expectClosed(int port) async {
  final again = await ServerSocket.bind(InternetAddress.loopbackIPv4, port);
  await again.close();
}

void main() {
  // N2: the listener binds the IPv4 loopback only, takes exactly one
  // request, and a redirect that is not the one it waits for ends the
  // sign-in.
  test('the redirect is on 127.0.0.1 at the port the system gave', () async {
    final listener = await LoopbackRedirect.bind();
    final redirect = listener.redirect;
    expect(
      redirect.text,
      matches(RegExp(r'^http://127\.0\.0\.1:\d+/oauth/callback$')),
    );
    expect(AppRedirect.parse(redirect.text), redirect);
    // Nothing listens on the machine's other addresses at that port.
    final others = (await NetworkInterface.list(includeLoopback: false))
        .expand((i) => i.addresses)
        .where((a) => a.type == InternetAddressType.IPv4);
    for (final address in others) {
      await expectLater(
        Socket.connect(
          address,
          redirect.port!,
          timeout: const Duration(seconds: 2),
        ),
        throwsA(isA<SocketException>()),
        reason: address.address,
      );
    }
    await listener.close();
  });

  test(
    'the redirect with the state gives the code, then the port closes',
    () async {
      final listener = await LoopbackRedirect.bind();
      final code = listener.code('st-1', wait: const Duration(seconds: 5));
      final (status, page) = await get(
        Uri.parse('${listener.redirect.text}?code=c-1&state=st-1'),
      );
      expect(await code, 'c-1');
      expect(status, 200);
      expect(page, contains('Signed in'));
      await expectClosed(listener.redirect.port!);
    },
  );

  for (final (name, query, path) in [
    ('another state', 'code=c-1&state=st-2', '/oauth/callback'),
    ('no state', 'code=c-1', '/oauth/callback'),
    ('another path', 'code=c-1&state=st-1', '/favicon.ico'),
  ]) {
    test(
      'a first request with $name ends the sign-in, and the port closes',
      () async {
        final listener = await LoopbackRedirect.bind();
        final code = listener.code('st-1', wait: const Duration(seconds: 5));
        final port = listener.redirect.port;
        final failed = expectLater(
          code,
          throwsA(
            isA<AppSignInFailed>().having(
              (e) => e.error,
              'error',
              'foreign_redirect',
            ),
          ),
        );
        final (_, page) = await get(
          Uri.parse('http://127.0.0.1:$port$path?$query'),
        );
        expect(page, contains('did not come from the dalbang app'));
        await failed;
        await expectClosed(port!);
      },
    );
  }

  test('a sign-in the person cancelled ends with access_denied', () async {
    final listener = await LoopbackRedirect.bind();
    final code = listener.code('st-1', wait: const Duration(seconds: 5));
    final failed = expectLater(
      code,
      throwsA(
        isA<AppSignInFailed>().having((e) => e.error, 'error', 'access_denied'),
      ),
    );
    await get(
      Uri.parse('${listener.redirect.text}?error=access_denied&state=st-1'),
    );
    await failed;
  });

  test('a sign-in given up closes its port at once and fails', () async {
    final cancel = Completer<void>();
    Uri? page;
    final signIn = LoopbackSignIn((url) async => page = url);
    final authorizing = signIn.authorize(
      Uri.parse('https://dalbang.test/'),
      cancel: cancel.future,
    );
    await pumpEventQueue();
    final port = AppRedirect.parse(page!.queryParameters['redirect_uri']!)!
        .port;

    cancel.complete();
    await expectLater(
      authorizing,
      throwsA(
        isA<AppSignInFailed>().having((e) => e.error, 'error', 'access_denied'),
      ),
    );
    await expectClosed(port!);
  });

  test('a redirect that never comes closes the port after the wait', () async {
    final listener = await LoopbackRedirect.bind();
    final port = listener.redirect.port;
    await expectLater(
      listener.code('st-1', wait: const Duration(milliseconds: 50)),
      throwsA(isA<TimeoutException>()),
    );
    await expectClosed(port!);
  });

  test(
    'the verifier goes only to the token endpoint, never in the browser',
    () async {
      // The server: it records every request, approves the page the browser
      // opens with a code, and exchanges a code for a session.
      final server = await HttpServer.bind(InternetAddress.loopbackIPv4, 0);
      final seen = <String>[];
      String? challenge;
      String? redirect;
      server.listen((request) async {
        final body = await utf8.decodeStream(request);
        seen.add('${request.method} ${request.uri} $body');
        if (request.uri.path == '/v1/app-sign-in/token') {
          final form = Uri.splitQueryString(body);
          final good =
              request.headers.contentType?.mimeType ==
                  'application/x-www-form-urlencoded' &&
              challengeOf(form['code_verifier']!) == challenge &&
              form['redirect_uri'] == redirect &&
              form['grant_type'] == 'authorization_code' &&
              form['code'] == 'c-1' &&
              form['client_id'] == 'dalbang';
          request.response
            ..statusCode = good ? 200 : 400
            ..headers.contentType = ContentType.json
            ..write(
              jsonEncode(
                good
                    ? {
                        'access_token': 'access-1',
                        'token_type': 'Bearer',
                        'expires_in': 3600,
                        'refresh_token': 'refresh-1',
                        'access_expires_at': '2026-12-10T10:00:00Z',
                        'refresh_expires_at': '2027-01-09T09:00:00Z',
                      }
                    : {'error': 'invalid_grant'},
              ),
            );
        } else {
          request.response.statusCode = 404;
        }
        await request.response.close();
      });
      addTearDown(() => server.close(force: true));
      final origin = Uri.parse('http://127.0.0.1:${server.port}/');

      // The browser: it opens the sign-in page, the person allows, and it
      // follows the redirect back with a code.
      final browser = <Uri>[];
      final signIn = LoopbackSignIn((page) async {
        browser.add(page);
        challenge = page.queryParameters['code_challenge'];
        redirect = page.queryParameters['redirect_uri'];
        final back = Uri.parse(redirect!);
        unawaited(
          get(
            back.replace(
              queryParameters: {
                'code': 'c-1',
                'state': page.queryParameters['state']!,
              },
            ),
          ),
        );
      });
      final code = await signIn.authorize(
        origin,
        cancel: Completer<void>().future,
      );
      await const HttpGateway().exchangeAppCode(origin, code);

      final page = browser.single;
      expect(page.path, '/app-sign-in');
      expect(page.queryParameters, {
        'response_type': 'code',
        'client_id': 'dalbang',
        'redirect_uri': code.redirect.text,
        'code_challenge': challengeOf(code.verifier),
        'code_challenge_method': 'S256',
        'state': page.queryParameters['state'],
      });
      expect(page.toString(), isNot(contains(code.verifier)));
      expect(seen, hasLength(1));
      expect(seen.single, startsWith('POST /v1/app-sign-in/token '));
      expect(seen.single, contains('code_verifier=${code.verifier}'));
    },
  );

  test('a refused exchange says why, as OAuth names it', () async {
    final server = await HttpServer.bind(InternetAddress.loopbackIPv4, 0);
    server.listen((request) async {
      await request.drain<void>();
      request.response
        ..statusCode = 400
        ..headers.contentType = ContentType.json
        ..write('{"error":"invalid_grant"}');
      await request.response.close();
    });
    addTearDown(() => server.close(force: true));
    await expectLater(
      const HttpGateway().exchangeAppCode(
        Uri.parse('http://127.0.0.1:${server.port}/'),
        AppCode(
          code: 'c',
          verifier: randomToken(verifierLength),
          redirect: AppRedirect.scheme,
        ),
      ),
      throwsA(
        isA<AppSignInFailed>().having((e) => e.error, 'error', 'invalid_grant'),
      ),
    );
  });
}
