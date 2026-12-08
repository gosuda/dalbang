// The frames of the screen socket, as the comment on viewScreen in
// internal/in/http/screen.go defines them.
library;

import 'dart:typed_data';

import 'wire.dart';

/// A frame the server sends on the screen socket.
sealed class ScreenFrame {
  const ScreenFrame();

  /// decodeText decodes a text frame.
  static ScreenFrame decodeText(String text) {
    final o = JsonObject.decode(text);
    return switch (o.string('type')) {
      'resize' => ScreenResize(o.integer('width'), o.integer('height')),
      'lease' => LeaseFrame(
        held: o.flag('held'),
        expiresAt: o.flag('held') ? o.time('expires_at') : null,
      ),
      'error' => ErrorFrame(ApiException.decode(o), o.optString('reply_to')),
      final type => throw ProtocolException('unknown screen frame $type'),
    };
  }
}

/// The screen is now width by height and blank.
final class ScreenResize extends ScreenFrame {
  const ScreenResize(this.width, this.height);

  final int width;
  final int height;
}

enum TileCodec { png, jpeg }

/// A rectangle of the screen, carried by a binary frame.
final class ScreenTile extends ScreenFrame {
  const ScreenTile({
    required this.codec,
    required this.x,
    required this.y,
    required this.width,
    required this.height,
    required this.image,
  });

  /// decode reads a binary frame: a 9-byte header of the codec, then x, y,
  /// width and height as big-endian 16-bit numbers, then the image.
  factory ScreenTile.decode(Uint8List frame) {
    if (frame.length <= _headerBytes) {
      throw ProtocolException('a tile frame of ${frame.length} bytes');
    }
    final header = ByteData.sublistView(frame, 0, _headerBytes);
    final codec = switch (header.getUint8(0)) {
      1 => TileCodec.png,
      2 => TileCodec.jpeg,
      final other => throw ProtocolException('unknown tile codec $other'),
    };
    final tile = ScreenTile(
      codec: codec,
      x: header.getUint16(1),
      y: header.getUint16(3),
      width: header.getUint16(5),
      height: header.getUint16(7),
      image: Uint8List.sublistView(frame, _headerBytes),
    );
    if (tile.width == 0 || tile.height == 0) {
      throw const ProtocolException('an empty tile');
    }
    return tile;
  }

  static const _headerBytes = 9;

  final TileCodec codec;
  final int x;
  final int y;
  final int width;
  final int height;
  final Uint8List image;
}

/// The answer to acquire and renew (held) or to release.
final class LeaseFrame extends ScreenFrame {
  const LeaseFrame({required this.held, this.expiresAt});

  final bool held;
  final DateTime? expiresAt;
}

/// A failure. replyTo names the type of the client message it answers, and
/// is null when it answers none.
final class ErrorFrame extends ScreenFrame {
  const ErrorFrame(this.error, this.replyTo);

  final ApiException error;
  final String? replyTo;
}

/// A message the client sends on the screen socket.
sealed class ScreenMessage {
  const ScreenMessage();

  Map<String, Object?> toJson();
}

final class AcquireLease extends ScreenMessage {
  const AcquireLease();

  @override
  Map<String, Object?> toJson() => {'type': 'acquire'};
}

final class RenewLease extends ScreenMessage {
  const RenewLease();

  @override
  Map<String, Object?> toJson() => {'type': 'renew'};
}

final class ReleaseLease extends ScreenMessage {
  const ReleaseLease();

  @override
  Map<String, Object?> toJson() => {'type': 'release'};
}

/// Presses (down) or releases the key with an X11 keysym.
final class KeyInput extends ScreenMessage {
  const KeyInput(this.keysym, {required this.down});

  final int keysym;
  final bool down;

  @override
  Map<String, Object?> toJson() => {
    'type': 'key',
    'keysym': keysym,
    'down': down,
  };
}

/// Pointer button bits: the wheel is two buttons.
abstract final class PointerButtons {
  static const left = 1;
  static const middle = 2;
  static const right = 4;
  static const wheelUp = 8;
  static const wheelDown = 16;
}

/// Moves the pointer to x, y in desktop pixels with buttons held.
final class PointerInput extends ScreenMessage {
  const PointerInput(this.x, this.y, this.buttons);

  final int x;
  final int y;
  final int buttons;

  @override
  Map<String, Object?> toJson() => {
    'type': 'pointer',
    'x': x,
    'y': y,
    'buttons': buttons,
  };
}

/// Types text, Korean included.
final class TypedText extends ScreenMessage {
  const TypedText(this.text);

  /// The most characters one message may carry.
  static const maxRunes = 4096;

  final String text;

  @override
  Map<String, Object?> toJson() => {'type': 'text', 'text': text};
}
