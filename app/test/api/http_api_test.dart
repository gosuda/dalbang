import 'dart:async';
import 'dart:convert';
import 'dart:io';
import 'dart:typed_data';

import 'package:dalbang/api/api.dart';
import 'package:dalbang/api/http_api.dart';
import 'package:flutter_test/flutter_test.dart';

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
    final text = socket ? '' : await utf8.decodeStream(request);
    await route(request, text.isEmpty ? null : jsonDecode(text));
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

/// signedIn signs in as access-1 / refresh-1.
Future<Api> signedIn(TestServer server) async {
  server.routes['POST /v1/sessions'] = (r, _) => answer(r, 201, session(1));
  return const HttpGateway().signIn(
    server.uri,
    email: 'ada@example.com',
    password: 'pw',
  );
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
      api.decide('ap-1', Verdict.allowOnce),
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
}
