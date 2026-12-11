import 'dart:async';

import 'package:clock/clock.dart';
import 'package:flutter/foundation.dart';

import '../api/api.dart';
import '../screen/session.dart';
import 'bot_feed.dart';
import 'browser.dart';
import 'mcp_returns.dart';
import 'mcp_starts.dart';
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

/// How long the events that came with an attention raised in the chat in
/// front have to end it before the chat acknowledges it.
const _ackSettle = Duration(seconds: 1);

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
    this.closePages,
    this.returns = const Stream.empty(),
    McpStarts? starts,
  }) : screen = ScreenSession(api),
       starts = starts ?? MemoryMcpStarts();

  final Api api;
  final DeviceMarks marks;
  final Browser browser;
  final Notifier? notifier;

  /// The returns of MCP sign-ins and X links that reach this device: over the
  /// web's channels, or as the links a native app is opened with.
  final Stream<McpReturn> returns;

  /// The MCP sign-ins this client started and has not taken the return of.
  /// Every tab of the web client sees every return, and the system hands a
  /// native app every dalbang:// link, so a return is taken up only when its
  /// state is in here: a return for a sign-in another tab, another account or
  /// someone else started finishes nothing here, and posts nothing that the
  /// server would refuse and spend.
  final McpStarts starts;
  final ScreenSession screen;

  /// closePages closes the pages that cover the chat, such as Settings, so
  /// an opened bot's chat comes in front.
  final void Function()? closePages;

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

  /// The channel each change or Test the person saved answered, with its
  /// place in the same order, so a read begun before a save does not undo
  /// it: the saved channel stands whole over what the read lists, as the
  /// state of a stream's change does.
  final _channelSaves = <String, (int, Channel)>{};
  var _channelChangeCount = 0;
  final _channelRead = Reread();

  /// The since of the cold-boot fallback the person dismissed.
  DateTime? coldBootSeen;

  /// Whether a wake or recover the person asked for is under way.
  var busy = false;

  /// The signed-in account, once read: whether it is the instance admin.
  Account? account;

  /// The account's team and its place there; null while it is in none.
  TeamView? team;

  /// The team's members, Team Bots, as last read while in a team.
  List<Member>? members;
  List<Bot>? teamBots;

  /// The name of the team the server stopped answering for the account,
  /// which removed it (row 29), until the person dismisses it.
  String? lostTeam;

  /// The policy limits and retention the person dismissed (rows 31 and
  /// 32); a change of them shows their banner again.
  (NetworkPolicy, bool)? limitsSeen;
  Retention? retentionSeen;

  Timer? _computerTimer;
  Timer? _serverTimer;
  var _disposed = false;

  /// The attentions raised and not yet ended that this device knows of.
  final _attentions = <String, _Attention>{};

  /// The attentions this device acknowledged, so it tells the server once.
  final _acknowledged = <String>{};

  /// Waits for the events that come with an attention raised in the chat
  /// in front, then acknowledges: a history replayed on connect raises and
  /// ends its attentions together, and those need no acknowledgement.
  Timer? _ackTimer;

  /// The subjects whose notice shows, by notice id: a subject notifies
  /// once while its notice shows, and again once that is gone.
  final _notified = <String, String>{};

  /// How many answers each bot has posted, so a message's attention knows
  /// whether the unread notice still shows its answer or a later one.
  final _answers = <String, int>{};

  /// The notices of the openings taken while the app was not in front,
  /// which count as seen once it comes in front.
  final _tappedAway = <String>{};

  /// The state of each X link this client started and has not taken the
  /// return of, kept as [starts] keeps the MCP sign-ins': a tab of the web
  /// client takes up only the returns of the links it started.
  final _startedX = <String>{};

  StreamSubscription<McpReturn>? _returnSubscription;
  final _signInNotices = StreamController<String>.broadcast();

  /// What became of each sign-in and X link this client took the return of,
  /// for the person to read.
  Stream<String> get mcpSignInNotices => _signInNotices.stream;

  /// start loads the bots and begins following the computer and server,
  /// and takes what the person opened from outside the window.
  Future<void> start() async {
    _serverTimer = Timer.periodic(_serverPoll, (_) {
      unawaited(_readServer());
      unawaited(readMcpServers());
      unawaited(readChannels());
      unawaited(readTeam());
    });
    _returnSubscription = returns.listen((r) => unawaited(_takeUp(r)));
    notifier?.openings.addListener(_takeOpening);
    _takeOpening();
    await Future.wait([
      loadBots(),
      readComputer(),
      _readServer().then((_) => _renewPush()),
      readMcpServers(),
      readChannels(),
      _readAccount(),
      readTeam(),
    ]);
  }

  Future<void> _readAccount() async {
    try {
      final me = await api.me();
      if (!_disposed) {
        account = me;
        notifyListeners();
      }
    } on Exception {
      // Without the account the admin's forms stay hidden; the server
      // refuses them to anyone else in any case.
    }
  }

  /// readTeam reads the account's team, then its members and Team Bots.
  /// The team is not on any bot's stream, so the client polls it. A team
  /// that answers not_found after it answered is one the account was
  /// removed from: the server made its shared bots private and archived
  /// its chats, so the bots are read again. Any other failure keeps what
  /// was read; the next poll reads it again.
  Future<void> readTeam() async {
    final TeamView view;
    try {
      view = await api.team();
    } on ApiException catch (e) {
      if (e.code == ErrorCode.notFound) {
        _leftTeam();
      }
      return;
    } on Exception {
      return;
    }
    if (_disposed) {
      return;
    }
    team = view;
    lostTeam = null;
    notifier?.dismiss(teamNoticeId);
    notifyListeners();
    await Future.wait([
      _readTeamLists(view.team.id),
      if (bots != null) _refreshBots(),
    ]);
  }

  void _leftTeam() {
    final was = team;
    if (_disposed || was == null) {
      return;
    }
    team = null;
    members = null;
    teamBots = null;
    lostTeam = was.team.name;
    if (!_foreground) {
      notifier?.show(
        Notice(teamNoticeId, 'You were removed from ${was.team.name}', ''),
      );
    }
    notifyListeners();
    unawaited(_refreshBots());
  }

  Future<void> _readTeamLists(String teamId) async {
    try {
      final (people, shared) = await (api.members(teamId), api.teamBots()).wait;
      if (!_disposed && team?.team.id == teamId) {
        members = people;
        teamBots = shared;
        notifyListeners();
      }
    } on Object {
      // As readTeam: the next poll reads them again.
    }
  }

  /// _refreshBots reads the bots again, keeping the list shown when the
  /// read fails.
  Future<void> _refreshBots() async {
    try {
      final list = await api.bots();
      if (!_disposed) {
        bots = list;
        list.forEach(_follow);
        notifyListeners();
      }
    } on Exception {
      // As readTeam: the next poll reads them again.
    }
  }

  /// setTeam keeps a team a screen changed, such as a new policy.
  void setTeam(Team changed) {
    final view = team;
    if (view != null && view.team.id == changed.id) {
      team = TeamView(changed, view.membership);
      notifyListeners();
    }
  }

  /// joinTeam puts the account into the team of an invite code.
  Future<void> joinTeam(String code) async {
    await api.joinTeam(code);
    await readTeam();
  }

  /// shareBot shares one of the account's bots with its team, or makes it
  /// private, and reads the Team Bots again.
  Future<void> shareBot(Bot bot, {required bool shared}) async {
    _keepBot(await api.shareBot(bot.id, shared: shared));
    if (team case final view?) {
      await _readTeamLists(view.team.id);
    }
  }

  /// openTeamBot opens the account's chat with a Team Bot, which the
  /// server creates on first use, and puts it in front.
  Future<void> openTeamBot(Bot teamBot) async {
    final chat = await api.openTeamBotChat(teamBot.id);
    _keepBot(chat);
    select(chat.id);
  }

  void _keepBot(Bot bot) {
    final list = bots ?? const <Bot>[];
    bots = list.any((b) => b.id == bot.id)
        ? [for (final b in list) b.id == bot.id ? bot : b]
        : [...list, bot];
    _follow(bot);
    _notify();
  }

  /// Whether bot is a chat whose Team Bot its team no longer shares (row
  /// 30). Only a list of Team Bots the server answered can say so.
  bool chatUnshared(Bot bot) {
    final shared = teamBots;
    final teamBot = bot.teamBotId;
    return teamBot != null &&
        bot.status == BotStatus.archived &&
        shared != null &&
        !shared.any((b) => b.id == teamBot);
  }

  /// The name of the member with accountId, or the id while none is known.
  String personName(String accountId) =>
      members?.where((m) => m.accountId == accountId).firstOrNull?.name ??
      accountId;

  /// teamBanners are the banners every bot's chat shows for the team:
  /// removed from it, its policy's limits and its retention, each until
  /// the person dismisses it.
  List<ChatBanner> get teamBanners {
    final policy = team?.team.policy;
    return [
      if (lostTeam case final name?) lostTeamBanner(name),
      if (policy != null && (policy.network, policy.rootCommands) != limitsSeen)
        ?limitsBanner(policy),
      if (policy != null && policy.retention != retentionSeen)
        ?retentionBanner(policy.retention),
    ];
  }

  void dismissLostTeam() {
    lostTeam = null;
    notifyListeners();
  }

  void dismissLimits() {
    if (team?.team.policy case final policy?) {
      limitsSeen = (policy.network, policy.rootCommands);
      notifyListeners();
    }
  }

  void dismissRetention() {
    retentionSeen = team?.team.policy.retention;
    notifyListeners();
  }

  /// _takeOpening puts the chat of an opened bot in front. A tapped
  /// notification also counts as seeing its subject; it decides nothing.
  void _takeOpening() {
    final opening = notifier?.openings.take();
    if (opening == null) {
      return;
    }
    select(opening.botId);
    closePages?.call();
    if (opening.noticeId case final noticeId?) {
      _tappedAway.add(noticeId);
    }
    _acknowledgeTapped();
  }

  /// _acknowledgeTapped acknowledges the attentions of the notices the
  /// person tapped, once the app is in front of them: a tap that reaches an
  /// app whose window stays hidden shows the person nothing.
  void _acknowledgeTapped() {
    if (!_foreground) {
      return;
    }
    for (final MapEntry(key: id, value: attention) in _attentions.entries) {
      if (_tappedAway.contains(attention.noticeId)) {
        _acknowledge(id);
      }
    }
    _tappedAway.clear();
  }

  /// _renewPush subscribes this session to the pushes of the browser's
  /// subscription: a subscription belongs to the session that made it, and
  /// a page signs in to a new session each time it loads.
  Future<void> _renewPush() async {
    final key = server?.pushKey;
    final push = notifier?.webPush;
    if (key == null || push == null) {
      return;
    }
    try {
      if (await push.current() case final subscription?) {
        await api.subscribePush(subscription);
      }
    } on Exception {
      // Settings shows whether push is on; the browser's notifications
      // still show while the page is open.
    }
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
    _acknowledgeTapped();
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
    _acknowledgeInFront();
    for (final MapEntry(key: id, value: feed) in feeds.entries) {
      final unread = feed.unread;
      feed.inFront = _inFront(id);
      if (!feed.inFront) {
        continue;
      }
      if (unread) {
        _dismiss(unreadNoticeId(id));
      }
      if (feed.task case TaskStateChanged(
        to: TaskState.failed,
        :final taskId,
      )) {
        _dismiss(taskNoticeId(taskId));
      }
    }
  }

  /// _onEvent applies event to the channels, and what it does to the
  /// notifications. A dismissal
  /// applies whether or not the bot's chat is in front, so a card decided
  /// or a form closed while the person reads the chat leaves no notice
  /// behind; a notice shows only for a recent event this device has not
  /// shown.
  ///
  /// A notice shows once for its subject. An attention ties a notice to
  /// the server's escalation: the chat in front acknowledges it, and its end
  /// dismisses the notice on every device.
  void _onEvent(BotFeed feed, BotEvent event, {required bool unseen}) {
    if (event.payload case final ChannelStateChanged change) {
      _channelChanged(feed.bot.id, change);
    }
    final botId = feed.bot.id;
    switch (event.payload) {
      case AttentionRaised(:final attentionId, :final kind, :final subjectId):
        _attentions[attentionId] = _Attention(
          botId,
          attentionNoticeId(kind, subjectId, botId),
          kind == AttentionKind.message ? _answers[botId] ?? 0 : null,
        );
        if (feed.inFront) {
          _ackTimer?.cancel();
          _ackTimer = Timer(_ackSettle, _acknowledgeInFront);
        }
        return;
      case AttentionEnded(:final attentionId):
        final attention = _attentions.remove(attentionId);
        if (attention != null &&
            (attention.answers == null ||
                _answers[botId] == attention.answers)) {
          _dismiss(attention.noticeId);
        }
        return;
      case _:
    }
    final recent = clock.now().difference(event.time) <= _noticeAge;
    final subject = switch (event.payload) {
      MessagePosted(:final taskId) => 'message:$taskId',
      _ => null,
    };
    final change = noticeFor(feed, event.payload);
    if (subject != null && change is ShowNotice) {
      _answers[botId] = (_answers[botId] ?? 0) + 1;
    }
    switch (change) {
      case ShowNotice(:final notice)
          when unseen &&
              recent &&
              _notified[notice.id] != (subject ?? notice.id):
        _notified[notice.id] = subject ?? notice.id;
        notifier?.show(notice);
      case DismissNotice(:final id):
        _dismiss(id);
      case ShowNotice() || null:
    }
  }

  /// _dismiss takes notice id away, and lets its subject notify again.
  void _dismiss(String id) {
    _notified.remove(id);
    notifier?.dismiss(id);
  }

  /// _acknowledgeInFront acknowledges every attention whose bot's chat is
  /// in front: seeing a chat is seeing every attention it shows.
  void _acknowledgeInFront() {
    for (final MapEntry(key: attentionId, value: attention)
        in _attentions.entries) {
      if (_inFront(attention.botId)) {
        _acknowledge(attentionId);
      }
    }
  }

  /// _acknowledge tells the server, once, that the person saw the
  /// attention's subject. It decides nothing: a card still waits for Allow
  /// or Deny. A failed call is tried again the next time the chat comes in
  /// front.
  void _acknowledge(String attentionId) {
    if (!_acknowledged.add(attentionId)) {
      return;
    }
    unawaited(
      api.acknowledgeAttention(attentionId).catchError((Object _) {
        _acknowledged.remove(attentionId);
      }),
    );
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

  /// readChannels reads the account's channels. A channel the person saved,
  /// and a state change the streams gave, after the read began stand over
  /// what it answers. A failed read keeps the last list shown; the next
  /// poll reads it again.
  Future<void> readChannels() => _channelRead.run(() async {
    final begun = _channelChangeCount;
    try {
      channels = _standing(await api.channels(), begun);
      channelsError = null;
    } on Exception catch (e) {
      channelsError = e.toString();
    }
    _spreadChannels();
  });

  /// _standing is read, the channels a read begun at begun listed, with
  /// what came after it: each channel saved since stands whole, listed or
  /// not, and the state a change gave since stands on it.
  List<Channel> _standing(List<Channel> read, int begun) {
    Channel newest(Channel channel) {
      var standing = channel;
      if (_channelSaves[channel.id] case (final at, final saved)
          when at > begun && saved.botId == channel.botId) {
        standing = saved;
      }
      if (_channelChanges[channel.id] case (final at, final botId, final change)
          when at > begun && botId == standing.botId) {
        standing = standing.withState(change.state, change.problem);
      }
      return standing;
    }

    final listed = {for (final channel in read) channel.id};
    return [
      for (final channel in read) newest(channel),
      for (final MapEntry(value: (at, saved)) in _channelSaves.entries)
        if (at > begun && !listed.contains(saved.id)) newest(saved),
    ];
  }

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

  /// putChannel keeps the channel a change or a Test answered. The whole
  /// channel stands over a read begun before it, as a stream's change does
  /// its state.
  void putChannel(Channel channel) {
    final at = ++_channelChangeCount;
    _channelSaves[channel.id] = (at, channel);
    _channelChanges[channel.id] = (
      at,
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
  /// connectMcp's does. The link's return finishes it here, in the tab that
  /// started it. The app refuses to start one, since it hears no return of an
  /// X link: the refusal comes from the gateway, before anything opens.
  Future<void> linkX(String botId) async {
    final window = browser.open();
    try {
      await window.show(_rememberX(await api.linkX(botId)));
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
  /// closes when there is nothing to sign in to. The sign-in's return finishes
  /// it here, in the client that started it. Then the servers are read again.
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
        final start = await _remember(url);
        await (window ?? browser.open()).show(start);
      }
    } on Object {
      window?.close();
      rethrow;
    } finally {
      await readMcpServers();
    }
  }

  /// _remember remembers the sign-in at url as this client's, and returns
  /// url. It throws when the address has no state to recognize the sign-in's
  /// return by.
  Future<Uri> _remember(Uri url) async {
    await starts.add(_stateOf(url));
    return url;
  }

  /// _rememberX remembers the X link at url as this client's, as _remember
  /// does a sign-in.
  Uri _rememberX(Uri url) {
    _startedX.add(_stateOf(url));
    return url;
  }

  String _stateOf(Uri url) {
    final state = url.queryParameters['state'];
    if (state == null) {
      throw const ProtocolException('sign_in_url has no state');
    }
    return state;
  }

  /// _takeUp finishes the MCP sign-in or the X link that r returned, when
  /// this client started it, with the session this client holds, and says
  /// what came of it. A return of anything else finishes nothing.
  Future<void> _takeUp(McpReturn r) async {
    if (await starts.take(r.state)) {
      await _finishMcp(r);
    } else if (_startedX.remove(r.state)) {
      await _finishX(r);
    }
  }

  Future<void> _finishMcp(McpReturn r) async {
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

  Future<void> _finishX(McpReturn r) async {
    try {
      final channel = await api.finishXLink(r.state, r.handoff);
      final account = switch (channel.spec) {
        XAccount(:final username) => '@$username ',
        _ => '',
      };
      _say(
        'Your X account ${account}is linked: posts that mention this '
        "server's X account now reach your bot.",
      );
    } on Exception catch (e) {
      _say(switch (e) {
        ApiException(code: ErrorCode.notFound) =>
          'The X link was used already, or it is not one this account '
              'started. Link your X account again.',
        ApiException(code: ErrorCode.expired) =>
          'The X link took more than ten minutes. Link your X account again.',
        ApiException(code: ErrorCode.conflict) =>
          'Another account linked this X account, or the bot is archived.',
        _ => 'The X link did not finish: $e',
      });
    }
    await readChannels();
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

  /// dispose also takes away every notice this session showed: once it
  /// ends, as on sign-out or a switch of server, no event of it can end
  /// them, and a tap would open a bot of an account the app left.
  @override
  void dispose() {
    for (final id in [
      ..._notified.keys,
      if (computer?.state == ComputerState.failed) computerNoticeId,
    ]) {
      _dismiss(id);
    }
    _disposed = true;
    _ackTimer?.cancel();
    notifier?.openings.removeListener(_takeOpening);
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

/// An attention this device knows: the bot it is about, the notice of its
/// row, and for a message, how many answers its bot had posted when it was
/// raised: its own answer is the last of them.
final class _Attention {
  const _Attention(this.botId, this.noticeId, this.answers);

  final String botId;
  final String noticeId;
  final int? answers;
}
