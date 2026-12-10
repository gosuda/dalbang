@TestOn('browser')
library;

import 'dart:async';
import 'dart:js_interop';

import 'package:dalbang/state/mcp_returns.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:web/web.dart' as web;

/// land posts the return of the sign-in with state the way the landing page
/// of a web sign-in does, on a channel of its own.
void land(String state) {
  web.BroadcastChannel('dalbang-mcp-sign-in')
    ..postMessage('{"state":"$state","handoff":"h"}'.toJS)
    ..close();
}

/// next is the state of the next return a new listener hears.
Future<String> next(Stream<McpReturn> returns, String posted) {
  final heard = returns.first.timeout(const Duration(seconds: 10));
  land(posted);
  return heard.then((r) => r.state);
}

void main() {
  test('a shell after a sign-out hears returns on the same stream', () async {
    final returns = platformMcpReturns()!;

    expect(await next(returns, 's1'), 's1');
    expect(await next(returns, 's2'), 's2');
  });

  test(
    'a return posted while nothing listens reaches no later listener',
    () async {
      final returns = platformMcpReturns()!;
      await returns.listen((_) {}).cancel();
      land('s1');
      await Future<void>.delayed(const Duration(milliseconds: 200));

      expect(await next(returns, 's2'), 's2');
    },
  );
}
