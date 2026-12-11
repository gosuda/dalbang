// The app sign-in of docs/api.md: dalbang is the authorization server of
// its own apps (RFC 8252), with PKCE S256 (RFC 7636).
library;

import 'dart:convert';
import 'dart:math';

import 'package:crypto/crypto.dart';

/// The client_id of every dalbang app.
const appClientId = 'dalbang';

/// The path of a redirect back to the app.
const appCallbackPath = '/oauth/callback';

/// Where the browser sends a sign-in back to the app. The server accepts
/// exactly two forms, and so does parse: the scheme the Android, iOS and
/// macOS builds claim, and the loopback address a Windows or Linux build
/// listens on for the one redirect.
final class AppRedirect {
  const AppRedirect._(this.text, this.port);

  /// The redirect of the builds that claim a private-use scheme.
  static const scheme = AppRedirect._(
    'org.gosuda.dalbang:/oauth/callback',
    null,
  );

  /// The loopback redirect on port, on IPv4.
  AppRedirect.loopback(int this.port)
    : text = 'http://127.0.0.1:$port$appCallbackPath';

  static final _loopback = RegExp(
    r'^http://(?:127\.0\.0\.1|\[::1\]):([1-9][0-9]{0,4})/oauth/callback$',
  );

  /// parse reads text as written, without normalising it, as the server
  /// does: no other host, such as localhost, no user, query or fragment,
  /// and a port of 1 to 65535 without a leading zero. It returns null for
  /// anything else.
  static AppRedirect? parse(String text) {
    if (text == scheme.text) {
      return scheme;
    }
    final port = int.tryParse(_loopback.firstMatch(text)?.group(1) ?? '');
    if (port == null || port > 65535) {
      return null;
    }
    return AppRedirect._(text, port);
  }

  /// The redirect as the server compares it.
  final String text;

  /// The port of a loopback redirect; null for the scheme.
  final int? port;

  /// carrying is the redirect with params in its query, as the browser is sent to it.
  Uri carrying(Map<String, String> params) =>
      Uri.parse(text).replace(queryParameters: params);

  @override
  bool operator ==(Object other) => other is AppRedirect && other.text == text;

  @override
  int get hashCode => text.hashCode;

  @override
  String toString() => text;
}

const _unreserved =
    'ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-._~';

/// randomToken is length unreserved characters from a secure random
/// source: a PKCE verifier or an OAuth state.
String randomToken(int length, [Random? random]) {
  final source = random ?? Random.secure();
  return String.fromCharCodes([
    for (var i = 0; i < length; i++)
      _unreserved.codeUnitAt(source.nextInt(_unreserved.length)),
  ]);
}

/// The length of the verifiers this app makes, which carry 64 random
/// characters of 66, well over the 256 bits RFC 7636 asks for.
const verifierLength = 64;

/// challengeOf is the S256 code challenge of verifier: the unpadded
/// base64url SHA-256 of its ASCII bytes.
String challengeOf(String verifier) => base64Url
    .encode(sha256.convert(ascii.encode(verifier)).bytes)
    .replaceAll('=', '');

/// Whether challenge is the 43 characters that encode a SHA-256, so the
/// plain method cannot pass.
bool validChallenge(String challenge) {
  if (!RegExp(r'^[A-Za-z0-9_-]{43}$').hasMatch(challenge)) {
    return false;
  }
  // Strict: the last character's unused bits must be zero, as the
  // server's decoder demands, so only the canonical text passes.
  try {
    final bytes = base64Url.decode('$challenge=');
    return bytes.length == 32 &&
        base64Url.encode(bytes).replaceAll('=', '') == challenge;
  } on FormatException {
    return false;
  }
}

/// appSignInPage is the page of server the system browser opens to sign
/// in the app at redirect, which proves itself later with the verifier of
/// challenge.
Uri appSignInPage(
  Uri server,
  AppRedirect redirect, {
  required String challenge,
  required String state,
}) => server
    .resolve('app-sign-in')
    .replace(
      queryParameters: {
        'response_type': 'code',
        'client_id': appClientId,
        'redirect_uri': redirect.text,
        'code_challenge': challenge,
        'code_challenge_method': 'S256',
        'state': state,
      },
    );

/// The app's half of a finished sign-in: the code the redirect carried, the
/// verifier it kept, and the redirect it asked for.
final class AppCode {
  const AppCode({
    required this.code,
    required this.verifier,
    required this.redirect,
  });

  final String code;
  final String verifier;
  final AppRedirect redirect;
}

/// AppSignInFailed is an app sign-in that ended without a session: an OAuth
/// error the token endpoint or the browser's redirect gave, such as
/// invalid_grant or access_denied.
final class AppSignInFailed implements Exception {
  const AppSignInFailed(this.error);

  final String error;

  @override
  String toString() => switch (error) {
    'access_denied' => 'The sign-in was cancelled in the browser.',
    'foreign_redirect' =>
      'A sign-in this app did not start reached it, so it stopped. Sign in '
          'again.',
    'invalid_grant' =>
      'The sign-in code was used, lapsed or did not match. Sign in again.',
    _ => 'The server refused the sign-in: $error.',
  };
}

/// What the web app's sign-in page makes of its query, by the checks of
/// docs/api.md.
sealed class AppSignInQuery {
  const AppSignInQuery();

  /// parse reads the page's query. Parameters it does not know are
  /// ignored; one it knows that appears twice is bad.
  static AppSignInQuery parse(Map<String, List<String>> query) {
    String? one(String key) => switch (query[key]) {
      [final value] => value,
      _ => null,
    };
    final redirectText = one('redirect_uri');
    if (redirectText == null) {
      return const AppSignInBroken('it names no single redirect_uri');
    }
    final redirect = AppRedirect.parse(redirectText);
    if (redirect == null) {
      return const AppSignInBroken(
        'its redirect_uri is not one of the dalbang apps',
      );
    }
    final state = one('state');
    final challenge = one('code_challenge');
    if (one('response_type') != 'code' ||
        one('client_id') != appClientId ||
        one('code_challenge_method') != 'S256' ||
        challenge == null ||
        !validChallenge(challenge) ||
        state == null ||
        state.isEmpty) {
      return AppSignInRefused(redirect, state);
    }
    return AppSignInRequest(redirect, challenge: challenge, state: state);
  }
}

/// A query to show the person: the app at redirect asks to sign in.
final class AppSignInRequest extends AppSignInQuery {
  const AppSignInRequest(
    this.redirect, {
    required this.challenge,
    required this.state,
  });

  final AppRedirect redirect;
  final String challenge;
  final String state;

  /// The redirect that gives the app its code.
  Uri allowed(String code) => redirect.carrying({'code': code, 'state': state});

  /// The redirect that tells the app the person said no.
  Uri get denied =>
      redirect.carrying({'error': 'access_denied', 'state': state});
}

/// A query with a good redirect and another bad parameter: the app is told
/// so at once.
final class AppSignInRefused extends AppSignInQuery {
  const AppSignInRefused(this.redirect, this.state);

  final AppRedirect redirect;
  final String? state;

  Uri get back =>
      redirect.carrying({'error': 'invalid_request', 'state': ?state});
}

/// A query without a redirect the server accepts: it goes nowhere.
final class AppSignInBroken extends AppSignInQuery {
  const AppSignInBroken(this.reason);

  final String reason;
}
