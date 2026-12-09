import 'dart:typed_data';

import 'package:dalbang/api/api.dart';
import 'package:dalbang/ui/files.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:material_ui/material_ui.dart';

import '../fakes.dart';

FileEntry entry(String path, FileKind kind, [int size = 0]) => FileEntry(
  path: path,
  kind: kind,
  size: size,
  modTime: DateTime.utc(2026, 12, 9),
);

void main() {
  late FakeApi api;
  late FakeLocalFiles local;

  setUp(() {
    api = FakeApi()
      ..dirs = {
        '/home/ubuntu': [
          entry('/home/ubuntu/notes', FileKind.dir),
          entry('/home/ubuntu/report.md', FileKind.file, 2048),
          entry('/home/ubuntu/latest', FileKind.link),
        ],
        '/home/ubuntu/notes': [
          entry('/home/ubuntu/notes/a.txt', FileKind.file, 3),
        ],
        '/workspace': const [],
      }
      ..contents = {
        '/home/ubuntu/report.md': Uint8List.fromList([1, 2, 3]),
      };
    local = FakeLocalFiles();
  });

  Future<void> open(WidgetTester tester) async {
    await tester.pumpWidget(
      MaterialApp(
        home: FilesScreen(files: api, local: local),
      ),
    );
    await tester.pumpAndSettle();
  }

  testWidgets('browses into a directory, back up, and to the other root', (
    tester,
  ) async {
    await open(tester);
    expect(find.text('report.md'), findsOneWidget);
    expect(find.text('2.0 KiB'), findsOneWidget);
    expect(find.text('Link'), findsOneWidget);
    expect(find.byTooltip('Up to /home'), findsNothing);

    await tester.tap(find.text('notes'));
    await tester.pumpAndSettle();
    expect(find.text('a.txt'), findsOneWidget);
    await tester.tap(find.byTooltip('Up to /home/ubuntu'));
    await tester.pumpAndSettle();
    expect(find.text('report.md'), findsOneWidget);

    await tester.tap(find.text('/workspace'));
    await tester.pumpAndSettle();
    expect(find.text('This directory is empty.'), findsOneWidget);
  });

  testWidgets('downloads a file to the place the person picks', (tester) async {
    await open(tester);
    await tester.tap(find.byTooltip('Download report.md'));
    await tester.pumpAndSettle();
    expect(local.saved['report.md'], [1, 2, 3]);
    expect(find.text('Saved report.md'), findsOneWidget);
  });

  testWidgets('uploads a picked file into the open directory', (tester) async {
    local.picked = (name: '보고서.pdf', bytes: Uint8List.fromList([9, 8]));
    await open(tester);
    await tester.tap(find.text('notes'));
    await tester.pumpAndSettle();
    await tester.tap(find.byTooltip('Upload a file here'));
    await tester.pumpAndSettle();
    expect(api.uploads.keys, ['/home/ubuntu/notes/보고서.pdf']);
    expect(api.uploads.values.single, [9, 8]);
  });

  testWidgets('refuses an upload over the limit without sending it', (
    tester,
  ) async {
    local.picked = (name: 'big.bin', bytes: Uint8List(maxUploadBytes + 1));
    await open(tester);
    await tester.tap(find.byTooltip('Upload a file here'));
    await tester.pumpAndSettle();
    expect(api.uploads, isEmpty);
    expect(
      find.text('big.bin is over the 100 MiB upload limit'),
      findsOneWidget,
    );
  });

  testWidgets('a save that fails with an Error says so and frees the screen', (
    tester,
  ) async {
    local.saveFailure = UnimplementedError('no save dialog');
    await open(tester);
    await tester.tap(find.byTooltip('Download report.md'));
    await tester.pumpAndSettle();
    expect(
      find.text('Could not download: UnimplementedError: no save dialog'),
      findsOneWidget,
    );
    final download = tester.widget<IconButton>(
      find.widgetWithIcon(IconButton, Icons.download),
    );
    expect(download.onPressed, isNotNull);
  });

  testWidgets('a listing that fails with an Error says why, with Retry', (
    tester,
  ) async {
    api.filesFailure = StateError('bad listing');
    await open(tester);
    expect(find.text('Bad state: bad listing'), findsOneWidget);
    expect(find.text('Retry'), findsOneWidget);
  });

  testWidgets('a computer that is not ready says why, with Retry', (
    tester,
  ) async {
    api.filesFailure = const ApiException(
      ErrorCode.conflict,
      'the computer is not ready',
    );
    await open(tester);
    expect(find.text('the computer is not ready'), findsOneWidget);
    api.filesFailure = null;
    await tester.tap(find.text('Retry'));
    await tester.pumpAndSettle();
    expect(find.text('report.md'), findsOneWidget);
  });
}
