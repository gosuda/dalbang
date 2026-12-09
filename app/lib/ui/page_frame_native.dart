import 'package:material_ui/material_ui.dart';

/// No view the app ships on a device sandboxes a document as a browser
/// frame does, so pages open in the system browser instead.
Widget Function(String document)? get pageFrame => null;
