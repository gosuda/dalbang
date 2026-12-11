// What the client computes from PCM audio as Pcm describes it, apart from
// any device: frames for the voice socket, a recording, the person's voice
// over a reply, and how much of a reply played.
library;

import 'dart:math';
import 'dart:typed_data';

import '../api/api.dart';

/// PcmFramer cuts what a microphone gives, in chunks of any length, into
/// the frames the voice socket takes: whole samples, at most
/// Pcm.maxFrameBytes each. The first byte of a sample split across two
/// chunks waits for the second.
final class PcmFramer {
  int? _carry;

  List<Uint8List> add(Uint8List chunk) {
    final carry = _carry;
    final bytes = carry == null
        ? chunk
        : (Uint8List(chunk.length + 1)
            ..[0] = carry
            ..setRange(1, chunk.length + 1, chunk));
    final whole = bytes.length - bytes.length % Pcm.bytesPerSample;
    _carry = whole < bytes.length ? bytes[whole] : null;
    return [
      for (var at = 0; at < whole; at += Pcm.maxFrameBytes)
        Uint8List.sublistView(bytes, at, min(at + Pcm.maxFrameBytes, whole)),
    ];
  }

  /// reset drops a half sample held, at the end of an utterance.
  void reset() => _carry = null;
}

/// Recording keeps what a microphone gives for one dictation or voice
/// memo, up to Pcm.maxRecordingBytes.
final class Recording {
  final _bytes = BytesBuilder(copy: false);

  /// add keeps chunk, cut at the limit, and answers whether the recording
  /// is full.
  bool add(Uint8List chunk) {
    final room = Pcm.maxRecordingBytes - _bytes.length;
    _bytes.add(
      chunk.length <= room ? chunk : Uint8List.sublistView(chunk, 0, room),
    );
    return _bytes.length >= Pcm.maxRecordingBytes;
  }

  /// take returns the audio kept, in whole samples, and empties the
  /// recording.
  Uint8List take() {
    final all = _bytes.takeBytes();
    return Uint8List.sublistView(
      all,
      0,
      all.length - all.length % Pcm.bytesPerSample,
    );
  }
}

/// SpeechDetector finds the person speaking over a reply by the
/// microphone's energy alone: the level of each 20 ms of samples, held at
/// threshold or above, as a share of full scale, for hold. The reply's own
/// sound from the device's speakers reaches the microphone too; the
/// recorder's echo cancelling is what keeps it out.
final class SpeechDetector {
  SpeechDetector({
    this.threshold = 0.03,
    this.hold = const Duration(milliseconds: 200),
  });

  static const _window = Duration(milliseconds: 20);
  static final _windowSamples =
      Pcm.sampleRate * _window.inMicroseconds ~/ Duration.microsecondsPerSecond;

  final double threshold;
  final Duration hold;
  double _squares = 0;
  int _samples = 0;
  int _loud = 0;

  /// add takes the next audio, whole samples, and answers whether the
  /// level has held for hold at any point of it, even when the audio goes
  /// on in silence.
  bool add(Uint8List audio) {
    var heard = _held;
    final data = ByteData.sublistView(audio);
    for (var at = 0; at + 1 < audio.length; at += Pcm.bytesPerSample) {
      final sample = data.getInt16(at, Endian.little) / 32768;
      _squares += sample * sample;
      if (++_samples == _windowSamples) {
        _loud = sqrt(_squares / _samples) >= threshold ? _loud + 1 : 0;
        heard = heard || _held;
        _squares = 0;
        _samples = 0;
      }
    }
    return heard;
  }

  bool get _held => _loud * _window.inMicroseconds >= hold.inMicroseconds;

  void reset() {
    _squares = 0;
    _samples = 0;
    _loud = 0;
  }
}

/// ReplyMeter counts the audio of one reply the player received, and
/// answers how much of it played: what the player's position says, never
/// more than it received, never less than none.
final class ReplyMeter {
  ReplyMeter(this.replyId);

  final String replyId;
  int _bytes = 0;

  void received(Uint8List audio) => _bytes += audio.length;

  /// How long the audio received plays.
  Duration get receivedTime => Pcm.duration(_bytes);

  Duration played(Duration position) {
    final received = receivedTime;
    if (position.isNegative) {
      return Duration.zero;
    }
    return position < received ? position : received;
  }
}
