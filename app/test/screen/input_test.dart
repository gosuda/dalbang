import 'package:dalbang/api/api.dart';
import 'package:dalbang/screen/input.dart';
import 'package:fake_async/fake_async.dart';
import 'package:flutter/gestures.dart';
import 'package:flutter/services.dart';
import 'package:flutter_test/flutter_test.dart';

KeyDownEvent down(
  LogicalKeyboardKey key,
  PhysicalKeyboardKey physical, [
  String? character,
]) => KeyDownEvent(
  physicalKey: physical,
  logicalKey: key,
  character: character,
  timeStamp: Duration.zero,
);

KeyUpEvent up(LogicalKeyboardKey key, PhysicalKeyboardKey physical) =>
    KeyUpEvent(
      physicalKey: physical,
      logicalKey: key,
      timeStamp: Duration.zero,
    );

Map<String, Object?>? json(ScreenMessage? m) => m?.toJson();

void main() {
  test('keys map to the keysyms of keysymdef.h', () {
    // Expected values copied from /usr/include/X11/keysymdef.h.
    final cases = <(KeyEvent, int)>[
      (down(LogicalKeyboardKey.enter, PhysicalKeyboardKey.enter, '\r'), 0xff0d),
      (
        down(LogicalKeyboardKey.backspace, PhysicalKeyboardKey.backspace),
        0xff08,
      ),
      (down(LogicalKeyboardKey.escape, PhysicalKeyboardKey.escape), 0xff1b),
      (
        down(LogicalKeyboardKey.arrowLeft, PhysicalKeyboardKey.arrowLeft),
        0xff51,
      ),
      (down(LogicalKeyboardKey.f12, PhysicalKeyboardKey.f12), 0xffc9),
      (
        down(LogicalKeyboardKey.shiftLeft, PhysicalKeyboardKey.shiftLeft),
        0xffe1,
      ),
      (
        down(LogicalKeyboardKey.controlRight, PhysicalKeyboardKey.controlRight),
        0xffe4,
      ),
      (down(LogicalKeyboardKey.metaLeft, PhysicalKeyboardKey.metaLeft), 0xffeb),
      (down(LogicalKeyboardKey.keyA, PhysicalKeyboardKey.keyA, 'A'), 0x41),
      (down(LogicalKeyboardKey.keyC, PhysicalKeyboardKey.keyC, '\x03'), 0x63),
      (down(LogicalKeyboardKey(0xe9), PhysicalKeyboardKey.keyE, 'é'), 0xe9),
      (
        down(LogicalKeyboardKey(0x3131), PhysicalKeyboardKey.keyR, 'ㄱ'),
        0x01003131,
      ),
    ];
    for (final (event, keysym) in cases) {
      expect(keysymOf(event), keysym, reason: '${event.logicalKey.debugName}');
    }
  });

  test(
    'a release sends the keysym its press sent, whatever it reads as now',
    () {
      final keys = KeyTracker();
      expect(
        json(
          keys.onKey(
            down(LogicalKeyboardKey.keyA, PhysicalKeyboardKey.keyA, 'A'),
          ),
        ),
        {'type': 'key', 'keysym': 0x41, 'down': true},
      );
      expect(
        json(
          keys.onKey(
            const KeyRepeatEvent(
              physicalKey: PhysicalKeyboardKey.keyA,
              logicalKey: LogicalKeyboardKey.keyA,
              character: 'a',
              timeStamp: Duration.zero,
            ),
          ),
        ),
        {'type': 'key', 'keysym': 0x41, 'down': true},
      );
      // Shift went up first, so the key now reads as a lowercase a.
      expect(
        json(keys.onKey(up(LogicalKeyboardKey.keyA, PhysicalKeyboardKey.keyA))),
        {'type': 'key', 'keysym': 0x41, 'down': false},
      );
      // A release whose press this tracker never saw sends nothing.
      expect(
        keys.onKey(up(LogicalKeyboardKey.keyB, PhysicalKeyboardKey.keyB)),
        isNull,
      );
    },
  );

  test('pointer moves are paced to one per 16 ms; presses and the last move are never dropped', () {
    fakeAsync((time) {
      final sent = <Map<String, Object?>>[];
      final pacer = PointerPacer((m) => sent.add(m.toJson()));
      Map<String, Object?> at(int x, int b) => {
        'type': 'pointer',
        'x': x,
        'y': 0,
        'buttons': b,
      };

      pacer.move(const PointerInput(1, 0, 0));
      for (var x = 2; x <= 5; x++) {
        pacer.move(PointerInput(x, 0, 0));
      }
      expect(sent, [at(1, 0)]);
      time.elapse(const Duration(milliseconds: 16));
      expect(sent, [at(1, 0), at(5, 0)]);

      pacer
        ..move(const PointerInput(6, 0, 0))
        ..press(const PointerInput(7, 0, PointerButtons.left));
      expect(sent, [at(1, 0), at(5, 0), at(7, PointerButtons.left)]);
      time.elapse(const Duration(seconds: 1));
      expect(sent, hasLength(3));

      // A second of moves at 1000 Hz stays far under the server's 250.
      sent.clear();
      for (var ms = 0; ms < 1000; ms++) {
        pacer.move(PointerInput(ms % 100, 0, 0));
        time.elapse(const Duration(milliseconds: 1));
      }
      expect(sent.length, lessThanOrEqualTo(1000 ~/ 16 + 1));
      pacer.dispose();
    });
  });

  test('text splits into messages of at most 4096 characters, none broken', () {
    final text = '가' * 4096 + '😀' * 2;
    final chunks = [for (final c in textChunks(text)) c.text];
    expect(chunks.map((c) => c.runes.length), [4096, 2]);
    expect(chunks.join(), text);
    expect(textChunks(''), isEmpty);
  });

  test(
    "Flutter's buttons map to the wire's bits: left 1, middle 2, right 4",
    () {
      expect(buttonsOf(kPrimaryMouseButton), 1);
      expect(buttonsOf(kMiddleMouseButton), 2);
      expect(buttonsOf(kSecondaryMouseButton), 4);
      expect(buttonsOf(kPrimaryMouseButton | kSecondaryMouseButton), 5);
      expect(buttonsOf(kBackMouseButton), 0);
    },
  );

  group('TouchMouse', () {
    late List<Map<String, Object?>> sent;
    late TouchMouse touch;

    setUp(() {
      sent = [];
      touch = TouchMouse(
        press: (input) => sent.add({'press': input.toJson()}),
        move: (input) => sent.add({'move': input.toJson()}),
      );
    });

    Map<String, Object?> at(String kind, int x, int y, int buttons) => {
      kind: {'type': 'pointer', 'x': x, 'y': y, 'buttons': buttons},
    };

    test('a finger that lands sends nothing, and a tap clicks where it '
        'landed', () {
      touch.land(const Offset(100, 100), (x: 10, y: 20));
      touch.slide(const Offset(105, 103), (x: 11, y: 21));
      expect(sent, isEmpty);
      touch.lift((x: 11, y: 21));
      expect(sent, [at('press', 10, 20, 1), at('press', 10, 20, 0)]);
    });

    test('a finger that moves past the touch slop drags from where it '
        'landed', () {
      touch.land(const Offset(100, 100), (x: 10, y: 20));
      // kTouchSlop is 18 logical pixels; 30 along x is past it.
      touch.slide(const Offset(130, 100), (x: 13, y: 20));
      touch.slide(const Offset(140, 100), (x: 14, y: 20));
      touch.lift((x: 14, y: 20));
      expect(sent, [
        at('press', 10, 20, 1),
        at('move', 13, 20, 1),
        at('move', 14, 20, 1),
        at('press', 14, 20, 0),
      ]);
    });

    test('a second finger abandons the touch: no click, and a drag lets go '
        'where it was', () {
      touch.land(const Offset(100, 100), (x: 10, y: 20));
      touch.abandon();
      touch.lift((x: 10, y: 20));
      expect(sent, isEmpty);

      touch.land(const Offset(100, 100), (x: 10, y: 20));
      touch.slide(const Offset(130, 100), (x: 13, y: 20));
      sent.clear();
      touch.abandon();
      touch.slide(const Offset(160, 100), (x: 16, y: 20));
      touch.lift((x: 16, y: 20));
      expect(sent, [at('press', 13, 20, 0)]);
    });

    test('a finger that never landed on the picture sends nothing', () {
      touch.slide(const Offset(200, 100), (x: 20, y: 20));
      touch.lift((x: 20, y: 20));
      expect(sent, isEmpty);
    });
  });

  group('typableText', () {
    TextEditingValue value(String text, [TextRange composing = .empty]) =>
        TextEditingValue(text: text, composing: composing);

    test('text still being composed is not typable', () {
      // The input method holds the last syllable, 하, as jamo in progress.
      expect(
        typableText(value('안녕하', const TextRange(start: 2, end: 3))),
        null,
      );
      expect(typableText(value('안녕하세요')), '안녕하세요');
      // A collapsed composing range composes nothing.
      expect(typableText(value('안녕', const TextRange.collapsed(2))), '안녕');
    });

    test('control characters the server refuses are dropped, newline and '
        'tab kept', () {
      // The table of TextInput.Validate in internal/port/types_test.go:
      // newline and tab pass; escape, DEL and C1 controls do not.
      for (final (text, typed) in const [
        ('line\n\tindented', 'line\n\tindented'),
        ('a\x1b[2Jb', 'a[2Jb'),
        ('a\r\nb', 'a\nb'),
        ('a\x7fb\x85c\x9fd', 'abcd'),
        ('\x00\x07', null),
        ('', null),
        ('\u{a0}é', '\u{a0}é'),
      ]) {
        expect(typableText(value(text)), typed, reason: text);
      }
    });
  });
}
