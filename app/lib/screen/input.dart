import 'dart:async';
import 'dart:math';

import 'package:flutter/gestures.dart';
import 'package:flutter/services.dart';

import '../api/api.dart';
import 'view.dart';

/// keysymOf returns the X11 keysym (keysymdef.h) of the key event, or null
/// for a key the desktop has no keysym for.
int? keysymOf(KeyEvent event) {
  final special = _specialKeysyms[event.logicalKey];
  if (special != null) {
    return special;
  }
  final character = event.character;
  if (character != null && character.runes.length == 1) {
    final rune = character.runes.single;
    if (rune >= 0x20 && rune != 0x7f) {
      return textKeysym(rune);
    }
  }
  // A key held with Control can report a control character; the key's own
  // character, which a key in the Unicode plane carries as its ID, is what
  // the desktop needs to see with Control down.
  final id = event.logicalKey.keyId;
  if (id >= 0x20 && id <= 0x10ffff && id != 0x7f) {
    return textKeysym(id);
  }
  return null;
}

/// textKeysym is the keysym of a character: Latin-1 is its own code, and
/// every other character is 0x01000000 plus its code.
int textKeysym(int rune) => rune <= 0xff ? rune : 0x01000000 | rune;

final _specialKeysyms = <LogicalKeyboardKey, int>{
  LogicalKeyboardKey.backspace: 0xff08,
  LogicalKeyboardKey.tab: 0xff09,
  LogicalKeyboardKey.enter: 0xff0d,
  LogicalKeyboardKey.numpadEnter: 0xff0d,
  LogicalKeyboardKey.escape: 0xff1b,
  LogicalKeyboardKey.delete: 0xffff,
  LogicalKeyboardKey.home: 0xff50,
  LogicalKeyboardKey.arrowLeft: 0xff51,
  LogicalKeyboardKey.arrowUp: 0xff52,
  LogicalKeyboardKey.arrowRight: 0xff53,
  LogicalKeyboardKey.arrowDown: 0xff54,
  LogicalKeyboardKey.pageUp: 0xff55,
  LogicalKeyboardKey.pageDown: 0xff56,
  LogicalKeyboardKey.end: 0xff57,
  LogicalKeyboardKey.insert: 0xff63,
  LogicalKeyboardKey.f1: 0xffbe,
  LogicalKeyboardKey.f2: 0xffbf,
  LogicalKeyboardKey.f3: 0xffc0,
  LogicalKeyboardKey.f4: 0xffc1,
  LogicalKeyboardKey.f5: 0xffc2,
  LogicalKeyboardKey.f6: 0xffc3,
  LogicalKeyboardKey.f7: 0xffc4,
  LogicalKeyboardKey.f8: 0xffc5,
  LogicalKeyboardKey.f9: 0xffc6,
  LogicalKeyboardKey.f10: 0xffc7,
  LogicalKeyboardKey.f11: 0xffc8,
  LogicalKeyboardKey.f12: 0xffc9,
  LogicalKeyboardKey.shiftLeft: 0xffe1,
  LogicalKeyboardKey.shiftRight: 0xffe2,
  LogicalKeyboardKey.controlLeft: 0xffe3,
  LogicalKeyboardKey.controlRight: 0xffe4,
  LogicalKeyboardKey.capsLock: 0xffe5,
  LogicalKeyboardKey.altLeft: 0xffe9,
  LogicalKeyboardKey.altRight: 0xffea,
  LogicalKeyboardKey.metaLeft: 0xffeb,
  LogicalKeyboardKey.metaRight: 0xffec,
};

/// KeyTracker turns key events into key messages. A release names the
/// keysym its press sent, whatever the modifiers say by then, so the
/// desktop never keeps a key held that the person let go of.
final class KeyTracker {
  final _held = <PhysicalKeyboardKey, int>{};

  KeyInput? onKey(KeyEvent event) {
    switch (event) {
      case KeyDownEvent():
        final keysym = keysymOf(event);
        if (keysym == null) {
          return null;
        }
        _held[event.physicalKey] = keysym;
        return KeyInput(keysym, down: true);
      case KeyRepeatEvent():
        final keysym = _held[event.physicalKey];
        return keysym == null ? null : KeyInput(keysym, down: true);
      case KeyUpEvent():
        final keysym = _held.remove(event.physicalKey);
        return keysym == null ? null : KeyInput(keysym, down: false);
    }
    return null;
  }

  /// releaseAll lets go of every key still held, for when their key-ups can
  /// no longer arrive, and returns one release per keysym.
  List<KeyInput> releaseAll() {
    final keysyms = _held.values.toSet().toList()..sort();
    _held.clear();
    return [for (final keysym in keysyms) KeyInput(keysym, down: false)];
  }
}

/// buttonsOf maps Flutter's pointer buttons to the screen socket's bits.
int buttonsOf(int flutterButtons) =>
    (flutterButtons & kPrimaryButton != 0 ? PointerButtons.left : 0) |
    (flutterButtons & kMiddleMouseButton != 0 ? PointerButtons.middle : 0) |
    (flutterButtons & kSecondaryButton != 0 ? PointerButtons.right : 0);

/// PointerPacer sends pointer messages without passing the server's budget
/// of 250 a second, past which it closes the socket. A move goes out at once
/// unless one went out in the last 16 ms; then only the latest position
/// waits for the end of that window. A change of buttons goes out at once.
final class PointerPacer {
  PointerPacer(this._send);

  static const window = Duration(milliseconds: 16);

  final void Function(PointerInput) _send;
  PointerInput? _waiting;
  Timer? _timer;

  void move(PointerInput input) {
    if (_timer != null) {
      _waiting = input;
      return;
    }
    _sendNow(input);
  }

  void press(PointerInput input) {
    _waiting = null;
    _sendNow(input);
  }

  void _sendNow(PointerInput input) {
    _send(input);
    _timer?.cancel();
    _timer = Timer(window, _flush);
  }

  void _flush() {
    _timer = null;
    final waiting = _waiting;
    _waiting = null;
    if (waiting != null) {
      _sendNow(waiting);
    }
  }

  void dispose() {
    _timer?.cancel();
    _waiting = null;
  }
}

/// TouchMouse turns one finger into the desktop's left button. A finger
/// that lands sends nothing until it moves past the touch slop or lifts,
/// since a second finger may yet make the touch a pinch, which the desktop
/// never sees. A tap clicks where the finger landed.
final class TouchMouse {
  TouchMouse({required this.press, required this.move});

  final void Function(PointerInput) press;
  final void Function(PointerInput) move;
  _Touch? _touch;

  /// land starts a touch at point at of the view, over pixel on.
  void land(Offset at, Pixel on) => _touch = _Landed(at, on);

  /// slide follows the finger to point at, over pixel on.
  void slide(Offset at, Pixel on) {
    switch (_touch) {
      case _Landed(at: final landedAt, on: final landed)
          when (at - landedAt).distance > kTouchSlop:
        press(_input(landed, PointerButtons.left));
        move(_input(on, PointerButtons.left));
        _touch = _Pressed(on);
      case _Pressed():
        move(_input(on, PointerButtons.left));
        _touch = _Pressed(on);
      case _Landed() || null:
    }
  }

  /// lift ends the touch with the finger over pixel on.
  void lift(Pixel on) {
    switch (_touch) {
      case _Landed(on: final landed):
        press(_input(landed, PointerButtons.left));
        press(_input(landed, 0));
      case _Pressed():
        press(_input(on, 0));
      case null:
    }
    _touch = null;
  }

  /// abandon ends the touch without a click, as a second finger does; a
  /// button already pressed is let go where it last was.
  void abandon() {
    if (_touch case _Pressed(:final on)) {
      press(_input(on, 0));
    }
    _touch = null;
  }

  static PointerInput _input(Pixel on, int buttons) =>
      PointerInput(on.x, on.y, buttons);
}

sealed class _Touch {}

final class _Landed extends _Touch {
  _Landed(this.at, this.on);

  final Offset at;
  final Pixel on;
}

final class _Pressed extends _Touch {
  _Pressed(this.on);

  final Pixel on;
}

/// typableText is what a type-text field holding value sends: null while
/// an input method is composing, since a Korean syllable mid-composition is
/// not yet the person's text, and otherwise the text without the control
/// characters the server refuses, all but newline and tab, or null when
/// nothing is left.
String? typableText(TextEditingValue value) {
  if (value.composing.isValid && !value.composing.isCollapsed) {
    return null;
  }
  final text = String.fromCharCodes(value.text.runes.where(_typable));
  return text.isEmpty ? null : text;
}

/// _typable is false for the Unicode control characters (C0, DEL and C1),
/// as Go's unicode.IsControl reads them, except newline and tab.
bool _typable(int rune) =>
    rune == 0x0a ||
    rune == 0x09 ||
    !(rune < 0x20 || (rune >= 0x7f && rune <= 0x9f));

/// textChunks splits text into messages the server accepts, each at most
/// TypedText.maxRunes characters.
Iterable<TypedText> textChunks(String text) sync* {
  final runes = text.runes.toList();
  for (var i = 0; i < runes.length; i += TypedText.maxRunes) {
    yield TypedText(
      String.fromCharCodes(runes, i, min(i + TypedText.maxRunes, runes.length)),
    );
  }
}
