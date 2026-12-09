import 'dart:async';

import 'package:material_ui/material_ui.dart';

import '../api/api.dart';
import 'act.dart';
import 'loaded.dart';

/// SkillsScreen lists the account's skills, and makes, edits and deletes
/// them.
class SkillsScreen extends StatefulWidget {
  const SkillsScreen({super.key, required this.skills});

  final SkillsApi skills;

  @override
  State<SkillsScreen> createState() => _SkillsScreenState();
}

class _SkillsScreenState extends State<SkillsScreen> {
  final _list = Loaded<List<Skill>>();

  @override
  void initState() {
    super.initState();
    unawaited(_load());
  }

  Future<void> _load() =>
      _list.read(widget.skills.skills, () => mounted ? setState(() {}) : null);

  Future<void> _open([Skill? skill]) async {
    final saved = await Navigator.of(context).push<bool>(
      MaterialPageRoute(
        builder: (_) => SkillEditor(skills: widget.skills, skillId: skill?.id),
      ),
    );
    if (saved ?? false) {
      await _load();
    }
  }

  Future<void> _delete(Skill skill) async {
    if (await confirmDelete(context, skill.name) && mounted) {
      await act(
        context,
        () => widget.skills.deleteSkill(skill.id),
        'Could not delete ${skill.name}',
      );
      await _load();
    }
  }

  @override
  Widget build(BuildContext context) => Scaffold(
    appBar: AppBar(title: const Text('Skills')),
    floatingActionButton: FloatingActionButton.extended(
      onPressed: _list.data == null ? null : _open,
      icon: const Icon(Icons.add),
      label: const Text('New skill'),
    ),
    body: LoadedView(
      loaded: _list,
      retry: _load,
      builder: (skills) => skills.isEmpty
          ? const Center(child: Text('No skills yet.'))
          : ListView(
              children: [
                for (final skill in skills)
                  ListTile(
                    title: Text(skill.name),
                    subtitle: Text(
                      '${skill.description}\n${skill.files.length} files',
                    ),
                    onTap: () => _open(skill),
                    trailing: IconButton(
                      tooltip: 'Delete ${skill.name}',
                      icon: const Icon(Icons.delete_outline),
                      onPressed: () => _delete(skill),
                    ),
                  ),
              ],
            ),
    ),
  );
}

/// _FileDraft is one file of a skill as the editor holds it.
final class _FileDraft {
  _FileDraft([String path = '', String content = ''])
    : path = TextEditingController(text: path),
      content = TextEditingController(text: content);

  final TextEditingController path;
  final TextEditingController content;

  void dispose() {
    path.dispose();
    content.dispose();
  }
}

/// SkillEditor makes a skill, or edits the skill skillId, and answers true
/// once the server has saved it. An update replaces every file, so an edit
/// first reads the skill with its files' content and sends them all back.
class SkillEditor extends StatefulWidget {
  const SkillEditor({super.key, required this.skills, this.skillId});

  final SkillsApi skills;
  final String? skillId;

  @override
  State<SkillEditor> createState() => _SkillEditorState();
}

class _SkillEditorState extends State<SkillEditor> {
  final _skill = Loaded<Skill?>();
  final _name = TextEditingController();
  final _description = TextEditingController();
  final _instructions = TextEditingController();
  final _files = <_FileDraft>[];
  var _busy = false;
  String? _error;

  @override
  void initState() {
    super.initState();
    unawaited(_load());
  }

  Future<void> _load() => _skill.read(() async {
    final id = widget.skillId;
    if (id == null) {
      return null;
    }
    final skill = await widget.skills.skill(id);
    _name.text = skill.name;
    _description.text = skill.description;
    _instructions.text = skill.instructions;
    for (final f in _files) {
      f.dispose();
    }
    _files
      ..clear()
      ..addAll([
        // An update sends every file, so a file without its content would
        // be emptied.
        for (final f in skill.files)
          _FileDraft(
            f.path,
            f.content ??
                (throw ProtocolException('skill file ${f.path} lacks content')),
          ),
      ]);
    return skill;
  }, () => mounted ? setState(() {}) : null);

  @override
  void dispose() {
    for (final c in [_name, _description, _instructions]) {
      c.dispose();
    }
    for (final f in _files) {
      f.dispose();
    }
    super.dispose();
  }

  bool get _ready => widget.skillId == null || _skill.data != null;

  Future<void> _save() async {
    final input = SkillInput(
      name: _name.text.trim(),
      description: _description.text,
      instructions: _instructions.text,
      files: [for (final f in _files) (f.path.text.trim(), f.content.text)],
    );
    setState(() {
      _busy = true;
      _error = null;
    });
    try {
      final id = widget.skillId;
      if (id == null) {
        await widget.skills.createSkill(input);
      } else {
        await widget.skills.updateSkill(id, input);
      }
      if (mounted) {
        Navigator.of(context).pop(true);
      }
    } on Exception catch (e) {
      if (mounted) {
        setState(() {
          _busy = false;
          _error = e.toString();
        });
      }
    }
  }

  @override
  Widget build(BuildContext context) => Scaffold(
    appBar: AppBar(
      title: Text(widget.skillId == null ? 'New skill' : 'Edit skill'),
      actions: [
        TextButton(
          onPressed: _busy || !_ready ? null : _save,
          child: const Text('Save'),
        ),
      ],
    ),
    body: widget.skillId != null && _skill.data == null
        ? LoadedView(loaded: _skill, retry: _load, builder: (_) => _form())
        : _form(),
  );

  Widget _form() => ListView(
    padding: const EdgeInsets.all(16),
    children: [
      TextField(
        controller: _name,
        autocorrect: false,
        decoration: const InputDecoration(
          labelText: 'Name',
          helperText:
              'Lowercase words joined by hyphens, such as weekly-report',
        ),
      ),
      TextField(
        controller: _description,
        minLines: 1,
        maxLines: 4,
        maxLength: 1024,
        decoration: const InputDecoration(
          labelText: 'Description',
          helperText: 'Bots see this to decide when to load the skill.',
        ),
      ),
      TextField(
        controller: _instructions,
        minLines: 4,
        maxLines: 20,
        decoration: const InputDecoration(labelText: 'Instructions'),
      ),
      const SizedBox(height: 12),
      Text(
        'Files (${_files.length} of $maxSkillFiles)',
        style: Theme.of(context).textTheme.titleMedium,
      ),
      for (final (i, file) in _files.indexed)
        Card(
          key: ObjectKey(file),
          child: Padding(
            padding: const EdgeInsets.all(12),
            child: Column(
              children: [
                Row(
                  children: [
                    Expanded(
                      child: TextField(
                        controller: file.path,
                        autocorrect: false,
                        decoration: const InputDecoration(
                          labelText: 'Path',
                          helperText: 'Such as templates/report.md',
                        ),
                      ),
                    ),
                    IconButton(
                      tooltip: 'Remove file ${i + 1}',
                      icon: const Icon(Icons.delete_outline),
                      onPressed: () =>
                          setState(() => _files.removeAt(i).dispose()),
                    ),
                  ],
                ),
                TextField(
                  controller: file.content,
                  minLines: 2,
                  maxLines: 12,
                  decoration: const InputDecoration(labelText: 'Content'),
                ),
              ],
            ),
          ),
        ),
      Align(
        alignment: Alignment.centerLeft,
        child: OutlinedButton.icon(
          onPressed: _files.length >= maxSkillFiles
              ? null
              : () => setState(() => _files.add(_FileDraft())),
          icon: const Icon(Icons.add),
          label: const Text('Add file'),
        ),
      ),
      if (_error case final error?) ErrorText(error),
    ],
  );
}
