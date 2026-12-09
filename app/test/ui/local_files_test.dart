import 'dart:io';

import 'package:dalbang/ui/local_files.dart';
import 'package:file_selector_platform_interface/file_selector_platform_interface.dart';
import 'package:flutter/foundation.dart';
import 'package:flutter/services.dart';
import 'package:flutter_test/flutter_test.dart';

/// What file_selector's Android and iOS plugins implement: picking only.
/// Their save methods are the platform interface's, which throw.
final class PickOnlySelector extends FileSelectorPlatform {}

/// A desktop selector whose save dialog answers place.
final class SaveSelector extends FileSelectorPlatform {
  SaveSelector(this.place);

  final String? place;

  @override
  Future<FileSaveLocation?> getSaveLocation({
    List<XTypeGroup>? acceptedTypeGroups,
    SaveDialogOptions options = const SaveDialogOptions(),
  }) async => switch (place) {
    final place? => FileSaveLocation(place),
    null => null,
  };
}

// file_selector 1.1.0's README, "Features supported by platform": it chooses
// a save location on Linux, macOS and Windows, not on Android or iOS.
const selectorSaves = {
  TargetPlatform.linux,
  TargetPlatform.macOS,
  TargetPlatform.windows,
};
const platforms = [
  TargetPlatform.android,
  TargetPlatform.iOS,
  ...selectorSaves,
];

void main() {
  TestWidgetsFlutterBinding.ensureInitialized();
  const dialogChannel = MethodChannel('flutter_file_dialog');
  final bytes = Uint8List.fromList([1, 2, 3]);
  late Directory dir;
  late List<MethodCall> dialogCalls;
  late String? dialogAnswer;

  setUp(() async {
    dir = await Directory.systemTemp.createTemp('local_files_test');
    dialogCalls = [];
    dialogAnswer = null;
    TestDefaultBinaryMessengerBinding.instance.defaultBinaryMessenger
        .setMockMethodCallHandler(dialogChannel, (call) async {
          dialogCalls.add(call);
          return dialogAnswer;
        });
  });

  tearDown(() async {
    debugDefaultTargetPlatformOverride = null;
    TestDefaultBinaryMessengerBinding.instance.defaultBinaryMessenger
        .setMockMethodCallHandler(dialogChannel, null);
    await dir.delete(recursive: true);
  });

  for (final platform in platforms) {
    final viaSelector = selectorSaves.contains(platform);

    test(
      'saves on ${platform.name} through a dialog the platform has',
      () async {
        debugDefaultTargetPlatformOverride = platform;
        final place = '${dir.path}/report.md';
        FileSelectorPlatform.instance = viaSelector
            ? SaveSelector(place)
            : PickOnlySelector();
        dialogAnswer = place;

        expect(await const DeviceFiles().save('report.md', bytes), isTrue);

        if (viaSelector) {
          expect(dialogCalls, isEmpty);
          expect(await File(place).readAsBytes(), bytes);
        } else {
          final call = dialogCalls.single;
          expect(call.method, 'saveFile');
          final args = call.arguments as Map<Object?, Object?>;
          expect(args['fileName'], 'report.md');
          expect(args['data'], bytes);
        }
      },
    );

    test('a cancelled save on ${platform.name} saves nothing', () async {
      debugDefaultTargetPlatformOverride = platform;
      FileSelectorPlatform.instance = viaSelector
          ? SaveSelector(null)
          : PickOnlySelector();

      expect(await const DeviceFiles().save('report.md', bytes), isFalse);
      expect(dialogCalls, hasLength(viaSelector ? 0 : 1));
      expect(dir.listSync(), isEmpty);
    });
  }
}
