import 'package:file_selector/file_selector.dart';
import 'package:flutter/foundation.dart';
import 'package:flutter_file_dialog/flutter_file_dialog.dart';

/// A file the person picked on this device.
typedef PickedFile = ({String name, Uint8List bytes});

/// LocalFiles reaches this device's files: the person picks one to upload,
/// or a place to save a download. On the web, a save is a browser download.
abstract interface class LocalFiles {
  /// pick asks for one file; null when the person cancels.
  Future<PickedFile?> pick();

  /// save asks where to save bytes as name; false when the person cancels.
  Future<bool> save(String name, Uint8List bytes);
}

/// The platform's file dialogs. file_selector has no save dialog on Android
/// and iOS, so there flutter_file_dialog saves.
final class DeviceFiles implements LocalFiles {
  const DeviceFiles();

  @override
  Future<PickedFile?> pick() async {
    final file = await openFile();
    if (file == null) {
      return null;
    }
    return (name: file.name, bytes: await file.readAsBytes());
  }

  @override
  Future<bool> save(String name, Uint8List bytes) async {
    // A browser on a phone reports Android or iOS too, and saves through
    // file_selector's download.
    final mobile =
        !kIsWeb &&
        (defaultTargetPlatform == TargetPlatform.android ||
            defaultTargetPlatform == TargetPlatform.iOS);
    if (mobile) {
      final saved = await FlutterFileDialog.saveFile(
        params: SaveFileDialogParams(data: bytes, fileName: name),
      );
      return saved != null;
    }
    final place = await getSaveLocation(suggestedName: name);
    if (place == null) {
      return false;
    }
    await XFile.fromData(
      bytes,
      name: name,
      mimeType: 'application/octet-stream',
    ).saveTo(place.path);
    return true;
  }
}
