// The voice routes over HTTP and the voice socket, against a loopback
// server that speaks docs/api.md's wire.
import 'dart:async';
import 'dart:convert';
import 'dart:io';
import 'dart:typed_data';

import 'package:dalbang/api/api.dart';
import 'package:flutter_test/flutter_test.dart';

import 'http_api_test.dart' show TestServer, answer, expired, session, signedIn;

void main() {
  late TestServer server;

  setUp(() async => server = await TestServer.start());
  tearDown(() => server.close());

  final recording = Uint8List.fromList(List.generate(4800, (i) => i % 251));

  test(
    'dictation sends the recording as audio/pcm and reads its words',
    () async {
      final api = await signedIn(server);
      String? type;
      Object? sent;
      server.routes['POST /v1/speech/transcriptions'] = (r, body) {
        type = r.headers.contentType?.mimeType;
        sent = body;
        return answer(r, 200, {'text': 'Book a table'});
      };

      expect(await api.transcribe(recording), 'Book a table');
      expect(type, 'audio/pcm');
      expect(sent, recording);
      expect(
        server.seen.last,
        'POST /v1/speech/transcriptions Bearer access-1',
      );
    },
  );

  test(
    'a voice memo posts the recording to the bot and reads its task',
    () async {
      final api = await signedIn(server);
      Object? sent;
      server.routes['POST /v1/bots/bot%201/voice-memos'] = (r, body) {
        sent = body;
        return answer(r, 201, {'task_id': 't-9', 'text': 'Buy milk'});
      };

      final memo = await api.postVoiceMemo('bot 1', recording);
      expect((memo.taskId, memo.text), ('t-9', 'Buy milk'));
      expect(sent, recording);
    },
  );

  test('a speech service that does not answer is unavailable, with its '
      'message', () async {
    final api = await signedIn(server);
    server.routes['POST /v1/speech/transcriptions'] = (r, _) => answer(r, 503, {
      'code': 'unavailable',
      'message': 'The speech service is not answering. Typing still works.',
    });

    await expectLater(
      api.transcribe(recording),
      throwsA(
        isA<ApiException>()
            .having((e) => e.code, 'code', ErrorCode.unavailable)
            .having(
              (e) => e.message,
              'message',
              'The speech service is not answering. Typing still works.',
            ),
      ),
    );
  });

  test('the voice socket opens in its mode, sends audio and messages, and '
      'decodes frames', () async {
    final api = await signedIn(server);
    final received = <Object?>[];
    final done = Completer<void>();
    String? mode;
    server.routes['GET /v1/bots/bot-1/voice'] = (r, _) async {
      mode = r.uri.queryParameters['mode'];
      final socket = await WebSocketTransformer.upgrade(r);
      socket.listen((m) {
        received.add(m is String ? jsonDecode(m) : m);
        if (received.length == 1) {
          socket
            ..add(jsonEncode({'type': 'state', 'state': 'speaking'}))
            ..add(jsonEncode({'type': 'reply', 'reply_id': 'r-1'}))
            ..add(Uint8List.fromList([1, 0, 255, 127]))
            ..add(jsonEncode({'type': 'reply_end', 'reply_id': 'r-1'}));
        }
        if (received.length == 4) {
          done.complete();
        }
      });
    };

    final link = api.openVoice('bot-1', VoiceMode.realtime);
    final frames = StreamIterator(link.frames);
    expect(await frames.moveNext(), isTrue);
    expect(frames.current, isA<VoiceStateFrame>());
    expect(await frames.moveNext(), isTrue);
    expect(frames.current, isA<ReplyStarted>());
    expect(await frames.moveNext(), isTrue);
    expect(
      frames.current,
      isA<ReplyAudio>().having((f) => f.audio, 'audio', [1, 0, 255, 127]),
    );
    expect(await frames.moveNext(), isTrue);
    expect(frames.current, isA<ReplyEnded>());

    link
      ..sendAudio(Uint8List.fromList([9, 0]))
      ..send(const EndOfSpeech())
      ..send(PlayedReply('r-1', const Duration(milliseconds: 40)));
    await done.future;
    await link.close();

    expect(mode, 'realtime');
    expect(received, [
      {'type': 'auth', 'access_token': 'access-1'},
      [9, 0],
      {'type': 'end_of_speech'},
      {'type': 'played', 'reply_id': 'r-1', 'played_ms': 40},
    ]);
  });

  test(
    'a voice socket out of step ends its frames with a protocol error',
    () async {
      final api = await signedIn(server);
      server.routes['GET /v1/bots/bot-1/voice'] = (r, _) async {
        final socket = await WebSocketTransformer.upgrade(r);
        await socket.first;
        socket.add(Uint8List.fromList([1, 0]));
      };

      await expectLater(
        api.openVoice('bot-1', VoiceMode.pipeline).frames.toList(),
        throwsA(isA<ProtocolException>()),
      );
    },
  );

  test('the voice socket refreshes a refused access token once, and passes '
      'on an unavailable ending', () async {
    final api = await signedIn(server);
    server.routes['POST /v1/sessions/refresh'] = (r, _) =>
        answer(r, 200, session(2));
    final tokens = <Object?>[];
    server.routes['GET /v1/bots/bot-1/voice'] = (r, _) async {
      final socket = await WebSocketTransformer.upgrade(r);
      final auth =
          jsonDecode(await socket.first as String) as Map<String, Object?>;
      tokens.add(auth['access_token']);
      if (tokens.length == 1) {
        socket.add(
          jsonEncode({'type': 'error', 'reply_to': 'auth', ...expired}),
        );
        await socket.close(1008);
        return;
      }
      socket.add(
        jsonEncode({
          'type': 'error',
          'code': 'unavailable',
          'message': 'Voice needs speech.base_url.',
        }),
      );
      // dart:io cannot send 1013, the status the server closes with here;
      // the client reads the error frame, not the status.
      await socket.close();
    };

    final frames = await api
        .openVoice('bot-1', VoiceMode.pipeline)
        .frames
        .toList();

    expect(tokens, ['access-1', 'access-2']);
    expect(
      frames.single,
      isA<VoiceError>()
          .having((f) => f.error.code, 'code', ErrorCode.unavailable)
          .having(
            (f) => f.error.message,
            'message',
            'Voice needs speech.base_url.',
          ),
    );
  });
}
