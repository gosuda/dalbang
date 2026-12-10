import 'package:clock/clock.dart';
import 'package:dalbang/api/api.dart';
import 'package:dalbang/ui/live_view.dart';
import 'package:flutter/gestures.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:material_ui/material_ui.dart';

import '../../fakes.dart';
import '../../harness.dart';

// The phone sizes: a portrait phone and the same phone turned sideways.
const portrait = Size(390, 844);
const sideways = Size(844, 390);

const card = ApprovalRequested(
  approvalId: 'ap-1',
  taskId: 'task-1',
  tool: 'browser',
  action: 'Submit the order form',
  target: 'shop.example.com',
  review: AutoReview(ReviewVerdict.ask, 'It spends money.'),
);

void main() {
  late FakeApi api;
  late ShellHarness h;

  setUp(() {
    useMemoryPrefs();
    api = FakeApi()..botList = [scout];
  });

  Future<void> open(WidgetTester tester, Size size) async {
    h = ShellHarness(tester, api, FakeNotifier());
    await h.open(width: size.width, height: size.height);
  }

  /// Opens the full screen from the sheet, on a 1280x800 desktop.
  Future<FakeLink> openFull(WidgetTester tester) async {
    await h.openPanel();
    await tester.tap(find.byTooltip('Full screen'));
    await h.settleRoute();
    final link = api.links.single;
    link.server.add(const ScreenResize(1280, 800));
    await tester.pump();
    return link;
  }

  Future<void> takeControl(WidgetTester tester, FakeLink link) async {
    await tester.tap(find.text('Take control'));
    link.server.add(
      LeaseFrame(
        held: true,
        expiresAt: clock.now().add(const Duration(seconds: 15)),
      ),
    );
    await tester.pump();
  }

  Future<void> turn(WidgetTester tester, Size size) async {
    tester.view.physicalSize = size;
    await tester.pump();
  }

  List<Object?> types(FakeLink link) => [for (final m in link.sent) m['type']];

  Finder inScreen(Finder f) =>
      find.descendant(of: find.byType(LiveViewScreen), matching: f);

  Map<String, Object?> pointer(int x, int y, int buttons) => {
    'type': 'pointer',
    'x': x,
    'y': y,
    'buttons': buttons,
  };

  group('the three sizes on a phone', () {
    for (final size in [
      portrait,
      sideways,
      const Size(320, 640),
      const Size(640, 360),
    ]) {
      testWidgets('waking, the approval strip and a failed computer show at '
          'every size, $size', (tester) async {
        api.computerStatus = ComputerStatus(
          ComputerState.booting,
          since: DateTime.utc(2026, 12, 9),
        );
        await open(tester, size);
        await h.overlayShows('Waking your computer');
        await h.close();

        api.computerStatus = ComputerStatus(
          ComputerState.failed,
          since: DateTime.utc(2026, 12, 9),
          failure: const ComputerFailure(FailureCause.booting, 'free memory'),
        );
        await open(tester, size);
        await h.overlayShows('Computer failed');
        await h.close();

        api.computerStatus = const ComputerStatus(ComputerState.ready);
        await open(tester, size);
        await h.emit(card);
        await h.showScreen();
        await h.overlayShows('Needs your approval');
        await h.close();
      });
    }

    testWidgets('the chip has a bar of its own, and the sheet sits under the '
        'chat', (tester) async {
      await open(tester, portrait);
      final bar = tester.getRect(find.byType(LiveViewChip));
      final appBar = tester.getRect(find.byType(AppBar));
      expect(bar.bottom, lessThanOrEqualTo(appBar.bottom));
      expect(bar.top, greaterThanOrEqualTo(appBar.top + 56));

      await h.openPanel();
      final sheet = tester.getRect(find.byType(LiveViewPanel));
      expect(sheet.bottom, portrait.height);
      expect(sheet.width, portrait.width);
      expect(find.text('Choose a bot to chat with.'), findsOneWidget);
      await h.close();
    });
  });

  group("I'm done (P3)", () {
    for (final size in [portrait, sideways, const Size(320, 640)]) {
      testWidgets('without the lease nothing is sent and Take control shows; '
          'with it, I am done answers at every size, card waiting, $size', (
        tester,
      ) async {
        await open(tester, portrait);
        final link = await openFull(tester);
        await turn(tester, size);
        final picture = tester.getRect(
          inScreen(find.bySemanticsLabel('Computer screen')),
        );
        await tester.tapAt(picture.center);
        await tester.pump();
        expect(link.sent, isEmpty);
        expect(inScreen(find.text('Take control')), findsOneWidget);

        await takeControl(tester, link);
        await h.emit(card);
        expect(inScreen(find.text('Needs your approval')), findsOneWidget);
        final done = inScreen(find.text("I'm done")).hitTestable();
        expect(done, findsOneWidget);

        await tester.pageBack();
        await h.settleRoute();
        for (final view in [LiveViewChip, LiveViewPanel]) {
          expect(
            find
                .descendant(
                  of: find.byType(view),
                  matching: find.text("I'm done"),
                )
                .hitTestable(),
            findsOneWidget,
            reason: '$view',
          );
        }
        await tester.tap(
          find.descendant(
            of: find.byType(LiveViewPanel),
            matching: find.text("I'm done"),
          ),
        );
        await tester.pump();
        expect(types(link), ['acquire', 'release']);
        expect(find.text("I'm done"), findsNothing);
        await h.close();
      });
    }

    testWidgets(
      "with the keyboard up in the takeover, I'm done still answers",
      (tester) async {
        // A small phone sideways, with a keyboard over most of it.
        await open(tester, const Size(640, 360));
        final link = await openFull(tester);
        await takeControl(tester, link);
        await tester.tap(find.byTooltip('Type text'));
        await tester.pump();
        tester.view.viewInsets = const FakeViewPadding(bottom: 220);
        addTearDown(tester.view.resetViewInsets);
        await tester.pump();

        expect(
          find.widgetWithText(TextField, 'Type text into the computer'),
          findsOneWidget,
        );
        await tester.tap(inScreen(find.text("I'm done")));
        await tester.pump();
        expect(types(link), ['acquire', 'release']);
        await h.close();
      },
    );
  });

  testWidgets('turning the phone while holding the screen enters the takeover '
      'and leaves it, and keeps the lease (P4)', (tester) async {
    await open(tester, portrait);
    final link = await openFull(tester);
    await takeControl(tester, link);
    expect(inScreen(find.byType(AppBar)), findsOneWidget);
    expect(find.byTooltip('Type text'), findsNothing);

    await turn(tester, sideways);
    expect(inScreen(find.byType(AppBar)), findsNothing);
    expect(find.byTooltip('Type text'), findsOneWidget);
    expect(inScreen(find.text("I'm done")), findsOneWidget);
    await tester.pump(const Duration(seconds: 1));
    expect(api.links, [link]);
    expect(link.closed, isFalse);
    expect(types(link), ['acquire']);

    // Input still reaches the desktop after the turn.
    final picture = tester.getRect(
      inScreen(find.bySemanticsLabel('Computer screen')),
    );
    await tester.tapAt(picture.center);
    await tester.pump();
    expect(types(link), ['acquire', 'pointer', 'pointer']);

    await turn(tester, portrait);
    expect(inScreen(find.byType(AppBar)), findsOneWidget);
    expect(inScreen(find.text('You have control')), findsOneWidget);
    expect(
      find.widgetWithText(TextField, 'Type text into the computer'),
      findsOneWidget,
    );
    await tester.pump(const Duration(seconds: 1));
    expect(api.links, [link]);
    expect(link.closed, isFalse);
    expect(types(link).where((t) => t == 'release'), isEmpty);
    await h.close();
  });

  testWidgets('under a pinch and a pan, a tap clicks the desktop pixel under '
      'the finger, the pinch itself sends nothing, and the letterbox sends '
      'nothing (P1)', (tester) async {
    await open(tester, sideways);
    final link = await openFull(tester);
    await takeControl(tester, link);
    link.sent.clear();

    // The takeover leaves the picture a 700x390 view at the display's top
    // left, beside a 144-wide rail. A 1280x800 desktop fits it at
    // 390 / 800 = 0.4875: 624x390, 38 pixels in from either side.
    final view = tester.getRect(
      inScreen(find.bySemanticsLabel('Computer screen')),
    );
    expect(view, const Rect.fromLTWH(0, 0, 700, 390));

    await tester.tapAt(const Offset(20, 195));
    await tester.pump();
    expect(link.sent, isEmpty, reason: 'the letterbox');

    // Unzoomed, (100.3, 50.2) is (62.3 / 0.4875, 50.2 / 0.4875) =
    // (127.79, 102.97).
    await tester.tapAt(const Offset(100.3, 50.2));
    await tester.pump();
    expect(link.sent, [pointer(127, 102, 1), pointer(127, 102, 0)]);
    link.sent.clear();

    // Two fingers 100 apart about (350, 195) spread to 200 apart, then both
    // move by (40, 30): twice the fit, 0.975 screen pixels to a desktop
    // pixel, with the picture point first under (350, 195), 312 and 195
    // into the fitted picture, now under (390, 225). The picture starts at
    // 390 - 312 * 2 = -234 and 225 - 195 * 2 = -165.
    final a = await tester.startGesture(
      const Offset(300, 195),
      kind: PointerDeviceKind.touch,
    );
    final b = await tester.startGesture(
      const Offset(400, 195),
      kind: PointerDeviceKind.touch,
    );
    await a.moveTo(const Offset(250, 195));
    await b.moveTo(const Offset(450, 195));
    await tester.pump();
    await a.moveTo(const Offset(290, 225));
    await b.moveTo(const Offset(490, 225));
    await tester.pump();
    await a.up();
    await b.up();
    await tester.pump();
    expect(link.sent, isEmpty, reason: 'the pinch');

    // (500.6 + 234) / 0.975 = 753.44; (100.3 + 165) / 0.975 = 272.10.
    await tester.tapAt(const Offset(500.6, 100.3));
    await tester.pump();
    expect(link.sent, [pointer(753, 272, 1), pointer(753, 272, 0)]);
    await h.close();
  });

  testWidgets('the type-text field sends nothing while the input method '
      'composes, then the whole text once (P2)', (tester) async {
    await open(tester, sideways);
    final link = await openFull(tester);
    await takeControl(tester, link);
    await tester.tap(find.byTooltip('Type text'));
    await tester.pump();
    link.sent.clear();
    IconButton typeButton() => tester.widget<IconButton>(
      find.widgetWithIcon(IconButton, Icons.keyboard_return),
    );

    // Each jamo the input method composes updates the field; none is sent,
    // and Type waits.
    for (final (text, start) in const [('안녕ㅎ', 2), ('안녕하', 2)]) {
      tester.testTextInput.updateEditingValue(
        TextEditingValue(
          text: text,
          selection: const TextSelection.collapsed(offset: 3),
          composing: TextRange(start: start, end: 3),
        ),
      );
      await tester.pump();
      expect(typeButton().onPressed, isNull, reason: text);
    }
    expect(link.sent, isEmpty);

    tester.testTextInput.updateEditingValue(
      const TextEditingValue(
        text: '안녕하세요',
        selection: TextSelection.collapsed(offset: 5),
      ),
    );
    await tester.pump();
    expect(link.sent, isEmpty);
    await tester.tap(find.byTooltip('Type'));
    await tester.pump();
    await tester.tap(find.byTooltip('Type'));
    await tester.pump();
    expect(link.sent, [
      {'type': 'text', 'text': '안녕하세요'},
    ]);
    await h.close();
  });

  testWidgets('Return sends nothing while the input method composes, then '
      'the committed text once; control characters stay behind (P2)', (
    tester,
  ) async {
    await open(tester, sideways);
    final link = await openFull(tester);
    await takeControl(tester, link);
    await tester.tap(find.byTooltip('Type text'));
    await tester.pump();
    link.sent.clear();

    tester.testTextInput.updateEditingValue(
      const TextEditingValue(
        text: '안녕하',
        selection: TextSelection.collapsed(offset: 3),
        composing: TextRange(start: 2, end: 3),
      ),
    );
    await tester.pump();
    await tester.testTextInput.receiveAction(TextInputAction.done);
    await tester.pump();
    expect(link.sent, isEmpty);

    tester.testTextInput.updateEditingValue(
      const TextEditingValue(
        text: '안녕하세요',
        selection: TextSelection.collapsed(offset: 5),
      ),
    );
    await tester.pump();
    await tester.testTextInput.receiveAction(TextInputAction.done);
    await tester.pump();
    await tester.testTextInput.receiveAction(TextInputAction.done);
    await tester.pump();
    expect(link.sent, [
      {'type': 'text', 'text': '안녕하세요'},
    ]);
    link.sent.clear();

    // A pasted CR LF and a bell: the one-line field drops the line feed,
    // and the carriage return and the bell are control characters the
    // server refuses.
    await tester.enterText(
      find.widgetWithText(TextField, 'Type text into the computer'),
      'a\r\nb\x07',
    );
    await tester.testTextInput.receiveAction(TextInputAction.done);
    await tester.pump();
    expect(link.sent, [
      {'type': 'text', 'text': 'ab'},
    ]);
    await h.close();
  });
}
