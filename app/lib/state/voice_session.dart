import 'dart:async';

import 'package:flutter/foundation.dart';

import '../api/api.dart';
import '../voice/devices.dart';
import '../voice/pcm.dart';
import 'bot_feed.dart';

/// One reply, from its start until the client has said how much of it
/// played.
final class _Reply {
  _Reply(this.meter);

  final ReplyMeter meter;

  /// Its player, opened once the reply before it finished playing, so
  /// replies play one after the other; null for a reply stopped before
  /// then.
  late final Future<PlayingReply?> player;

  /// Whether it stopped, by a barge-in or a silence.
  var stopped = false;

  /// Where it was when it stopped.
  var stoppedAt = Duration.zero;

  /// Whether the client sent barge_in or played for it.
  var answered = false;

  /// The player, or null when it did not open: _open reports that failure.
  Future<PlayingReply?> get opened =>
      player.then((p) => p, onError: (Object _) => null);

  /// finished completes once the reply played to its end or stopped.
  Future<void> get finished async => (await opened)?.done;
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

  /// How much of the utterance under way went out: one holds at most
  /// Pcm.maxRecordingBytes, as a recording does.
  var _uttered = 0;

  /// Whether a reply still plays, or waits to: the server may be done with
  /// it while the device has yet to play it out.
  bool get replying => _replies.isNotEmpty;

  /// Whether the socket is open: its first state frame came, and it has
  /// not ended.
  bool get open => state != null && ended == null && !closed;

  VoiceLink? _link;
  Microphone? _microphone;
  StreamSubscription<Uint8List>? _audio;
  final _framer = PcmFramer();
  final _detector = SpeechDetector();

  /// The replies not yet answered, oldest first: the one playing, then
  /// those waiting for it.
  final _replies = <_Reply>[];
  var _disposed = false;

  /// start opens the conversation. It is called from the person's tap,
  /// which a browser asks before a page may play sound. A disposed session
  /// opens nothing: its dispose has closed what it held, and a retry that
  /// waited for the old socket to close reaches start after it.
  Future<void> start() async {
    if (_disposed) {
      return;
    }
    state = null;
    taskId = null;
    ended = null;
    closed = false;
    pushing = false;
    final player = _devices.player();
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

  /// Whether the client sends what the microphone hears: once the socket is
  /// open, always in realtime, which finds where the person stops itself, and
  /// between a press and its release in pipeline. The socket drops what is
  /// sent before it opens, which would cut the start off an utterance.
  bool get _sending => open && (mode == VoiceMode.realtime || pushing);

  void _heard(Uint8List chunk) {
    for (final frame in _framer.add(chunk)) {
      if (_sending) {
        _send(frame);
      }
      // The person speaking over a reply stops it, as a tap on Stop
      // speaking does.
      if (_replies.isNotEmpty && _detector.add(frame)) {
        unawaited(stopSpeaking());
      }
    }
  }

  /// _send sends frame of what the person says. In pipeline, an utterance
  /// that reaches its limit ends there, so what was said is transcribed.
  void _send(Uint8List frame) {
    if (mode == VoiceMode.realtime) {
      _link?.sendAudio(frame);
      return;
    }
    final room = Pcm.maxRecordingBytes - _uttered;
    final kept = frame.length <= room
        ? frame
        : Uint8List.sublistView(frame, 0, room);
    _link?.sendAudio(kept);
    _uttered += kept.length;
    if (_uttered >= Pcm.maxRecordingBytes) {
      release();
    }
  }

  /// press starts the person's utterance in pipeline mode; a reply playing
  /// stops, since the person talks over it. Before the socket opens it starts
  /// nothing: the utterance would reach the server with its start cut off.
  Future<void> press() async {
    if (!open) {
      return;
    }
    pushing = true;
    _uttered = 0;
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

  /// stopSpeaking stops the reply playing, and those waiting for it, and
  /// tells the server how much of each played. The task goes on.
  Future<void> stopSpeaking() async {
    final link = _link;
    final replies = [..._replies];
    _replies.clear();
    for (final reply in replies) {
      reply.answered = true;
    }
    _notify();
    await _stop(replies);
    for (final reply in replies) {
      link?.send(
        BargeIn(reply.meter.replyId, reply.meter.played(reply.stoppedAt)),
      );
    }
  }

  /// stopTask stops the task the conversation follows, as Stop does.
  Future<void> stopTask() async {
    if (taskId case final id?) {
      await feed.stop(id);
    }
  }

  /// _stop stops replies, oldest first. Each is marked first, so one that
  /// waits for an earlier one never opens its player.
  Future<void> _stop(List<_Reply> replies) async {
    for (final reply in replies) {
      reply.stopped = true;
    }
    _detector.reset();
    for (final reply in replies) {
      if (await reply.opened case final player?) {
        reply.stoppedAt = player.position;
        await player.stop();
      }
    }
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
        _replies.add(_open(player, ReplyMeter(replyId), _replies.lastOrNull));
      // The frame reader lets audio and an end come only for the reply that
      // started last, and a silence only name it.
      case ReplyAudio(:final audio):
        if (_replies.lastOrNull case final reply? when !reply.stopped) {
          reply.meter.received(audio);
          unawaited(reply.opened.then((p) => _play(reply, p, audio)));
        }
      case ReplyEnded():
        if (_replies.lastOrNull case final reply? when !reply.stopped) {
          unawaited(reply.opened.then((p) => _end(reply, p)));
          unawaited(reply.finished.then((_) => _answer(link, reply)));
        }
      case ReplySilenced():
        // The person spoke over what plays: every reply still to be heard
        // stops, each answered as it stopped.
        final replies = [..._replies];
        await _stop(replies);
        for (final reply in replies) {
          _answer(link, reply);
        }
      case VoiceDenied(:final approvalId):
        feed.deniedByVoice(approvalId);
      case VoiceError(:final error):
        ended = error;
    }
    _notify();
  }

  /// _open starts reply meter's playback once the reply before it, if any,
  /// finished playing.
  _Reply _open(ReplyPlayer player, ReplyMeter meter, _Reply? before) {
    final reply = _Reply(meter);
    reply.player = () async {
      await before?.finished;
      return reply.stopped ? null : await player.open();
    }();
    unawaited(reply.player.then((_) {}, onError: _fail));
    return reply;
  }

  static void _play(_Reply reply, PlayingReply? player, Uint8List audio) {
    if (player != null && !reply.stopped) {
      player.add(audio);
    }
  }

  static void _end(_Reply reply, PlayingReply? player) {
    if (player != null && !reply.stopped) {
      player.end();
    }
  }

  /// _answer says how much of reply played, once: all it received when it
  /// played to its end, or where it stopped. An answered reply no longer
  /// plays, so speech or a tap does not stop it again.
  void _answer(VoiceLink link, _Reply reply) {
    if (reply.answered) {
      return;
    }
    reply.answered = true;
    _replies.remove(reply);
    final played = reply.stopped ? reply.stoppedAt : reply.meter.receivedTime;
    link.send(PlayedReply(reply.meter.replyId, reply.meter.played(played)));
    _notify();
  }

  void _fail(Object error) {
    ended ??= error;
    unawaited(_close().then((_) => _notify()));
  }

  /// _close ends the socket, the microphone and the replies.
  Future<void> _close() async {
    final link = _link;
    final microphone = _microphone;
    final replies = [..._replies];
    _link = null;
    _microphone = null;
    _replies.clear();
    unawaited(_audio?.cancel());
    _audio = null;
    await _stop(replies);
    await link?.close();
    await microphone?.stop();
    await microphone?.dispose();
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
