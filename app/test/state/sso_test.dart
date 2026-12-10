import 'dart:async';
import 'dart:convert';

import 'package:dalbang/api/api.dart';
import 'package:dalbang/state/sso.dart';
import 'package:flutter_test/flutter_test.dart';

final class FakePage implements Page {
  FakePage(this.address);

  @override
  Uri address;
  final replaced = <Uri>[];
  var closed = false;

  @override
  void replace(Uri address) {
    replaced.add(address);
    this.address = address;
  }

  @override
  void close() => closed = true;
}

final class FakeChannel implements PageChannel {
  final posted = <String>[];
  final incoming = StreamController<String>.broadcast(sync: true);

  @override
  void post(String message) => posted.add(message);

  @override
  Stream<String> get messages => incoming.stream;
}

void main() {
  test('S256 of the RFC 7636 Appendix B verifier is its challenge', () {
    expect(
      s256('dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk'),
      'E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM',
    );
  });

  test('a new pair has a 43-character verifier of unreserved characters, '
      'its S256 challenge, and prints no verifier', () {
    final pairs = [for (var i = 0; i < 50; i++) Pkce.generate()];
    for (final pair in pairs) {
      expect(pair.verifier, matches(RegExp(r'^[A-Za-z0-9_-]{43}$')));
      expect(pair.challenge, s256(pair.verifier));
      expect(pair.toString(), isNot(contains(pair.verifier)));
    }
    expect(pairs.map((p) => p.verifier).toSet(), hasLength(pairs.length));
  });

  test('the web return is #sso_code= or #sso_error=, and the app\'s '
      'dalbang://sso #code= or #sso_error=, each naming its challenge', () {
    SsoResult? web(String a) => readSsoReturn(Uri.parse(a), SsoReturnTo.web);
    SsoResult? app(String a) => readSsoReturn(Uri.parse(a), SsoReturnTo.app);

    final granted =
        web('https://d.test/#sso_code=abc&sso_challenge=ch')! as SsoGranted;
    expect((granted.code, granted.challenge), ('abc', 'ch'));
    expect(
      web('https://d.test/#sso_code=abc'),
      isNull,
      reason: 'a grant names the challenge that alone may take it up',
    );
    expect(web('https://d.test/#sso_code=abc&sso_challenge='), isNull);
    final refused =
        web('https://d.test/#sso_error=expired&sso_challenge=ch')!
            as SsoRefused;
    expect((refused.error, refused.challenge), (SsoError.expired, 'ch'));
    expect(
      (web('https://d.test/#sso_error=expired')! as SsoRefused).challenge,
      isNull,
      reason: 'the return of a sign-in the server did not know names none',
    );
    expect(
      (web('https://d.test/#sso_error=unauthenticated')! as SsoRefused).error,
      SsoError.unauthenticated,
    );
    expect(
      (web('https://d.test/#sso_error=unavailable')! as SsoRefused).error,
      SsoError.unavailable,
    );
    expect(
      (web('https://d.test/#sso_error=other')! as SsoRefused).error,
      SsoError.unauthenticated,
      reason: 'an unknown error reads as the sign-in failing',
    );
    expect(web('https://d.test/'), isNull);
    expect(web('https://d.test/#/'), isNull);
    expect(web('https://d.test/#code=abc'), isNull);
    expect(web('https://d.test/#sso_code='), isNull);
    expect(web('https://d.test/#sso_code=a&sso_error=expired'), isNull);

    expect(
      (app('dalbang://sso#code=xyz&sso_challenge=ch')! as SsoGranted).code,
      'xyz',
    );
    expect(app('dalbang://sso#code=xyz'), isNull);
    expect(
      (app('dalbang://sso#sso_error=expired')! as SsoRefused).error,
      SsoError.expired,
    );
    expect(app('dalbang://sso#sso_code=xyz'), isNull);
    expect(app('dalbang://other#code=xyz'), isNull);
    expect(app('https://d.test/#code=xyz'), isNull);
  });

  test('a page that opens on a return clears it from the address, hands it '
      'to the page that started the sign-in, and closes', () async {
    final page = FakePage(
      Uri.parse('https://d.test/app?x=1#sso_code=c-1&sso_challenge=ch-1'),
    );
    final channel = FakeChannel();
    final returns = PageSsoReturns(page, channel);

    final opened = await returns.opened();

    expect((opened! as SsoGranted).code, 'c-1');
    expect(page.replaced, [Uri.parse('https://d.test/app?x=1')]);
    expect(page.address.hasFragment, isFalse);
    expect(page.address.toString(), isNot(contains('c-1')));
    expect(channel.posted.map(jsonDecode), [
      {'sso_code': 'c-1', 'sso_challenge': 'ch-1'},
    ]);
    expect(page.closed, isTrue);
  });

  test('a refused return is cleared and handed over too, and the page stays '
      'to say why', () async {
    final page = FakePage(Uri.parse('https://d.test/#sso_error=expired'));
    final channel = FakeChannel();

    final opened = await PageSsoReturns(page, channel).opened();

    expect((opened! as SsoRefused).error, SsoError.expired);
    expect(page.replaced, [Uri.parse('https://d.test/')]);
    expect(channel.posted.map(jsonDecode), [
      {'sso_error': 'expired'},
    ]);
    expect(page.closed, isFalse);
  });

  test('a page without a return leaves its address alone', () async {
    final page = FakePage(Uri.parse('https://d.test/'));
    final channel = FakeChannel();

    expect(await PageSsoReturns(page, channel).opened(), isNull);
    expect(page.replaced, isEmpty);
    expect(channel.posted, isEmpty);
  });

  test('the starting page reads what another page hands over, and nothing '
      'else on the channel', () async {
    final channel = FakeChannel();
    final returns = PageSsoReturns(
      FakePage(Uri.parse('https://d.test/')),
      channel,
    );
    final arrived = <SsoResult>[];
    returns.arrivals.listen(arrived.add);

    channel.incoming
      ..add('not json')
      ..add('[1]')
      ..add('{"other":"x"}')
      ..add('{"sso_code":"c-1"}')
      ..add('{"sso_code":"c-1","sso_challenge":7}')
      ..add('{"sso_code":"c-2","sso_challenge":"ch-2"}')
      ..add('{"sso_error":"unauthenticated","sso_challenge":"ch-3"}');
    await pumpEventQueue();

    expect(arrived, hasLength(2));
    final granted = arrived[0] as SsoGranted;
    expect((granted.code, granted.challenge), ('c-2', 'ch-2'));
    final refused = arrived[1] as SsoRefused;
    expect(
      (refused.error, refused.challenge),
      (SsoError.unauthenticated, 'ch-3'),
    );
  });

  test('the app link the app started with is its opened return, and not an '
      'arrival', () async {
    final first = Uri.parse('dalbang://sso#code=old&sso_challenge=ch');
    final links = StreamController<Uri>.broadcast(sync: true);
    final returns = LinkSsoReturns(() async => first, links.stream);
    final arrived = <SsoResult>[];
    returns.arrivals.listen(arrived.add);

    expect(((await returns.opened())! as SsoGranted).code, 'old');
    links
      ..add(first)
      ..add(Uri.parse('https://elsewhere.test/'))
      ..add(Uri.parse('dalbang://sso#code=new&sso_challenge=ch'));
    await pumpEventQueue();

    expect(arrived.map((r) => (r as SsoGranted).code), ['new']);
  });
}
