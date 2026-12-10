import 'package:dalbang/api/api.dart';
import 'package:flutter_test/flutter_test.dart';

Matcher get breaksTheContract => throwsA(isA<ProtocolException>());

Map<String, Object?> run({
  String outcome = 'succeeded',
  Map<String, Object?>? failure,
  String? skip,
  bool test = false,
  bool ended = true,
}) => {
  'id': 'run-1',
  'routine_id': 'routine-1',
  if (!test) 'trigger_id': 'trigger-1',
  if (test) 'test': true,
  'started_at': '2026-12-09T09:30:00Z',
  if (ended) 'ended_at': '2026-12-09T09:31:10Z',
  'outcome': outcome,
  'failure': ?failure,
  'skip': ?skip,
};

void main() {
  group('run', () {
    test('carries a failure exactly when failed and a skip exactly when '
        'skipped', () {
      final failed = RoutineRun.decode(
        JsonObject(
          run(
            outcome: 'failed',
            failure: {'cause': 'credentials', 'fix': 'Sign in again.'},
          ),
        ),
      );
      expect((failed.outcome as RunFailed).failure.cause, RunCause.credentials);
      final skipped = RoutineRun.decode(
        JsonObject(run(outcome: 'skipped', skip: 'min_gap')),
      );
      expect((skipped.outcome as RunSkipped).skip, RunSkip.minGap);
      for (final bad in [
        run(outcome: 'failed'),
        run(outcome: 'skipped'),
        run(outcome: 'succeeded', skip: 'paused'),
        run(outcome: 'stopped', failure: {'cause': 'model', 'fix': 'x'}),
        run(outcome: 'skipped', skip: 'sleepy'),
        run(outcome: 'paused'),
      ]) {
        expect(
          () => RoutineRun.decode(JsonObject(bad)),
          breaksTheContract,
          reason: '$bad',
        );
      }
    });

    test('has an end exactly once it is not running, and a trigger exactly '
        'when it is no Test', () {
      expect(
        RoutineRun.decode(JsonObject(run(outcome: 'running', ended: false)))
            .endedAt,
        isNull,
      );
      expect(RoutineRun.decode(JsonObject(run(test: true))).test, isTrue);
      for (final bad in [
        run(outcome: 'running'),
        run(ended: false),
        {...run(test: true), 'trigger_id': 'trigger-1'},
        {...run(), 'trigger_id': null},
      ]) {
        expect(
          () => RoutineRun.decode(JsonObject(bad)),
          breaksTheContract,
          reason: '$bad',
        );
      }
    });
  });

  group('trigger', () {
    test('a webhook and only a webhook has an endpoint', () {
      final hook = Trigger.decode(
        const JsonObject({
          'id': 't',
          'kind': 'webhook',
          'endpoint': '/v1/hooks/t',
        }),
      );
      expect(hook.endpoint, '/v1/hooks/t');
      for (final bad in [
        {'id': 't', 'kind': 'webhook'},
        {
          'id': 't',
          'kind': 'schedule',
          'syntax': 'cron',
          'rule': '* * * * *',
          'time_zone': 'UTC',
          'endpoint': '/v1/hooks/t',
        },
        {'id': 't', 'kind': 'sms'},
      ]) {
        expect(
          () => Trigger.decode(JsonObject(bad)),
          breaksTheContract,
          reason: '$bad',
        );
      }
    });

    test('an input sends its id only for a trigger the routine has, and a '
        'phrase only for one that appears or disappears', () {
      const watch = PageWatchSpec(
        url: 'https://a.example',
        everyMinutes: 15,
        change: WatchChange.text,
        text: 'stale',
      );
      expect(const TriggerInput(watch).toJson(), {
        'kind': 'page_watch',
        'url': 'https://a.example',
        'every_minutes': 15,
        'change': 'text',
      });
      expect(const TriggerInput(WebhookSpec(), id: 't1').toJson(), {
        'id': 't1',
        'kind': 'webhook',
      });
    });
  });

  test('a saved routine carries its new keys, which never print', () {
    final saved = RoutineSaved.decode(
      const JsonObject({
        'routine': {
          'id': 'r',
          'bot_id': 'b',
          'name': 'n',
          'instructions': 'i',
          'triggers': [
            {'id': 't', 'kind': 'webhook', 'endpoint': '/v1/hooks/t'},
          ],
          'paused_by': 'budget',
          'created_at': '2026-12-09T09:30:00Z',
          'updated_at': '2026-12-09T09:30:00Z',
        },
        'webhook_keys': [
          {'trigger_id': 't', 'key': 'k-secret-value'},
        ],
      }),
    );
    expect(saved.routine.pausedBy, PauseCause.budget);
    expect(saved.keys.single.value, 'k-secret-value');
    expect('${saved.keys}', isNot(contains('k-secret-value')));
  });

  test('a sign-in opens only at an https address with a host and no user', () {
    expect(
      signInAddress('https://auth.example.com/authorize?state=s').host,
      'auth.example.com',
    );
    for (final bad in [
      'http://auth.example.com/authorize',
      'javascript:alert(1)',
      'file:///etc/passwd',
      'https://user:pw@auth.example.com/',
      'https:///path',
      'auth.example.com',
    ]) {
      expect(() => signInAddress(bad), breaksTheContract, reason: bad);
    }
  });

  group('events', () {
    EventPayload? decode(String kind, Map<String, Object?> p) =>
        decodeEventPayload(kind, 1, JsonObject(p));

    test('a pause change without a cause is a routine that runs again', () {
      final resumed =
          decode('routine.pause_changed', {'routine_id': 'r'})!
              as RoutinePauseChanged;
      expect(resumed.pausedBy, isNull);
      final paused =
          decode('routine.pause_changed', {
                'routine_id': 'r',
                'paused_by': 'run_limit',
              })!
              as RoutinePauseChanged;
      expect(paused.pausedBy, PauseCause.runLimit);
    });

    test('a finished run reads its outcome as a run does', () {
      final finished =
          decode('routine.run_finished', {
                'routine_id': 'r',
                'run_id': 'x',
                'outcome': 'failed',
                'failure': {'cause': 'source', 'fix': 'f'},
              })!
              as RoutineRunFinished;
      expect((finished.outcome as RunFailed).failure.cause, RunCause.source);
      expect(
        () => decode('routine.run_finished', {
          'routine_id': 'r',
          'run_id': 'x',
          'outcome': 'failed',
        }),
        breaksTheContract,
      );
    });

    test('a memory decision is active or rejected, never pending', () {
      expect(
        (decode('memory.decided', {'entry_id': 'e', 'state': 'rejected'})!
                as MemoryDecided)
            .approved,
        isFalse,
      );
      expect(
        () => decode('memory.decided', {'entry_id': 'e', 'state': 'pending'}),
        breaksTheContract,
      );
      final proposed =
          decode('memory.proposed', {
                'entry_id': 'e',
                'kind': 'work_log',
                'proposed_by': 'a',
              })!
              as MemoryProposed;
      expect(proposed.kind, MemoryKind.workLog);
    });
  });

  test('a memory entry reads its source and its untrusted mark', () {
    final entry = MemoryEntry.decode(
      const JsonObject({
        'id': 'e',
        'bot_id': 'b',
        'kind': 'preference',
        'text': 'Write in Korean.',
        'source': {'kind': 'tool_call', 'task_id': 't', 'call_id': 'c'},
        'proposed_by': 'a',
        'state': 'active',
        'untrusted': true,
        'created_at': '2026-12-09T09:30:00Z',
        'updated_at': '2026-12-09T09:30:00Z',
      }),
    );
    expect(entry.untrusted, isTrue);
    expect((entry.source as ToolCallSource).callId, 'c');
    expect(
      () => MemorySource.decode(const JsonObject({'kind': 'email'})),
      breaksTheContract,
    );
  });

  test('an MCP tool takes one of the four effect classes', () {
    final server = McpServer.decode(
      const JsonObject({
        'id': 'm',
        'name': 'github',
        'transport': {
          'kind': 'stdio',
          'command': ['npx', 'gh-mcp'],
        },
        'auth': {'kind': 'none'},
        'enabled': true,
        'state': 'ready',
        'tools': [
          {'name': 'search', 'description': 'd', 'effect': 'write'},
        ],
      }),
    );
    expect(server.tools.single.effect, Effect.write);
    expect(
      () =>
          McpTool.decode(const JsonObject({'name': 's', 'effect': 'harmless'})),
      breaksTheContract,
    );
  });
}
