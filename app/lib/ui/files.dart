import 'package:material_ui/material_ui.dart';

import '../api/api.dart';
import 'local_files.dart';

/// FilesScreen browses the computer's two lasting directories, downloads a
/// file to this device, and uploads one into the open directory.
class FilesScreen extends StatefulWidget {
  const FilesScreen({super.key, required this.files, required this.local});

  final FilesApi files;
  final LocalFiles local;

  @override
  State<FilesScreen> createState() => _FilesScreenState();
}

class _FilesScreenState extends State<FilesScreen> {
  var _dir = fileRoots.first;
  List<FileEntry>? _entries;
  String? _error;
  var _busy = false;

  @override
  void initState() {
    super.initState();
    _load();
  }

  Future<void> _load() async {
    final dir = _dir;
    setState(() {
      _entries = null;
      _error = null;
    });
    try {
      final entries = await widget.files.listFiles(dir);
      if (mounted && dir == _dir) {
        setState(() => _entries = entries);
      }
    } on Exception catch (e) {
      if (mounted && dir == _dir) {
        setState(() => _error = e.toString());
      }
    }
  }

  void _open(String dir) {
    _dir = dir;
    _load();
  }

  /// The directory above the open one, or null at a root.
  String? get _parent => fileRoots.contains(_dir)
      ? null
      : _dir.substring(0, _dir.lastIndexOf('/'));

  Future<void> _download(FileEntry entry) => _run(() async {
    final bytes = await widget.files.download(entry.path);
    if (await widget.local.save(entry.name, bytes)) {
      _snack('Saved ${entry.name}');
    }
  }, 'Could not download');

  Future<void> _upload() => _run(() async {
    final picked = await widget.local.pick();
    if (picked == null) {
      return;
    }
    if (picked.bytes.length > maxUploadBytes) {
      _snack('${picked.name} is over the 100 MiB upload limit');
      return;
    }
    await widget.files.upload('$_dir/${picked.name}', picked.bytes);
    _snack('Uploaded ${picked.name}');
    await _load();
  }, 'Could not upload');

  Future<void> _run(Future<void> Function() call, String failure) async {
    setState(() => _busy = true);
    try {
      await call();
    } on Exception catch (e) {
      _snack('$failure: $e');
    } finally {
      if (mounted) {
        setState(() => _busy = false);
      }
    }
  }

  void _snack(String text) {
    if (mounted) {
      ScaffoldMessenger.of(context).showSnackBar(SnackBar(content: Text(text)));
    }
  }

  @override
  Widget build(BuildContext context) {
    final parent = _parent;
    return Scaffold(
      appBar: AppBar(
        title: const Text('Files'),
        actions: [
          IconButton(
            tooltip: 'Upload a file here',
            icon: const Icon(Icons.upload_file),
            onPressed: _busy || _entries == null ? null : _upload,
          ),
        ],
      ),
      body: Column(
        crossAxisAlignment: CrossAxisAlignment.stretch,
        children: [
          Padding(
            padding: const EdgeInsets.all(8),
            child: Wrap(
              spacing: 8,
              children: [
                for (final root in fileRoots)
                  ChoiceChip(
                    label: Text(root),
                    selected: _dir.startsWith(root),
                    onSelected: (_) => _open(root),
                  ),
              ],
            ),
          ),
          ListTile(
            leading: parent == null
                ? null
                : IconButton(
                    tooltip: 'Up to $parent',
                    icon: const Icon(Icons.arrow_upward),
                    onPressed: () => _open(parent),
                  ),
            title: Text(_dir),
          ),
          if (_busy) const LinearProgressIndicator(),
          Expanded(
            child: switch ((_entries, _error)) {
              (_, final String error) => Center(
                child: Column(
                  mainAxisSize: MainAxisSize.min,
                  children: [
                    Padding(
                      padding: const EdgeInsets.all(12),
                      child: Text(error),
                    ),
                    TextButton(onPressed: _load, child: const Text('Retry')),
                  ],
                ),
              ),
              (null, _) => const Center(child: CircularProgressIndicator()),
              (final List<FileEntry> entries, _) when entries.isEmpty =>
                const Center(child: Text('This directory is empty.')),
              (final List<FileEntry> entries, _) => ListView(
                children: [for (final entry in entries) _entry(entry)],
              ),
            },
          ),
        ],
      ),
    );
  }

  Widget _entry(FileEntry entry) => switch (entry.kind) {
    FileKind.dir => ListTile(
      leading: const Icon(Icons.folder_outlined),
      title: Text(entry.name),
      onTap: () => _open(entry.path),
    ),
    FileKind.file => ListTile(
      leading: const Icon(Icons.insert_drive_file_outlined),
      title: Text(entry.name),
      subtitle: Text(_size(entry.size)),
      trailing: IconButton(
        tooltip: 'Download ${entry.name}',
        icon: const Icon(Icons.download),
        onPressed: _busy ? null : () => _download(entry),
      ),
    ),
    // The routes follow no symbolic link, so a link and anything else is
    // listed but not opened.
    FileKind.link || FileKind.other => ListTile(
      leading: const Icon(Icons.link),
      title: Text(entry.name),
      subtitle: Text(entry.kind == FileKind.link ? 'Link' : 'Special file'),
    ),
  };

  static String _size(int bytes) => switch (bytes) {
    < 1024 => '$bytes B',
    < 1024 * 1024 => '${(bytes / 1024).toStringAsFixed(1)} KiB',
    < 1024 * 1024 * 1024 => '${(bytes / (1024 * 1024)).toStringAsFixed(1)} MiB',
    _ => '${(bytes / (1024 * 1024 * 1024)).toStringAsFixed(1)} GiB',
  };
}
