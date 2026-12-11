import 'package:dalbang/api/api.dart';
import 'package:flutter_test/flutter_test.dart';

import 'http_api_test.dart' show TestServer, answer, signedIn;

Matcher get breaksTheContract => throwsA(isA<ProtocolException>());

Map<String, Object?> channel({
  Map<String, Object?> spec = const {
    'kind': 'slack',
    'app_token_item': 'item-app',
    'bot_token_item': 'item-bot',
  },
  String state = 'ready',
  String? problem,
}) => {
  'id': 'ch-1',
  'bot_id': 'bot-1',
  'spec': spec,
  'enabled': true,
  'state': state,
  'problem': ?problem,
  'created_at': '2026-12-10T09:30:00Z',
  'updated_at': '2026-12-10T09:30:00Z',
};

void main() {
  group('channel', () {
    test('carries a problem exactly when failed', () {
      final failed = Channel.decode(
        JsonObject(channel(state: 'failed', problem: 'vault_item')),
      );
      expect(failed.problem, ChannelProblem.vaultItem);
      expect(Channel.decode(JsonObject(channel())).problem, isNull);
      for (final bad in [
        channel(state: 'failed'),
        channel(problem: 'credentials'),
        channel(state: 'failed', problem: 'sleepy'),
        channel(state: 'paused'),
        channel(spec: const {'kind': 'sms'}),
      ]) {
        expect(
          () => Channel.decode(JsonObject(bad)),
          breaksTheContract,
          reason: '$bad',
        );
      }
    });

    test('each kind of settings writes the spec of docs/api.md, and an X '
        'account reads as no settings', () {
      const mailbox = {
        'kind': 'mailbox',
        'login_item': 'item-login',
        'address': 'scout@example.com',
        'imap_host': 'imap.example.com',
        'imap_port': 993,
        'smtp_host': 'smtp.example.com',
        'smtp_port': 465,
        'folder': 'INBOX',
      };
      const teams = {
        'kind': 'teams',
        'app_id': '00000000-0000-0000-0000-000000000001',
        'tenant_id': '00000000-0000-0000-0000-000000000002',
        'client_secret_item': 'item-secret',
      };
      for (final spec in [
        channel()['spec']! as Map<String, Object?>,
        teams,
        mailbox,
      ]) {
        final read = Channel.decode(JsonObject(channel(spec: spec))).spec;
        expect(ChannelInput(read as ChannelSettings, enabled: false).toJson(), {
          'spec': spec,
          'enabled': false,
        });
      }
      final x = Channel.decode(
        JsonObject(
          channel(
            spec: const {
              'kind': 'x',
              'user_id': '2244994945',
              'username': 'ada',
            },
          ),
        ),
      ).spec;
      expect(x, isA<XAccount>().having((a) => a.username, 'username', 'ada'));
      expect(x, isNot(isA<ChannelSettings>()));
    });
  });

  group('events', () {
    test('channel.state_changed carries a problem exactly when failed', () {
      final failed = decodeEventPayload(
        'channel.state_changed',
        1,
        const JsonObject({
          'channel_id': 'ch-1',
          'kind': 'teams',
          'state': 'failed',
          'problem': 'unreachable',
        }),
      );
      expect(
        failed,
        isA<ChannelStateChanged>()
            .having((c) => c.kind, 'kind', ChannelKind.teams)
            .having((c) => c.problem, 'problem', ChannelProblem.unreachable),
      );
      for (final bad in [
        {'channel_id': 'ch-1', 'kind': 'teams', 'state': 'failed'},
        {
          'channel_id': 'ch-1',
          'kind': 'teams',
          'state': 'ready',
          'problem': 'credentials',
        },
      ]) {
        expect(
          () => decodeEventPayload('channel.state_changed', 1, JsonObject(bad)),
          breaksTheContract,
          reason: '$bad',
        );
      }
    });

    test('channel.task_started reads the sender as the service sent it', () {
      final started = decodeEventPayload(
        'channel.task_started',
        1,
        const JsonObject({
          'channel_id': 'ch-1',
          'kind': 'mailbox',
          'message_id': 'msg-1',
          'task_id': 'task-1',
          'from': 'Ada <ada@example.com>',
        }),
      );
      expect(
        started,
        isA<ChannelTaskStarted>()
            .having((s) => s.from, 'from', 'Ada <ada@example.com>')
            .having((s) => s.taskId, 'taskId', 'task-1'),
      );
      expect(
        decodeEventPayload('channel.task_started', 2, const JsonObject({})),
        isNull,
      );
    });
  });

  group('over HTTP', () {
    late TestServer server;

    setUp(() async => server = await TestServer.start());
    tearDown(() => server.close());

    test('each route of docs/api.md, with its body', () async {
      final api = await signedIn(server);
      final bodies = <String, Object?>{};
      Future<void> Function(dynamic, Object?) reply(int status, Object? body) =>
          (r, sent) {
            bodies['${r.method} ${r.uri.path}'] = sent;
            return answer(r, status, body);
          };
      server.routes
        ..['GET /v1/channels'] = reply(200, {
          'channels': [channel()],
        })
        ..['POST /v1/bots/b%2F1/channels'] = reply(201, channel())
        ..['PUT /v1/channels/ch-1'] = reply(200, channel())
        ..['DELETE /v1/channels/ch-1'] = reply(204, null)
        ..['POST /v1/channels/ch-1/test'] = reply(
          200,
          channel(state: 'failed', problem: 'credentials'),
        )
        ..['POST /v1/bots/b%2F1/x-link'] = reply(200, {
          'sign_in_url': 'https://x.com/i/oauth2/authorize?state=s',
        })
        ..['POST /v1/x/oauth/finish'] = reply(
          200,
          channel(spec: {'kind': 'x', 'user_id': '42', 'username': 'ada'}),
        );
      const input = ChannelInput(
        SlackSettings(appTokenItem: 'item-app', botTokenItem: 'item-bot'),
        enabled: true,
      );

      expect((await api.channels()).single.id, 'ch-1');
      await api.createChannel('b/1', input);
      await api.updateChannel('ch-1', input);
      await api.deleteChannel('ch-1');
      expect(
        (await api.testChannel('ch-1')).problem,
        ChannelProblem.credentials,
      );
      expect(
        await api.linkX('b/1'),
        Uri.parse('https://x.com/i/oauth2/authorize?state=s'),
      );
      expect(
        (await api.finishXLink('s', 'h')).spec,
        isA<XAccount>()
            .having((x) => x.userId, 'userId', '42')
            .having((x) => x.username, 'username', 'ada'),
      );
      expect(bodies, {
        'GET /v1/channels': null,
        'POST /v1/bots/b%2F1/channels': input.toJson(),
        'PUT /v1/channels/ch-1': input.toJson(),
        'DELETE /v1/channels/ch-1': null,
        'POST /v1/channels/ch-1/test': null,
        'POST /v1/bots/b%2F1/x-link': null,
        'POST /v1/x/oauth/finish': {'state': 's', 'handoff': 'h'},
      });
      expect(
        api.teamsEndpoint('ch-1').toString(),
        '${server.uri}v1/channels/ch-1/teams/activities',
      );
    });

    test('an X sign-in that is not https opens nothing', () async {
      final api = await signedIn(server);
      server.routes['POST /v1/bots/b/x-link'] = (r, _) =>
          answer(r, 200, {'sign_in_url': 'javascript:alert(1)'});
      await expectLater(api.linkX('b'), breaksTheContract);
    });
  });
}
