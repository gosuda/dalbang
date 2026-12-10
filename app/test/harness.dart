import 'dart:async';

import 'package:dalbang/api/api.dart';
import 'package:dalbang/state/mcp_returns.dart';
import 'package:dalbang/ui/live_view.dart';
import 'package:dalbang/ui/shell.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:material_ui/material_ui.dart';

import 'fakes.dart';
import 'team_fakes.dart';

const scout = Bot(
  id: 'bot-1',
  name: 'Scout',
  model: ModelRef('xai', 'grok-5'),
  status: BotStatus.active,
);
const other = Bot(
  id: 'bot-2',
  name: 'Other',
  model: ModelRef('xai', 'grok-5'),
  status: BotStatus.active,
);

/// ShellHarness drives the real shell over a fake API, as a person would.
final class ShellHarness {
  ShellHarness(this.tester, this.api, this.notifier);

  final WidgetTester tester;
  final FakeApi api;
  final FakeNotifier notifier;
  final local = FakeLocalFiles();
  final browser = FakeBrowser();

  /// What the web client's channel delivers; a test adds a return to it.
  final returns = StreamController<McpReturn>.broadcast();
  final voice = FakeVoice();
  final ssoReturns = FakeSsoReturns();

  /// open shows the shell at width x height, with Other's chat in front when
  /// Other is a bot, so Scout's events notify.
  Future<void> open({double width = 1600, double height = 1000}) async {
    tester.view.physicalSize = Size(width, height);
    tester.view.devicePixelRatio = 1;
    addTearDown(tester.view.reset);
    addTearDown(returns.close);
    await tester.pumpWidget(
      MaterialApp(
        home: Shell(
          api: api,
          marks: memoryMarks(),
          notifier: notifier,
          local: local,
          browser: browser,
          voice: voice.devices,
          returns: returns.stream,
          ssoReturns: ssoReturns,
          signOut: () async {},
        ),
      ),
    );
    await tester.pump();
    await tester.pump();
    if (width >= wideLayout && api.botList.contains(other)) {
      await select('Other');
    }
  }

  /// close takes the shell away, which ends its timers.
  Future<void> close() => tester.pumpWidget(const SizedBox());

  Future<void> select(String bot) async {
    await tester.tap(find.widgetWithText(ListTile, bot));
    await tester.pump();
  }

  /// talk opens bot's chat and a voice conversation in it, and answers
  /// its socket.
  Future<FakeVoiceLink> talk({String bot = 'Scout'}) async {
    await select(bot);
    await tester.tap(find.byTooltip('Talk with $bot'));
    await tester.pump();
    return api.voiceLinks.last;
  }

  /// say sends message on link as its server, a JSON object or audio.
  Future<void> say(FakeVoiceLink link, Object message) async {
    link.say(message);
    await tester.pump();
  }

  Future<void> emit(EventPayload payload, {String botId = 'bot-1'}) async {
    api.emit(botId, payload);
    await tester.pump();
  }

  /// The badge label on bot's row in the sidebar, or null for none.
  String? badge(String bot) {
    final chips = find.descendant(
      of: find.widgetWithText(ListTile, bot),
      matching: find.byType(Chip),
    );
    if (chips.evaluate().isEmpty) {
      return null;
    }
    return (tester.widget<Chip>(chips).label as Text).data;
  }

  /// settleRoute lets a page transition end; a spinner on screen never
  /// settles, so pumpAndSettle would not return.
  Future<void> settleRoute() async {
    for (var i = 0; i < 4; i++) {
      await tester.pump(const Duration(milliseconds: 200));
    }
  }

  Future<void> openPanel() async {
    await tester.tap(find.byTooltip('Open the live view'));
    await tester.pump();
  }

  Future<void> closePanel() async {
    await tester.tap(find.byTooltip('Close the live view'));
    await tester.pump();
  }

  /// atAllSizes runs check at each of the live view's three sizes, with a
  /// finder that looks inside that size's view.
  Future<void> atAllSizes(
    void Function(Finder Function(Finder) within, String size) check,
  ) async {
    check(
      (f) => find.descendant(of: find.byType(LiveViewChip), matching: f),
      'chip',
    );
    await openPanel();
    check(
      (f) => find.descendant(of: find.byType(LiveViewPanel), matching: f),
      'panel',
    );
    await tester.tap(find.byTooltip('Full screen'));
    await settleRoute();
    check(
      (f) => find.descendant(of: find.byType(LiveViewScreen), matching: f),
      'full screen',
    );
    await tester.pageBack();
    await settleRoute();
    await closePanel();
  }

  /// showScreen opens the screen once, so the live view has a picture to
  /// show at each size.
  Future<void> showScreen() async {
    await openPanel();
    api.links.last.server.add(const ScreenResize(4, 3));
    await tester.pump();
    await closePanel();
  }

  /// noOverlay checks that nothing covers the live view at any size.
  Future<void> noOverlay() async {
    await showScreen();
    await atAllSizes((within, size) {
      for (final text in [
        'Waking your computer',
        'Waiting for the screen',
        'Computer failed',
        'Needs your approval',
      ]) {
        expect(within(find.text(text)), findsNothing, reason: '$text, $size');
      }
    });
  }

  /// overlayShows checks that text shows at every size of the live view.
  Future<void> overlayShows(String text) => atAllSizes(
    (within, size) => expect(
      within(find.text(text)),
      findsWidgets,
      reason: '"$text" at the $size size',
    ),
  );
}
