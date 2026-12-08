import 'dart:async';

import 'package:flutter/foundation.dart';

import '../api/api.dart';
import '../screen/session.dart';
import 'bot_feed.dart';
import 'notifier.dart';
import 'read_marks.dart';
import 'surfaces.dart';

/// How often the computer's status is read while it changes state, and
/// while it rests. The status is not on any bot's stream, so the client
/// polls it.
const _computerPollBusy = Duration(seconds: 3);
const _computerPollIdle = Duration(seconds: 30);

/// How often the server's status is read.
const _serverPoll = Duration(minutes: 1);

/// Workspace is the signed-in account as the screens see it: every bot's
/// feed, the computer, the server's status, and which chat is in front.
final class Workspace extends ChangeNotifier {
  Workspace({required this.api, required this.marks, this.notifier})
    : screen = ScreenSession(api);

  final Api api;
  final ReadMarks marks;
  final Notifier? notifier;
  final ScreenSession screen;

  List<Bot>? bots;
  Object? botsError;
  final feeds = <String, BotFeed>{};
  String? _selected;
  var _foreground = true;

  ComputerStatus? computer;
  ServerStatus? server;

  /// The since of the cold-boot fallback the person dismissed.
  DateTime? coldBootSeen;

  /// Whether a wake or recover the person asked for is under way.
  var busy = false;

  Timer? _computerTimer;
  Timer? _serverTimer;
  var _disposed = false;

  /// start loads the bots and begins following the computer and server.
  Future<void> start() async {
    _serverTimer = Timer.periodic(_serverPoll, (_) => _readServer());
    await Future.wait([loadBots(), _readComputer(), _readServer()]);
  }

  Future<void> loadBots() async {
    botsError = null;
    notifyListeners();
    try {
      final list = await api.bots();
      if (_disposed) {
        return;
      }
      bots = list;
      list.forEach(_follow);
    } on Exception catch (e) {
      botsError = e;
    }
    _notify();
  }

  void _follow(Bot bot) {
    final existing = feeds[bot.id];
    if (existing != null) {
      existing.bot = bot;
      return;
    }
    final feed = BotFeed(
      bot: bot,
      chat: api,
      vault: api,
      marks: marks,
      onUnseen: _onUnseen,
    )..addListener(notifyListeners);
    feeds[bot.id] = feed;
    feed.inFront = _inFront(bot.id);
    unawaited(feed.start());
  }

  Future<Bot> createBot(BotSettings settings) async {
    final bot = await api.createBot(settings);
    bots = [...?bots, bot];
    _follow(bot);
    _notify();
    return bot;
  }

  /// The bot whose chat is open, if any.
  BotFeed? get selected => feeds[_selected];

  void select(String? botId) {
    _selected = botId;
    _updateFront();
    notifyListeners();
  }

  /// Whether the app is in front of the person on this device.
  set foreground(bool value) {
    _foreground = value;
    _updateFront();
  }

  bool _inFront(String botId) => _foreground && botId == _selected;

  void _updateFront() {
    for (final MapEntry(key: id, value: feed) in feeds.entries) {
      final unread = feed.unread;
      feed.inFront = _inFront(id);
      if (feed.inFront && unread) {
        notifier?.dismiss(unreadNoticeId(id));
      }
    }
  }

  void _onUnseen(BotFeed feed, EventPayload payload) {
    switch (noticeFor(feed.bot, payload)) {
      case ShowNotice(:final notice):
        notifier?.show(notice);
      case DismissNotice(:final id):
        notifier?.dismiss(id);
      case null:
    }
  }

  /// Whether any bot has a card that waits for a person.
  bool get anyCardWaiting =>
      feeds.values.any((feed) => feed.openCards.isNotEmpty);

  Future<void> _readComputer() async {
    _computerTimer?.cancel();
    try {
      _setComputer(await api.computer());
    } on Exception {
      // The next poll tries again; the last status stays on screen.
    }
    if (_disposed) {
      return;
    }
    final state = computer?.state;
    final changing =
        busy ||
        state == ComputerState.provisioning ||
        state == ComputerState.booting ||
        state == ComputerState.resetting;
    _computerTimer = Timer(
      changing ? _computerPollBusy : _computerPollIdle,
      _readComputer,
    );
  }

  void _setComputer(ComputerStatus status) {
    if (_disposed) {
      return;
    }
    final wasFailed = computer?.state == ComputerState.failed;
    computer = status;
    screen.computerReady = status.state == ComputerState.ready;
    if (status.state == ComputerState.failed && !wasFailed && !_foreground) {
      notifier?.show(
        const Notice(computerNoticeId, 'Your computer failed', ''),
      );
    } else if (status.state != ComputerState.failed && wasFailed) {
      notifier?.dismiss(computerNoticeId);
    }
    notifyListeners();
  }

  Future<void> _readServer() async {
    try {
      final status = await api.serverStatus();
      if (!_disposed) {
        server = status;
        notifyListeners();
      }
    } on Exception {
      // A server that does not report its status shows no server banner.
    }
  }

  /// wake and recover run the computer's change, reading its status while
  /// the change runs, since the answer can take minutes.
  Future<void> wake() => _change(api.wake);

  Future<void> recover() => _change(api.recover);

  Future<void> _change(Future<ComputerStatus> Function() call) async {
    busy = true;
    unawaited(_readComputer());
    try {
      _setComputer(await call());
    } finally {
      busy = false;
      _notify();
    }
  }

  void dismissColdBoot() {
    coldBootSeen = computer?.since;
    notifyListeners();
  }

  void _notify() {
    if (!_disposed) {
      notifyListeners();
    }
  }

  @override
  void dispose() {
    _disposed = true;
    _computerTimer?.cancel();
    _serverTimer?.cancel();
    for (final feed in feeds.values) {
      feed.dispose();
    }
    screen.dispose();
    super.dispose();
  }
}
