import 'dart:async';

import 'package:clock/clock.dart';
import 'package:dalbang/api/api.dart';
import 'package:dalbang/ui/live_view.dart';
import 'package:flutter/services.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:material_ui/material_ui.dart';

import '../fakes.dart';
import '../harness.dart';

void main() {
  late FakeApi api;
  late ShellHarness h;

  setUp(() {
    useMemoryPrefs();
    api = FakeApi()..botList = [scout];
  });

  /// Opens the full-screen live view on a 4x3 screen.
  Future<FakeLink> openFull(WidgetTester tester) async {
    h = ShellHarness(tester, api, FakeNotifier());
    await h.open();
    await h.openPanel();
    await tester.tap(find.byTooltip('Full screen'));
    await tester.pumpAndSettle();
    final link = api.links.single;
    expect(
      tester
          .widget<FilledButton>(
            find.widgetWithText(FilledButton, 'Take control'),
          )
          .onPressed,
      isNull,
    );
    link.server.add(const ScreenResize(4, 3));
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

  Finder screen() => find.descendant(
    of: find.byType(LiveViewScreen),
    matching: find.bySemanticsLabel('Computer screen'),
  );

  List<Object?> types(FakeLink link) => [for (final m in link.sent) m['type']];

  testWidgets("Take control asks for the lease, and I'm done gives it back", (
    tester,
  ) async {
    final link = await openFull(tester);
    await takeControl(tester, link);
    expect(types(link), ['acquire']);
    expect(find.text('You have control'), findsOneWidget);
    expect(
      find.widgetWithText(TextField, 'Type text into the computer'),
      findsOneWidget,
    );

    await tester.tap(find.text("I'm done"));
    await tester.pump();
    expect(types(link), ['acquire', 'release']);
    expect(find.text('Take control'), findsOneWidget);
    expect(find.byType(TextField), findsNothing);
    await h.close();
    expect(link.closed, isTrue);
  });

  testWidgets(
    "I'm done shows at every size, and the sizes share one socket and lease",
    (tester) async {
      final link = await openFull(tester);
      await takeControl(tester, link);
      await tester.pageBack();
      await tester.pumpAndSettle();

      for (final size in [LiveViewPanel, LiveViewChip]) {
        expect(
          find.descendant(
            of: find.byType(size),
            matching: find.text("I'm done"),
          ),
          findsOneWidget,
          reason: '$size',
        );
      }
      expect(api.links, [link]);
      expect(link.closed, isFalse);
      expect(types(link), ['acquire']);

      await tester.tap(
        find.descendant(
          of: find.byType(LiveViewChip),
          matching: find.text("I'm done"),
        ),
      );
      await tester.pump();
      expect(types(link), ['acquire', 'release']);
      expect(find.text("I'm done"), findsNothing);
      await h.close();
    },
  );

  testWidgets(
    'under the lease, the pointer, keys and committed Korean text reach the desktop',
    (tester) async {
      final link = await openFull(tester);
      await takeControl(tester, link);
      link.sent.clear();

      // A tap at four fifths across and two fifths down the 4x3 screen is
      // desktop pixel (3.2, 1.2).
      final rect = tester.getRect(screen());
      await tester.tapAt(
        rect.topLeft + Offset(rect.width * 0.8, rect.height * 0.4),
      );
      await tester.sendKeyEvent(LogicalKeyboardKey.enter);
      expect(link.sent, [
        {'type': 'pointer', 'x': 3, 'y': 1, 'buttons': PointerButtons.left},
        {'type': 'pointer', 'x': 3, 'y': 1, 'buttons': 0},
        {'type': 'key', 'keysym': 0xff0d, 'down': true},
        {'type': 'key', 'keysym': 0xff0d, 'down': false},
      ]);
      link.sent.clear();

      await tester.tap(
        find.widgetWithText(TextField, 'Type text into the computer'),
      );
      await tester.pump();
      IconButton typeButton() => tester.widget<IconButton>(
        find.widgetWithIcon(IconButton, Icons.keyboard_return),
      );

      // An input method still composing a syllable: nothing is typed yet.
      tester.testTextInput.updateEditingValue(
        const TextEditingValue(
          text: '안녕하',
          selection: TextSelection.collapsed(offset: 3),
          composing: TextRange(start: 2, end: 3),
        ),
      );
      await tester.pump();
      expect(typeButton().onPressed, isNull);

      tester.testTextInput.updateEditingValue(
        const TextEditingValue(
          text: '안녕하세요',
          selection: TextSelection.collapsed(offset: 5),
        ),
      );
      await tester.pump();
      await tester.tap(find.widgetWithIcon(IconButton, Icons.keyboard_return));
      await tester.pump();
      expect(link.sent, [
        {'type': 'text', 'text': '안녕하세요'},
      ]);
      await h.close();
    },
  );

  testWidgets(
    "F8 takes the keyboard back to I'm done, and reaches no desktop",
    (tester) async {
      final link = await openFull(tester);
      await takeControl(tester, link);
      await tester.tap(screen());
      link.sent.clear();

      await tester.sendKeyEvent(LogicalKeyboardKey.f8);
      expect(link.sent, isEmpty);
      final done = tester.widget<FilledButton>(
        find.widgetWithText(FilledButton, "I'm done"),
      );
      expect(done.focusNode!.hasFocus, isTrue);

      await tester.sendKeyEvent(LogicalKeyboardKey.enter);
      await tester.pump();
      expect(types(link), ['release']);
      await h.close();
    },
  );

  testWidgets('a key held when focus moves to the text field is let go', (
    tester,
  ) async {
    final link = await openFull(tester);
    await takeControl(tester, link);
    await tester.tap(screen());
    link.sent.clear();

    await tester.sendKeyDownEvent(LogicalKeyboardKey.controlLeft);
    await tester.tap(
      find.widgetWithText(TextField, 'Type text into the computer'),
    );
    await tester.pump();
    // Control_L in keysymdef.h.
    expect(link.sent, [
      {'type': 'key', 'keysym': 0xffe3, 'down': true},
      {'type': 'key', 'keysym': 0xffe3, 'down': false},
    ]);

    // The physical release reaches the text field, and nothing more is sent.
    await tester.sendKeyUpEvent(LogicalKeyboardKey.controlLeft);
    expect(link.sent, hasLength(2));
    await h.close();
  });

  testWidgets('a key held when the window loses focus is let go', (
    tester,
  ) async {
    final link = await openFull(tester);
    await takeControl(tester, link);
    await tester.tap(screen());
    link.sent.clear();

    await tester.sendKeyDownEvent(LogicalKeyboardKey.shiftLeft);
    tester.binding.handleAppLifecycleStateChanged(AppLifecycleState.inactive);
    await tester.pump();
    // Shift_L in keysymdef.h.
    expect(link.sent, [
      {'type': 'key', 'keysym': 0xffe1, 'down': true},
      {'type': 'key', 'keysym': 0xffe1, 'down': false},
    ]);

    tester.binding.handleAppLifecycleStateChanged(AppLifecycleState.resumed);
    await tester.sendKeyUpEvent(LogicalKeyboardKey.shiftLeft);
    expect(link.sent, hasLength(2));
    await h.close();
  });

  testWidgets('without the lease, input sends nothing', (tester) async {
    final link = await openFull(tester);
    await tester.tap(screen());
    await tester.sendKeyEvent(LogicalKeyboardKey.keyA);
    expect(link.sent, isEmpty);
    await h.close();
  });

  testWidgets('a takeover ends control and says so', (tester) async {
    final link = await openFull(tester);
    await takeControl(tester, link);
    link.server.add(
      const ErrorFrame(ApiException(ErrorCode.forbidden, 'forbidden'), 'renew'),
    );
    await tester.pump();

    expect(find.text('Someone else has control now.'), findsOneWidget);
    expect(find.text('Take control'), findsOneWidget);
    expect(find.byType(TextField), findsNothing);
    await h.close();
  });

  testWidgets('a closed socket ends control and offers to reconnect', (
    tester,
  ) async {
    final link = await openFull(tester);
    await takeControl(tester, link);
    // Not awaited: its future waits for a delivery that the next pump makes.
    unawaited(link.server.close());
    await tester.pump();

    expect(find.text('Disconnected.'), findsOneWidget);
    expect(find.byType(TextField), findsNothing);
    await tester.tap(find.text('Reconnect'));
    await tester.pump();
    expect(api.links, hasLength(2));
    await h.close();
  });

  testWidgets("I'm done stays on a screen pushed over the live view", (
    tester,
  ) async {
    final link = await openFull(tester);
    await takeControl(tester, link);
    await tester.pageBack();
    await tester.pumpAndSettle();
    await tester.tap(find.text('Files'));
    await tester.pumpAndSettle();

    expect(find.text('You have control of the computer.'), findsOneWidget);
    await tester.tap(find.text("I'm done"));
    await tester.pump();
    expect(types(link), ['acquire', 'release']);
    expect(find.text("I'm done"), findsNothing);
    await h.close();
  });

  testWidgets('a computer whose status cannot be read says why', (
    tester,
  ) async {
    api.computerFailure = const ApiException(
      ErrorCode.unavailable,
      'This server has no computer backend.',
    );
    h = ShellHarness(tester, api, FakeNotifier());
    await h.open();
    expect(find.text('Computer unavailable'), findsOneWidget);
    await h.openPanel();
    expect(find.text('This server has no computer backend.'), findsOneWidget);
    expect(api.links, isEmpty);

    api.computerFailure = null;
    await tester.tap(find.text('Retry'));
    await tester.pump();
    await tester.pump();
    expect(find.text('This server has no computer backend.'), findsNothing);
    await h.close();
  });

  testWidgets('a computer that is not running offers Wake', (tester) async {
    api.computerStatus = ComputerStatus(
      ComputerState.hibernated,
      since: DateTime.utc(2026, 12, 9),
    );
    h = ShellHarness(tester, api, FakeNotifier());
    await h.open();
    await h.openPanel();
    expect(api.links, isEmpty);
    expect(find.text('Your computer is not running.'), findsOneWidget);
    await tester.tap(find.text('Wake'));
    await tester.pump();
    expect(api.computerCalls, contains('wake'));
    await h.close();
  });

  testWidgets('a refused Wake or Recover says why', (tester) async {
    Future<void> refused(String button, ComputerStatus status) async {
      final change = Completer<ComputerStatus>();
      api
        ..computerStatus = status
        ..change = change;
      h = ShellHarness(tester, api, FakeNotifier());
      await h.open();
      await h.openPanel();
      await tester.tap(
        find.descendant(
          of: find.byType(LiveViewPanel),
          matching: find.text(button),
        ),
      );
      await tester.pump();
      change.completeError(const ApiException(ErrorCode.conflict, 'not now'));
      await tester.pump();
      await tester.pump();
      expect(
        find.textContaining('Could not ${button.toLowerCase()} the computer: '),
        findsOneWidget,
      );
      await h.close();
    }

    await refused('Wake', const ComputerStatus(ComputerState.destroyed));
    await refused(
      'Recover',
      ComputerStatus(
        ComputerState.failed,
        failure: const ComputerFailure(FailureCause.booting, 'free memory'),
      ),
    );
  });

  testWidgets(
    'on a narrow window the chip opens a sheet under the chat, whose Full '
    'screen opens the full screen',
    (tester) async {
      h = ShellHarness(tester, api, FakeNotifier());
      await h.open(width: 600);
      await h.openPanel();
      final sheet = tester.getRect(find.byType(LiveViewPanel));
      final chat = tester.getRect(find.text('Choose a bot to chat with.'));
      expect(sheet.top, greaterThan(chat.bottom));
      expect(api.links, hasLength(1));

      await tester.tap(find.byTooltip('Full screen'));
      await tester.pumpAndSettle();
      expect(find.byType(LiveViewScreen), findsOneWidget);
      expect(api.links, hasLength(1));
      await h.close();
    },
  );
}
