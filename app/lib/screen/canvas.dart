import 'dart:ui' as ui;

import 'package:flutter/foundation.dart';

import '../api/api.dart';

/// ScreenCanvas composites the screen socket's tiles into one image of the
/// desktop. Tiles apply in the order they arrived, although each decodes on
/// its own time, and a resize drops the tiles still decoding before it,
/// since they belong to the screen it blanked.
final class ScreenCanvas extends ChangeNotifier {
  ui.Image? _image;
  int _generation = 0;
  Future<void> _queue = Future.value();

  /// The screen as composited so far, or null before the first resize.
  ui.Image? get image => _image;

  /// resize blanks the screen at its new size.
  void resize(int width, int height) {
    _generation++;
    final recorder = ui.PictureRecorder();
    ui.Canvas(recorder).drawRect(
      ui.Rect.fromLTWH(0, 0, width.toDouble(), height.toDouble()),
      ui.Paint()..color = const ui.Color(0xFF000000),
    );
    _paint(recorder, width, height);
  }

  /// addTile draws tile over the screen once every tile before it is drawn.
  /// It fails with a ProtocolException for a tile that does not fit the
  /// screen or whose image is not what its header says.
  Future<void> addTile(ScreenTile tile) {
    final generation = _generation;
    final drawn = _queue.then((_) => _draw(tile, generation));
    _queue = drawn.then((_) {}, onError: (Object _) {});
    return drawn;
  }

  Future<void> _draw(ScreenTile tile, int generation) async {
    final decoded = await _decode(tile);
    try {
      if (generation != _generation) {
        return;
      }
      final screen = _image;
      if (screen == null) {
        throw const ProtocolException('a tile before the first resize');
      }
      if (tile.x + tile.width > screen.width ||
          tile.y + tile.height > screen.height) {
        throw ProtocolException(
          'a ${tile.width}x${tile.height} tile at ${tile.x},${tile.y} '
          'outside a ${screen.width}x${screen.height} screen',
        );
      }
      final recorder = ui.PictureRecorder();
      ui.Canvas(recorder)
        ..drawImage(screen, ui.Offset.zero, ui.Paint())
        ..drawImage(
          decoded,
          ui.Offset(tile.x.toDouble(), tile.y.toDouble()),
          ui.Paint()..blendMode = ui.BlendMode.src,
        );
      _paint(recorder, screen.width, screen.height);
    } finally {
      decoded.dispose();
    }
  }

  static Future<ui.Image> _decode(ScreenTile tile) async {
    final ui.Codec codec;
    try {
      codec = await ui.instantiateImageCodec(tile.image);
    } on Exception catch (e) {
      throw ProtocolException(
        'a ${tile.codec.name} tile that does not decode: $e',
      );
    }
    try {
      final image = (await codec.getNextFrame()).image;
      if (image.width != tile.width || image.height != tile.height) {
        image.dispose();
        throw ProtocolException(
          'a tile of ${tile.width}x${tile.height} holds a '
          '${image.width}x${image.height} image',
        );
      }
      return image;
    } finally {
      codec.dispose();
    }
  }

  void _paint(ui.PictureRecorder recorder, int width, int height) {
    final picture = recorder.endRecording();
    final next = picture.toImageSync(width, height);
    picture.dispose();
    _image?.dispose();
    _image = next;
    notifyListeners();
  }

  @override
  void dispose() {
    // Tiles still queued see a new generation and draw nothing.
    _generation++;
    _image?.dispose();
    _image = null;
    super.dispose();
  }
}
