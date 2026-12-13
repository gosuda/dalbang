import 'dart:async';

import 'package:material_ui/material_ui.dart';

import '../api/api.dart';
import '../state/bot_feed.dart';
import '../state/browser.dart';
import '../state/notifier.dart';
import '../state/device_marks.dart';
import '../state/mcp_returns.dart';
import '../state/mcp_starts.dart';
import '../state/sso.dart';
import '../state/workspace.dart';
import '../voice/devices.dart';
import 'channels.dart';
import 'chat.dart';
import 'files.dart';
import 'live_view.dart';
import 'local_files.dart';
import 'mcp.dart';
import 'memory.dart';
import 'pages.dart';
import 'routines.dart';
import 'settings.dart';
import 'sidebar.dart';
import 'skills.dart';
import 'team.dart';
import 'team_bots.dart';
import 'vault.dart';

/// The width from which the sidebar, the chat and the live-view panel sit
/// side by side.
const wideLayout = 1000.0;

/// Shell is the signed-in app: the Bot sidebar, the open bot's chat, and
/// the live view as a chip, a panel, or the full screen. On a wide window
/// the chip sits in the app bar and the panel beside the chat; on a narrow
/// one, a phone's, the chip has a bar of its own under the app bar and the
/// panel is a sheet under the chat, so both stay in view.
class Shell extends StatefulWidget {
  const Shell({
    super.key,
    required this.api,
    required this.marks,
    required this.notifier,
    required this.local,
    required this.browser,
    required this.returns,
    required this.voice,
    required this.ssoReturns,
    this.starts,
    this.xStarts,
    required this.signOut,
  });

  final Api api;
  final DeviceMarks marks;
  final Notifier? notifier;
  final LocalFiles local;
  final Browser browser;
  final VoiceDevices voice;

  /// The returns of MCP sign-ins and X links that reach this device, and where this client
  /// remembers the MCP sign-ins it started; see [Workspace.returns] and
  /// [Workspace.starts]. Without a ledger the shell keeps its own.
  final Stream<McpReturn> returns;
  final McpStarts? starts;

  /// Where this client remembers the X links it started; see
  /// [Workspace.xStarts].
  final McpStarts? xStarts;

  /// How the team's sign-in page returns, for a link from Settings.
  final SsoReturns ssoReturns;
  final Future<void> Function() signOut;

  @override
  State<Shell> createState() => _ShellState();
}

class _ShellState extends State<Shell> {
  late final Workspace _workspace = Workspace(
    api: widget.api,
    marks: widget.marks,
    browser: widget.browser,
    notifier: widget.notifier,
    closePages: _closePages,
    returns: widget.returns,
    starts: widget.starts,
    xStarts: widget.xStarts,
  );
  late final AppLifecycleListener _lifecycle;
  final _pages = <Route<void>>{};
  late final StreamSubscription<String> _signInNotices;
  var _panel = false;

  @override
  void initState() {
    super.initState();
    _lifecycle = AppLifecycleListener(
      onStateChange: (state) =>
          _workspace.foreground = state == AppLifecycleState.resumed,
    );
    _signInNotices = _workspace.mcpSignInNotices.listen((text) {
      if (mounted) {
        ScaffoldMessenger.of(context)
            .showSnackBar(SnackBar(content: Text(text)));
      }
    });
    unawaited(_workspace.start());
  }

  @override
  void dispose() {
    unawaited(_signInNotices.cancel());
    _lifecycle.dispose();
    _workspace.dispose();
    super.dispose();
  }

  void _openBot(Bot bot, {required bool closeDrawer}) {
    _workspace.select(bot.id);
    if (closeDrawer) {
      Navigator.of(context).pop();
    }
  }

  /// _cover pushes route over the chat, which is not in front of the
  /// person until it pops.
  Future<void> _cover(Route<void> route) async {
    _workspace.chatCovered = true;
    await Navigator.of(context).push(route);
    if (mounted) {
      _workspace.chatCovered = false;
    }
  }

  /// _page pushes child, under the live view's control bar, over the chat.
  Future<void> _page(Widget child) async {
    final route = MaterialPageRoute<void>(
      builder: (_) => ControlBar(screen: _workspace.screen, child: child),
    );
    _pages.add(route);
    try {
      await _cover(route);
    } finally {
      _pages.remove(route);
    }
  }

  /// _closePages pops the pages on top of the chat. A dialog or the full
  /// screen live view on top stays, so neither a half-typed answer nor the
  /// screen under the person's control is taken away.
  void _closePages() {
    if (mounted && _pages.isNotEmpty) {
      Navigator.of(context).popUntil((route) => !_pages.contains(route));
    }
  }

  void _open(Place place) => unawaited(
    _page(switch (place) {
      Place.files => FilesScreen(files: widget.api, local: widget.local),
      Place.vault => VaultScreen(vault: widget.api),
      Place.skills => SkillsScreen(skills: widget.api),
      Place.mcp => McpScreen(workspace: _workspace),
      Place.pages => PagesScreen(
        pages: widget.api,
        bots: _workspace.bots ?? const [],
        browser: widget.browser,
      ),
      Place.team => TeamScreen(workspace: _workspace),
      Place.settings => SettingsScreen(
        api: widget.api,
        notifier: widget.notifier,
        signOut: widget.signOut,
        browser: widget.browser,
        ssoReturns: widget.ssoReturns,
        inTeam: _workspace.team != null,
      ),
    }),
  );

  /// _openMemory and _openRoutines open the bot's memory or routines. A
  /// deletion there sends no event, so the bot's feed reads them again
  /// once the screen closes.
  Future<void> _openMemory(BotFeed feed) async {
    await _page(MemoryScreen(memory: widget.api, bot: feed.bot));
    await feed.reloadMemory();
  }

  Future<void> _openRoutines(BotFeed feed) async {
    await _page(
      RoutinesScreen(routines: widget.api, vault: widget.api, bot: feed.bot),
    );
    await feed.reloadRoutines();
  }

  /// _openChannels opens the bot's channels; the X link and every change
  /// there are read again once the screen closes.
  Future<void> _openChannels(BotFeed feed) async {
    await _page(ChannelsScreen(workspace: _workspace, bot: feed.bot));
    await _workspace.readChannels();
  }

  void _fullScreen() => unawaited(
    _cover(
      MaterialPageRoute<void>(
        builder: (_) => LiveViewScreen(workspace: _workspace),
      ),
    ),
  );

  @override
  Widget build(BuildContext context) => LayoutBuilder(
    builder: (context, constraints) {
      final wide = constraints.maxWidth >= wideLayout;
      final sideways = constraints.maxWidth > constraints.maxHeight;
      final chip = LiveViewChip(
        workspace: _workspace,
        open: () => setState(() => _panel = !_panel),
      );
      final panel = LiveViewPanel(
        workspace: _workspace,
        fullScreen: _fullScreen,
        close: () => setState(() => _panel = false),
      );
      Widget sidebar({required bool inDrawer}) => Sidebar(
        workspace: _workspace,
        openBot: (bot) => _openBot(bot, closeDrawer: inDrawer),
        open: (place) {
          if (inDrawer) {
            Navigator.of(context).pop();
          }
          _open(place);
        },
      );
      return ListenableBuilder(
        listenable: _workspace,
        builder: (context, _) {
          final feed = _workspace.selected;
          final chatView = feed == null
              ? const Center(child: Text('Choose a bot to chat with.'))
              : ChatView(
                  key: ValueKey(feed.bot.id),
                  workspace: _workspace,
                  feed: feed,
                  openChannels: () => unawaited(_openChannels(feed)),
                  voice: widget.voice,
                );
          return Scaffold(
            appBar: AppBar(
              title: Text(feed?.bot.name ?? 'dalbang'),
              actions: [
                if (feed != null) ...[
                  if (feed.bot.teamBotId != null)
                    IconButton(
                      tooltip: 'Settings of ${feed.bot.name}',
                      icon: const Icon(Icons.tune),
                      onPressed: () => unawaited(
                        _page(
                          BotSettingsScreen(
                            workspace: _workspace,
                            bot: feed.bot,
                          ),
                        ),
                      ),
                    ),
                  IconButton(
                    tooltip: 'Memory of ${feed.bot.name}',
                    icon: const Icon(Icons.psychology_outlined),
                    onPressed: () => unawaited(_openMemory(feed)),
                  ),
                  IconButton(
                    tooltip: 'Channels of ${feed.bot.name}',
                    icon: const Icon(Icons.forum_outlined),
                    onPressed: () => unawaited(_openChannels(feed)),
                  ),
                  IconButton(
                    tooltip: 'Routines of ${feed.bot.name}',
                    icon: const Icon(Icons.schedule),
                    onPressed: () => unawaited(_openRoutines(feed)),
                  ),
                ],
                if (wide) ...[chip, const SizedBox(width: 8)],
              ],
              bottom: wide
                  ? null
                  : PreferredSize(
                      preferredSize: const Size.fromHeight(48),
                      child: Align(
                        alignment: Alignment.centerLeft,
                        child: Padding(
                          padding: const EdgeInsets.symmetric(horizontal: 8),
                          child: chip,
                        ),
                      ),
                    ),
            ),
            drawer: wide ? null : Drawer(child: sidebar(inDrawer: true)),
            body: wide
                ? Row(
                    crossAxisAlignment: CrossAxisAlignment.stretch,
                    children: [
                      SizedBox(width: 300, child: sidebar(inDrawer: false)),
                      const VerticalDivider(width: 1),
                      Expanded(child: chatView),
                      if (_panel) ...[
                        const VerticalDivider(width: 1),
                        SizedBox(width: 420, child: panel),
                      ],
                    ],
                  )
                // A phone held upright has the sheet under the chat; held
                // sideways, beside it, where the picture has the height.
                : Flex(
                    direction: sideways ? Axis.horizontal : Axis.vertical,
                    crossAxisAlignment: CrossAxisAlignment.stretch,
                    children: [
                      Expanded(flex: 3, child: chatView),
                      if (_panel)
                        Expanded(
                          flex: 2,
                          child: Semantics(
                            container: true,
                            label: 'Live view',
                            child: Material(
                              elevation: 3,
                              shape: RoundedRectangleBorder(
                                borderRadius: sideways
                                    ? const BorderRadius.horizontal(
                                        left: Radius.circular(16),
                                      )
                                    : const BorderRadius.vertical(
                                        top: Radius.circular(16),
                                      ),
                              ),
                              clipBehavior: Clip.antiAlias,
                              child: panel,
                            ),
                          ),
                        ),
                    ],
                  ),
          );
        },
      );
    },
  );
}
