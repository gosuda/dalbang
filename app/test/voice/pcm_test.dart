// The PCM computations of voice, each against an oracle of its own: frames
// for the socket, a recording's limit, speech over a reply, and how much
// of a reply played.
import 'dart:math';
import 'dart:typed_data';

import 'package:dalbang/api/api.dart';
import 'package:dalbang/voice/pcm.dart';
import 'package:flutter/foundation.dart';
import 'package:flutter_test/flutter_test.dart';

/// tone is ms of a sine at amplitude, a share of full scale.
Uint8List tone(int ms, double amplitude) {
  final samples = Pcm.sampleRate * ms ~/ 1000;
  final data = ByteData(samples * 2);
  for (var i = 0; i < samples; i++) {
    final v = amplitude * 32767 * sin(2 * pi * 440 * i / Pcm.sampleRate);
    data.setInt16(i * 2, v.round(), Endian.little);
  }
  return data.buffer.asUint8List();
}

void main() {
  test('the framer gives back every whole sample, in order, in frames the '
      'socket takes, for chunks of any length', () {
    final random = Random(7);
    for (var run = 0; run < 300; run++) {
      final framer = PcmFramer();
      final given = BytesBuilder();
      final framed = BytesBuilder();
      for (var c = random.nextInt(6); c >= 0; c--) {
        // Mostly short chunks with odd lengths, now and then one longer
        // than a frame.
        final length = random.nextInt(8) == 0
            ? random.nextInt(130000)
            : random.nextInt(9);
        final chunk = Uint8List(length);
        for (var i = 0; i < length; i++) {
          chunk[i] = random.nextInt(256);
        }
        given.add(chunk);
        for (final frame in framer.add(chunk)) {
          if (frame.length < 2 || frame.length > 48000 || frame.length.isOdd) {
            fail('a frame of ${frame.length} bytes');
          }
          framed.add(frame);
        }
      }
      final all = given.takeBytes();
      expect(
        listEquals(framed.takeBytes(), all.sublist(0, all.length ~/ 2 * 2)),
        isTrue,
        reason: 'run $run',
      );
    }
  });

  test('the framer drops a half sample at the end of an utterance', () {
    final framer = PcmFramer()..add(Uint8List.fromList([1, 2, 3]));
    framer.reset();
    expect(framer.add(Uint8List.fromList([4, 5])).single, [4, 5]);
  });

  test('a recording stops at five minutes and keeps whole samples', () {
    final recording = Recording();
    final second = Uint8List(Pcm.bytesPerSecond);
    var full = false;
    var seconds = 0;
    while (!full) {
      full = recording.add(second);
      seconds++;
    }
    expect(seconds, 300);
    expect(recording.add(Uint8List.fromList([1])), isTrue);
    expect(recording.take().length, 14400000);

    final odd = Recording()..add(Uint8List(5));
    expect(odd.take().length, 4);
  });

  group('speech over a reply', () {
    test('a voice held for 200 ms counts, at any chunking', () {
      for (final chunk in [2, 960, 4800, 48000]) {
        final detector = SpeechDetector();
        final voice = tone(400, 0.2);
        var heardAt = -1;
        for (var at = 0; at < voice.length; at += chunk) {
          final piece = Uint8List.sublistView(
            voice,
            at,
            min(at + chunk, voice.length),
          );
          if (detector.add(piece) && heardAt < 0) {
            heardAt = at + piece.length;
          }
        }
        // Heard once 200 ms had passed, and no later than the chunk that
        // finished them.
        expect(heardAt, greaterThanOrEqualTo(Pcm.bytesPerSecond ~/ 5));
        expect(heardAt, lessThanOrEqualTo(Pcm.bytesPerSecond ~/ 5 + chunk));
      }
    });

    test('silence, a whisper below the threshold, and a short click do not '
        'count', () {
      expect(SpeechDetector().add(Uint8List(Pcm.bytesPerSecond)), isFalse);
      expect(SpeechDetector().add(tone(1000, 0.02)), isFalse);
      final detector = SpeechDetector();
      expect(detector.add(tone(100, 0.9)), isFalse);
      expect(detector.add(Uint8List(Pcm.bytesPerSecond ~/ 50)), isFalse);
      expect(detector.add(tone(100, 0.9)), isFalse);
    });

    test('a voice held for 200 ms counts when the chunk goes on in silence, '
        'and a shorter one does not', () {
      Uint8List then(Uint8List voice) =>
          Uint8List(Pcm.bytesPerSecond)..setRange(0, voice.length, voice);
      expect(SpeechDetector().add(then(tone(300, 0.2))), isTrue);
      expect(SpeechDetector().add(then(tone(180, 0.2))), isFalse);
    });

    test('reset forgets the voice heard so far', () {
      final detector = SpeechDetector()..add(tone(180, 0.5));
      detector.reset();
      expect(detector.add(tone(40, 0.5)), isFalse);
    });
  });

  test('played is never more than the audio received, nor less than none', () {
    final random = Random(11);
    for (var run = 0; run < 2000; run++) {
      final meter = ReplyMeter('r-1');
      var bytes = 0;
      for (var c = random.nextInt(8); c > 0; c--) {
        final chunk = Uint8List(random.nextInt(24000) * 2);
        bytes += chunk.length;
        meter.received(chunk);
      }
      // The oracle: 48 bytes of audio are one millisecond.
      final receivedMs = bytes ~/ 48;
      final position = Duration(
        microseconds: random.nextInt(40000000) - 2000000,
      );
      final played = meter.played(position);
      expect(played.inMilliseconds, lessThanOrEqualTo(receivedMs));
      expect(played.isNegative, isFalse);
      if (!position.isNegative && position.inMilliseconds < receivedMs) {
        expect(played, position);
      }
      expect(meter.played(const Duration(days: 1)).inMilliseconds, receivedMs);
    }
  });
}
