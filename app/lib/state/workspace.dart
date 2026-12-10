import 'dart:async';

import 'package:clock/clock.dart';
import 'package:flutter/foundation.dart';

import '../api/api.dart';
import '../screen/session.dart';
import 'bot_feed.dart';
import 'browser.dart';
import 'notifier.dart';
import 'device_marks.dart';
import 'surfaces.dart';

/// How often the computer's status is read while it changes state, and
/// while it rests. The status is not on any bot's stream, so the client
/// polls it.
const _computerPollBusy = Duration(seconds: 3);
const _computerPollIdle = Duration(seconds: 30);

/// How often the server's status is read.
const _serverPoll = Duration(minutes: 1);

/// How old an event may be and still notify. The stream replays a bot's
/// history on every connect, and a notice is for news: what is older shows
/// only as the bot's badge. The age is read against the device's clock, so
/// a device clock this far ahead of the server's mutes the notices.
const _noticeAge = Duration(minutes: 15);

/// Workspace is the signed-in account as the screens see it: every bot's
/// feed, the computer, the server's status, and which chat is in front.
final class Workspace extends ChangeNotifier {
  Workspace({
    required this.api,
    required this.marks,
    required this.browser,
    this.notifier,
  }) : screen = ScreenSession(api);

  final Api api;
  final DeviceMarks marks;
  final Browser browser;
  final Notifier? notifier;
  final ScreenSession screen;

  List<Bot>? bots;
  Object? botsError;
  final feeds = <String, BotFeed>{};
  String? _selected;
  var _foreground = true;
  var _chatCovered = false;

  ComputerStatus? computer;

  /// Why the computer's status cannot be read, such as a server without a
  /// computer backend; null once it is read.
  String? computerProblem;
  ServerStatus? server;

  /// The account's MCP servers, as last read; null until the first read
  /// answers, and on a server without its vault identity, which has none.
  List<McpServer>? mcpServers;

  /// The account's channels, as last read and moved since by the streams'
  /// state changes; null until the first read answers.
  List<Channel>? channels;

  /// Why the last read of the channels failed; null once one answers.
  String? channelsError;

  /// The newest state change of each channel the streams gave, with its
  /// place in the order of all of them and the bot whose stream gave it, so
  /// a read begun before a change does not undo it.
  final _channelChanges = <String, (int, String, ChannelStateChanged)>{};
  var _channelChangeCount = 0;
  final _channelRead = Reread();

  /// The since of the cold-boot fallback the person dismissed.
  DateTime? coldBootSeen;

  /// Whether a wake or recover the person asked for is under way.
  var busy = false;

  Timer? _computerTimer;
  Timer? _serverTimer;
  var _disposed = false;

  /// start loads the bots and begins following the computer and server.
  Future<void> start() async {
    _serverTimer = Timer.periodic(_serverPoll, (_) {
      unawaited(_readServer());
      unawaited(readMcpServers());
      unawaited(readChannels());
    });
    await Future.wait([
      loadBots(),
      readComputer(),
      _readServer(),
      readMcpServers(),
      readChannels(),
    ]);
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
      _spreadChannels();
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
      routinesApi: api,
      memoryApi: api,
      mcpApi: api,
      marks: marks,
      notice: _onEvent,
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
    // A sign-in or an X link finishes in the browser, so the servers and
    // channels are read again when the person comes back.
    if (value) {
      unawaited(readMcpServers());
      unawaited(readChannels());
    }
  }

  /// Whether a screen pushed over the shell, such as Settings or the full
  /// live view, covers the chat.
  set chatCovered(bool value) {
    _chatCovered = value;
    _updateFront();
    notifyListeners();
  }

  bool _inFront(String botId) =>
      _foreground && !_chatCovered && botId == _selected;

  void _updateFront() {
    for (final MapEntry(key: id, value: feed) in feeds.entries) {
      final unread = feed.unread;
      feed.inFront = _inFront(id);
      if (!feed.inFront) {
        continue;
      }
      if (unread) {
        notifier?.dismiss(unreadNoticeId(id));
      }
      if (feed.task case TaskStateChanged(
        to: TaskState.failed,
        :final taskId,
      )) {
        notifier?.dismiss(taskNoticeId(taskId));
      }
    }
  }

  /// _onEvent applies event to the channels, and what it does to the
  /// notifications. A dismissal
  /// applies whether or not the bot's chat is in front, so a card decided
  /// or a form closed while the person reads the chat leaves no notice
  /// behind; a notice shows only for a recent event this device has not
  /// shown.
  void _onEvent(BotFeed feed, BotEvent event, {required bool unseen}) {
    if (event.payload case final ChannelStateChanged change) {
      _channelChanged(feed.bot.id, change);
    }
    final recent = clock.now().difference(event.time) <= _noticeAge;
    switch (noticeFor(feed, event.payload)) {
      case ShowNotice(:final notice) when unseen && recent:
        notifier?.show(notice);
      case DismissNotice(:final id):
        notifier?.dismiss(id);
      case ShowNotice() || null:
    }
  }

  /// Whether any bot has a card that waits for a person.
  bool get anyCardWaiting =>
      feeds.values.any((feed) => feed.openCards.isNotEmpty);

  /// readComputer reads the computer's status now, and schedules the next
  /// read.
  Future<void> readComputer() async {
    _computerTimer?.cancel();
    try {
      _setComputer(await api.computer());
    } on ApiException catch (e) {
      _setProblem(e.message);
    } on Exception catch (e) {
      _setProblem('Cannot reach the server: $e');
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
      readComputer,
    );
  }

  /// _setProblem keeps the last status on screen, if any, and says why the
  /// next one could not be read.
  void _setProblem(String problem) {
    if (!_disposed) {
      computerProblem = problem;
      notifyListeners();
    }
  }

  void _setComputer(ComputerStatus status) {
    if (_disposed) {
      return;
    }
    computerProblem = null;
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
      // A failed read keeps the last status shown; the next poll reads it
      // again.
    }
  }

  /// readMcpServers reads the account's MCP servers. A failed read keeps
  /// the last list shown; the next poll reads it again.
  Future<void> readMcpServers() async {
    try {
      final servers = await api.mcpServers();
      if (!_disposed) {
        mcpServers = servers;
        notifyListeners();
      }
    } on Exception {
      // As _readServer: the next poll reads it again.
    }
  }

  /// readChannels reads the account's channels. A state change the streams
  /// gave after the read began stands over what it answers. A failed read
  /// keeps the last list shown; the next poll reads it again.
  Future<void> readChannels() => _channelRead.run(() async {
    final begun = _channelChangeCount;
    try {
      final read = await api.channels();
      channels = [
        for (final channel in read)
          switch (_channelChanges[channel.id]) {
            (final at, final botId, final change)
                when at > begun && botId == channel.botId =>
              channel.withState(change.state, change.problem),
            _ => channel,
          },
      ];
      channelsError = null;
    } on Exception catch (e) {
      channelsError = e.toString();
    }
    _spreadChannels();
  });

  /// _channelChanged moves a listed channel of botId to its new state, and
  /// reads the channels again for one the list does not hold yet. A change
  /// from another bot's stream is that of an X channel before a link moved
  /// it, so it does not count.
  void _channelChanged(String botId, ChannelStateChanged change) {
    final listed = channels?.where((c) => c.id == change.channelId).firstOrNull;
    if (listed != null && listed.botId != botId) {
      return;
    }
    _channelChanges[change.channelId] = (++_channelChangeCount, botId, change);
    if (listed == null) {
      unawaited(readChannels());
      return;
    }
    channels = [
      for (final c in channels!)
        c.id == change.channelId
            ? c.withState(change.state, change.problem)
            : c,
    ];
    _spreadChannels();
  }

  /// putChannel keeps the channel a change or a Test answered. Its state
  /// stands over a read begun before it, as a stream's change does.
  void putChannel(Channel channel) {
    _channelChanges[channel.id] = (
      ++_channelChangeCount,
      channel.botId,
      ChannelStateChanged(
        channelId: channel.id,
        kind: channel.kind,
        state: channel.state,
        problem: channel.problem,
      ),
    );
    channels = [
      for (final c in channels ?? const <Channel>[])
        if (c.id != channel.id) c,
      channel,
    ];
    _spreadChannels();
  }

  /// _spreadChannels gives each bot's feed its channels.
  void _spreadChannels() {
    if (_disposed) {
      return;
    }
    for (final MapEntry(key: id, value: feed) in feeds.entries) {
      feed.channels = [
        for (final c in channels ?? const <Channel>[])
          if (c.botId == id) c,
      ];
    }
    notifyListeners();
  }

  /// linkX starts a link of the person's X account to bot id and opens X's
  /// sign-in in the browser. The window opens inside the person's tap, as
  /// connectMcp's does.
  Future<void> linkX(String botId) async {
    final window = browser.open();
    try {
      await window.show(await api.linkX(botId));
    } on Object {
      window.close();
      rethrow;
    }
  }

  /// signInMcp connects server id again and opens its sign-in, if it
  /// needs one, in the browser.
  Future<void> signInMcp(String id) =>
      connectMcp(() => api.connectMcpServer(id), signIn: true);

  /// connectMcp runs call, a change or connection of an MCP server, and
  /// opens the sign-in it answers in the browser. When signIn says one is
  /// likely, the window opens before the server answers, inside the
  /// person's tap, since a web browser blocks a popup opened later; it
  /// closes when there is nothing to sign in to. Then the servers are read
  /// again.
  Future<void> connectMcp(
    Future<McpConnection> Function() call, {
    required bool signIn,
  }) async {
    final window = signIn ? browser.open() : null;
    try {
      final url = (await call()).signInUrl;
      if (url == null) {
        window?.close();
      } else {
        await (window ?? browser.open()).show(url);
      }
    } on Object {
      window?.close();
      rethrow;
    } finally {
      await readMcpServers();
    }
  }

  /// wake and recover run the computer's change, reading its status while
  /// the change runs, since the answer can take minutes.
  Future<void> wake() => _change(api.wake);

  Future<void> recover() => _change(api.recover);

  Future<void> _change(Future<ComputerStatus> Function() call) async {
    busy = true;
    unawaited(readComputer());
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
