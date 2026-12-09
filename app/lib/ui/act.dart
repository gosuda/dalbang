import 'package:material_ui/material_ui.dart';

/// act runs call, the work of a button, and shows a failure in a SnackBar
/// as failure followed by the error, so a refused action never fails
/// without a word to the person.
Future<void> act(
  BuildContext context,
  Future<void> Function() call,
  String failure,
) async {
  final messenger = ScaffoldMessenger.of(context);
  try {
    await call();
  } on Exception catch (e) {
    messenger.showSnackBar(SnackBar(content: Text('$failure: $e')));
  }
}
