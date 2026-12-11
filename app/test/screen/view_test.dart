import 'dart:ui';

import 'package:dalbang/screen/view.dart';
import 'package:flutter_test/flutter_test.dart';

void main() {
  // A 1280x800 desktop in a 700x390 view fits at 390 / 800 = 0.4875: a
  // 624x390 picture, 38 pixels in from either side.
  const picture = Size(1280, 800);
  const view = Size(700, 390);

  test('the whole picture fits the view, in the middle', () {
    expect(
      Zoom.whole.place(picture, view),
      const Rect.fromLTWH(38, 0, 624, 390),
    );
  });

  test('the pixel under a point is the inverse of the fit', () {
    const rect = Rect.fromLTWH(38, 0, 624, 390);
    // (100.3 - 38) / 0.4875 = 127.79; 50.2 / 0.4875 = 102.97.
    expect(pixelUnder(rect, 1280, 800, const Offset(100.3, 50.2)), (
      x: 127,
      y: 102,
    ));
    // The last pixel ends at the picture's edge.
    expect(pixelUnder(rect, 1280, 800, const Offset(661.9, 389.9)), (
      x: 1279,
      y: 799,
    ));
  });

  test('a point off the picture has no pixel, and a drag keeps the edge', () {
    const rect = Rect.fromLTWH(38, 0, 624, 390);
    for (final p in const [
      Offset(37.9, 100),
      Offset(662, 100),
      Offset(300, -0.1),
      Offset(300, 390),
    ]) {
      expect(pixelUnder(rect, 1280, 800, p), isNull, reason: '$p');
    }
    expect(nearestPixel(rect, 1280, 800, const Offset(10, 500)), (
      x: 0,
      y: 799,
    ));
  });

  test('a pinch keeps the pixel under the fingers under them', () {
    // Fingers 100 apart about (350, 195) spread to 200 apart and move to
    // (390, 225): twice the fit, 1248x780, with the picture point that was
    // at (350, 195) now at (390, 225). That point was 312 and 195 into the
    // fitted picture, so the picture starts at 390 - 624 = -234 and at
    // 225 - 390 = -165.
    final zoom = Zoom.whole.pinched(
      picture,
      view,
      from: const Offset(350, 195),
      to: const Offset(390, 225),
      factor: 2,
    );
    final rect = zoom.place(picture, view);
    expect(rect.left, moreOrLessEquals(-234));
    expect(rect.top, moreOrLessEquals(-165));
    expect(rect.width, moreOrLessEquals(1248));
    expect(rect.height, moreOrLessEquals(780));
    // (500.6 + 234) / 0.975 = 753.44; (100.3 + 165) / 0.975 = 272.10.
    expect(pixelUnder(rect, 1280, 800, const Offset(500.6, 100.3)), (
      x: 753,
      y: 272,
    ));
  });

  test('a zoomed picture always covers the view, and never shrinks past '
      'the fit or grows past the most', () {
    // Pulled far right and down, the picture stops at the view's top left.
    final pulled = Zoom.whole
        .pinched(
          picture,
          view,
          from: const Offset(350, 195),
          to: const Offset(2000, 2000),
          factor: 2,
        )
        .place(picture, view);
    expect(pulled.topLeft, Offset.zero);

    expect(
      Zoom.whole
          .pinched(
            picture,
            view,
            from: const Offset(350, 195),
            to: const Offset(350, 195),
            factor: 0.25,
          )
          .place(picture, view),
      const Rect.fromLTWH(38, 0, 624, 390),
    );
    expect(
      Zoom.whole
          .pinched(
            picture,
            view,
            from: const Offset(350, 195),
            to: const Offset(350, 195),
            factor: 100,
          )
          .place(picture, view)
          .width,
      moreOrLessEquals(624 * 8),
    );
  });

  test('a turned view keeps the same part of the desktop in its middle', () {
    final zoom = Zoom.whole.pinched(
      picture,
      view,
      from: const Offset(350, 195),
      to: const Offset(350, 195),
      factor: 4,
    );
    // The middle of the 700x390 view shows desktop pixel (640, 400); so does
    // the middle of a 390x700 one.
    const turned = Size(390, 700);
    expect(
      pixelUnder(zoom.place(picture, view), 1280, 800, const Offset(350, 195)),
      (x: 640, y: 400),
    );
    expect(
      pixelUnder(
        zoom.place(picture, turned),
        1280,
        800,
        const Offset(195, 350),
      ),
      (x: 640, y: 400),
    );
  });
}
