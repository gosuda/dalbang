// The wire of voice in docs/api.md: the audio every recording and reply
// carries, the frames of the voice socket, and the answer to a voice memo.
library;

import 'dart:typed_data';

import 'wire.dart';

/// The audio of every voice path: 16-bit signed little-endian PCM, one
/// channel, 24000 samples a second. Clients record and play it as it is.
abstract final class Pcm {
  static const sampleRate = 24000;
  static const bytesPerSample = 2;
  static const bytesPerSecond = sampleRate * bytesPerSample;

  /// The most one recording, a dictation or a voice memo, may hold: five
  /// minutes.
  static const maxRecordingBytes = 5 * 60 * bytesPerSecond;

  /// The most one microphone frame of the voice socket may hold: a second.
  static const maxFrameBytes = bytesPerSecond;

  /// duration is how long bytes of audio play: their whole samples.
  static Duration duration(int bytes) => Duration(
    microseconds:
        bytes ~/ bytesPerSample * Duration.microsecondsPerSecond ~/ sampleRate,
  );
}

/// How a conversation turns speech into the bot's work: the speech
/// endpoint transcribes each utterance, or a realtime model talks.
enum VoiceMode { pipeline, realtime }

/// What a conversation is doing, as its state frames say.
enum VoiceState { listening, thinking, speaking }

/// A frame the server sends on the voice socket.
sealed class VoiceFrame {
  const VoiceFrame();
}

/// The conversation is now in state. taskId is the bot's task it follows,
/// null before its first.
final class VoiceStateFrame extends VoiceFrame {
  const VoiceStateFrame(this.state, this.taskId);

  final VoiceState state;
  final String? taskId;
}

/// A reply starts; its audio follows.
final class ReplyStarted extends VoiceFrame {
  const ReplyStarted(this.replyId);

  final String replyId;
}

/// The next piece of reply replyId, to play in order: whole samples.
final class ReplyAudio extends VoiceFrame {
  const ReplyAudio(this.replyId, this.audio);

  final String replyId;
  final Uint8List audio;
}

/// Every piece of reply replyId was sent; the client answers PlayedReply
/// once it has played them.
final class ReplyEnded extends VoiceFrame {
  const ReplyEnded(this.replyId);

  final String replyId;
}

/// Stop playing reply replyId now and drop what is held of it; the client
/// answers PlayedReply.
final class ReplySilenced extends VoiceFrame {
  const ReplySilenced(this.replyId);

  final String replyId;
}

/// The person denied card approvalId by voice in this conversation.
final class VoiceDenied extends VoiceFrame {
  const VoiceDenied(this.approvalId);

  final String approvalId;
}

/// A failure, as the screen socket's error frames carry it. replyTo names
/// the type of the client message it answers, and is null when it answers
/// none.
final class VoiceError extends VoiceFrame {
  const VoiceError(this.error, this.replyTo);

  final ApiException error;
  final String? replyTo;
}

/// VoiceFrameReader decodes the frames of one voice socket in their order.
/// A binary frame is audio of the reply the last reply frame started, until
/// its reply_end or silence; audio outside a reply, or a frame that names
/// another reply than the one under way, puts the socket out of step and
/// is a ProtocolException.
final class VoiceFrameReader {
  /// The reply whose audio may still come.
  String? _open;

  /// The last reply started, which a silence may stop after its end.
  String? _last;

  VoiceFrame read(Object? message) => switch (message) {
    final Uint8List bytes => _audio(bytes),
    final String text => _text(text),
    _ => throw ProtocolException(
      'a ${message.runtimeType} on the voice socket',
    ),
  };

  ReplyAudio _audio(Uint8List bytes) {
    final reply = _open;
    if (reply == null) {
      throw const ProtocolException('audio outside a reply');
    }
    if (bytes.isEmpty || bytes.length % Pcm.bytesPerSample != 0) {
      throw ProtocolException('reply audio of ${bytes.length} bytes');
    }
    return ReplyAudio(reply, bytes);
  }

  VoiceFrame _text(String text) {
    final o = JsonObject.decode(text);
    switch (o.string('type')) {
      case 'state':
        return VoiceStateFrame(
          o.oneOf('state', VoiceState.values, (s) => s.name),
          o.optString('task_id'),
        );
      case 'reply':
        final id = o.string('reply_id');
        if (_open case final open?) {
          throw ProtocolException('reply $id before reply $open ended');
        }
        _open = _last = id;
        return ReplyStarted(id);
      case 'reply_end':
        final id = _named(o, _open);
        _open = null;
        return ReplyEnded(id);
      case 'silence':
        final id = _named(o, _last);
        if (_open == id) {
          _open = null;
        }
        return ReplySilenced(id);
      case 'denied':
        return VoiceDenied(o.string('approval_id'));
      case 'error':
        return VoiceError(ApiException.decode(o), o.optString('reply_to'));
      case final type:
        throw ProtocolException('unknown voice frame $type');
    }
  }

  /// _named reads the reply a frame names, which must be expected.
  static String _named(JsonObject o, String? expected) {
    final id = o.string('reply_id');
    if (id != expected) {
      throw ProtocolException(
        '${o.string('type')} for reply $id, not ${expected ?? 'none'}',
      );
    }
    return id;
  }
}

/// A message the client sends on the voice socket, besides its audio. None
/// carries a decision: voice may deny or stop, never allow.
sealed class VoiceMessage {
  const VoiceMessage();

  Map<String, Object?> toJson();
}

/// Ends an utterance in pipeline mode.
final class EndOfSpeech extends VoiceMessage {
  const EndOfSpeech();

  @override
  Map<String, Object?> toJson() => {'type': 'end_of_speech'};
}

/// Stops reply replyId, of which the client played played.
final class BargeIn extends VoiceMessage {
  BargeIn(this.replyId, this.played) {
    _checkPlayed(played);
  }

  final String replyId;
  final Duration played;

  @override
  Map<String, Object?> toJson() => {
    'type': 'barge_in',
    'reply_id': replyId,
    'played_ms': played.inMilliseconds,
  };
}

/// Says the client played played of reply replyId and stopped, at its end
/// or after a silence.
final class PlayedReply extends VoiceMessage {
  PlayedReply(this.replyId, this.played) {
    _checkPlayed(played);
  }

  final String replyId;
  final Duration played;

  @override
  Map<String, Object?> toJson() => {
    'type': 'played',
    'reply_id': replyId,
    'played_ms': played.inMilliseconds,
  };
}

void _checkPlayed(Duration played) {
  if (played.isNegative) {
    throw ArgumentError.value(played, 'played', 'must be 0 or more');
  }
}

/// A posted voice memo: the task its words joined or started, and the
/// words.
final class VoiceMemo {
  const VoiceMemo(this.taskId, this.text);

  factory VoiceMemo.decode(JsonObject o) =>
      VoiceMemo(o.string('task_id'), o.string('text'));

  final String taskId;
  final String text;
}
