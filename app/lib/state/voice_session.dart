import 'dart:async';

import 'package:flutter/foundation.dart';

import '../api/api.dart';
import '../voice/devices.dart';
import '../voice/pcm.dart';
import 'bot_feed.dart';

/// One reply as it plays.
final class _Reply {
  _Reply(this.meter, this.player);

  final ReplyMeter meter;
  final PlayingReply player;

  /// Whether it stopped, by a barge-in or a silence.
  var stopped = false;

  /// Where it was when it stopped.
  var stoppedAt = Duration.zero;

  /// Whether the client answered played for it.
  var answered = false;
}

/// VoiceSession is one spoken conversation with a bot, as the chat shows
/// it while it lasts: it streams the microphone to the voice socket, plays
/// each reply, and says how much of it played. It sends no decision on any
/// card: the socket's messages carry none, so voice cannot allow.
final class VoiceSession extends ChangeNotifier {
  VoiceSession({
    required this.feed,
    required this._api,
    required this.mode,
    required this._devices,
  });

  final BotFeed feed;
  final VoiceApi _api;
  final VoiceMode mode;
  final VoiceDevices _devices;

  /// What the conversation is doing; null until its first state frame.
  VoiceState? state;

  /// The bot's task the conversation follows, as the last state frame said.
  String? taskId;

  /// Why the conversation ended: the error frame's error, a protocol or
  /// device failure, or null while it lasts. closed tells an ending without
  /// a reason.
  Object? ended;
  var closed = false;

  /// Whether the person is talking in pipeline mode, between a press and
  /// its release.
  var pushing = false;

  /// The cards the person denied by voice in this conversation.
  final denied = <String>{};

  VoiceLink? _link;
  Microphone? _microphone;
  ReplyPlayer? _player;
  StreamSubscription<Uint8List>? _audio;
  final _framer = PcmFramer();
  final _detector = SpeechDetector();
  _Reply? _reply;
  var _disposed = false;

  /// start opens the conversation. It is called from the person's tap,
  /// which a browser asks before a page may play sound.
  Future<void> start() async {
    state = null;
    taskId = null;
    ended = null;
    closed = false;
    pushing = false;
    final player = _player = _devices.player();
    final microphone = _microphone = _devices.microphone();
    final link = _link = _api.openVoice(feed.bot.id, mode);
    _notify();
    unawaited(_follow(link, player));
    try {
      await player.prepare();
      final audio = await microphone.listen();
      if (_disposed || !identical(_link, link)) {
        return;
      }
      _audio = audio.listen(_heard, onError: _fail);
    } on Exception catch (e) {
      _fail(e);
    }
  }

  /// retry ends what is left of the conversation and opens it again.
  Future<void> retry() async {
    await _close();
    await start();
  }

  /// Whether the client sends what the microphone hears: always in
  /// realtime, which finds where the person stops itself, and between a
  /// press and its release in pipeline.
  bool get _sending => mode == VoiceMode.realtime || pushing;

  void _heard(Uint8List chunk) {
    for (final frame in _framer.add(chunk)) {
      if (_sending) {
        _link?.sendAudio(frame);
      }
      // The person speaking over a reply stops it, as a tap on Stop
      // speaking does.
      if (_reply case final reply? when !reply.stopped) {
        if (_detector.add(frame)) {
          unawaited(stopSpeaking());
        }
      }
    }
  }

  /// press starts the person's utterance in pipeline mode; a reply playing
  /// stops, since the person talks over it.
  Future<void> press() async {
    pushing = true;
    _notify();
    await stopSpeaking();
  }

  /// release ends the utterance, which the server then transcribes.
  void release() {
    pushing = false;
    _framer.reset();
    _link?.send(const EndOfSpeech());
    _notify();
  }

  /// stopSpeaking stops the reply playing and tells the server how much of
  /// it played. The task goes on.
  Future<void> stopSpeaking() async {
    final reply = _reply;
    if (reply == null || reply.stopped) {
      return;
    }
    await _stop(reply);
    _link?.send(
      BargeIn(reply.meter.replyId, reply.meter.played(reply.stoppedAt)),
    );
  }

  /// stopTask stops the task the conversation follows, as Stop does.
  Future<void> stopTask() async {
    if (taskId case final id?) {
      await feed.stop(id);
    }
  }

  Future<void> _stop(_Reply reply) async {
    reply.stopped = true;
    reply.stoppedAt = reply.player.position;
    _detector.reset();
    await reply.player.stop();
  }

  Future<void> _follow(VoiceLink link, ReplyPlayer player) async {
    try {
      await for (final frame in link.frames) {
        if (!identical(_link, link)) {
          return;
        }
        await _on(link, player, frame);
      }
      closed = true;
    } on Exception catch (e) {
      ended ??= e;
    }
    if (identical(_link, link)) {
      await _close();
      _notify();
    }
  }

  Future<void> _on(VoiceLink link, ReplyPlayer player, VoiceFrame frame) async {
    switch (frame) {
      case VoiceStateFrame(:final state, :final taskId):
        this.state = state;
        this.taskId = taskId;
      case ReplyStarted(:final replyId):
        _detector.reset();
        _reply = _Reply(ReplyMeter(replyId), await player.open());
      // The frame reader lets audio, an end and a silence come only for
      // the reply that started last.
      case ReplyAudio(:final audio):
        if (_reply case final reply? when !reply.stopped) {
          reply.meter.received(audio);
          reply.player.add(audio);
        }
      case ReplyEnded():
        if (_reply case final reply? when !reply.stopped) {
          reply.player.end();
          unawaited(reply.player.done.then((_) => _answer(link, reply)));
        }
      case ReplySilenced():
        if (_reply case final reply?) {
          if (!reply.stopped) {
            await _stop(reply);
          }
          _answer(link, reply);
        }
      case VoiceDenied(:final approvalId):
        denied.add(approvalId);
        feed.deniedByVoice(approvalId);
      case VoiceError(:final error):
        ended = error;
    }
    _notify();
  }

  /// _answer says how much of reply played, once: all it received when it
  /// played to its end, or where it stopped.
  void _answer(VoiceLink link, _Reply reply) {
    if (reply.answered) {
      return;
    }
    reply.answered = true;
    final played = reply.stopped ? reply.stoppedAt : reply.player.position;
    link.send(PlayedReply(reply.meter.replyId, reply.meter.played(played)));
  }

  void _fail(Object error) {
    ended ??= error;
    unawaited(_close().then((_) => _notify()));
  }

  /// _close ends the socket, the microphone and the players.
  Future<void> _close() async {
    final link = _link;
    final microphone = _microphone;
    final player = _player;
    final reply = _reply;
    _link = null;
    _microphone = null;
    _player = null;
    _reply = null;
    unawaited(_audio?.cancel());
    _audio = null;
    if (reply != null && !reply.stopped) {
      await reply.player.stop();
    }
    await link?.close();
    await microphone?.stop();
    await microphone?.dispose();
    await player?.dispose();
  }

  void _notify() {
    if (!_disposed) {
      notifyListeners();
    }
  }

  @override
  void dispose() {
    _disposed = true;
    unawaited(_close());
    super.dispose();
  }
}
