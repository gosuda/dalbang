import 'dart:async';

import 'package:clock/clock.dart';
import 'package:dalbang/api/api.dart';
import 'package:dalbang/ui/live_view.dart';
import 'package:flutter/services.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:material_ui/material_ui.dart';

import '../fakes.dart';

void main() {
  late FakeApi api;

  setUp(() => api = FakeApi());

  /// Opens the live view on a 4x3 screen.
  Future<FakeLink> open(WidgetTester tester) async {
    await tester.pumpWidget(MaterialApp(home: LiveViewScreen(screen: api)));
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

  /// Closes the view, which ends its timers.
  Future<void> close(WidgetTester tester) =>
      tester.pumpWidget(const SizedBox());

  Finder screen() => find.descendant(
    of: find.byType(FittedBox),
    matching: find.byType(CustomPaint),
  );

  List<Object?> types(FakeLink link) => [for (final m in link.sent) m['type']];

  testWidgets("Take control asks for the lease, and I'm done gives it back", (
    tester,
  ) async {
    final link = await open(tester);
    await takeControl(tester, link);
    expect(types(link), ['acquire']);
    expect(find.text("I'm done"), findsOneWidget);
    expect(find.text('You have control.'), findsOneWidget);
    expect(
      find.widgetWithText(TextField, 'Type text into the computer'),
      findsOneWidget,
    );

    await tester.tap(find.text("I'm done"));
    await tester.pump();
    expect(types(link), ['acquire', 'release']);
    expect(find.text('Take control'), findsOneWidget);
    expect(find.byType(TextField), findsNothing);

    await close(tester);
    expect(link.closed, isTrue);
  });

  testWidgets(
    'under the lease, the pointer, keys and committed Korean text reach the desktop',
    (tester) async {
      final link = await open(tester);
      await takeControl(tester, link);
      link.sent.clear();

      // The 4x3 screen fills the view; its middle is desktop pixel (2, 1.5).
      await tester.tap(screen());
      await tester.sendKeyEvent(LogicalKeyboardKey.enter);
      expect(link.sent, [
        {'type': 'pointer', 'x': 2, 'y': 2, 'buttons': PointerButtons.left},
        {'type': 'pointer', 'x': 2, 'y': 2, 'buttons': 0},
        {'type': 'key', 'keysym': 0xff0d, 'down': true},
        {'type': 'key', 'keysym': 0xff0d, 'down': false},
      ]);
      link.sent.clear();

      final field = find.widgetWithText(
        TextField,
        'Type text into the computer',
      );
      await tester.tap(field);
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

      await close(tester);
    },
  );

  testWidgets('a key held when focus moves to the text field is let go', (
    tester,
  ) async {
    final link = await open(tester);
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
    await close(tester);
  });

  testWidgets('a key held when the window loses focus is let go', (
    tester,
  ) async {
    final link = await open(tester);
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
    await close(tester);
  });

  testWidgets('without the lease, input sends nothing', (tester) async {
    final link = await open(tester);
    await tester.tap(screen());
    await tester.sendKeyEvent(LogicalKeyboardKey.keyA);
    expect(link.sent, isEmpty);
    await close(tester);
  });

  testWidgets('a takeover ends control and says so', (tester) async {
    final link = await open(tester);
    await takeControl(tester, link);
    link.server.add(
      const ErrorFrame(ApiException(ErrorCode.forbidden, 'forbidden'), 'renew'),
    );
    await tester.pump();

    expect(find.text('Someone else has control now.'), findsOneWidget);
    expect(find.text('Take control'), findsOneWidget);
    expect(find.byType(TextField), findsNothing);
    await close(tester);
  });

  testWidgets('a closed socket ends control and offers to reconnect', (
    tester,
  ) async {
    final link = await open(tester);
    await takeControl(tester, link);
    // Not awaited: its future waits for a delivery that the next pump makes.
    unawaited(link.server.close());
    await tester.pump();

    expect(find.text('Disconnected.'), findsOneWidget);
    expect(find.byType(TextField), findsNothing);
    await tester.tap(find.text('Reconnect'));
    await tester.pump();
    expect(api.links, hasLength(2));
    await close(tester);
  });
}
