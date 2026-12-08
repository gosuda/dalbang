import 'dart:io';
import 'dart:typed_data';
import 'dart:ui' as ui;

import 'package:dalbang/api/api.dart';
import 'package:dalbang/screen/canvas.dart';
import 'package:flutter_test/flutter_test.dart';

const black = [0, 0, 0, 255];
const red = [255, 0, 0, 255];
const blue = [0, 0, 255, 255];

/// frame lays out a tile frame byte by byte, as the comment on viewScreen in
/// internal/in/http/screen.go draws it.
Uint8List frame(
  int codec,
  int x,
  int y,
  int width,
  int height,
  List<int> image,
) => Uint8List.fromList([
  codec,
  x >> 8,
  x & 0xff,
  y >> 8,
  y & 0xff,
  width >> 8,
  width & 0xff,
  height >> 8,
  height & 0xff,
  ...image,
]);

Future<Uint8List> solidPng(int width, int height, int argb) async {
  final recorder = ui.PictureRecorder();
  ui.Canvas(recorder).drawRect(
    ui.Rect.fromLTWH(0, 0, width.toDouble(), height.toDouble()),
    ui.Paint()..color = ui.Color(argb),
  );
  final image = recorder.endRecording().toImageSync(width, height);
  final png = await image.toByteData(format: ui.ImageByteFormat.png);
  image.dispose();
  return png!.buffer.asUint8List();
}

Future<List<List<int>>> pixels(ui.Image image) async {
  final rgba = (await image.toByteData())!.buffer.asUint8List();
  return [for (var i = 0; i < rgba.length; i += 4) rgba.sublist(i, i + 4)];
}

void main() {
  testWidgets(
    'tiles land where their headers say, each over the tiles before it',
    (tester) async {
      await tester.runAsync(() async {
        final canvas = ScreenCanvas()..resize(4, 3);
        final redTile = ScreenTile.decode(
          frame(1, 1, 0, 2, 2, await solidPng(2, 2, 0xFFFF0000)),
        );
        final blueTile = ScreenTile.decode(
          frame(1, 2, 1, 1, 1, await solidPng(1, 1, 0xFF0000FF)),
        );

        await Future.wait([canvas.addTile(redTile), canvas.addTile(blueTile)]);

        expect(await pixels(canvas.image!), [
          black,
          red,
          red,
          black,
          black,
          red,
          blue,
          black,
          black,
          black,
          black,
          black,
        ]);
        canvas.dispose();
      });
    },
  );

  testWidgets('a JPEG tile decodes into place', (tester) async {
    await tester.runAsync(() async {
      final jpeg = await File('test/testdata/green_8x8.jpg').readAsBytes();
      final canvas = ScreenCanvas()..resize(10, 8);

      await canvas.addTile(ScreenTile.decode(frame(2, 2, 0, 8, 8, jpeg)));

      final all = await pixels(canvas.image!);
      for (final (i, p) in all.indexed) {
        final inside = i % 10 >= 2;
        // JPEG is lossy: a solid green may come back a few levels off.
        expect(p[1], inside ? greaterThan(240) : 0, reason: 'pixel $i');
        expect(p[0] + p[2], inside ? lessThan(16) : 0, reason: 'pixel $i');
      }
      canvas.dispose();
    });
  });

  testWidgets(
    'a resize blanks the screen and drops the tiles queued before it',
    (tester) async {
      await tester.runAsync(() async {
        final canvas = ScreenCanvas()..resize(2, 2);
        final tile = ScreenTile.decode(
          frame(1, 0, 0, 2, 2, await solidPng(2, 2, 0xFFFF0000)),
        );

        final drawn = canvas.addTile(tile);
        canvas.resize(3, 1);
        await drawn;

        expect(await pixels(canvas.image!), [black, black, black]);
        canvas.dispose();
      });
    },
  );

  testWidgets(
    'a tile that does not fit is a protocol error, and later tiles still draw',
    (tester) async {
      await tester.runAsync(() async {
        final png = await solidPng(2, 2, 0xFFFF0000);
        final early = ScreenCanvas();
        await expectLater(
          early.addTile(ScreenTile.decode(frame(1, 0, 0, 2, 2, png))),
          throwsA(isA<ProtocolException>()),
        );
        early.dispose();

        final canvas = ScreenCanvas()..resize(3, 3);
        final outside = canvas.addTile(
          ScreenTile.decode(frame(1, 2, 0, 2, 2, png)),
        );
        final misreported = canvas.addTile(
          ScreenTile.decode(frame(1, 0, 0, 1, 2, png)),
        );
        final notAnImage = canvas.addTile(
          ScreenTile.decode(frame(1, 0, 0, 2, 2, [1, 2, 3])),
        );
        final fits = canvas.addTile(
          ScreenTile.decode(frame(1, 1, 1, 2, 2, png)),
        );

        await expectLater(outside, throwsA(isA<ProtocolException>()));
        await expectLater(misreported, throwsA(isA<ProtocolException>()));
        await expectLater(notAnImage, throwsA(isA<ProtocolException>()));
        await fits;
        expect(await pixels(canvas.image!), [
          black,
          black,
          black,
          black,
          red,
          red,
          black,
          red,
          red,
        ]);
        canvas.dispose();
      });
    },
  );

  test('a malformed tile header is a protocol error', () {
    for (final bad in [
      Uint8List.fromList([1, 0, 0, 0, 0, 0, 1, 0, 1]),
      frame(3, 0, 0, 1, 1, [0]),
      frame(1, 0, 0, 0, 1, [0]),
      frame(2, 0, 0, 1, 0, [0]),
    ]) {
      expect(
        () => ScreenTile.decode(bad),
        throwsA(isA<ProtocolException>()),
        reason: '$bad',
      );
    }
  });
}
