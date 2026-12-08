import 'dart:typed_data';

import 'package:file_selector/file_selector.dart';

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

/// The platform's file dialogs.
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
