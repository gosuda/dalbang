import 'package:material_ui/material_ui.dart';

import '../api/api.dart';
import '../state/policy_check.dart';
import '../state/workspace.dart';
import 'loaded.dart';

/// PolicyScreen is where a team's owner sets the team's name and policy:
/// what its computers reach, root commands, how long it keeps data, and
/// Action Recording. Each problem shows under the input its field names,
/// whether the client's check or the server found it.
class PolicyScreen extends StatefulWidget {
  const PolicyScreen({super.key, required this.workspace, required this.team});

  final Workspace workspace;
  final Team team;

  @override
  State<PolicyScreen> createState() => _PolicyScreenState();
}

class _PolicyScreenState extends State<PolicyScreen> {
  late final _name = TextEditingController(text: widget.team.name);
  late final _rules = TextEditingController(
    text: widget.team.policy.network.rules.join('\n'),
  );
  late final _messages = TextEditingController(
    text: '${widget.team.policy.retention.messagesDays}',
  );
  late final _computers = TextEditingController(
    text: '${widget.team.policy.retention.computersDays}',
  );
  late var _mode = widget.team.policy.network.mode;
  late var _root = widget.team.policy.rootCommands;
  late var _recording = widget.team.policy.actionRecording;
  var _problems = <String, String>{};
  String? _error;
  var _busy = false;

  @override
  void dispose() {
    for (final c in [_name, _rules, _messages, _computers]) {
      c.dispose();
    }
    super.dispose();
  }

  /// _days reads a period; text that is no whole number reads as -1, which
  /// the check refuses under the period's field.
  static int _days(TextEditingController c) =>
      int.tryParse(c.text.trim()) ?? -1;

  TeamPolicy get _policy => TeamPolicy(
    network: NetworkPolicy(_mode, [
      for (final line in _rules.text.split('\n'))
        if (line.trim().isNotEmpty) line.trim(),
    ]),
    rootCommands: _root,
    retention: Retention(
      messagesDays: _days(_messages),
      computersDays: _days(_computers),
    ),
    actionRecording: _recording,
  );

  /// deletesMore says whether next deletes data that before kept: a period
  /// set where none was, or a shorter one.
  static bool deletesMore(Retention before, Retention next) {
    bool shorter(int was, int now) => now > 0 && (was == 0 || now < was);
    return shorter(before.messagesDays, next.messagesDays) ||
        shorter(before.computersDays, next.computersDays);
  }

  Future<void> _save() async {
    final policy = _policy;
    final problems = checkPolicy(policy);
    setState(() {
      _problems = problems;
      _error = null;
    });
    if (problems.isNotEmpty) {
      return;
    }
    if (deletesMore(widget.team.policy.retention, policy.retention) &&
        !await _confirmDeletion()) {
      return;
    }
    setState(() => _busy = true);
    try {
      final team = await widget.workspace.api.setPolicy(
        widget.team.id,
        _name.text.trim(),
        policy,
      );
      widget.workspace.setTeam(team);
      if (mounted) {
        Navigator.of(context).pop();
      }
    } on ApiException catch (e) {
      if (mounted) {
        setState(() {
          if (e.code == ErrorCode.invalid && e.field != null) {
            _problems = {e.field!: e.message};
          } else {
            _error = e.toString();
          }
        });
      }
    } on Exception catch (e) {
      if (mounted) {
        setState(() => _error = e.toString());
      }
    } finally {
      if (mounted) {
        setState(() => _busy = false);
      }
    }
  }

  Future<bool> _confirmDeletion() async =>
      await showDialog<bool>(
        context: context,
        builder: (context) => AlertDialog(
          title: const Text('Delete old data?'),
          content: const Text(
            'Every day, the server deletes what is older than these periods. '
            'Deleted data cannot come back.',
          ),
          actions: [
            TextButton(
              onPressed: () => Navigator.of(context).pop(false),
              child: const Text('Cancel'),
            ),
            FilledButton(
              onPressed: () => Navigator.of(context).pop(true),
              child: const Text('Save and delete'),
            ),
          ],
        ),
      ) ??
      false;

  @override
  Widget build(BuildContext context) {
    final textTheme = Theme.of(context).textTheme;
    return Scaffold(
      appBar: AppBar(title: const Text('Policy')),
      body: ListView(
        padding: const EdgeInsets.all(16),
        children: [
          TextField(
            controller: _name,
            decoration: InputDecoration(
              labelText: 'Team name',
              errorText: _problems['name'],
            ),
          ),
          const SizedBox(height: 24),
          Text('Network', style: textTheme.titleLarge),
          const Text(
            'In every mode a computer reaches no private or local address '
            "but those your server's operator lists. A change reaches each "
            "member's computer when it next starts.",
          ),
          RadioGroup<NetworkMode>(
            groupValue: _mode,
            onChanged: (mode) => setState(() => _mode = mode ?? _mode),
            child: Column(
              children: [
                for (final mode in NetworkMode.values)
                  RadioListTile<NetworkMode>(
                    value: mode,
                    title: Text(modeTitle(mode)),
                    subtitle: Text(modeWords(mode)),
                  ),
              ],
            ),
          ),
          if (_problems[PolicyField.mode] case final problem?)
            ErrorText(problem),
          TextField(
            controller: _rules,
            minLines: 3,
            maxLines: 10,
            autocorrect: false,
            decoration: InputDecoration(
              labelText: 'Rules',
              helperText:
                  'One per line: a CIDR prefix such as 203.0.113.0/24, or a '
                  'host name such as example.com or *.example.com.',
              helperMaxLines: 3,
              errorText: _problems[PolicyField.rules],
              errorMaxLines: 3,
            ),
          ),
          const SizedBox(height: 24),
          SwitchListTile(
            title: const Text('Root commands'),
            subtitle: const Text(
              'Bots may ask to run shell commands as root. Each such command '
              'asks a person first, whatever the rules and Auto Review say.',
            ),
            value: _root,
            onChanged: (on) => setState(() => _root = on),
          ),
          const SizedBox(height: 24),
          Text('Retention', style: textTheme.titleLarge),
          const Text(
            '0 keeps data for good; otherwise 30 to 365 days. Deleted data '
            'cannot come back.',
          ),
          _daysField(
            _messages,
            'Delete messages older than (days)',
            PolicyField.messagesDays,
          ),
          _daysField(
            _computers,
            'Delete a computer unused for (days)',
            PolicyField.computersDays,
          ),
          const SizedBox(height: 24),
          SwitchListTile(
            title: const Text('Action Recording'),
            subtitle: const Text(
              "Send a record of every tool call of the team's bots, how it "
              "ended and who allowed it, to the operator's collector. Records "
              'hold no arguments, results or message text.',
            ),
            value: _recording,
            onChanged: (on) => setState(() => _recording = on),
          ),
          if (_error case final error?) ErrorText(error),
          const SizedBox(height: 16),
          FilledButton(
            onPressed: _busy ? null : _save,
            child: const Text('Save'),
          ),
        ],
      ),
    );
  }

  Widget _daysField(TextEditingController c, String label, String field) =>
      TextField(
        controller: c,
        keyboardType: TextInputType.number,
        decoration: InputDecoration(
          labelText: label,
          errorText: _problems[field],
        ),
      );
}

String modeTitle(NetworkMode mode) => switch (mode) {
  NetworkMode.allowAll => 'Every site',
  NetworkMode.denyListed => 'Every site but the rules',
  NetworkMode.defaultsAndAllowlist => 'Common package sites and the rules',
  NetworkMode.allowlistOnly => 'Only the rules',
};

String modeWords(NetworkMode mode) => switch (mode) {
  NetworkMode.allowAll => 'Every public site. Takes no rules.',
  NetworkMode.denyListed => 'Every public site but those the rules match.',
  NetworkMode.defaultsAndAllowlist =>
    'The package registries and code hosts of Ubuntu, PyPI, npm, Go, '
        'crates.io and GitHub, and the sites the rules match.',
  NetworkMode.allowlistOnly => 'Only the sites the rules match: at least one.',
};
