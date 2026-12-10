import 'dart:async';

import 'package:clock/clock.dart';
import 'package:flutter/foundation.dart';

import '../api/api.dart';
import '../screen/session.dart';
import 'bot_feed.dart';
import 'browser.dart';
import 'mcp_returns.dart';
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
    this.returns,
  }) : screen = ScreenSession(api);

  final Api api;
  final DeviceMarks marks;
  final Browser browser;
  final Notifier? notifier;

  /// The returns of MCP sign-ins that reach this device, or null where the
  /// platform hears none, so a sign-in cannot finish here.
  final Stream<McpReturn>? returns;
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

  /// The since of the cold-boot fallback the person dismissed.
  DateTime? coldBootSeen;

  /// Whether a wake or recover the person asked for is under way.
  var busy = false;

  Timer? _computerTimer;
  Timer? _serverTimer;
  var _disposed = false;

  /// The state of each MCP sign-in this client started and has not taken the
  /// return of. Every tab of the client on the origin sees every return, so
  /// a return is taken up only when its state is in here: a return for a
  /// sign-in another tab, another account or someone else started finishes
  /// nothing here, and posts nothing that the server would refuse and spend.
  final _started = <String>{};

  StreamSubscription<McpReturn>? _returnSubscription;
  final _signInNotices = StreamController<String>.broadcast();

  /// What became of each sign-in this client took the return of, for the
  /// person to read.
  Stream<String> get mcpSignInNotices => _signInNotices.stream;

  /// start loads the bots and begins following the computer and server.
  Future<void> start() async {
    _serverTimer = Timer.periodic(_serverPoll, (_) {
      unawaited(_readServer());
      unawaited(readMcpServers());
    });
    _returnSubscription = returns?.listen((r) => unawaited(_takeUp(r)));
    await Future.wait([
      loadBots(),
      readComputer(),
      _readServer(),
      readMcpServers(),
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
      notice: _notice,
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
    // A sign-in finishes in the browser, so the servers are read again
    // when the person comes back.
    if (value) {
      unawaited(readMcpServers());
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

  /// _notice applies what event does to the notifications. A dismissal
  /// applies whether or not the bot's chat is in front, so a card decided
  /// or a form closed while the person reads the chat leaves no notice
  /// behind; a notice shows only for a recent event this device has not
  /// shown.
  void _notice(BotFeed feed, BotEvent event, {required bool unseen}) {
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

  /// signInMcp connects server id again and opens its sign-in, if it
  /// needs one, in the browser.
  Future<void> signInMcp(String id) =>
      connectMcp(() => api.connectMcpServer(id), signIn: true);

  /// connectMcp runs call, a change or connection of an MCP server, and
  /// opens the sign-in it answers in the browser. When signIn says one is
  /// likely, the window opens before the server answers, inside the
  /// person's tap, since a web browser blocks a popup opened later; it
  /// closes when there is nothing to sign in to. The sign-in's return finishes
  /// it here, in the tab that started it, so a sign-in on a platform that
  /// hears no return opens nothing. Then the servers are read again.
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
        await (window ?? browser.open()).show(_remember(url));
      }
    } on Object {
      window?.close();
      rethrow;
    } finally {
      await readMcpServers();
    }
  }

  /// _remember remembers the sign-in at url as this client's, and returns
  /// url. It throws when the sign-in cannot return here: the platform hears
  /// no return, or the address has no state to recognize it by.
  Uri _remember(Uri url) {
    final state = url.queryParameters['state'];
    if (returns == null) {
      throw Exception(
        'This app cannot finish an MCP sign-in. Open dalbang in a web '
        'browser to sign in.',
      );
    }
    if (state == null) {
      throw const ProtocolException('sign_in_url has no state');
    }
    _started.add(state);
    return url;
  }

  /// _takeUp finishes the sign-in that r returned, when this client started
  /// it, with the session this client holds, and says what came of it.
  Future<void> _takeUp(McpReturn r) async {
    if (!_started.remove(r.state)) {
      return;
    }
    try {
      final server = await api.finishMcpSignIn(r.state, r.handoff);
      _say('${server.name} is signed in, and your bots can use its tools.');
    } on Exception catch (e) {
      _say(switch (e) {
        ApiException(code: ErrorCode.notFound) =>
          'The sign-in was used already, or it is not one this account '
              'started. Start it again from the server that needs it.',
        ApiException(code: ErrorCode.expired) =>
          'The sign-in took more than ten minutes. Start it again.',
        _ => 'The sign-in did not finish: $e',
      });
    }
    await readMcpServers();
  }

  void _say(String text) {
    if (!_signInNotices.isClosed) {
      _signInNotices.add(text);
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
    unawaited(_returnSubscription?.cancel());
    unawaited(_signInNotices.close());
    for (final feed in feeds.values) {
      feed.dispose();
    }
    screen.dispose();
    super.dispose();
  }
}
