import 'package:dalbang/api/api.dart';
import 'package:flutter_test/flutter_test.dart';

void main() {
  // The vectors of internal/port/appsignin_test.go, which the server's
  // AppRedirect.Validate passes and refuses.
  test('a redirect is one of the two forms the server accepts, as written', () {
    for (final text in [
      'org.gosuda.dalbang:/oauth/callback',
      'http://127.0.0.1:1/oauth/callback',
      'http://127.0.0.1:49152/oauth/callback',
      'http://[::1]:65535/oauth/callback',
    ]) {
      expect(AppRedirect.parse(text)?.text, text, reason: text);
    }
    for (final text in [
      '',
      'dalbang://oauth/callback',
      'org.gosuda.dalbang://oauth/callback',
      'org.gosuda.dalbang:/oauth/callback?x=1',
      'http://localhost:8080/oauth/callback',
      'https://127.0.0.1:8080/oauth/callback',
      'http://127.0.0.1/oauth/callback',
      'http://127.0.0.1:0/oauth/callback',
      'http://127.0.0.1:65536/oauth/callback',
      'http://127.0.0.1:080/oauth/callback',
      'http://127.0.0.1:+80/oauth/callback',
      'http://127.0.0.1:8080/oauth/callback/',
      'http://127.0.0.1:8080/oauth/callback?code=stolen',
      'http://127.0.0.1:8080/oauth/callback#x',
      'http://evil@127.0.0.1:8080/oauth/callback',
      'http://127.0.0.2:8080/oauth/callback',
      'http://[::1]:8080/other',
    ]) {
      expect(AppRedirect.parse(text), isNull, reason: text);
    }
    expect(AppRedirect.parse('http://[::1]:8080/oauth/callback')?.port, 8080);
    expect(AppRedirect.scheme.port, isNull);
  });

  test("the S256 challenge is RFC 7636 Appendix B's", () {
    const verifier = 'dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk';
    expect(
      challengeOf(verifier),
      'E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM',
    );
  });

  test('only the canonical 43 characters of a SHA-256 pass as a challenge', () {
    expect(
      validChallenge('E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM'),
      isTrue,
    );
    for (final challenge in [
      '',
      'E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM=',
      'E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-c',
      'E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cN',
      'E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw+cM',
      'dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk0',
    ]) {
      expect(validChallenge(challenge), isFalse, reason: challenge);
    }
  });

  test('a verifier is 43 to 128 unreserved characters, as RFC 7636 asks', () {
    final verifier = randomToken(verifierLength);
    expect(verifier, matches(RegExp(r'^[A-Za-z0-9._~-]{43,128}$')));
    expect(randomToken(verifierLength), isNot(verifier));
  });

  group('the sign-in page reads its query', () {
    final good = {
      'response_type': ['code'],
      'client_id': ['dalbang'],
      'redirect_uri': ['http://127.0.0.1:5000/oauth/callback'],
      'code_challenge': ['E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM'],
      'code_challenge_method': ['S256'],
      'state': ['st-1'],
    };

    /// good with key set to value, or without key for null.
    Map<String, List<String>> changed(String key, List<String>? value) {
      final query = {...good};
      if (value == null) {
        query.remove(key);
      } else {
        query[key] = value;
      }
      return query;
    }

    test('and asks for a query that passes, ignoring unknown parameters', () {
      final query = AppSignInQuery.parse({
        ...good,
        'nonce': ['n'],
        'scope': ['openid'],
      });
      expect(query, isA<AppSignInRequest>());
      final request = query as AppSignInRequest;
      expect(
        request.allowed('c-1').toString(),
        'http://127.0.0.1:5000/oauth/callback?code=c-1&state=st-1',
      );
      expect(
        request.denied.toString(),
        'http://127.0.0.1:5000/oauth/callback?error=access_denied&state=st-1',
      );
    });

    test('and goes nowhere without a single accepted redirect_uri', () {
      for (final redirect in [
        null,
        <String>[],
        ['http://localhost:5000/oauth/callback'],
        ['https://evil.example/oauth/callback'],
        [
          'http://127.0.0.1:5000/oauth/callback',
          'http://127.0.0.1:5001/oauth/callback',
        ],
      ]) {
        expect(
          AppSignInQuery.parse(changed('redirect_uri', redirect)),
          isA<AppSignInBroken>(),
          reason: '$redirect',
        );
      }
    });

    test('and sends any other bad parameter back as invalid_request', () {
      for (final (key, value) in [
        ('response_type', ['token']),
        ('client_id', ['other']),
        ('code_challenge_method', ['plain']),
        ('code_challenge', ['dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk0']),
        ('code_challenge', null),
        ('state', <String>[]),
      ]) {
        final query = AppSignInQuery.parse(changed(key, value));
        expect(query, isA<AppSignInRefused>(), reason: '$key $value');
        expect(
          (query as AppSignInRefused).back.queryParameters['error'],
          'invalid_request',
        );
      }
      final noState = AppSignInQuery.parse(changed('state', null));
      expect(
        (noState as AppSignInRefused).back.toString(),
        'http://127.0.0.1:5000/oauth/callback?error=invalid_request',
      );
    });
  });
}
