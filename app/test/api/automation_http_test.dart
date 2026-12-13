import 'dart:io';

import 'package:dalbang/api/api.dart';
import 'package:dalbang/api/http_api.dart';
import 'package:flutter_test/flutter_test.dart';

import 'http_api_test.dart' show TestServer, answer, onToken, signedIn;

void main() {
  late TestServer server;

  setUp(() async => server = await TestServer.start());
  tearDown(() => server.close());

  test('a page document is read with the token in its header, never in '
      'its address', () async {
    final api = await signedIn(server);
    server.routes['GET /p/ABCD'] = (r, _) async {
      r.response.headers.contentType = ContentType.html;
      r.response.write('<h1>Report</h1>');
      await r.response.close();
    };

    expect(await api.pageDocument('ABCD'), '<h1>Report</h1>');
    expect(server.seen.last, 'GET /p/ABCD Bearer access-1');
    expect(api.pageAddress('ABCD').toString(), '${server.uri}p/ABCD');
    expect(api.pageAddress('ABCD').query, isEmpty);
  });

  test('a routine update sends its input and reads the keys it made', () async {
    final api = await signedIn(server);
    Object? sent;
    server.routes['PUT /v1/routines/r%2F1'] = (r, body) {
      sent = body;
      return answer(r, 200, {
        'routine': {
          'id': 'r/1',
          'bot_id': 'b',
          'name': 'Hooks',
          'instructions': 'i',
          'triggers': [
            {'id': 't-old', 'kind': 'webhook', 'endpoint': '/v1/hooks/t-old'},
            {'id': 't-new', 'kind': 'webhook', 'endpoint': '/v1/hooks/t-new'},
          ],
          'created_at': '2026-12-09T09:30:00Z',
          'updated_at': '2026-12-09T09:30:00Z',
        },
        'webhook_keys': [
          {'trigger_id': 't-new', 'key': 'k'},
        ],
      });
    };

    final saved = await api.updateRoutine(
      'r/1',
      const RoutineInput(
        name: 'Hooks',
        instructions: 'i',
        paused: false,
        triggers: [
          TriggerInput(WebhookSpec(), id: 't-old'),
          TriggerInput(WebhookSpec()),
        ],
      ),
    );

    expect(sent, {
      'name': 'Hooks',
      'instructions': 'i',
      'paused': false,
      'triggers': [
        {'id': 't-old', 'kind': 'webhook'},
        {'kind': 'webhook'},
      ],
    });
    expect(saved.keys.single.triggerId, 't-new');
  });

  test('runs are asked for with their limit', () async {
    final api = await signedIn(server);
    String? limit;
    server.routes['GET /v1/routines/r/runs'] = (r, _) {
      limit = r.uri.queryParameters['limit'];
      return answer(r, 200, {'runs': <Object?>[]});
    };
    expect(await api.runs('r', limit: 5), isEmpty);
    expect(limit, '5');
  });

  test('a memory decision sends its verdict', () async {
    final api = await signedIn(server);
    Object? sent;
    server.routes['POST /v1/memory/e/decision'] = (r, body) {
      sent = body;
      return answer(r, 409, {'code': 'conflict', 'message': 'decided already'});
    };
    await expectLater(
      api.decideMemory('e', MemoryVerdict.reject),
      throwsA(
        isA<ApiException>().having((e) => e.code, 'code', ErrorCode.conflict),
      ),
    );
    expect(sent, {'verdict': 'reject'});
  });

  test('an MCP connection answers its sign-in address', () async {
    final api = await signedIn(server);
    server.routes['POST /v1/mcp-servers/m/connect'] = onToken(1, {
      'server': {
        'id': 'm',
        'name': 'github',
        'transport': {'kind': 'sse', 'url': 'https://mcp.example.com'},
        'auth': {'kind': 'oauth'},
        'enabled': true,
        'state': 'needs_sign_in',
        'tools': <Object?>[],
      },
      'sign_in_url': 'https://auth.example.com/authorize?state=s',
    });
    final connection = await api.connectMcpServer('m');
    expect(connection.server.state, McpState.needsSignIn);
    expect(connection.signInUrl?.host, 'auth.example.com');
  });

  for (final (gateway, returnTo) in [
    (const HttpGateway(), null),
    (const HttpGateway(returnsToApp: true), 'app'),
  ]) {
    test(
      'a client that returns MCP sign-ins ${returnTo == null ? 'to the web' : 'by a link'} '
      'asks for return_to ${returnTo ?? 'nothing'} when it creates, changes '
      'or connects a server',
      () async {
        final api = await signedIn(server, gateway: gateway);
        final asked = <String>[];
        final created = {
          'server': {
            'id': 'm',
            'name': 'github',
            'transport': {'kind': 'sse', 'url': 'https://mcp.example.com'},
            'auth': {'kind': 'oauth'},
            'enabled': true,
            'state': 'needs_sign_in',
            'tools': <Object?>[],
          },
          'sign_in_url': 'https://auth.example.com/authorize?state=s',
        };
        for (final route in [
          'POST /v1/mcp-servers',
          'PUT /v1/mcp-servers/m',
          'POST /v1/mcp-servers/m/connect',
        ]) {
          final answered = onToken(1, created);
          server.routes[route] = (r, body) {
            asked.add('${r.method} ${r.uri.path}?${r.uri.query}');
            return answered(r, body);
          };
        }
        const input = McpServerInput(
          name: 'github',
          transport: RemoteTransport(RemoteKind.sse, 'https://mcp.example.com'),
          auth: OAuthAuth([]),
          enabled: true,
        );

        await api.createMcpServer(input);
        await api.updateMcpServer('m', input);
        await api.connectMcpServer('m');

        final query = returnTo == null ? '' : 'return_to=$returnTo';
        expect(asked, [
          'POST /v1/mcp-servers?$query',
          'PUT /v1/mcp-servers/m?$query',
          'POST /v1/mcp-servers/m/connect?$query',
        ]);
      },
    );
  }

  test('an MCP sign-in is finished with the state and handoff, under the '
      'session', () async {
    final api = await signedIn(server);
    Object? sent;
    server.routes['POST /v1/mcp/oauth/finish'] = (r, body) {
      sent = body;
      return onToken(1, {
        'server': {
          'id': 'm',
          'name': 'github',
          'transport': {'kind': 'sse', 'url': 'https://mcp.example.com'},
          'auth': {'kind': 'oauth'},
          'enabled': true,
          'state': 'ready',
          'tools': <Object?>[],
        },
      })(r, body);
    };

    final finished = await api.finishMcpSignIn('s1', 'h1');
    expect(finished.state, McpState.ready);
    expect(sent, {'state': 's1', 'handoff': 'h1'});
    expect(server.seen.last, 'POST /v1/mcp/oauth/finish Bearer access-1');
  });

  for (final (gateway, query) in [
    (const HttpGateway(), ''),
    (const HttpGateway(returnsToApp: true), 'return_to=app'),
  ]) {
    test(
      'a client asks for return_to ${query.isEmpty ? 'nothing' : 'app'} when it starts an X link',
      () async {
        final api = await signedIn(server, gateway: gateway);
        String? asked;
        server.routes['POST /v1/bots/b/x-link'] = (r, body) {
          asked = r.uri.query;
          return answer(r, 200, {
            'sign_in_url': 'https://x.com/i/oauth2/authorize?state=s',
          });
        };

        expect(
          await api.linkX('b'),
          Uri.parse('https://x.com/i/oauth2/authorize?state=s'),
        );
        expect(asked, query);
      },
    );
  }
}
