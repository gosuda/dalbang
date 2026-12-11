import 'package:dalbang/api/api.dart';
import 'package:flutter_test/flutter_test.dart';

EventPayload? decode(String kind, int version, Map<String, Object?> p) =>
    decodeEventPayload(kind, version, JsonObject(p));

Matcher get breaksTheContract => throwsA(isA<ProtocolException>());

void main() {
  group('task.state_changed', () {
    test('carries a problem exactly when blocked or failed', () {
      final failed = decode('task.state_changed', 1, {
        'task_id': 't',
        'from': 'working',
        'to': 'failed',
        'problem': 'step_limit',
      });
      expect((failed! as TaskStateChanged).problem, TaskProblem.stepLimit);
      for (final (to, problem) in [
        ('blocked', null),
        ('failed', null),
        ('done', 'model'),
        ('working', 'budget'),
        ('blocked', 'disk'),
      ]) {
        expect(
          () => decode('task.state_changed', 1, {
            'task_id': 't',
            'from': 'working',
            'to': to,
            'problem': ?problem,
          }),
          breaksTheContract,
          reason: '$to with $problem',
        );
      }
    });
  });

  group('approval.requested', () {
    final v2 = {
      'approval_id': 'ap-1',
      'task_id': 't',
      'call_id': 'c',
      'tool': 'browser',
      'digest': 'd' * 64,
      'action': 'Submit the order',
      'target': 'shop.example.com',
      'vault_item': 'Shop login',
      'review': {'verdict': 'ask', 'reason': 'It spends money.'},
      'taint': 'The page shop.example.com',
      'scope': {
        'tool': 'browser',
        'target': {'kind': 'domain', 'value': 'shop.example.com'},
      },
    };

    test('version 2 carries the full card, and no expiry waits', () {
      final card = decode('approval.requested', 2, v2)! as ApprovalRequested;
      expect(card.vaultItem, 'Shop login');
      expect(card.review!.verdict, ReviewVerdict.ask);
      expect(card.review!.reason, 'It spends money.');
      expect(card.taint, 'The page shop.example.com');
      expect(
        card.scope,
        const RuleScope(
          tool: 'browser',
          target: TargetPattern(TargetKind.domain, 'shop.example.com'),
        ),
      );
      expect(card.expiresAt, isNull);
    });

    test('version 1 decodes as a card without the new fields', () {
      final card =
          decode('approval.requested', 1, {
                'approval_id': 'ap-1',
                'task_id': 't',
                'tool': 'browser',
                'action': 'a',
                'target': 'b',
                'expires_at': '2026-12-09T10:00:00Z',
              })!
              as ApprovalRequested;
      expect(card.scope, isNull);
      expect(card.expiresAt, DateTime.utc(2026, 12, 9, 10));
    });

    test('an unknown review verdict or target kind breaks the contract', () {
      expect(
        () => decode('approval.requested', 2, {
          ...v2,
          'review': {'verdict': 'maybe', 'reason': ''},
        }),
        breaksTheContract,
      );
      expect(
        () => decode('approval.requested', 2, {
          ...v2,
          'scope': {
            'target': {'kind': 'ip', 'value': '10.0.0.1'},
          },
        }),
        breaksTheContract,
      );
    });

    test('a version the client does not know is skipped', () {
      expect(decode('approval.requested', 3, v2), isNull);
    });
  });

  test('approval.decided reads always_allow at version 2', () {
    final decided =
        decode('approval.decided', 2, {
              'approval_id': 'ap-1',
              'digest': 'd' * 64,
              'verdict': 'always_allow',
              'source': 'person',
              'rule_id': 'r1',
            })!
            as ApprovalDecided;
    expect(decided.verdict, Verdict.alwaysAllow);
  });

  test('review.denied decodes as documented', () {
    final denied =
        decode('review.denied', 1, {
              'task_id': 't',
              'call_id': 'c',
              'tool': 'shell',
              'digest': 'd' * 64,
              'action': 'Run a command',
              'target': 'rm -rf ~',
              'reason': 'It deletes the home folder.',
            })!
            as ReviewDenied;
    expect(denied.tool, 'shell');
    expect(denied.target, 'rm -rf ~');
    expect(denied.reason, 'It deletes the home folder.');
    expect(
      () => decode('review.denied', 1, {'task_id': 't', 'tool': 'shell'}),
      breaksTheContract,
    );
  });

  test('MCP question events decode as documented', () {
    final form =
        decode('mcp.elicitation_requested', 1, {
              'elicitation_id': 'e1',
              'task_id': 't',
              'server': 'github',
              'mode': 'form',
              'message': 'Which repository?',
              'fields': {
                'type': 'object',
                'properties': {
                  'repo': {'type': 'string', 'title': 'Repository'},
                  'visibility': {
                    'type': 'string',
                    'enum': ['public', 'private'],
                  },
                  'labels': {
                    'type': 'array',
                    'items': {
                      'type': 'string',
                      'enum': ['bug', 'docs'],
                    },
                  },
                  'count': {'type': 'integer'},
                },
                'required': ['repo'],
              },
              'expires_at': '2026-12-09T10:00:00Z',
            })!
            as McpElicitationRequested;
    expect(
      [for (final f in form.fields) f.name],
      ['repo', 'visibility', 'labels', 'count'],
    );
    expect(
      [for (final f in form.fields) f.required],
      [true, false, false, false],
    );
    expect(form.fields[0].title, 'Repository');
    expect(form.fields[1].choices, ['public', 'private']);
    expect(form.fields[2].choices, ['bug', 'docs']);
    expect(form.fields[3].type, McpFieldType.integer);
    expect(form.url, isNull);

    final page = {
      'elicitation_id': 'e2',
      'task_id': 't',
      'server': 'stripe',
      'mode': 'url',
      'message': 'Sign in.',
      'url': 'https://connect.stripe.example/a',
      'expires_at': '2026-12-09T10:00:00Z',
    };
    expect(
      (decode('mcp.elicitation_requested', 1, page)! as McpElicitationRequested)
          .url,
      Uri.parse('https://connect.stripe.example/a'),
    );
    expect(
      () => decode('mcp.elicitation_requested', 1, {
        ...page,
        'url': 'http://connect.stripe.example/a',
      }),
      breaksTheContract,
    );

    final titled =
        decode('mcp.elicitation_requested', 1, {
              ...page,
              'mode': 'form',
              'fields': {
                'type': 'object',
                'properties': {
                  'size': {
                    'type': 'string',
                    'oneOf': [
                      {'const': 's', 'title': 'Small'},
                    ],
                  },
                },
              },
            })!
            as McpElicitationRequested;
    expect(
      titled.fields.single.choices,
      isEmpty,
      reason: 'titled choices read as text',
    );

    final closed =
        decode('mcp.elicitation_closed', 1, {
              'elicitation_id': 'e1',
              'task_id': 't',
              'outcome': 'cancelled',
            })!
            as McpElicitationClosed;
    expect(closed.outcome, McpQuestionOutcome.cancelled);
    final finished =
        decode('tool.finished', 1, {
              'task_id': 't',
              'call_id': 'c',
              'status': 'succeeded',
              'result_bytes': 2,
            })!
            as ToolFinished;
    expect((finished.taskId, finished.callId), ('t', 'c'));
  });

  test('Secure Form events decode as documented', () {
    final asked =
        decode('secure_form.requested', 1, {
              'form_id': 'f1',
              'task_id': 't',
              'kind': 'command_variable',
              'name': 'Deploy key',
              'env_name': 'DEPLOY_KEY',
              'reason': 'The deploy needs it.',
              'expires_at': '2026-12-09T10:00:00Z',
            })!
            as SecureFormRequested;
    expect(asked.kind, VaultKind.commandVariable);
    expect(asked.origins, isEmpty);
    expect(asked.envName, 'DEPLOY_KEY');
    final closed =
        decode('secure_form.closed', 1, {
              'form_id': 'f1',
              'task_id': 't',
              'outcome': 'submitted',
              'item_id': 'i1',
              'at': '2026-12-09T10:00:00Z',
            })!
            as SecureFormClosed;
    expect(closed.outcome, FormOutcome.submitted);
    expect(
      () => decode('secure_form.closed', 1, {
        'form_id': 'f1',
        'task_id': 't',
        'outcome': 'lost',
      }),
      breaksTheContract,
    );
  });

  test('a computer status out of the contract breaks it', () {
    for (final body in [
      {'state': 'failed', 'since': '2026-12-09T10:00:00Z'},
      {
        'state': 'ready',
        'since': '2026-12-09T10:00:00Z',
        'failure': {'cause': 'booting', 'fix': 'x'},
      },
      {'state': 'ready', 'since': '2026-12-09T10:00:00Z', 'detail': 'warm'},
      {'state': 'asleep'},
    ]) {
      expect(
        () => ComputerStatus.decode(JsonObject(body)),
        breaksTheContract,
        reason: '$body',
      );
    }
  });

  test('a server status out of the contract breaks it', () {
    const offers = {
      'realtime': 'unavailable',
      'push': 'unavailable',
      'email': 'unavailable',
    };
    for (final body in [
      {...offers, 'voice': 'maybe', 'disk': 'ok'},
      {...offers, 'voice': 'available', 'disk': 'full'},
      {
        'voice': 'available',
        'realtime': 'unavailable',
        'disk': 'ok',
        'push': 'unavailable',
      },
      {
        'voice': 'available',
        'realtime': 'unavailable',
        'disk': 'ok',
        'email': 'unavailable',
      },
      {...offers, 'voice': 'available', 'disk': 'ok', 'email': 'yes'},
      {...offers, 'voice': 'available', 'disk': 'ok', 'push_key': 'BKey'},
      {
        'voice': 'available',
        'realtime': 'unavailable',
        'disk': 'ok',
        'push': 'available',
        'email': 'available',
      },
    ]) {
      expect(
        () => ServerStatus.decode(JsonObject(body)),
        breaksTheContract,
        reason: '$body',
      );
    }
  });

  test("push_key comes exactly with push, and is the server's key", () {
    final pushing = ServerStatus.decode(
      const JsonObject({
        'voice': 'unavailable',
        'realtime': 'unavailable',
        'disk': 'ok',
        'push': 'available',
        'push_key': 'BKey',
        'email': 'available',
      }),
    );
    expect((pushing.pushKey, pushing.email), ('BKey', EmailState.available));
    final silent = ServerStatus.decode(
      const JsonObject({
        'voice': 'unavailable',
        'realtime': 'unavailable',
        'disk': 'ok',
        'push': 'unavailable',
        'email': 'unavailable',
      }),
    );
    expect((silent.pushKey, silent.email), (null, EmailState.unavailable));
  });

  test('the status says whether the caller gets email, or could', () {
    EmailState emailOf(String email) => ServerStatus.decode(
      JsonObject({
        'voice': 'unavailable',
        'realtime': 'unavailable',
        'disk': 'ok',
        'push': 'unavailable',
        'email': email,
      }),
    ).email;

    expect([
      for (final wire in ['available', 'unconfirmed', 'unavailable'])
        emailOf(wire),
    ], EmailState.values);
  });

  test('an account is read by its address', () {
    final account = Account.decode(
      const JsonObject({
        'id': 'acc-1',
        'email': 'ada@example.com',
        'name': 'Ada',
        'role': 'admin',
        'created_at': '2026-12-01T09:30:00Z',
      }),
    );
    expect(account.email, 'ada@example.com');
    expect(() => Account.decode(const JsonObject({})), breaksTheContract);
  });

  test('the confirmation link is read from the fragment of its page', () {
    final page = Uri.parse('https://dalbang.test/confirm-email');

    expect(emailLinkToken(page.replace(fragment: 'tok-1')), 'tok-1');
    expect(emailLinkToken(page), '');
    expect(emailLinkToken(page.replace(query: 'token=tok-1')), '');
    expect(
      emailLinkToken(Uri.parse('https://dalbang.test/app-sign-in#tok-1')),
      isNull,
    );
    expect(emailLinkToken(Uri.parse('https://dalbang.test/#tok-1')), isNull);
  });

  test('attention events decode their kind, subject and end', () {
    final raised = decodeEventPayload(
      'attention.raised',
      1,
      const JsonObject({
        'attention_id': 'att-1',
        'kind': 'secure_form',
        'subject_id': 'form-1',
        'title': 'Scout asks for Shop login',
        'body': 'The shop asks me to sign in.',
      }),
    );
    expect(raised, isA<AttentionRaised>());
    raised as AttentionRaised;
    expect(
      (raised.attentionId, raised.kind, raised.subjectId),
      ('att-1', AttentionKind.secureForm, 'form-1'),
    );
    for (final outcome in ['acknowledged', 'resolved']) {
      final ended = decodeEventPayload(
        'attention.ended',
        1,
        JsonObject({
          'attention_id': 'att-1',
          'subject_id': 'form-1',
          'outcome': outcome,
        }),
      );
      expect(ended, isA<AttentionEnded>(), reason: outcome);
    }
    expect(
      () => decodeEventPayload(
        'attention.ended',
        1,
        const JsonObject({
          'attention_id': 'att-1',
          'subject_id': 'form-1',
          'outcome': 'ignored',
        }),
      ),
      breaksTheContract,
    );
    expect(
      () => decodeEventPayload(
        'attention.raised',
        1,
        const JsonObject({
          'attention_id': 'att-1',
          'kind': 'voice_call',
          'subject_id': 's',
          'title': 't',
          'body': 'b',
        }),
      ),
      breaksTheContract,
    );
    // An escalation changes nothing a client shows.
    expect(
      decodeEventPayload(
        'attention.escalated',
        1,
        const JsonObject({'attention_id': 'att-1', 'stage': 'pushed'}),
      ),
      isNull,
    );
  });

  test('each decision writes its verdict, and only always allow a scope', () {
    expect(const AllowOnce().toJson(), {'verdict': 'allow_once'});
    expect(const Deny().toJson(), {'verdict': 'deny'});
    expect(const AlwaysAllow(RuleScope(effect: Effect.read)).toJson(), {
      'verdict': 'always_allow',
      'scope': {'effect': 'read'},
    });
  });

  test('a vault input sends only the fields of its kind', () {
    final login = VaultItemInput(
      name: 'Shop',
      kind: VaultKind.login,
      origins: const ['https://shop.example.com'],
      username: 'ada',
      envName: 'IGNORED',
      values: {'password': Secret('p'), 'empty': Secret('')},
    ).toJson();
    expect(login, {
      'name': 'Shop',
      'kind': 'login',
      'origins': ['https://shop.example.com'],
      'username': 'ada',
      'values': {'password': 'p'},
    });
    final variable = VaultItemInput(
      name: 'Key',
      kind: VaultKind.commandVariable,
      origins: const ['https://ignored.example'],
      envName: 'API_KEY',
    ).toJson();
    expect(variable.keys, ['name', 'kind', 'env_name', 'values']);
  });
}
