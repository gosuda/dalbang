import 'dart:math';
import 'dart:ui';

/// Pixel is one pixel of the desktop.
typedef Pixel = ({int x, int y});

/// Zoom is how far the full-screen live view looks into the desktop's
/// picture: scale times the size at which the whole picture fits the view,
/// and the point of the picture at the middle of the view, as fractions of
/// the picture's size. Fractions keep the same part of the desktop in view
/// when a rotation changes the view's shape.
final class Zoom {
  const Zoom(this.scale, this.center);

  /// The whole picture, fitted to the view.
  static const whole = Zoom(1, Offset(0.5, 0.5));

  /// Eight times the fitted size shows a 1280-pixel-wide desktop at about
  /// three phone pixels to one desktop pixel, enough to hit a checkbox.
  static const maxScale = 8.0;

  final double scale;
  final Offset center;

  /// place is the rectangle of the view the picture is drawn in. On an axis
  /// where the picture overflows the view, it covers the view; on one where
  /// it does not, it sits in the middle.
  Rect place(Size picture, Size view) {
    final size =
        picture *
        (min(view.width / picture.width, view.height / picture.height) * scale);
    return Rect.fromLTWH(
      _start(view.width, size.width, center.dx),
      _start(view.height, size.height, center.dy),
      size.width,
      size.height,
    );
  }

  static double _start(double view, double size, double center) => size <= view
      ? (view - size) / 2
      : (view / 2 - center * size).clamp(view - size, 0);

  /// pinched is this zoom after a pinch that began with its fingers' middle
  /// at from and has them now at to, factor times as far apart: the point of
  /// the picture that was under from is under to.
  Zoom pinched(
    Size picture,
    Size view, {
    required Offset from,
    required Offset to,
    required double factor,
  }) {
    final start = place(picture, view);
    final scale = (this.scale * factor).clamp(1.0, maxScale);
    final size = start.size * (scale / this.scale);
    final left = to.dx - (from.dx - start.left) / start.width * size.width;
    final top = to.dy - (from.dy - start.top) / start.height * size.height;
    return Zoom(
      scale,
      Offset(
        (view.width / 2 - left) / size.width,
        (view.height / 2 - top) / size.height,
      ),
    );
  }
}

/// pixelUnder is the pixel of a width x height desktop under point p, for
/// the desktop drawn in rect, or null when p is off the picture.
Pixel? pixelUnder(Rect rect, int width, int height, Offset p) {
  final pixel = _pixel(rect, width, height, p);
  return pixel.x >= 0 && pixel.x < width && pixel.y >= 0 && pixel.y < height
      ? pixel
      : null;
}

/// nearestPixel is the pixel under p, or the edge pixel nearest it when p is
/// off the picture, for a drag that began on the picture and left it.
Pixel nearestPixel(Rect rect, int width, int height, Offset p) {
  final pixel = _pixel(rect, width, height, p);
  return (x: pixel.x.clamp(0, width - 1), y: pixel.y.clamp(0, height - 1));
}

Pixel _pixel(Rect rect, int width, int height, Offset p) => (
  x: ((p.dx - rect.left) * width / rect.width).floor(),
  y: ((p.dy - rect.top) * height / rect.height).floor(),
);
