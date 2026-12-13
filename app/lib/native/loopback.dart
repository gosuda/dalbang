import 'dart:async';
import 'dart:io';

import '../api/api.dart';
import 'native_sign_in.dart';

/// LoopbackRedirect is the one redirect of an app sign-in on Windows,
/// Linux and macOS (RFC 8252 section 7.3): a listener on
/// 127.0.0.1 only, on a port
/// the system picks, that takes exactly one request and then closes.
final class LoopbackRedirect {
  LoopbackRedirect._(this._server)
    : redirect = AppRedirect.loopback(_server.port);

  static Future<LoopbackRedirect> bind() async => LoopbackRedirect._(
    await HttpServer.bind(InternetAddress.loopbackIPv4, 0),
  );

  final HttpServer _server;

  /// The redirect the browser is sent back to.
  final AppRedirect redirect;

  /// code waits up to wait for the browser's redirect and returns its code.
  /// The first request is the only one: one at another path, with another
  /// state, or with an error ends the sign-in, as does a close before any.
  /// The listener closes either way.
  Future<String> code(String state, {required Duration wait}) async {
    try {
      final request = await _server
          .cast<HttpRequest?>()
          .firstWhere((_) => true, orElse: () => null)
          .timeout(wait);
      if (request == null) {
        throw const AppSignInFailed('access_denied');
      }
      final query = request.uri.queryParameters;
      final foreign =
          request.method != 'GET' ||
          request.uri.path != appCallbackPath ||
          query['state'] != state;
      final code = foreign ? null : query['code'];
      final answer = switch ((foreign, code)) {
        (true, _) =>
          'This sign-in did not come from the dalbang app. Close this tab '
              'and sign in again from the app.',
        (false, final String c) when c.isNotEmpty =>
          'Signed in. Close this tab and go back to the dalbang app.',
        _ => 'The sign-in ended. Close this tab and go back to the app.',
      };
      request.response
        ..statusCode = HttpStatus.ok
        ..headers.contentType = ContentType.text
        ..headers.set('Cache-Control', 'no-store')
        ..write(answer);
      await request.response.close();
      if (code == null || code.isEmpty) {
        throw AppSignInFailed(
          foreign ? 'foreign_redirect' : query['error'] ?? 'invalid_request',
        );
      }
      return code;
    } finally {
      await close();
    }
  }

  /// close stops listening; a sign-in the person gave up on ends here.
  Future<void> close() => _server.close(force: true);
}

/// How long the browser has for the person to sign in and allow the app.
const signInWait = Duration(minutes: 10);

/// LoopbackSignIn is the sign-in of the desktop builds, whose
/// browser comes back to a listener on this device's loopback.
final class LoopbackSignIn implements NativeSignIn {
  const LoopbackSignIn(this._openBrowser);

  final Future<void> Function(Uri url) _openBrowser;

  /// authorize closes its listener once cancel completes, so a sign-in the
  /// person gave up on holds no port, and a tab finished later reaches none.
  @override
  Future<AppCode> authorize(Uri server, {required Future<void> cancel}) async {
    final verifier = randomToken(verifierLength);
    final state = randomToken(32);
    final listener = await LoopbackRedirect.bind();
    unawaited(cancel.then((_) => listener.close()));
    try {
      await _openBrowser(
        appSignInPage(
          server,
          listener.redirect,
          challenge: challengeOf(verifier),
          state: state,
        ),
      );
    } on Object {
      await listener.close();
      rethrow;
    }
    final code = await listener.code(state, wait: signInWait);
    return AppCode(code: code, verifier: verifier, redirect: listener.redirect);
  }
}
