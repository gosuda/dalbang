// The device's microphone and players, as the voice paths use them. The
// adapters here convert between the devices and Pcm audio and make no
// decision of their own; tests use fakes of the interfaces.
library;

import 'dart:async';
import 'dart:typed_data';

import 'package:flutter_soloud/flutter_soloud.dart';
import 'package:record/record.dart';

import '../api/api.dart';

/// A failure of the device's microphone or players, in words for the
/// person.
final class DeviceException implements Exception {
  const DeviceException(this.message);

  final String message;

  @override
  String toString() => message;
}

/// What the voice paths need of a microphone.
abstract interface class Microphone {
  /// listen starts capturing and answers the audio as it comes, Pcm in
  /// chunks of any length, until stop. It throws DeviceException when the
  /// microphone is not allowed or cannot record Pcm.
  Future<Stream<Uint8List>> listen();

  Future<void> stop();

  Future<void> dispose();
}

/// What the voice paths need of the players.
abstract interface class ReplyPlayer {
  /// prepare readies the players. A browser lets a page play sound only
  /// after the person's tap, so the tap that starts a conversation calls it.
  Future<void> prepare();

  /// open starts playing a reply, which plays its audio as it is added.
  Future<PlayingReply> open();
}

/// One reply being played.
abstract interface class PlayingReply {
  /// add queues the next audio of the reply, Pcm in whole samples.
  void add(Uint8List audio);

  /// end says no more audio comes.
  void end();

  /// done completes once the reply played to its end, or stopped.
  Future<void> get done;

  /// How much of the reply played: the player's position; all the audio
  /// added once it played to its end; where it was once stopped.
  Duration get position;

  /// stop stops the reply now and drops what is queued.
  Future<void> stop();
}

/// The microphone and players of one conversation, dictation or memo.
final class VoiceDevices {
  const VoiceDevices({required this.microphone, required this.player});

  final Microphone Function() microphone;
  final ReplyPlayer Function() player;
}

/// The device's own microphone and players.
VoiceDevices deviceVoice() => const VoiceDevices(
  microphone: RecordMicrophone.new,
  player: SoloudPlayer.new,
);

/// RecordMicrophone records Pcm through the record package, with the
/// platform's echo cancelling, so a reply from the players is not taken
/// for the person's voice.
final class RecordMicrophone implements Microphone {
  RecordMicrophone();

  static const _config = RecordConfig(
    encoder: AudioEncoder.pcm16bits,
    sampleRate: Pcm.sampleRate,
    numChannels: 1,
    echoCancel: true,
    noiseSuppress: true,
  );

  final _recorder = AudioRecorder();

  @override
  Future<Stream<Uint8List>> listen() async {
    if (!await _recorder.hasPermission()) {
      throw const DeviceException(
        'The microphone is not allowed. Allow it in the settings of your '
        'browser or system, then try again.',
      );
    }
    if (!await _recorder.isEncoderSupported(AudioEncoder.pcm16bits)) {
      throw const DeviceException('This device cannot record raw audio.');
    }
    final out = StreamController<Uint8List>();
    var refused = false;
    // A platform that cannot record the config asked for records another
    // and says so here; that audio would play at the wrong speed.
    await _recorder.setOnConfigChanged((config) {
      if (config.sampleRate != Pcm.sampleRate || config.numChannels != 1) {
        refused = true;
        out.addError(
          const DeviceException(
            'This microphone cannot record at 24 kHz on one channel.',
          ),
        );
        unawaited(stop());
      }
    });
    final audio = await _recorder.startStream(_config);
    audio.listen(
      (chunk) {
        if (!refused) {
          out.add(chunk);
        }
      },
      onError: out.addError,
      onDone: out.close,
    );
    return out.stream;
  }

  @override
  Future<void> stop() async {
    await _recorder.stop();
  }

  @override
  Future<void> dispose() => _recorder.dispose();
}

/// SoloudPlayer plays each reply as a flutter_soloud buffer stream of Pcm.
/// The engine is the process's one SoLoud instance, kept for the next
/// conversation: a deinit when one ends could land after the next one's
/// init, as switching to realtime does.
final class SoloudPlayer implements ReplyPlayer {
  SoloudPlayer();

  final _soloud = SoLoud.instance;

  @override
  Future<void> prepare() async {
    if (!_soloud.isInitialized) {
      await _soloud.init(sampleRate: Pcm.sampleRate, channels: Channels.mono);
    }
  }

  @override
  Future<PlayingReply> open() async {
    await prepare();
    final source = _soloud.setBufferStream(
      // A reply starts with its first sentence's audio; waiting for more
      // would only delay it.
      bufferingTimeNeeds: 0.1,
      sampleRate: Pcm.sampleRate,
      channels: Channels.mono,
      format: BufferType.s16le,
    );
    final reply = _SoloudReply(_soloud, source);
    reply._handle = _soloud.play(source);
    return reply;
  }
}

final class _SoloudReply implements PlayingReply {
  _SoloudReply(this._soloud, this._source) {
    _events = _source.soundEvents.listen((e) {
      if (e.event == SoundEventType.handleIsNoMoreValid) {
        unawaited(_finish());
      }
    });
  }

  final SoLoud _soloud;
  final AudioSource _source;
  late final SoundHandle _handle;
  late final StreamSubscription<StreamSoundEvent> _events;
  final _done = Completer<void>();
  var _stopped = false;
  var _stoppedAt = Duration.zero;
  int _bytes = 0;

  @override
  void add(Uint8List audio) {
    _bytes += audio.length;
    _soloud.addAudioDataStream(_source, audio);
  }

  @override
  void end() => _soloud.setDataIsEnded(_source);

  @override
  Future<void> get done => _done.future;

  @override
  Duration get position => switch ((_done.isCompleted, _stopped)) {
    (true, false) => Pcm.duration(_bytes),
    (true, true) => _stoppedAt,
    (false, _) => _soloud.getPosition(_handle),
  };

  @override
  Future<void> stop() async {
    if (_done.isCompleted) {
      return;
    }
    _stoppedAt = _soloud.getPosition(_handle);
    _stopped = true;
    await _soloud.stop(_handle);
    await _finish();
  }

  /// _finish ends the reply, played out or stopped, and frees its audio.
  Future<void> _finish() async {
    if (_done.isCompleted) {
      return;
    }
    _done.complete();
    await _events.cancel();
    await _soloud.disposeSource(_source);
  }
}
