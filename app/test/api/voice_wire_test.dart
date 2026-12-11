// The wire of voice: server status, voice.transcript, usage.recorded, the
// voice socket's frames and messages, and the voice memo answer, each
// decoded strictly.
import 'dart:convert';
import 'dart:typed_data';

import 'package:dalbang/api/api.dart';
import 'package:flutter_test/flutter_test.dart';

final throwsProtocol = throwsA(isA<ProtocolException>());

/// frame is a server text frame of type with fields.
String frame(String type, [Map<String, Object?> fields = const {}]) =>
    jsonEncode({'type': type, ...fields});

void main() {
  group('server status', () {
    ServerStatus decode(Object? voice, Object? realtime) => ServerStatus.decode(
      JsonObject({
        'voice': voice,
        'realtime': realtime,
        'disk': 'ok',
        'push': 'unavailable',
        'email': 'unavailable',
      }),
    );

    test('voice and realtime read as one support', () {
      expect(decode('unavailable', 'unavailable').voice, VoiceSupport.none);
      expect(decode('available', 'unavailable').voice, VoiceSupport.pipeline);
      expect(decode('available', 'available').voice, VoiceSupport.realtime);
    });

    test('realtime without voice, an unknown value or a missing field is '
        'refused', () {
      expect(() => decode('unavailable', 'available'), throwsProtocol);
      expect(() => decode('available', 'soon'), throwsProtocol);
      expect(() => decode('available', null), throwsProtocol);
      expect(() => decode(true, 'unavailable'), throwsProtocol);
    });
  });

  group('voice.transcript', () {
    test('decodes a line, cut or whole', () {
      final cut = decodeEventPayload(
        'voice.transcript',
        1,
        const JsonObject({
          'session_id': 'vs-1',
          'from': 'assistant',
          'text': 'The flight leaves',
          'cut': true,
        }),
      ) as VoiceTranscript;
      expect(
        (cut.sessionId, cut.from, cut.text, cut.cut),
        ('vs-1', Speaker.assistant, 'The flight leaves', true),
      );
      final whole = decodeEventPayload(
        'voice.transcript',
        1,
        const JsonObject({
          'session_id': 'vs-1',
          'from': 'user',
          'text': 'When does it leave?',
        }),
      ) as VoiceTranscript;
      expect((whole.from, whole.cut), (Speaker.user, false));
    });

    test('refuses a line from nobody, without text, or with a cut that is '
        'not a flag', () {
      for (final payload in [
        {'session_id': 'vs-1', 'from': 'system', 'text': 'x'},
        {'session_id': 'vs-1', 'from': 'user'},
        {'from': 'user', 'text': 'x'},
        {'session_id': 'vs-1', 'from': 'user', 'text': 'x', 'cut': 'yes'},
      ]) {
        expect(
          () => decodeEventPayload('voice.transcript', 1, JsonObject(payload)),
          throwsProtocol,
          reason: '$payload',
        );
      }
    });

    test('a later version is skipped', () {
      expect(
        decodeEventPayload('voice.transcript', 2, const JsonObject({})),
        isNull,
      );
    });
  });

  test('usage.recorded is skipped at every version, a session\'s included', () {
    for (final version in [1, 2, 3]) {
      expect(
        decodeEventPayload(
          'usage.recorded',
          version,
          const JsonObject({
            'bot_id': 'bot-1',
            'account_id': 'acc-1',
            'session_id': 'vs-1',
            'model': {'provider': 'xai', 'id': 'grok-voice-3.0'},
            'tokens': {'input': 10, 'cached_input': 0, 'output': 5},
          }),
        ),
        isNull,
      );
    }
  });

  group('voice frames', () {
    test('decodes each server frame', () {
      final reader = VoiceFrameReader();
      expect(
        reader.read(frame('state', {'state': 'listening'})),
        isA<VoiceStateFrame>()
            .having((f) => f.state, 'state', VoiceState.listening)
            .having((f) => f.taskId, 'task', isNull),
      );
      expect(
        reader.read(frame('state', {'state': 'speaking', 'task_id': 't-1'})),
        isA<VoiceStateFrame>()
            .having((f) => f.state, 'state', VoiceState.speaking)
            .having((f) => f.taskId, 'task', 't-1'),
      );
      expect(
        reader.read(frame('reply', {'reply_id': 'r-1'})),
        isA<ReplyStarted>().having((f) => f.replyId, 'reply', 'r-1'),
      );
      expect(
        reader.read(Uint8List.fromList([1, 0, 2, 0])),
        isA<ReplyAudio>().having((f) => f.replyId, 'reply', 'r-1').having(
          (f) => f.audio,
          'audio',
          [1, 0, 2, 0],
        ),
      );
      expect(
        reader.read(frame('reply_end', {'reply_id': 'r-1'})),
        isA<ReplyEnded>().having((f) => f.replyId, 'reply', 'r-1'),
      );
      // A silence may stop a reply after its end, while it still plays.
      expect(
        reader.read(frame('silence', {'reply_id': 'r-1'})),
        isA<ReplySilenced>().having((f) => f.replyId, 'reply', 'r-1'),
      );
      expect(
        reader.read(frame('denied', {'approval_id': 'ap-1'})),
        isA<VoiceDenied>().having((f) => f.approvalId, 'card', 'ap-1'),
      );
      final error = reader.read(
        frame('error', {
          'code': 'unavailable',
          'message': 'The speech service is not answering.',
        }),
      ) as VoiceError;
      expect(
        (error.error.code, error.error.message, error.replyTo),
        (ErrorCode.unavailable, 'The speech service is not answering.', null),
      );
    });

    test('a silence ends the reply under way: its audio stops there', () {
      final reader = VoiceFrameReader()
        ..read(frame('reply', {'reply_id': 'r-1'}))
        ..read(frame('silence', {'reply_id': 'r-1'}));
      expect(() => reader.read(Uint8List(2)), throwsProtocol);
      expect(
        reader.read(frame('reply', {'reply_id': 'r-2'})),
        isA<ReplyStarted>(),
      );
    });

    test('refuses a frame out of step with its replies', () {
      final cases = <String, List<Object>>{
        'audio before any reply': [Uint8List(2)],
        'audio after its reply ended': [
          frame('reply', {'reply_id': 'r-1'}),
          frame('reply_end', {'reply_id': 'r-1'}),
          Uint8List(2),
        ],
        'a reply before the last ended': [
          frame('reply', {'reply_id': 'r-1'}),
          frame('reply', {'reply_id': 'r-2'}),
        ],
        'the end of another reply': [
          frame('reply', {'reply_id': 'r-1'}),
          frame('reply_end', {'reply_id': 'r-2'}),
        ],
        'an end with no reply': [
          frame('reply_end', {'reply_id': 'r-1'}),
        ],
        'a silence of an older reply': [
          frame('reply', {'reply_id': 'r-1'}),
          frame('reply_end', {'reply_id': 'r-1'}),
          frame('reply', {'reply_id': 'r-2'}),
          frame('silence', {'reply_id': 'r-1'}),
        ],
      };
      for (final MapEntry(key: name, value: messages) in cases.entries) {
        final reader = VoiceFrameReader();
        for (final m in messages.take(messages.length - 1)) {
          reader.read(m);
        }
        expect(() => reader.read(messages.last), throwsProtocol, reason: name);
      }
    });

    test('refuses malformed frames', () {
      final opened = [
        frame('reply', {'reply_id': 'r-1'}),
      ];
      final cases = <String, Object>{
        'half a sample': Uint8List(3),
        'empty audio': Uint8List(0),
        'an unknown type': frame('hello'),
        'an unknown state': frame('state', {'state': 'dreaming'}),
        'a state without one': frame('state'),
        'a task that is not text': frame('state', {
          'state': 'thinking',
          'task_id': 7,
        }),
        'a reply without an id': frame('reply'),
        'a denied without its card': frame('denied'),
        'not JSON': '{"type":',
        'not an object': '[1]',
      };
      for (final MapEntry(key: name, value: message) in cases.entries) {
        final reader = VoiceFrameReader();
        opened.forEach(reader.read);
        expect(() => reader.read(message), throwsProtocol, reason: name);
      }
      expect(() => VoiceFrameReader().read(42), throwsProtocol);
    });
  });

  group('voice messages', () {
    test('carry no decision, and played_ms in whole milliseconds', () {
      expect(const EndOfSpeech().toJson(), {'type': 'end_of_speech'});
      expect(BargeIn('r-1', const Duration(microseconds: 1200999)).toJson(), {
        'type': 'barge_in',
        'reply_id': 'r-1',
        'played_ms': 1200,
      });
      expect(PlayedReply('r-1', Duration.zero).toJson(), {
        'type': 'played',
        'reply_id': 'r-1',
        'played_ms': 0,
      });
    });

    test('refuse a negative time played', () {
      const back = Duration(milliseconds: -1);
      expect(() => BargeIn('r-1', back), throwsArgumentError);
      expect(() => PlayedReply('r-1', back), throwsArgumentError);
    });
  });

  test('a voice memo answer needs its task and words', () {
    final memo = VoiceMemo.decode(
      const JsonObject({'task_id': 't-1', 'text': 'Buy milk'}),
    );
    expect((memo.taskId, memo.text), ('t-1', 'Buy milk'));
    expect(
      () => VoiceMemo.decode(const JsonObject({'task_id': 't-1'})),
      throwsProtocol,
    );
  });

  test('audio lasts its whole samples at 24 kHz', () {
    expect(Pcm.duration(48000), const Duration(seconds: 1));
    expect(Pcm.duration(49), const Duration(microseconds: 1000));
    expect(Pcm.maxRecordingBytes, 14400000);
  });
}
