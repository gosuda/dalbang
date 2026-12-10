// Single sign-on as the client runs it: a PKCE pair whose verifier stays in
// this process's memory, and the return the provider sends the browser
// back with, which carries a grant code or an error.
library;

import 'dart:convert';
import 'dart:math';

import 'package:crypto/crypto.dart';

import '../api/api.dart';
import 'sso_native.dart'
    if (dart.library.js_interop) 'sso_web.dart'
    as platform;

/// A PKCE pair of RFC 7636 S256. The verifier goes only into the exchange
/// request: never to storage, a log, or a printed form of the pair.
final class Pkce {
  Pkce._(this.verifier) : challenge = s256(verifier);

  /// generate draws 32 random bytes, a 43-character verifier.
  factory Pkce.generate([Random? random]) {
    final source = random ?? Random.secure();
    return Pkce._(
      _unpadded(List<int>.generate(32, (_) => source.nextInt(256))),
    );
  }

  final String verifier;
  final String challenge;

  @override
  String toString() => 'Pkce(challenge: $challenge)';
}

/// s256 is BASE64URL(SHA256(ASCII(verifier))) without padding.
String s256(String verifier) =>
    _unpadded(sha256.convert(ascii.encode(verifier)).bytes);

String _unpadded(List<int> bytes) =>
    base64Url.encode(bytes).replaceAll('=', '');

/// Why a sign-in failed, as the return's sso_error says.
enum SsoError { unauthenticated, expired, unavailable }

/// What the provider's return carries.
sealed class SsoResult {
  const SsoResult();

  /// The challenge of the client that started the sign-in, which alone
  /// takes the return up: every page of the client's origin sees it.
  String? get challenge;
}

/// A finished sign-in: a code to exchange, once, within two minutes.
final class SsoGranted extends SsoResult {
  const SsoGranted(this.code, this.challenge);

  final String code;

  @override
  final String challenge;

  // The code signs in whoever holds the verifier; nothing prints it.
  @override
  String toString() => 'SsoGranted';
}

final class SsoRefused extends SsoResult {
  const SsoRefused(this.error, {this.challenge});

  final SsoError error;

  /// Null for the return of a sign-in the server did not know.
  @override
  final String? challenge;

  @override
  String toString() => 'SsoRefused(${error.name})';
}

/// The scheme and host of the app's return, dalbang://sso.
const appReturnScheme = 'dalbang';
const appReturnHost = 'sso';

/// readSsoReturn reads the return in address, or null when it holds none.
/// The web's is the app's own page with #sso_code= or #sso_error=, the
/// app's dalbang://sso with #code= or #sso_error=, each with sso_challenge=,
/// which a grant cannot lack. An error the client does
/// not know reads as unauthenticated, as docs/api.md asks of an unknown
/// error code: the sign-in failed either way.
SsoResult? readSsoReturn(Uri address, SsoReturnTo to) {
  if (to == SsoReturnTo.app &&
      !(address.isScheme(appReturnScheme) && address.host == appReturnHost)) {
    return null;
  }
  if (!address.hasFragment) {
    return null;
  }
  try {
    return _resultOf(
      Uri.splitQueryString(address.fragment),
      to == SsoReturnTo.web ? 'sso_code' : 'code',
    );
  } on FormatException {
    return null;
  }
}

/// _resultOf reads a return's fields: the code under codeKey and its
/// challenge, or the error and the challenge if any; null for neither, for
/// both, or for a grant without a challenge.
SsoResult? _resultOf(Map<String, Object?> fields, String codeKey) {
  final code = fields[codeKey];
  final error = fields['sso_error'];
  return switch ((code, error, fields['sso_challenge'])) {
    (final String code, null, final String challenge)
        when code.isNotEmpty && challenge.isNotEmpty =>
      SsoGranted(code, challenge),
    (null, final String error, final String? challenge) => SsoRefused(
      SsoError.values.where((e) => e.name == error).firstOrNull ??
          SsoError.unauthenticated,
      challenge: challenge,
    ),
    _ => null,
  };
}

/// The returns that reach this instance of the client.
abstract interface class SsoReturns {
  /// Where this platform asks the provider to send the browser back.
  SsoReturnTo get returnTo;

  /// The return this instance opened on, read once; null for none.
  Future<SsoResult?> opened();

  /// The returns that arrive while the instance runs.
  Stream<SsoResult> get arrivals;
}

/// The page the web client runs in.
abstract interface class Page {
  Uri get address;

  /// replace sets the address without loading it or adding a history entry.
  void replace(Uri address);

  /// close closes the page when a script opened it; elsewhere it does
  /// nothing.
  void close();
}

/// A channel between the pages of the client's origin.
abstract interface class PageChannel {
  void post(String message);

  Stream<String> get messages;
}

/// PageSsoReturns are the web's returns. The provider sends the browser
/// back to the popup the sign-in opened, where a new instance of the
/// client starts, without the verifier of the page that started it. That
/// instance clears the return from the address, so it never stays in the
/// history, and hands it over the origin's channel to the starting page,
/// which holds the verifier.
final class PageSsoReturns implements SsoReturns {
  PageSsoReturns(this._page, this._channel);

  final Page _page;
  final PageChannel _channel;

  @override
  SsoReturnTo get returnTo => SsoReturnTo.web;

  @override
  Future<SsoResult?> opened() async {
    final address = _page.address;
    final result = readSsoReturn(address, SsoReturnTo.web);
    if (result == null) {
      return null;
    }
    _page.replace(address.removeFragment());
    _channel.post(
      jsonEncode({
        ...switch (result) {
          SsoGranted(:final code) => {'sso_code': code},
          SsoRefused(:final error) => {'sso_error': error.name},
        },
        'sso_challenge': ?result.challenge,
      }),
    );
    if (result is SsoGranted) {
      _page.close();
    }
    return result;
  }

  @override
  Stream<SsoResult> get arrivals => _channel.messages
      .map(_handedOver)
      .where((r) => r != null)
      .cast<SsoResult>();

  /// _handedOver reads what another page posted; anything else on the
  /// channel is no return.
  static SsoResult? _handedOver(String message) {
    try {
      return switch (jsonDecode(message)) {
        final Map<String, Object?> fields => _resultOf(fields, 'sso_code'),
        _ => null,
      };
    } on FormatException {
      return null;
    }
  }
}

/// LinkSsoReturns are the native app's: dalbang://sso links the system
/// hands the running app. The link the app was started with is its opened
/// return, and is not repeated as an arrival.
final class LinkSsoReturns implements SsoReturns {
  LinkSsoReturns(this._initial, this._links);

  final Future<Uri?> Function() _initial;
  final Stream<Uri> _links;
  Uri? _first;

  @override
  SsoReturnTo get returnTo => SsoReturnTo.app;

  @override
  Future<SsoResult?> opened() async {
    final first = _first = await _initial();
    return first == null ? null : readSsoReturn(first, SsoReturnTo.app);
  }

  @override
  Stream<SsoResult> get arrivals => _links
      .where((link) => link != _first)
      .map((link) => readSsoReturn(link, SsoReturnTo.app))
      .where((r) => r != null)
      .cast<SsoResult>();
}

/// The returns of the platform the client runs on.
SsoReturns platformSsoReturns() => platform.ssoReturns();
