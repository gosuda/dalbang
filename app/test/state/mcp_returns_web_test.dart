@TestOn('browser')
library;

import 'dart:async';
import 'dart:js_interop';

import 'package:dalbang/state/mcp_returns.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:web/web.dart' as web;

/// land posts the return with state the way the landing page of a web
/// sign-in or link does, on a channel of its own named name.
void land(String state, {String name = 'dalbang-mcp-sign-in'}) {
  web.BroadcastChannel(name)
    ..postMessage('{"state":"$state","handoff":"h"}'.toJS)
    ..close();
}

/// next is the state of the next return a new listener hears, after a
/// return of posted on the channel name.
Future<(String, McpReturnKind)> next(
  Stream<McpReturn> returns,
  String posted, {
  String name = 'dalbang-mcp-sign-in',
}) {
  final heard = returns.first.timeout(const Duration(seconds: 10));
  land(posted, name: name);
  return heard.then((r) => (r.state, r.kind));
}

void main() {
  test('the returns of X links are heard on their own channel', () async {
    final returns = platformMcpReturns();

    expect(await next(returns, 'x1', name: 'dalbang-x-link'), (
      'x1',
      McpReturnKind.xLink,
    ));
    expect(await next(returns, 's1'), ('s1', McpReturnKind.mcpSignIn));
  });

  test('a shell after a sign-out hears returns on the same stream', () async {
    final returns = platformMcpReturns();

    expect(await next(returns, 's1'), ('s1', McpReturnKind.mcpSignIn));
    expect(await next(returns, 's2'), ('s2', McpReturnKind.mcpSignIn));
  });

  test(
    'a return posted while nothing listens reaches no later listener',
    () async {
      final returns = platformMcpReturns();
      await returns.listen((_) {}).cancel();
      land('s1');
      await Future<void>.delayed(const Duration(milliseconds: 200));

      expect(await next(returns, 's2'), ('s2', McpReturnKind.mcpSignIn));
    },
  );
}
