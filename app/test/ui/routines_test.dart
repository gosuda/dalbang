import 'package:dalbang/api/api.dart';
import 'package:dalbang/ui/routines.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:material_ui/material_ui.dart';

import '../fakes.dart';
import '../harness.dart';

const webhook = Trigger(
  id: 'trigger-hook',
  spec: WebhookSpec(),
  endpoint: '/v1/hooks/trigger-hook',
);
const watch = Trigger(
  id: 'trigger-watch',
  spec: PageWatchSpec(
    url: 'https://status.example.com',
    everyMinutes: 30,
    change: WatchChange.appears,
    text: 'outage',
  ),
);

Routine routine({
  PauseCause? pausedBy,
  List<Trigger> triggers = const [webhook, watch],
}) => Routine(
  id: 'routine-1',
  botId: scout.id,
  name: 'Status',
  instructions: 'Tell me about outages.',
  triggers: triggers,
  pausedBy: pausedBy,
);

void main() {
  late FakeApi api;

  setUp(() => api = FakeApi());

  Future<void> open(WidgetTester tester) async {
    tester.view.physicalSize = const Size(1000, 2400);
    tester.view.devicePixelRatio = 1;
    addTearDown(tester.view.reset);
    await tester.pumpWidget(
      MaterialApp(
        home: RoutinesScreen(routines: api, vault: api, bot: scout),
      ),
    );
    await tester.pumpAndSettle();
  }

  testWidgets('lists each routine with its pause and triggers, under the '
      'limits', (tester) async {
    api.routineList = {
      scout.id: [routine(pausedBy: PauseCause.runLimit)],
    };
    await open(tester);

    expect(find.textContaining('at most 50 routines'), findsOneWidget);
    expect(find.textContaining('1 to 8 triggers'), findsOneWidget);
    expect(find.textContaining('one run every 5 minutes'), findsOneWidget);
    expect(find.textContaining('300 runs an hour'), findsOneWidget);
    expect(find.textContaining('every 15 minutes or more'), findsOneWidget);
    expect(
      find.text(
        'Paused: your routines started 300 runs in the last hour\n'
        'Webhook\n'
        'Page watch every 30 minutes: https://status.example.com, when '
        '"outage" appears',
      ),
      findsOneWidget,
    );
  });

  testWidgets('an edit sends back each trigger the routine has by its id, so '
      'a webhook keeps its key', (tester) async {
    api.routineList = {
      scout.id: [routine()],
    };
    await open(tester);
    await tester.tap(find.text('Edit'));
    await tester.pumpAndSettle();
    expect(find.textContaining('POST /v1/hooks/trigger-hook'), findsOneWidget);
    await tester.enterText(find.widgetWithText(TextField, 'Phrase'), 'down');
    await tester.tap(find.widgetWithText(TextButton, 'Save'));
    await tester.pumpAndSettle();

    final sent = api.routineInputs.single;
    expect(api.routineCalls, ['update routine-1']);
    expect(
      [for (final t in sent.triggers) t.toJson()],
      [
        {'id': 'trigger-hook', 'kind': 'webhook'},
        {
          'id': 'trigger-watch',
          'kind': 'page_watch',
          'url': 'https://status.example.com',
          'every_minutes': 30,
          'change': 'appears',
          'text': 'down',
        },
      ],
    );
    expect(find.text('Webhook key'), findsNothing);
  });

  for (final (pausedBy, sends) in [
    (PauseCause.owner, true),
    (PauseCause.runLimit, false),
    (PauseCause.budget, false),
    (null, false),
  ]) {
    testWidgets('an edit of a routine paused by ${pausedBy?.wire} sends '
        'paused $sends', (tester) async {
      api.routineList = {
        scout.id: [routine(pausedBy: pausedBy)],
      };
      await open(tester);
      await tester.tap(find.text('Edit'));
      await tester.pumpAndSettle();
      await tester.tap(find.widgetWithText(TextButton, 'Save'));
      await tester.pumpAndSettle();
      expect(api.routineInputs.single.paused, sends);
    });
  }

  testWidgets('makes a routine with each trigger kind, and no more than 8 '
      'triggers', (tester) async {
    api.items = const [
      VaultItem(
        id: 'login-1',
        name: 'Work mail',
        kind: VaultKind.login,
        origins: ['https://imap.example.com'],
      ),
      VaultItem(id: 'value-1', name: 'Token', kind: VaultKind.secureValue),
    ];
    await open(tester);
    await tester.tap(find.text('New routine'));
    await tester.pumpAndSettle();
    await tester.enterText(find.widgetWithText(TextField, 'Name'), 'Inbox');
    await tester.enterText(
      find.widgetWithText(TextField, 'Instructions'),
      'Sort the mail.',
    );
    await tester.tap(find.text('Add schedule'));
    await tester.pump();
    await tester.enterText(find.widgetWithText(TextField, 'Rule'), '0 9 * * *');
    await tester.tap(find.text('Add email'));
    await tester.pumpAndSettle();
    await tester.tap(find.widgetWithText(InputDecorator, 'Mailbox login'));
    await tester.pumpAndSettle();
    expect(find.text('Token'), findsNothing);
    await tester.tap(find.text('Work mail').last);
    await tester.pumpAndSettle();
    await tester.enterText(
      find.widgetWithText(TextField, 'IMAP host'),
      'imap.example.com',
    );
    await tester.tap(find.widgetWithText(TextButton, 'Save'));
    await tester.pumpAndSettle();

    expect(api.routineCalls, ['create Inbox']);
    expect(
      [for (final t in api.routineInputs.single.triggers) t.toJson()],
      [
        {
          'kind': 'schedule',
          'syntax': 'cron',
          'rule': '0 9 * * *',
          'time_zone': 'UTC',
        },
        {
          'kind': 'email',
          'mailbox_item': 'login-1',
          'host': 'imap.example.com',
          'port': 993,
          'folder': 'INBOX',
        },
      ],
    );

    await tester.tap(find.text('New routine'));
    await tester.pumpAndSettle();
    for (var i = 0; i < 8; i++) {
      await tester.tap(find.text('Add webhook'));
      await tester.pump();
    }
    expect(find.text('Triggers (8 of 8)'), findsOneWidget);
    for (final kind in ['schedule', 'webhook', 'page watch', 'email']) {
      expect(
        tester
            .widget<OutlinedButton>(
              find.ancestor(
                of: find.text('Add $kind'),
                matching: find.byWidgetPredicate((w) => w is OutlinedButton),
              ),
            )
            .onPressed,
        isNull,
        reason: kind,
      );
    }
  });

  testWidgets('a refused save keeps the editor open with the reason', (
    tester,
  ) async {
    api.routineFailure = const ApiException(
      ErrorCode.invalid,
      'must be 15 or more',
      field: 'trigger.every_minutes',
    );
    await open(tester);
    await tester.tap(find.text('New routine'));
    await tester.pumpAndSettle();
    await tester.tap(find.text('Add page watch'));
    await tester.pump();
    await tester.tap(find.widgetWithText(TextButton, 'Save'));
    await tester.pumpAndSettle();
    expect(
      find.text('trigger.every_minutes: must be 15 or more'),
      findsOneWidget,
    );
    expect(find.text('New routine'), findsOneWidget);
  });

  testWidgets('Test runs the routine now, and a refused Test says why', (
    tester,
  ) async {
    api.routineList = {
      scout.id: [routine()],
    };
    await open(tester);
    await tester.tap(find.text('Test'));
    await tester.pumpAndSettle();
    expect(api.routineCalls, ['test routine-1']);
    expect(find.text('A test run of Status started.'), findsOneWidget);
    await tester.pump(const Duration(seconds: 5));
    await tester.pumpAndSettle();

    api.routineFailure = const ApiException(
      ErrorCode.rateLimited,
      'the routine ran less than 5 minutes ago',
    );
    await tester.tap(find.text('Test'));
    await tester.pumpAndSettle();
    expect(
      find.text(
        'Could not test Status: the routine ran less than 5 minutes ago',
      ),
      findsOneWidget,
    );
  });

  testWidgets('Runs lists each run: how it went, a failure with its fix, a '
      'skip with its reason, and Tests', (tester) async {
    final at = DateTime.utc(2026, 12, 9, 9);
    api
      ..routineList = {
        scout.id: [routine()],
      }
      ..runList = {
        'routine-1': [
          RoutineRun(
            id: 'run-3',
            routineId: 'routine-1',
            startedAt: at,
            outcome: const RunRunning(),
          ),
          RoutineRun(
            id: 'run-2',
            routineId: 'routine-1',
            triggerId: 'trigger-watch',
            startedAt: at,
            endedAt: at,
            outcome: const RunFailed(
              RunFailure(RunCause.source, 'Check the address.'),
            ),
          ),
          RoutineRun(
            id: 'run-1',
            routineId: 'routine-1',
            triggerId: 'trigger-hook',
            startedAt: at,
            endedAt: at,
            outcome: const RunSkipped(RunSkip.botBusy),
          ),
        ],
      };
    await open(tester);
    await tester.tap(find.text('Runs'));
    await tester.pumpAndSettle();

    expect(find.textContaining('· Test'), findsOneWidget);
    expect(find.text('Running'), findsOneWidget);
    expect(
      find.text(
        'Failed: the watched page or mailbox could not be read. Fix: Check '
        'the address.',
      ),
      findsOneWidget,
    );
    expect(
      find.text('Skipped: the bot had a task that had not ended'),
      findsOneWidget,
    );
  });

  testWidgets('deletes a routine after asking', (tester) async {
    api.routineList = {
      scout.id: [routine()],
    };
    await open(tester);
    await tester.tap(find.text('Delete'));
    await tester.pumpAndSettle();
    await tester.tap(find.widgetWithText(FilledButton, 'Delete'));
    await tester.pumpAndSettle();
    expect(api.routineCalls, ['delete routine-1']);
    expect(find.text('No routines yet.'), findsOneWidget);
  });
}
