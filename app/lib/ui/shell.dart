import 'dart:async';

import 'package:material_ui/material_ui.dart';

import '../api/api.dart';
import '../state/bot_feed.dart';
import '../state/browser.dart';
import '../state/notifier.dart';
import '../state/device_marks.dart';
import '../state/mcp_returns.dart';
import '../state/sso.dart';
import '../state/workspace.dart';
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
/// the live view as a chip, a side panel, or the full screen.
class Shell extends StatefulWidget {
  const Shell({
    super.key,
    required this.api,
    required this.marks,
    required this.notifier,
    required this.local,
    required this.browser,
    required this.returns,
    required this.ssoReturns,
    required this.signOut,
  });

  final Api api;
  final DeviceMarks marks;
  final Notifier? notifier;
  final LocalFiles local;
  final Browser browser;

  /// The returns of MCP sign-ins and X links that reach this device; see
  /// [Workspace.returns].
  final Stream<McpReturn>? returns;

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
    returns: widget.returns,
  );
  late final AppLifecycleListener _lifecycle;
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
  Future<void> _page(Widget child) => _cover(
    MaterialPageRoute<void>(
      builder: (_) => ControlBar(screen: _workspace.screen, child: child),
    ),
  );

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
                LiveViewChip(
                  workspace: _workspace,
                  open: wide
                      ? () => setState(() => _panel = !_panel)
                      : _fullScreen,
                ),
                const SizedBox(width: 8),
              ],
            ),
            drawer: wide ? null : Drawer(child: sidebar(inDrawer: true)),
            body: Row(
              crossAxisAlignment: CrossAxisAlignment.stretch,
              children: [
                if (wide) ...[
                  SizedBox(width: 300, child: sidebar(inDrawer: false)),
                  const VerticalDivider(width: 1),
                ],
                Expanded(
                  child: feed == null
                      ? const Center(child: Text('Choose a bot to chat with.'))
                      : ChatView(
                          key: ValueKey(feed.bot.id),
                          workspace: _workspace,
                          feed: feed,
                          openChannels: () => unawaited(_openChannels(feed)),
                        ),
                ),
                if (wide && _panel) ...[
                  const VerticalDivider(width: 1),
                  SizedBox(
                    width: 420,
                    child: LiveViewPanel(
                      workspace: _workspace,
                      fullScreen: _fullScreen,
                      close: () => setState(() => _panel = false),
                    ),
                  ),
                ],
              ],
            ),
          );
        },
      );
    },
  );
}
