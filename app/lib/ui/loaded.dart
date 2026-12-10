import 'package:material_ui/material_ui.dart';

/// Loaded holds what a screen read from the server: nothing yet, the data,
/// or why the read failed.
final class Loaded<T> {
  T? data;
  String? error;

  /// read runs call and keeps its answer or its failure, calling changed
  /// before and after.
  Future<void> read(Future<T> Function() call, void Function() changed) async {
    error = null;
    changed();
    try {
      data = await call();
    } on Exception catch (e) {
      error = e.toString();
    }
    changed();
  }
}

/// LoadedView shows a read: its failure with Retry, a spinner while it
/// runs the first time, or what builder makes of its data.
class LoadedView<T> extends StatelessWidget {
  const LoadedView({
    super.key,
    required this.loaded,
    required this.retry,
    required this.builder,
  });

  final Loaded<T> loaded;
  final VoidCallback retry;
  final Widget Function(T data) builder;

  @override
  Widget build(BuildContext context) => switch ((loaded.data, loaded.error)) {
    (_, final String error) => Center(
      child: Column(
        mainAxisSize: MainAxisSize.min,
        children: [
          Padding(padding: const EdgeInsets.all(12), child: Text(error)),
          TextButton(onPressed: retry, child: const Text('Retry')),
        ],
      ),
    ),
    (null, _) => const Center(child: CircularProgressIndicator()),
    (final T data, _) => builder(data),
  };
}

/// confirmDelete asks whether to delete what, which is gone for good; true
/// once the person agrees.
Future<bool> confirmDelete(BuildContext context, String what) async =>
    await showDialog<bool>(
      context: context,
      builder: (context) => AlertDialog(
        title: Text('Delete $what?'),
        content: const Text('It is gone for good.'),
        actions: [
          TextButton(
            onPressed: () => Navigator.of(context).pop(false),
            child: const Text('Cancel'),
          ),
          FilledButton(
            onPressed: () => Navigator.of(context).pop(true),
            child: const Text('Delete'),
          ),
        ],
      ),
    ) ??
    false;

/// ErrorText shows a failure under a form, in the error colour.
class ErrorText extends StatelessWidget {
  const ErrorText(this.text, {super.key});

  final String text;

  @override
  Widget build(BuildContext context) => Padding(
    padding: const EdgeInsets.only(top: 12),
    child: Text(
      text,
      style: TextStyle(color: Theme.of(context).colorScheme.error),
    ),
  );
}
