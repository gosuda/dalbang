// The API over HTTP and WebSockets, as docs/api.md defines it.
library;

import 'dart:async';
import 'dart:convert';
import 'dart:math';
import 'dart:typed_data';

import 'package:http/http.dart' as http;
import 'package:web_socket_channel/web_socket_channel.dart';

import 'api.dart';

/// The wait before the first reconnect of the events socket; each failed
/// attempt doubles it up to _maxRetryDelay.
const _firstRetryDelay = Duration(seconds: 1);
const _maxRetryDelay = Duration(seconds: 30);

final class HttpGateway implements Gateway {
  const HttpGateway();

  @override
  Future<Api> signIn(
    Uri server, {
    required String email,
    required String password,
  }) => _open(server, 'v1/sessions', {'email': email, 'password': password});

  @override
  Future<Api> setUp(
    Uri server, {
    required String token,
    required String email,
    required String name,
    required String password,
  }) => _open(server, 'v1/setup', {
    'token': token,
    'email': email,
    'name': name,
    'password': password,
  });

  @override
  Future<Api> acceptInvite(
    Uri server, {
    required String code,
    required String email,
    required String name,
    required String password,
  }) => _open(server, 'v1/invites/accept', {
    'code': code,
    'email': email,
    'name': name,
    'password': password,
  });

  Future<Api> _open(Uri server, String path, Map<String, Object?> body) async {
    final client = http.Client();
    try {
      final session = Session.decode(
        _object(
          await _request(client, 'POST', server.resolve(path), body: body),
        ),
      );
      return HttpApi._(server, client, session);
    } on Object {
      client.close();
      rethrow;
    }
  }
}

/// A signed-in session over HTTP. It refreshes its tokens when the server
/// answers expired, one refresh at a time: a refresh token used twice
/// revokes the whole session.
final class HttpApi implements Api {
  HttpApi._(this._server, this._http, this._session);

  final Uri _server;
  final http.Client _http;
  Session _session;
  Future<void>? _refreshing;

  @override
  Future<List<ModelRef>> models() async => [
    for (final offer in _object(
      await _call('GET', 'v1/models'),
    ).objects('models'))
      ModelRef.decode(offer.object('model')),
  ];

  @override
  Future<List<Bot>> bots() async => [
    for (final bot in _object(await _call('GET', 'v1/bots')).objects('bots'))
      Bot.decode(bot),
  ];

  @override
  Future<Bot> createBot(BotSettings settings) async =>
      Bot.decode(_object(await _call('POST', 'v1/bots', settings.toJson())));

  @override
  Future<String> postMessage(String botId, String text) async => _object(
    await _call('POST', 'v1/bots/${_segment(botId)}/messages', {'text': text}),
  ).string('task_id');

  @override
  Future<void> stopTask(String taskId) =>
      _call('POST', 'v1/tasks/${_segment(taskId)}/stop');

  @override
  Future<void> decide(String approvalId, Verdict verdict) => _call(
    'POST',
    'v1/approvals/${_segment(approvalId)}/decision',
    {'verdict': verdict.wire},
  );

  @override
  Stream<BotEvent> watchBot(String botId) =>
      _EventWatch(this, 'v1/bots/${_segment(botId)}/events').events.stream;

  @override
  ScreenLink openScreen() => _ScreenSocket(this);

  /// signOut ends the session. One that has ended already counts as signed
  /// out: revoked, or past its refresh expiry, when the refresh the DELETE
  /// needs answers expired.
  @override
  Future<void> signOut() async {
    try {
      await _call('DELETE', 'v1/sessions/current');
    } on ApiException catch (e) {
      if (e.code != ErrorCode.unauthenticated && e.code != ErrorCode.expired) {
        rethrow;
      }
    }
    _http.close();
  }

  /// _call sends an authenticated request. A 410 expired is either the access
  /// token or, on a decision, the card: the wire does not tell them apart, so
  /// the request is retried once after a refresh. A 401 unauthenticated for a
  /// token another call rotated away meanwhile is retried once with the new
  /// one. A request refused at authentication never ran, so the retry cannot
  /// do anything twice.
  Future<JsonObject?> _call(String method, String path, [Object? body]) async {
    final sent = _session;
    try {
      return await _send(method, path, body, sent);
    } on ApiException catch (e) {
      if (e.code == ErrorCode.expired) {
        await _refresh(sent);
      } else if (e.code != ErrorCode.unauthenticated ||
          !await _superseded(sent)) {
        rethrow;
      }
    }
    return _send(method, path, body, _session);
  }

  Future<JsonObject?> _send(
    String method,
    String path,
    Object? body,
    Session session,
  ) => _request(
    _http,
    method,
    _server.resolve(path),
    body: body,
    token: session.accessToken,
  );

  /// _superseded reports whether the session has changed since sent, once a
  /// refresh on the way has ended. The server forgets a rotated-away access
  /// token, so it refuses one as unauthenticated rather than expired.
  Future<bool> _superseded(Session sent) async {
    // A failed refresh fails the call that started it; here it only leaves
    // the session as it was.
    await _refreshing?.catchError((Object _) {});
    return !identical(_session, sent);
  }

  /// _refresh replaces stale with a new session, unless another call has
  /// replaced it already or is doing so now.
  Future<void> _refresh(Session stale) {
    if (!identical(_session, stale)) {
      return Future.value();
    }
    return _refreshing ??= _rotate(stale)
        .whenComplete(() => _refreshing = null);
  }

  Future<void> _rotate(Session stale) async {
    final answer = await _request(
      _http,
      'POST',
      _server.resolve('v1/sessions/refresh'),
      body: {'refresh_token': stale.refreshToken},
    );
    _session = Session.decode(_object(answer));
  }

  /// _openSocket opens the WebSocket at path and sends the auth message.
  Future<(WebSocketChannel, Session)> _openSocket(
    String path, [
    Map<String, String>? query,
  ]) async {
    final url = _server.resolve(path);
    final channel = WebSocketChannel.connect(
      Uri(
        scheme: url.isScheme('https') ? 'wss' : 'ws',
        host: url.host,
        port: url.port,
        path: url.path,
        queryParameters: query,
      ),
    );
    await channel.ready;
    // Read only now, so a refresh during the handshake is not missed.
    final sent = _session;
    channel.sink.add(
      jsonEncode({'type': 'auth', 'access_token': sent.accessToken}),
    );
    return (channel, sent);
  }
}

/// One bot's event stream, reconnecting after the last event it gave.
final class _EventWatch {
  _EventWatch(this._api, this._path) {
    events = StreamController(onListen: _run, onCancel: _cancel);
  }

  final HttpApi _api;
  final String _path;
  late final StreamController<BotEvent> events;
  int _after = 0;
  WebSocketChannel? _channel;
  bool _cancelled = false;

  Future<void> _run() async {
    var retry = _firstRetryDelay;
    while (!_cancelled) {
      Session? sent;
      ErrorFrame? ending;
      try {
        final (channel, session) = await _api._openSocket(_path, {
          'after': '$_after',
        });
        _channel = channel;
        if (_cancelled) {
          await channel.sink.close();
          break;
        }
        sent = session;
        ending = await _read(channel, () => retry = _firstRetryDelay);
      } on ProtocolException catch (e) {
        _fail(e);
        break;
      } on Exception {
        ending = null;
      }
      if (_cancelled) {
        break;
      }
      final error = ending?.error;
      if (error?.code == ErrorCode.expired &&
          ending?.replyTo == 'auth' &&
          sent != null) {
        try {
          await _api._refresh(sent);
        } on Exception catch (e) {
          _fail(e);
          break;
        }
        continue;
      }
      if (error?.code == ErrorCode.unauthenticated &&
          ending?.replyTo == 'auth' &&
          sent != null &&
          await _api._superseded(sent)) {
        continue;
      }
      if (error != null && !_transient.contains(error.code)) {
        _fail(error);
        break;
      }
      await Future<void>.delayed(retry);
      retry = Duration(
        microseconds: min(
          retry.inMicroseconds * 2,
          _maxRetryDelay.inMicroseconds,
        ),
      );
    }
    await events.close();
  }

  /// The error codes after which a reconnect can succeed.
  static const _transient = {
    ErrorCode.conflict,
    ErrorCode.rateLimited,
    ErrorCode.unavailable,
    ErrorCode.internal,
  };

  /// _read passes on events until the socket ends, and returns the error
  /// frame that ended it, if any.
  Future<ErrorFrame?> _read(
    WebSocketChannel channel,
    void Function() progressed,
  ) async {
    try {
      await for (final message in channel.stream) {
        if (message is! String) {
          throw const ProtocolException(
            'a binary message on the events socket',
          );
        }
        final frame = JsonObject.decode(message);
        switch (frame.string('type')) {
          case 'event':
            final seq = frame.integer('seq');
            if (seq <= _after) {
              throw ProtocolException('event $seq after event $_after');
            }
            _after = seq;
            progressed();
            final payload = decodeEventPayload(
              frame.string('kind'),
              frame.integer('kind_version'),
              frame.object('payload'),
            );
            if (payload != null) {
              events.add(BotEvent(seq, payload));
            }
          case 'error':
            return ErrorFrame(
              ApiException.decode(frame),
              frame.optString('reply_to'),
            );
          case final type:
            throw ProtocolException('unknown events frame $type');
        }
      }
      return null;
    } finally {
      await channel.sink.close();
    }
  }

  void _fail(Object error) {
    if (!_cancelled) {
      events.addError(error);
    }
  }

  Future<void> _cancel() async {
    _cancelled = true;
    await _channel?.sink.close();
  }
}

/// The screen socket. An access token refused as expired is refreshed once
/// and the socket opened again, as is one refused as unknown after another
/// call rotated it away; every other ending ends frames.
final class _ScreenSocket implements ScreenLink {
  _ScreenSocket(this._api) {
    _frames = StreamController(onListen: _run, onCancel: close);
  }

  final HttpApi _api;
  late final StreamController<ScreenFrame> _frames;
  WebSocketChannel? _channel;
  bool _closed = false;

  @override
  Stream<ScreenFrame> get frames => _frames.stream;

  @override
  void send(ScreenMessage message) {
    final channel = _channel;
    if (channel == null || _closed) {
      return;
    }
    channel.sink.add(jsonEncode(message.toJson()));
  }

  @override
  Future<void> close() async {
    _closed = true;
    await _channel?.sink.close();
  }

  Future<void> _run() async {
    try {
      var refreshed = false;
      while (!_closed) {
        final (channel, sent) = await _api._openSocket('v1/computer/screen');
        _channel = channel;
        if (_closed) {
          await channel.sink.close();
          break;
        }
        final refused = await _read(channel);
        if (refused == null) {
          break;
        }
        if (refused.error.code == ErrorCode.unauthenticated) {
          if (await _api._superseded(sent)) {
            continue;
          }
          _frames.add(refused);
          break;
        }
        if (refreshed) {
          _frames.add(refused);
          break;
        }
        refreshed = true;
        await _api._refresh(sent);
      }
    } on Exception catch (e) {
      if (!_closed) {
        _frames.addError(e);
      }
    } finally {
      _closed = true;
      await _channel?.sink.close();
      await _frames.close();
    }
  }

  /// _read passes on frames until the socket ends. It returns the error
  /// frame that refused the access token as expired or unknown, which it does
  /// not pass on.
  Future<ErrorFrame?> _read(WebSocketChannel channel) async {
    await for (final message in channel.stream) {
      final ScreenFrame frame = switch (message) {
        final Uint8List bytes => ScreenTile.decode(bytes),
        final List<int> bytes => ScreenTile.decode(Uint8List.fromList(bytes)),
        final String text => ScreenFrame.decodeText(text),
        _ => throw ProtocolException(
          'a ${message.runtimeType} on the screen socket',
        ),
      };
      if (frame is ErrorFrame &&
          frame.replyTo == 'auth' &&
          (frame.error.code == ErrorCode.expired ||
              frame.error.code == ErrorCode.unauthenticated)) {
        return frame;
      }
      _frames.add(frame);
    }
    return null;
  }
}

String _segment(String id) => Uri.encodeComponent(id);

JsonObject _object(JsonObject? body) =>
    body ?? (throw const ProtocolException('an answer without a body'));

/// _request sends one request and decodes its answer: a JSON object, null
/// for an answer without a body, or an ApiException.
Future<JsonObject?> _request(
  http.Client client,
  String method,
  Uri uri, {
  Object? body,
  String? token,
}) async {
  final request = http.Request(method, uri)..headers['Dalbang-Api'] = '1';
  if (token != null) {
    request.headers['Authorization'] = 'Bearer $token';
  }
  if (body != null) {
    request.headers['Content-Type'] = 'application/json';
    request.bodyBytes = utf8.encode(jsonEncode(body));
  }
  final answer = await http.Response.fromStream(await client.send(request));
  final text = utf8.decode(answer.bodyBytes);
  if (answer.statusCode >= 200 && answer.statusCode < 300) {
    return text.isEmpty ? null : JsonObject.decode(text);
  }
  try {
    throw ApiException.decode(JsonObject.decode(text));
  } on ProtocolException {
    throw ApiException(
      ErrorCode.internal,
      'the server answered ${answer.statusCode}',
    );
  }
}
