import 'dart:async';

import 'package:material_ui/material_ui.dart';

import '../api/api.dart';
import '../state/surfaces.dart';
import 'act.dart';
import 'loaded.dart';
import 'routine_editor.dart';

/// The routine limits, as a person reads them.
const routineLimitsText =
    'A bot keeps at most $maxRoutinesPerBot routines, and a routine 1 to '
    '$maxTriggers triggers. A routine starts at most one run every '
    '$minRunGapMinutes minutes, and your routines together at most '
    '$maxRunsPerHour runs an hour; a Test counts as a run. A page watch '
    'checks every $minWatchMinutes minutes or more.';

/// RoutinesScreen lists a bot's routines, makes and edits them, tests them
/// and shows each one's runs.
class RoutinesScreen extends StatefulWidget {
  const RoutinesScreen({
    super.key,
    required this.routines,
    required this.vault,
    required this.bot,
  });

  final RoutinesApi routines;

  /// The vault, whose logins an email trigger signs in with.
  final VaultApi vault;
  final Bot bot;

  @override
  State<RoutinesScreen> createState() => _RoutinesScreenState();
}

class _RoutinesScreenState extends State<RoutinesScreen> {
  final _list = Loaded<List<Routine>>();

  @override
  void initState() {
    super.initState();
    unawaited(_load());
  }

  Future<void> _load() => _list.read(
    () => widget.routines.routines(widget.bot.id),
    () => mounted ? setState(() {}) : null,
  );

  Future<void> _edit([Routine? routine]) async {
    final saved = await Navigator.of(context).push<bool>(
      MaterialPageRoute(
        builder: (_) => RoutineEditor(
          routines: widget.routines,
          vault: widget.vault,
          botId: widget.bot.id,
          routine: routine,
        ),
      ),
    );
    if (saved ?? false) {
      await _load();
    }
  }

  Future<void> _test(Routine routine) => act(context, () async {
    await widget.routines.testRoutine(routine.id);
    if (mounted) {
      ScaffoldMessenger.of(context).showSnackBar(
        SnackBar(content: Text('A test run of ${routine.name} started.')),
      );
    }
  }, 'Could not test ${routine.name}');

  Future<void> _delete(Routine routine) async {
    if (await confirmDelete(context, routine.name) && mounted) {
      await act(
        context,
        () => widget.routines.deleteRoutine(routine.id),
        'Could not delete ${routine.name}',
      );
      await _load();
    }
  }

  @override
  Widget build(BuildContext context) {
    final count = _list.data?.length;
    return Scaffold(
      appBar: AppBar(title: Text("${widget.bot.name}'s routines")),
      floatingActionButton: FloatingActionButton.extended(
        onPressed: count == null || count >= maxRoutinesPerBot ? null : _edit,
        icon: const Icon(Icons.add),
        label: const Text('New routine'),
      ),
      body: LoadedView(
        loaded: _list,
        retry: _load,
        builder: (routines) => ListView(
          padding: const EdgeInsets.fromLTRB(12, 12, 12, 88),
          children: [
            const Padding(
              padding: EdgeInsets.all(4),
              child: Text(routineLimitsText),
            ),
            if (routines.isEmpty)
              const Padding(
                padding: EdgeInsets.all(16),
                child: Text('No routines yet.'),
              ),
            for (final routine in routines) _tile(routine),
          ],
        ),
      ),
    );
  }

  Widget _tile(Routine routine) => Card(
    child: Column(
      crossAxisAlignment: CrossAxisAlignment.stretch,
      children: [
        ListTile(
          title: Text(routine.name),
          subtitle: Text(
            [
              ?pauseText(routine.pausedBy),
              for (final t in routine.triggers) triggerText(t.spec),
            ].join('\n'),
          ),
          onTap: () => _edit(routine),
        ),
        Wrap(
          spacing: 8,
          children: [
            Tooltip(
              message: 'Test ${routine.name}',
              child: TextButton(
                onPressed: () => _test(routine),
                child: const Text('Test'),
              ),
            ),
            Tooltip(
              message: 'Runs of ${routine.name}',
              child: TextButton(
                onPressed: () => showDialog<void>(
                  context: context,
                  builder: (_) =>
                      RunHistory(routines: widget.routines, routine: routine),
                ),
                child: const Text('Runs'),
              ),
            ),
            Tooltip(
              message: 'Edit ${routine.name}',
              child: TextButton(
                onPressed: () => _edit(routine),
                child: const Text('Edit'),
              ),
            ),
            Tooltip(
              message: 'Delete ${routine.name}',
              child: TextButton(
                onPressed: () => _delete(routine),
                child: const Text('Delete'),
              ),
            ),
          ],
        ),
      ],
    ),
  );
}

/// pauseText says why a routine is paused, or null while it runs.
String? pauseText(PauseCause? cause) => switch (cause) {
  null => null,
  PauseCause.owner => 'Paused by you',
  PauseCause.runLimit =>
    'Paused: your routines started $maxRunsPerHour runs in the last hour',
  PauseCause.budget => "Paused: this month's token budget is used up",
};

/// triggerText says in one line what makes a trigger fire.
String triggerText(TriggerSpec spec) => switch (spec) {
  ScheduleSpec(:final syntax, :final rule, :final timeZone) =>
    'Schedule (${syntax.name}): $rule, $timeZone',
  WebhookSpec() => 'Webhook',
  PageWatchSpec(:final url, :final everyMinutes, :final change, :final text) =>
    'Page watch every $everyMinutes minutes: $url, ${switch (change) {
      WatchChange.text => 'when its text changes',
      WatchChange.appears => 'when "$text" appears',
      WatchChange.disappears => 'when "$text" disappears',
    }}',
  EmailSpec(:final host, :final folder) => 'Email: $folder on $host',
};

/// RunHistory lists a routine's runs, newest first.
class RunHistory extends StatefulWidget {
  const RunHistory({super.key, required this.routines, required this.routine});

  final RoutinesApi routines;
  final Routine routine;

  @override
  State<RunHistory> createState() => _RunHistoryState();
}

class _RunHistoryState extends State<RunHistory> {
  final _runs = Loaded<List<RoutineRun>>();

  @override
  void initState() {
    super.initState();
    unawaited(_load());
  }

  Future<void> _load() => _runs.read(
    () => widget.routines.runs(widget.routine.id),
    () => mounted ? setState(() {}) : null,
  );

  @override
  Widget build(BuildContext context) => AlertDialog(
    title: Text('Runs of ${widget.routine.name}'),
    content: SizedBox(
      width: 480,
      height: 400,
      child: LoadedView(
        loaded: _runs,
        retry: _load,
        builder: (runs) => runs.isEmpty
            ? const Text('No runs yet.')
            : ListView(
                children: [
                  for (final run in runs)
                    ListTile(
                      title: Text(
                        '${timeText(run.startedAt)}${run.test ? ' · Test' : ''}',
                      ),
                      subtitle: Text(runText(run.outcome)),
                    ),
                ],
              ),
      ),
    ),
    actions: [
      TextButton(
        onPressed: () => Navigator.of(context).pop(),
        child: const Text('Close'),
      ),
    ],
  );
}

/// runText says how a run went, with the fix of a failure.
String runText(RunOutcome outcome) => switch (outcome) {
  RunRunning() => 'Running',
  RunSucceeded() => 'Succeeded',
  RunStopped() => 'Stopped',
  RunFailed(:final failure) =>
    'Failed: ${runCauseWords(failure.cause)}. Fix: ${failure.fix}',
  RunSkipped(:final skip) =>
    'Skipped: ${switch (skip) {
      RunSkip.minGap => 'it ran less than $minRunGapMinutes minutes before',
      RunSkip.runLimit => 'your routines started $maxRunsPerHour runs this hour',
      RunSkip.budget => "this month's token budget is used up",
      RunSkip.botBusy => 'the bot had a task that had not ended',
      RunSkip.paused => 'the routine is paused',
    }}',
};
