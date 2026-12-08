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
}
