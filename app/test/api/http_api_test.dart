import 'dart:async';
import 'dart:convert';
import 'dart:io';
import 'dart:typed_data';

import 'package:dalbang/api/api.dart';
import 'package:dalbang/api/http_api.dart';
import 'package:dalbang/api/session_keep.dart';
import 'package:flutter_test/flutter_test.dart';

import '../fakes.dart' show MemoryKeep;

/// A dalbang server on a loopback port that answers as docs/api.md says,
/// with the routes each test gives it.
final class TestServer {
  TestServer._(this._server);

  static Future<TestServer> start() async {
    final server = TestServer._(
      await HttpServer.bind(InternetAddress.loopbackIPv4, 0),
    );
    server._server.listen(server._serve);
    return server;
  }

  final HttpServer _server;
  final routes =
      <String, Future<void> Function(HttpRequest request, Object? body)>{};
  final seen = <String>[];

  Uri get uri => Uri.parse('http://127.0.0.1:${_server.port}/');

  Future<void> close() => _server.close(force: true);

  Future<void> _serve(HttpRequest request) async {
    final key = '${request.method} ${request.uri.path}';
    seen.add('$key ${request.headers.value('authorization') ?? '-'}');
    final route = routes[key];
    // A browser cannot set headers on a WebSocket, so the server takes a
    // request without Dalbang-Api; the client sends it on every other one.
    final socket = WebSocketTransformer.isUpgradeRequest(request);
    if (route == null ||
        !socket && request.headers.value('dalbang-api') != '1') {
      await answer(request, 404, {'code': 'not_found', 'message': 'not found'});
      return;
    }
    final bytes = socket
        ? const <int>[]
        : await request.fold<List<int>>([], (all, chunk) => all..addAll(chunk));
    // A JSON body arrives decoded; any other body as its bytes.
    final Object? body = bytes.isEmpty
        ? null
        : request.headers.contentType?.mimeType == 'application/json'
        ? jsonDecode(utf8.decode(bytes))
        : bytes;
    await route(request, body);
  }
}

Future<void> answer(HttpRequest request, int status, Object? body) async {
  request.response.statusCode = status;
  if (body != null) {
    request.response.headers.contentType = ContentType.json;
    request.response.write(jsonEncode(body));
  }
  await request.response.close();
}

Map<String, Object?> session(int n) => {
  'access_token': 'access-$n',
  'access_expires_at': '2026-12-08T10:30:00Z',
  'refresh_token': 'refresh-$n',
  'refresh_expires_at': '2027-01-07T09:30:00Z',
};

final expired = {'code': 'expired', 'message': 'expired'};

/// signedIn signs in as access-1 / refresh-1, through gateway.
Future<Api> signedIn(
  TestServer server, {
  HttpGateway gateway = const HttpGateway(),
}) async {
  server.routes['POST /v1/sessions'] = (r, _) => answer(r, 201, session(1));
  return gateway.signIn(server.uri, email: 'ada@example.com', password: 'pw');
}

/// Answers on access-n with body, and refuses every other token as expired.
Future<void> Function(HttpRequest, Object?) onToken(int n, Object body) =>
    (r, _) => r.headers.value('authorization') == 'Bearer access-$n'
    ? answer(r, 200, body)
    : answer(r, 410, expired);

Map<String, Object?> eventFrame(
  int seq,
  String kind,
  Map<String, Object?> payload,
) => {
  'type': 'event',
  'seq': seq,
  'id': 'evt-$seq',
  'kind': kind,
  'kind_version': 1,
  'time': '2026-12-08T09:30:00Z',
  'payload': payload,
};

void main() {
  late TestServer server;

  setUp(() async => server = await TestServer.start());
  tearDown(() => server.close());

  test(
    'sign-in sends the credentials and later calls carry its access token',
    () async {
      Object? credentials;
      server.routes['POST /v1/sessions'] = (r, body) {
        credentials = body;
        return answer(r, 201, session(1));
      };
      server.routes['GET /v1/bots'] = onToken(1, {
        'bots': [
          {
            'id': 'bot-1',
            'owner': 'acc-1',
            'name': 'Scout',
            'model': {'provider': 'xai', 'id': 'grok-5'},
            'instructions': '',
            'status': 'archived',
            'created_at': '2026-12-08T09:30:00Z',
          },
        ],
      });

      final api = await const HttpGateway().signIn(
        server.uri,
        email: 'ada@example.com',
        password: 'pw',
      );
      final bots = await api.bots();

      expect(credentials, {'email': 'ada@example.com', 'password': 'pw'});
      expect(bots.single.id, 'bot-1');
      expect(bots.single.model, const ModelRef('xai', 'grok-5'));
      expect(bots.single.status, BotStatus.archived);
      expect(server.seen.last, 'GET /v1/bots Bearer access-1');
    },
  );

  test(
    'errors follow the error contract, and an unknown code reads as internal',
    () async {
      final api = await signedIn(server);
      server.routes['POST /v1/bots'] = (r, _) => answer(r, 400, {
        'code': 'invalid',
        'message': 'must not be blank',
        'field': 'name',
        'request_id': 'req-1',
      });
      server.routes['GET /v1/models'] = (r, _) =>
          answer(r, 418, {'code': 'teapot', 'message': 'short and stout'});
      server.routes['POST /v1/tasks/t%2F1/stop'] = (r, _) async {
        r.response.statusCode = 502;
        r.response.write('<html>bad gateway</html>');
        await r.response.close();
      };

      final settings = BotSettings(
        name: ' ',
        model: const ModelRef('xai', 'grok-5'),
        instructions: '',
      );
      await expectLater(
        api.createBot(settings),
        throwsA(
          isA<ApiException>()
              .having((e) => e.code, 'code', ErrorCode.invalid)
              .having((e) => e.field, 'field', 'name'),
        ),
      );
      await expectLater(
        api.models(),
        throwsA(
          isA<ApiException>().having((e) => e.code, 'code', ErrorCode.internal),
        ),
      );
      await expectLater(
        api.stopTask('t/1'),
        throwsA(
          isA<ApiException>().having((e) => e.code, 'code', ErrorCode.internal),
        ),
      );
    },
  );

  test(
    'concurrent calls that find the access token expired refresh it once',
    () async {
      final api = await signedIn(server);
      final refreshes = <Object?>[];
      final reused = Completer<void>();
      server.routes['POST /v1/sessions/refresh'] = (r, body) async {
        refreshes.add(body);
        if (refreshes.length > 1) {
          // A refresh token used twice revokes the session.
          reused.complete();
          return answer(r, 401, {
            'code': 'unauthenticated',
            'message': 'reused',
          });
        }
        return answer(r, 200, session(2));
      };
      server.routes['GET /v1/bots'] = onToken(2, {'bots': <Object?>[]});
      server.routes['GET /v1/models'] = onToken(2, {
        'models': [
          {
            'model': {'provider': 'anthropic', 'id': 'claude-opus-5-5'},
            'image_input': true,
            'computer': true,
            'search': {'web': true, 'x': false},
          },
        ],
      });

      final (bots, models) = await (api.bots(), api.models()).wait;
      await api.bots();

      expect(bots, isEmpty);
      expect(models, [const ModelRef('anthropic', 'claude-opus-5-5')]);
      expect(refreshes, [
        {'refresh_token': 'refresh-1'},
      ]);
      expect(reused.isCompleted, isFalse);
      expect(server.seen.last, 'GET /v1/bots Bearer access-2');
    },
  );

  test(
    'the event stream resumes after the last event it saw, across a drop',
    () async {
      final api = await signedIn(server);
      final afters = <String?>[];
      final auths = <Object?>[];
      server.routes['GET /v1/bots/bot-1/events'] = (r, _) async {
        final after = r.uri.queryParameters['after'];
        final socket = await WebSocketTransformer.upgrade(r);
        final auth = jsonDecode(await socket.first as String);
        afters.add(after);
        auths.add(auth);
        if (afters.length == 1) {
          socket
            ..add(
              jsonEncode(
                eventFrame(1, 'message.posted', {
                  'task_id': 'task-1',
                  'from': 'user',
                  'text': 'hi',
                }),
              ),
            )
            // A kind the client does not render still moves the resume point.
            ..add(
              jsonEncode(eventFrame(2, 'usage.recorded', {'bot_id': 'bot-1'})),
            );
          await socket.close(1001);
        } else {
          socket.add(
            jsonEncode(
              eventFrame(3, 'task.state_changed', {
                'task_id': 'task-1',
                'from': 'idle',
                'to': 'thinking',
              }),
            ),
          );
        }
      };

      final events = await api.watchBot('bot-1').take(2).toList();

      expect(events.map((e) => e.seq), [1, 3]);
      expect(
        events[0].payload,
        isA<MessagePosted>().having((p) => p.text, 'text', 'hi'),
      );
      expect(
        events[1].payload,
        isA<TaskStateChanged>().having((p) => p.to, 'to', TaskState.thinking),
      );
      expect(afters, ['0', '2']);
      expect(auths, [
        {'type': 'auth', 'access_token': 'access-1'},
        {'type': 'auth', 'access_token': 'access-1'},
      ]);
    },
  );

  test('the event stream refreshes a refused access token and ends when the bot is gone', () async {
    final api = await signedIn(server);
    server.routes['POST /v1/sessions/refresh'] = (r, _) =>
        answer(r, 200, session(2));
    final tokens = <Object?>[];
    server.routes['GET /v1/bots/bot-1/events'] = (r, _) async {
      final socket = await WebSocketTransformer.upgrade(r);
      final auth =
          jsonDecode(await socket.first as String) as Map<String, Object?>;
      tokens.add(auth['access_token']);
      final error = auth['access_token'] == 'access-1'
          ? {
              'type': 'error',
              'reply_to': 'auth',
              'code': 'expired',
              'message': 'expired',
            }
          : {'type': 'error', 'code': 'not_found', 'message': 'not found'};
      socket.add(jsonEncode(error));
      await socket.close(1008);
    };

    await expectLater(
      api.watchBot('bot-1'),
      emitsError(
        isA<ApiException>().having((e) => e.code, 'code', ErrorCode.notFound),
      ),
    );
    expect(tokens, ['access-1', 'access-2']);
  });

  test(
    'an event that breaks the seq order ends the stream with a protocol error',
    () async {
      final api = await signedIn(server);
      server.routes['GET /v1/bots/bot-1/events'] = (r, _) async {
        final socket = await WebSocketTransformer.upgrade(r);
        await socket.first;
        final posted = {'task_id': 'task-1', 'from': 'assistant', 'text': 'x'};
        socket
          ..add(jsonEncode(eventFrame(2, 'message.posted', posted)))
          ..add(jsonEncode(eventFrame(2, 'message.posted', posted)));
      };

      await expectLater(
        api.watchBot('bot-1'),
        emitsInOrder([isA<BotEvent>(), emitsError(isA<ProtocolException>())]),
      );
    },
  );

  test(
    'the screen socket decodes tiles and frames, and sends messages as JSON',
    () async {
      final api = await signedIn(server);
      final received = <Object?>[];
      final done = Completer<void>();
      server.routes['GET /v1/computer/screen'] = (r, _) async {
        final socket = await WebSocketTransformer.upgrade(r);
        socket.listen((m) {
          received.add(jsonDecode(m as String));
          if (received.length == 1) {
            socket
              ..add(
                jsonEncode({'type': 'resize', 'width': 1280, 'height': 800}),
              )
              ..add(
                Uint8List.fromList([
                  2,
                  0x01,
                  0x02,
                  0x00,
                  0x10,
                  0x00,
                  0x03,
                  0x00,
                  0x04,
                  0xff,
                  0xd8,
                ]),
              )
              ..add(
                jsonEncode({
                  'type': 'lease',
                  'held': true,
                  'expires_at': '2026-12-08T09:30:15Z',
                }),
              );
          }
          if (received.length == 3) {
            done.complete();
          }
        });
      };

      final link = api.openScreen();
      final frames = StreamIterator(link.frames);
      expect(await frames.moveNext(), isTrue);
      expect(
        frames.current,
        isA<ScreenResize>().having((f) => (f.width, f.height), 'size', (
          1280,
          800,
        )),
      );
      expect(await frames.moveNext(), isTrue);
      final tile = frames.current as ScreenTile;
      expect(
        (tile.codec, tile.x, tile.y, tile.width, tile.height),
        (TileCodec.jpeg, 258, 16, 3, 4),
      );
      expect(tile.image, [0xff, 0xd8]);
      expect(await frames.moveNext(), isTrue);
      expect(
        frames.current,
        isA<LeaseFrame>().having(
          (f) => f.expiresAt,
          'expires',
          DateTime.utc(2026, 12, 8, 9, 30, 15),
        ),
      );

      link
        ..send(const KeyInput(0xff0d, down: true))
        ..send(const TypedText('안녕하세요'));
      await done.future;
      await link.close();

      expect(received, [
        {'type': 'auth', 'access_token': 'access-1'},
        {'type': 'key', 'keysym': 0xff0d, 'down': true},
        {'type': 'text', 'text': '안녕하세요'},
      ]);
    },
  );

  test('a sign-out the server cannot take leaves the session usable', () async {
    final api = await signedIn(server);
    server.routes['GET /v1/bots'] = onToken(1, {'bots': <Object?>[]});
    server.routes['DELETE /v1/sessions/current'] = (r, _) =>
        answer(r, 503, {'code': 'unavailable', 'message': 'shutting down'});
    await expectLater(
      api.signOut(),
      throwsA(
        isA<ApiException>().having(
          (e) => e.code,
          'code',
          ErrorCode.unavailable,
        ),
      ),
    );
    expect(await api.bots(), isEmpty);

    // A session that has ended already counts as signed out.
    server.routes['DELETE /v1/sessions/current'] = (r, _) =>
        answer(r, 401, {'code': 'unauthenticated', 'message': 'revoked'});
    await api.signOut();
  });

  test('a call sent with a token another call rotated away goes again with the new one', () async {
    final api = await signedIn(server);
    final rotated = Completer<void>();
    server.routes['POST /v1/sessions/refresh'] = (r, _) async {
      await answer(r, 200, session(2));
      rotated.complete();
    };
    server.routes['GET /v1/models'] = onToken(2, {'models': <Object?>[]});
    // The server forgets a rotated-away access token, so it refuses it as
    // unknown rather than expired.
    server.routes['GET /v1/bots'] = (r, _) async {
      if (r.headers.value('authorization') == 'Bearer access-2') {
        return answer(r, 200, {'bots': <Object?>[]});
      }
      await rotated.future;
      return answer(r, 401, {'code': 'unauthenticated', 'message': 'unknown'});
    };

    final (bots, models) = await (api.bots(), api.models()).wait;

    expect(bots, isEmpty);
    expect(models, isEmpty);
    expect(server.seen.last, 'GET /v1/bots Bearer access-2');
  });

  test('the event stream goes again when its token was rotated away during the handshake', () async {
    final api = await signedIn(server);
    final rotated = Completer<void>();
    server.routes['POST /v1/sessions/refresh'] = (r, _) async {
      await answer(r, 200, session(2));
      rotated.complete();
    };
    server.routes['GET /v1/models'] = onToken(2, {'models': <Object?>[]});
    final tokens = <Object?>[];
    server.routes['GET /v1/bots/bot-1/events'] = (r, _) async {
      final socket = await WebSocketTransformer.upgrade(r);
      final auth =
          jsonDecode(await socket.first as String) as Map<String, Object?>;
      tokens.add(auth['access_token']);
      if (auth['access_token'] == 'access-1') {
        await rotated.future;
        socket.add(
          jsonEncode({
            'type': 'error',
            'reply_to': 'auth',
            'code': 'unauthenticated',
            'message': 'unknown',
          }),
        );
        await socket.close(1008);
        return;
      }
      socket.add(
        jsonEncode(
          eventFrame(1, 'message.posted', {
            'task_id': 'task-1',
            'from': 'user',
            'text': 'hi',
          }),
        ),
      );
    };

    final first = api.watchBot('bot-1').first;
    await api.models();

    expect((await first).seq, 1);
    expect(tokens, ['access-1', 'access-2']);
  });

  test('the screen socket goes again when its token was rotated away during the handshake', () async {
    final api = await signedIn(server);
    final rotated = Completer<void>();
    server.routes['POST /v1/sessions/refresh'] = (r, _) async {
      await answer(r, 200, session(2));
      rotated.complete();
    };
    server.routes['GET /v1/models'] = onToken(2, {'models': <Object?>[]});
    final tokens = <Object?>[];
    server.routes['GET /v1/computer/screen'] = (r, _) async {
      final socket = await WebSocketTransformer.upgrade(r);
      final auth =
          jsonDecode(await socket.first as String) as Map<String, Object?>;
      tokens.add(auth['access_token']);
      if (auth['access_token'] == 'access-1') {
        await rotated.future;
        socket.add(
          jsonEncode({
            'type': 'error',
            'reply_to': 'auth',
            'code': 'unauthenticated',
            'message': 'unknown',
          }),
        );
      } else {
        socket.add(jsonEncode({'type': 'resize', 'width': 8, 'height': 6}));
      }
      await socket.close(1000);
    };

    final frames = api.openScreen().frames.toList();
    await api.models();

    expect((await frames).single, isA<ScreenResize>());
    expect(tokens, ['access-1', 'access-2']);
  });

  test('a watch cancelled while it connects closes the socket', () async {
    final api = await signedIn(server);
    var open = 0;
    server.routes['GET /v1/bots/bot-1/events'] = (r, _) async {
      await Future<void>.delayed(const Duration(milliseconds: 500));
      final socket = await WebSocketTransformer.upgrade(r);
      open++;
      socket.listen(null, onDone: () => open--);
    };

    final watch = api.watchBot('bot-1').listen(null);
    await Future<void>.delayed(const Duration(milliseconds: 100));
    await watch.cancel();
    await Future<void>.delayed(const Duration(seconds: 2));

    expect(open, 0);
  });

  test('a session past its refresh expiry signs out', () async {
    final api = await signedIn(server);
    server.routes['DELETE /v1/sessions/current'] = (r, _) =>
        answer(r, 410, expired);
    server.routes['POST /v1/sessions/refresh'] = (r, _) =>
        answer(r, 410, expired);

    await api.signOut();
  });

  test('a lapsed card answers expired once the token is refreshed', () async {
    final api = await signedIn(server);
    var refreshes = 0;
    server.routes['POST /v1/sessions/refresh'] = (r, _) {
      refreshes++;
      return answer(r, 200, session(2));
    };
    server.routes['POST /v1/approvals/ap-1/decision'] = (r, _) =>
        answer(r, 410, expired);

    await expectLater(
      api.decide('ap-1', const AllowOnce()),
      throwsA(
        isA<ApiException>().having((e) => e.code, 'code', ErrorCode.expired),
      ),
    );
    expect(refreshes, 1);
    expect(server.seen.where((s) => s.startsWith('POST /v1/approvals')), [
      'POST /v1/approvals/ap-1/decision Bearer access-1',
      'POST /v1/approvals/ap-1/decision Bearer access-2',
    ]);
  });

  test('the screen socket refreshes a refused access token once', () async {
    final api = await signedIn(server);
    server.routes['POST /v1/sessions/refresh'] = (r, _) =>
        answer(r, 200, session(2));
    final tokens = <Object?>[];
    server.routes['GET /v1/computer/screen'] = (r, _) async {
      final socket = await WebSocketTransformer.upgrade(r);
      final auth =
          jsonDecode(await socket.first as String) as Map<String, Object?>;
      tokens.add(auth['access_token']);
      socket.add(
        jsonEncode({
          'type': 'error',
          'reply_to': 'auth',
          'code': 'expired',
          'message': 'expired',
        }),
      );
      await socket.close(1008);
    };

    final frames = await api.openScreen().frames.toList();

    // The second refusal is passed on, and the socket is not opened again.
    expect(tokens, ['access-1', 'access-2']);
    expect(
      frames.single,
      isA<ErrorFrame>().having((f) => f.error.code, 'code', ErrorCode.expired),
    );
  });

  test('times keep their fraction, up to nanoseconds, and must be UTC', () {
    final card =
        decodeEventPayload(
              'approval.requested',
              1,
              JsonObject({
                'approval_id': 'ap-1',
                'task_id': 'task-1',
                'call_id': 'call-1',
                'tool': 'browser',
                'digest': 'd' * 64,
                'action': 'Submit',
                'target': 'shop.example',
                'expires_at': '2026-12-08T09:30:15.123456789Z',
              }),
            )!
            as ApprovalRequested;
    expect(card.expiresAt, DateTime.utc(2026, 12, 8, 9, 30, 15, 123, 456));

    final local = JsonObject({'at': '2026-12-08T09:30:15'});
    expect(() => local.time('at'), throwsA(isA<ProtocolException>()));
  });

  test('cards and decisions decode at version 2, a card without expiry', () {
    final card =
        decodeEventPayload(
              'approval.requested',
              2,
              JsonObject({
                'approval_id': 'ap-1',
                'task_id': 'task-1',
                'call_id': 'call-1',
                'tool': 'browser',
                'digest': 'd' * 64,
                'action': 'Submit',
                'target': 'shop.example',
                'taint': 'this turn read outside content',
              }),
            )!
            as ApprovalRequested;
    expect(card.expiresAt, isNull);

    final decided =
        decodeEventPayload(
              'approval.decided',
              2,
              JsonObject({
                'approval_id': 'ap-1',
                'digest': 'd' * 64,
                'verdict': 'always_allow',
                'source': 'person',
                'rule_id': 'rule-1',
              }),
            )!
            as ApprovalDecided;
    expect(decided.verdict, Verdict.alwaysAllow);

    expect(
      decodeEventPayload('message.posted', 2, JsonObject({})),
      isNull,
      reason: 'a version the client does not know is skipped',
    );
  });

  group('GET /v1/server', () {
    for (final (answer_, claimed) in [
      ({'setup_claimed': false}, false),
      ({'setup_claimed': true}, true),
    ]) {
      test('reads setup_claimed $claimed without a session', () async {
        server.routes['GET /v1/server'] = (r, _) => answer(r, 200, answer_);
        expect(await const HttpGateway().setupClaimed(server.uri), claimed);
        expect(server.seen, ['GET /v1/server -']);
      });
    }
  });

  test('always allow sends the verdict with its scope', () async {
    final api = await signedIn(server);
    Object? sent;
    server.routes['POST /v1/approvals/ap%2F1/decision'] = (r, body) {
      sent = body;
      return answer(r, 204, null);
    };
    await api.decide(
      'ap/1',
      const AlwaysAllow(
        RuleScope(
          tool: 'browser',
          effect: Effect.write,
          target: TargetPattern(TargetKind.recipient, '@example.com'),
        ),
      ),
    );
    expect(sent, {
      'verdict': 'always_allow',
      'scope': {
        'tool': 'browser',
        'effect': 'write',
        'target': {'kind': 'recipient', 'value': '@example.com'},
      },
    });
  });

  test('the computer, server status and usage decode as documented', () async {
    final api = await signedIn(server);
    server.routes['POST /v1/computer/wake'] = (r, _) => answer(r, 200, {
      'state': 'ready',
      'since': '2026-12-09T09:30:00Z',
      'detail': 'cold_boot_fallback',
    });
    server.routes['POST /v1/computer/recover'] = (r, _) => answer(r, 200, {
      'state': 'failed',
      'since': '2026-12-09T09:30:00Z',
      'failure': {'cause': 'running', 'fix': 'free disk'},
    });
    server.routes['GET /v1/server/status'] = (r, _) => answer(r, 200, {
      'voice': 'available',
      'realtime': 'available',
      'disk': 'nearly_full',
      'push': 'available',
      'push_key': 'BPushKey',
      'email': 'unavailable',
    });
    server.routes['GET /v1/usage'] = (r, _) => answer(r, 200, {
      'from': '2026-12-01T00:00:00Z',
      'to': '2027-01-01T00:00:00Z',
      'tokens': {'input': 120450, 'cached_input': 110000, 'output': 8120},
      'budget': 5000000,
      'reached': true,
    });

    final woke = await api.wake();
    expect((woke.state, woke.coldBootFallback), (ComputerState.ready, true));
    final failed = await api.recover();
    expect(failed.failure!.cause, FailureCause.running);
    expect(failed.failure!.fix, 'free disk');
    final status = await api.serverStatus();
    expect(
      (status.voice, status.diskNearlyFull),
      (VoiceSupport.realtime, true),
    );
    expect(
      (status.pushKey, status.email),
      ('BPushKey', EmailState.unavailable),
    );
    final usage = await api.usage();
    expect(
      (usage.input, usage.cachedInput, usage.output),
      (120450, 110000, 8120),
    );
    expect((usage.budget, usage.reached), (5000000, true));
  });

  test('rules list, create, update and delete on their routes', () async {
    final api = await signedIn(server);
    final bodies = <String, Object?>{};
    Map<String, Object?> rule(String id, Object? body) => {
      'id': id,
      ...(body! as Map<String, Object?>),
    };
    server.routes['GET /v1/rules'] = (r, _) => answer(r, 200, {
      'rules': [
        {
          'id': 'b1',
          'kind': 'ask_first',
          'scope': {'effect': 'gated'},
          'builtin': true,
        },
      ],
    });
    server.routes['POST /v1/rules'] = (r, body) {
      bodies['create'] = body;
      return answer(r, 201, rule('r1', body));
    };
    server.routes['PUT /v1/rules/r1'] = (r, body) {
      bodies['update'] = body;
      return answer(r, 200, rule('r1', body));
    };
    server.routes['DELETE /v1/rules/r1'] = (r, _) => answer(r, 204, null);

    final builtin = (await api.rules()).single;
    expect((builtin.builtin, builtin.kind), (true, RuleKind.askFirst));
    expect(builtin.scope, const RuleScope(effect: Effect.gated));
    final made = await api.createRule(
      RuleKind.allow,
      const RuleScope(target: TargetPattern(TargetKind.path, '/workspace')),
    );
    expect(made.builtin, isFalse);
    await api.updateRule(
      'r1',
      RuleKind.askFirst,
      const RuleScope(tool: 'shell'),
    );
    await api.deleteRule('r1');
    expect(bodies, {
      'create': {
        'kind': 'allow',
        'scope': {
          'target': {'kind': 'path', 'value': '/workspace'},
        },
      },
      'update': {
        'kind': 'ask_first',
        'scope': {'tool': 'shell'},
      },
    });
  });

  test(
    'vault values go out on create, and items come back without them',
    () async {
      final api = await signedIn(server);
      Object? sent;
      server.routes['POST /v1/vault/items'] = (r, body) {
        sent = body;
        return answer(r, 201, {
          'id': 'i1',
          'name': 'Deploy key',
          'kind': 'command_variable',
          'env_name': 'DEPLOY_KEY',
          'created_at': '2026-12-09T09:30:00Z',
          'updated_at': '2026-12-09T09:30:00Z',
        });
      };
      server.routes['POST /v1/secure-forms/f1/answer'] = (r, body) {
        sent = body;
        return answer(r, 201, {
          'id': 'i2',
          'name': 'Shop login',
          'kind': 'login',
          'origins': ['https://shop.example.com'],
          'username': 'ada',
          'created_at': '2026-12-09T09:30:00Z',
          'updated_at': '2026-12-09T09:30:00Z',
        });
      };
      server.routes['POST /v1/secure-forms/f2/decline'] = (r, _) =>
          answer(r, 204, null);
      final value = 'v${DateTime.now().microsecondsSinceEpoch}';

      final item = await api.createVaultItem(
        VaultItemInput(
          name: 'Deploy key',
          kind: VaultKind.commandVariable,
          envName: 'DEPLOY_KEY',
          values: {'value': Secret(value)},
        ),
      );
      expect(sent, {
        'name': 'Deploy key',
        'kind': 'command_variable',
        'env_name': 'DEPLOY_KEY',
        'values': {'value': value},
      });
      expect(item.envName, 'DEPLOY_KEY');

      final answered = await api.answerForm(
        'f1',
        FormAnswer(
          username: 'ada',
          values: {'password': Secret(value)},
          save: true,
        ),
      );
      expect(sent, {
        'username': 'ada',
        'values': {'password': value},
        'save': true,
      });
      expect(answered.username, 'ada');
      await api.declineForm('f2');
    },
  );

  test('an MCP question is answered with its action, and content only '
      'with a form\'s accept', () async {
    final api = await signedIn(server);
    final sent = <Object?>[];
    server.routes['POST /v1/mcp-elicitations/e1/answer'] = (r, body) {
      sent.add(body);
      return answer(r, 204, null);
    };

    await api.answerMcpElicitation(
      'e1',
      McpAnswerAction.accept,
      content: {'repo': 'gosuda/dalbang'},
    );
    await api.answerMcpElicitation('e1', McpAnswerAction.decline);
    expect(sent, [
      {
        'action': 'accept',
        'content': {'repo': 'gosuda/dalbang'},
      },
      {'action': 'decline'},
    ]);
  });

  test('files list by path, and their content moves as bytes', () async {
    final api = await signedIn(server);
    final paths = <String?>[];
    Object? uploaded;
    String? uploadType;
    server.routes['GET /v1/computer/files'] = (r, _) {
      paths.add(r.uri.queryParameters['path']);
      return answer(r, 200, {
        'entries': [
          {
            'path': '/workspace/보고서.md',
            'kind': 'file',
            'size': 3,
            'mod_time': '2026-12-09T09:30:00Z',
          },
        ],
      });
    };
    server.routes['GET /v1/computer/files/content'] = (r, _) async {
      paths.add(r.uri.queryParameters['path']);
      r.response.headers.contentType = ContentType.binary;
      r.response.add([0, 159, 255]);
      await r.response.close();
    };
    server.routes['PUT /v1/computer/files/content'] = (r, body) {
      paths.add(r.uri.queryParameters['path']);
      uploaded = body;
      uploadType = r.headers.contentType?.mimeType;
      return answer(r, 200, {
        'path': '/workspace/up.bin',
        'kind': 'file',
        'size': 2,
        'mod_time': '2026-12-09T09:30:00Z',
      });
    };

    final entries = await api.listFiles('/workspace');
    expect(entries.single.name, '보고서.md');
    expect(await api.download('/workspace/보고서.md'), [0, 159, 255]);
    final put = await api.upload(
      '/workspace/up.bin',
      Uint8List.fromList([7, 0]),
    );
    expect(put.size, 2);
    expect(uploaded, [7, 0]);
    expect(uploadType, 'application/octet-stream');
    expect(paths, ['/workspace', '/workspace/보고서.md', '/workspace/up.bin']);
  });

  test('an acknowledgement, a push subscription and an app code go to their '
      'routes with only their documented fields', () async {
    final api = await signedIn(server);
    final bodies = <String, Object?>{};
    server.routes['POST /v1/attentions/att%201/acknowledge'] = (r, body) {
      bodies['acknowledge'] = body;
      return answer(r, 204, null);
    };
    server.routes['POST /v1/push-subscriptions'] = (r, body) {
      bodies['push'] = body;
      return answer(r, 201, {
        'id': 'sub-1',
        'created_at': '2026-12-10T09:00:00Z',
      });
    };
    server.routes['POST /v1/app-sign-in/codes'] = (r, body) {
      bodies['code'] = body;
      return answer(r, 201, {'code': 'c-1'});
    };

    await api.acknowledgeAttention('att 1');
    await api.subscribePush(
      PushSubscriptionInput(
        endpoint: Uri.parse('https://push.example/s/1'),
        p256dh: 'BP256',
        auth: 'AUTH',
      ),
    );
    final code = await api.createAppCode(
      AppRedirect.scheme,
      'E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM',
    );

    expect(code, 'c-1');
    expect(bodies, {
      'acknowledge': null,
      'push': {
        'endpoint': 'https://push.example/s/1',
        'keys': {'p256dh': 'BP256', 'auth': 'AUTH'},
      },
      'code': {
        'redirect_uri': 'org.gosuda.dalbang:/oauth/callback',
        'code_challenge': 'E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM',
      },
    });
    expect(server.seen.where((s) => s.contains('/v1/attentions/')), [
      'POST /v1/attentions/att%201/acknowledge Bearer access-1',
    ]);
  });

  group('a native build keeps its session', () {
    late MemoryKeep keep;
    late HttpGateway gateway;

    setUp(() {
      keep = MemoryKeep();
      gateway = HttpGateway(keep: keep);
    });

    Future<Api> signIn() {
      server.routes['POST /v1/sessions'] = (r, _) => answer(r, 201, session(1));
      return gateway.signIn(
        server.uri,
        email: 'ada@example.com',
        password: 'pw',
      );
    }

    /// refuses answers every refresh as the server answers a dead token.
    void refuses(int status, String code) =>
        server.routes['POST /v1/sessions/refresh'] = (r, _) =>
            answer(r, status, {'code': code, 'message': 'no'});

    test(
      'each way to sign in keeps the refresh token with its server',
      () async {
        server.routes['POST /v1/setup'] = (r, _) => answer(r, 201, session(1));
        server.routes['POST /v1/invites/accept'] = (r, _) =>
            answer(r, 201, session(1));
        server.routes['POST /v1/app-sign-in/token'] = (r, _) =>
            answer(r, 200, session(1));
        final ways = <Future<Api> Function()>[
          signIn,
          () => gateway.setUp(
            server.uri,
            token: 't',
            email: 'ada@example.com',
            name: 'Ada',
            password: 'pw',
          ),
          () => gateway.acceptInvite(
            server.uri,
            code: 'c',
            email: 'ada@example.com',
            name: 'Ada',
            password: 'pw',
          ),
          () => gateway.exchangeAppCode(
            server.uri,
            const AppCode(
              code: 'c',
              verifier: 'v',
              redirect: AppRedirect.scheme,
            ),
          ),
        ];
        for (final way in ways) {
          keep.kept = null;
          await way();
          expect(keep.kept?.server, server.uri);
          expect(keep.kept?.refreshToken, 'refresh-1');
        }
      },
    );

    test('each refresh keeps the next refresh token', () async {
      final api = await signIn();
      server.routes['POST /v1/sessions/refresh'] = (r, _) =>
          answer(r, 200, session(2));
      server.routes['GET /v1/bots'] = onToken(2, {'bots': <Object?>[]});

      await api.bots();

      expect(keep.kept?.refreshToken, 'refresh-2');
    });

    test('the next refresh token is kept before any call uses the new '
        'session', () async {
      final api = await signIn();
      final release = Completer<void>();
      keep.saving = release.future;
      server.routes['POST /v1/sessions/refresh'] = (r, _) =>
          answer(r, 200, session(2));
      server.routes['GET /v1/bots'] = onToken(2, {'bots': <Object?>[]});
      server.routes['GET /v1/models'] = onToken(2, {'models': <Object?>[]});

      // The refresh is answered, and its save waits on the slow keychain.
      final bots = api.bots();
      await Future<void>.delayed(const Duration(milliseconds: 200));
      final models = api.models();
      await Future<void>.delayed(const Duration(milliseconds: 200));

      expect(keep.kept?.refreshToken, 'refresh-1');
      expect(server.seen.where((s) => s.endsWith('Bearer access-2')), isEmpty);

      release.complete();
      await (bots, models).wait;

      expect(keep.kept?.refreshToken, 'refresh-2');
    });

    test(
      'signing out forgets it, also when the session ended already',
      () async {
        var api = await signIn();
        expect(keep.kept?.refreshToken, 'refresh-1');
        server.routes['DELETE /v1/sessions/current'] = (r, _) =>
            answer(r, 204, null);
        await api.signOut();
        expect(keep.kept, isNull);

        api = await signIn();
        expect(keep.kept?.refreshToken, 'refresh-1');
        server.routes['DELETE /v1/sessions/current'] = (r, _) =>
            answer(r, 401, {'code': 'unauthenticated', 'message': 'revoked'});
        await api.signOut();
        expect(keep.kept, isNull);
      },
    );

    test('a sign-out the server cannot take keeps it, as the session stays '
        'usable', () async {
      final api = await signIn();
      server.routes['DELETE /v1/sessions/current'] = (r, _) =>
          answer(r, 503, {'code': 'unavailable', 'message': 'shutting down'});

      await expectLater(api.signOut(), throwsA(isA<ApiException>()));

      expect(keep.kept?.refreshToken, 'refresh-1');
    });

    test('discarding a session forgets it, unless the device kept another '
        'since, and asks the server to end it', () async {
      server.routes['DELETE /v1/sessions/current'] = (r, _) =>
          answer(r, 204, null);

      var api = await signIn();
      await api.discard();
      expect(keep.kept, isNull);
      expect(
        server.seen,
        contains('DELETE /v1/sessions/current Bearer access-1'),
      );

      api = await signIn();
      keep.kept = KeptSession(server.uri, 'refresh-newer');
      await api.discard();
      expect(keep.kept?.refreshToken, 'refresh-newer');
    });

    test('a discard the server cannot take has forgotten the session '
        'already', () async {
      final api = await signIn();
      server.routes['DELETE /v1/sessions/current'] = (r, _) =>
          answer(r, 503, {'code': 'unavailable', 'message': 'shutting down'});

      await expectLater(api.discard(), throwsA(isA<ApiException>()));

      expect(keep.kept, isNull);
    });

    test('a refresh the server refuses forgets it', () async {
      for (final (status, code) in [
        (401, 'unauthenticated'),
        (410, 'expired'),
      ]) {
        final api = await signIn();
        expect(keep.kept?.refreshToken, 'refresh-1');
        refuses(status, code);
        server.routes['GET /v1/bots'] = (r, _) => answer(r, 410, expired);

        await expectLater(api.bots(), throwsA(isA<ApiException>()));

        expect(keep.kept, isNull, reason: code);
      }
    });

    test('a refresh that fails some other way keeps it', () async {
      final api = await signIn();
      refuses(503, 'unavailable');
      server.routes['GET /v1/bots'] = (r, _) => answer(r, 410, expired);

      await expectLater(api.bots(), throwsA(isA<ApiException>()));

      expect(keep.kept?.refreshToken, 'refresh-1');
    });

    test('restore trades the kept refresh token for a session, and keeps the '
        'next one', () async {
      keep.kept = KeptSession(server.uri, 'refresh-1');
      final refreshes = <Object?>[];
      server.routes['POST /v1/sessions/refresh'] = (r, body) {
        refreshes.add(body);
        return answer(r, 200, session(2));
      };
      server.routes['GET /v1/bots'] = onToken(2, {'bots': <Object?>[]});

      final restored = await gateway.restore();

      expect(restored?.$1, server.uri);
      expect(await restored?.$2.bots(), isEmpty);
      expect(refreshes, [
        {'refresh_token': 'refresh-1'},
      ]);
      expect(keep.kept?.refreshToken, 'refresh-2');
      expect(server.seen.last, 'GET /v1/bots Bearer access-2');
    });

    test('restore asks nothing when the device kept none', () async {
      expect(await gateway.restore(), isNull);
      expect(server.seen, isEmpty);
    });

    test('restore signs nobody in on a session the server refuses, and forgets '
        'it', () async {
      for (final (status, code) in [
        (401, 'unauthenticated'),
        (410, 'expired'),
      ]) {
        keep.kept = KeptSession(server.uri, 'refresh-1');
        refuses(status, code);

        expect(await gateway.restore(), isNull, reason: code);
        expect(keep.kept, isNull, reason: code);
      }
    });

    test('restore that cannot reach the server throws, and keeps the '
        'session for the next launch', () async {
      keep.kept = KeptSession(server.uri, 'refresh-1');
      refuses(503, 'unavailable');
      await expectLater(gateway.restore(), throwsA(isA<ApiException>()));
      expect(keep.kept?.refreshToken, 'refresh-1');

      await server.close();
      await expectLater(gateway.restore(), throwsA(isA<Exception>()));
      expect(keep.kept?.refreshToken, 'refresh-1');
    });

    test('a build without a keep keeps nothing and restores nothing', () async {
      server.routes['POST /v1/sessions'] = (r, _) => answer(r, 201, session(1));
      await const HttpGateway().signIn(
        server.uri,
        email: 'ada@example.com',
        password: 'pw',
      );
      server.seen.clear();

      expect(await const HttpGateway().restore(), isNull);
      expect(server.seen, isEmpty);
    });
  });

  group('the account and its email', () {
    const account = {
      'id': 'acc-1',
      'email': 'ada@example.com',
      'name': 'Ada',
      'role': 'admin',
      'created_at': '2026-12-01T09:30:00Z',
    };

    test('the account is read, and its address changed with the '
        'password', () async {
      final api = await signedIn(server);
      Object? change;
      server.routes['GET /v1/me'] = onToken(1, account);
      server.routes['PUT /v1/me/email'] = (r, body) {
        change = body;
        return answer(r, 200, {...account, 'email': 'ada@lovelace.example'});
      };

      expect((await api.me()).email, 'ada@example.com');
      expect(
        (await api.changeEmail('ada@lovelace.example', 'pw')).email,
        'ada@lovelace.example',
      );
      expect(change, {'email': 'ada@lovelace.example', 'password': 'pw'});
    });

    test('a refused change keeps its code and field', () async {
      final api = await signedIn(server);
      server.routes['PUT /v1/me/email'] = (r, _) => answer(r, 400, {
        'code': 'invalid',
        'message': 'is not this account password',
        'field': 'password',
      });

      await expectLater(
        api.changeEmail('ada@lovelace.example', 'no'),
        throwsA(
          isA<ApiException>().having(
            (e) => (e.code, e.field),
            'code and field',
            (ErrorCode.invalid, 'password'),
          ),
        ),
      );
    });

    test('asking for the link takes a session and no body', () async {
      final api = await signedIn(server);
      Object? sent = 'not called';
      server.routes['POST /v1/email-confirmations'] = (r, body) {
        sent = body;
        return answer(r, 204, null);
      };

      await api.sendEmailConfirmation();

      expect(sent, isNull);
      expect(
        server.seen,
        contains('POST /v1/email-confirmations Bearer access-1'),
      );
    });

    test(
      'following the link needs no session, and answers the address',
      () async {
        Object? sent;
        server.routes['POST /v1/email-confirmations/confirm'] = (r, body) {
          sent = body;
          return answer(r, 200, {'email': 'ada@example.com'});
        };

        expect(
          await const HttpGateway().confirmEmail(server.uri, 'tok-1'),
          'ada@example.com',
        );
        expect(sent, {'token': 'tok-1'});
        expect(server.seen, ['POST /v1/email-confirmations/confirm -']);
      },
    );

    test('a link the server refuses keeps its code', () async {
      for (final (status, code) in [
        (404, 'not_found'),
        (410, 'expired'),
        (409, 'conflict'),
      ]) {
        server.routes['POST /v1/email-confirmations/confirm'] = (r, _) =>
            answer(r, status, {'code': code, 'message': code});

        await expectLater(
          const HttpGateway().confirmEmail(server.uri, 'tok-1'),
          throwsA(
            isA<ApiException>().having(
              (e) => e.code,
              'code',
              ErrorCode.parse(code),
            ),
          ),
          reason: code,
        );
      }
    });
  });
}
