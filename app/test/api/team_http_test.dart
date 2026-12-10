import 'dart:convert';
import 'dart:io';

import 'package:dalbang/api/api.dart';
import 'package:dalbang/api/http_api.dart';
import 'package:dalbang/state/sso.dart';
import 'package:flutter_test/flutter_test.dart';

import 'http_api_test.dart' show TestServer, answer, session, signedIn;

const policyJson = {
  'network': {
    'mode': 'defaults_and_allowlist',
    'rules': ['*.example.com', '203.0.113.0/24'],
  },
  'root_commands': false,
  'retention': {'messages_days': 90, 'computers_days': 0},
  'action_recording': true,
};

const teamJson = {
  'id': 't/1',
  'name': 'Research',
  'policy': policyJson,
  'created_at': '2026-12-10T09:30:00Z',
};

const memberJson = {
  'account_id': 'a1',
  'email': 'bo@example.com',
  'name': 'Bo',
  'role': 'manager',
  'since': '2026-12-10T09:30:00Z',
};

Map<String, Object?> botJson(String id, {String? team, String? teamBot}) => {
  'id': id,
  'owner': 'a1',
  'name': 'Scout',
  'model': {'provider': 'xai', 'id': 'grok-5'},
  'instructions': '',
  'status': 'active',
  'created_at': '2026-12-08T09:30:00Z',
  'team_id': ?team,
  'team_bot_id': ?teamBot,
};

void main() {
  late TestServer server;

  setUp(() async => server = await TestServer.start());
  tearDown(() => server.close());

  test('GET /v1/team reads the team, its policy and the caller\'s place, '
      'and not_found for an account in no team', () async {
    final api = await signedIn(server);
    server.routes['GET /v1/team'] = (r, _) =>
        answer(r, 200, {'team': teamJson, 'membership': memberJson});

    final view = await api.team();
    expect(view.team.id, 't/1');
    expect(view.team.policy.network.mode, NetworkMode.defaultsAndAllowlist);
    expect(view.team.policy.network.rules, ['*.example.com', '203.0.113.0/24']);
    expect(view.team.policy.retention.messagesDays, 90);
    expect(view.team.policy.actionRecording, isTrue);
    expect(view.membership.role, TeamRole.manager);

    server.routes['GET /v1/team'] = (r, _) =>
        answer(r, 404, {'code': 'not_found', 'message': 'no team'});
    await expectLater(
      api.team(),
      throwsA(
        isA<ApiException>().having((e) => e.code, 'code', ErrorCode.notFound),
      ),
    );
  });

  test(
    'a policy goes out whole, with the name, and comes back the same',
    () async {
      final api = await signedIn(server);
      Object? sent;
      server.routes['PUT /v1/teams/t%2F1/policy'] = (r, body) {
        sent = body;
        return answer(r, 200, teamJson);
      };

      final view = TeamView.decode(
        const JsonObject({'team': teamJson, 'membership': memberJson}),
      );
      final team = await api.setPolicy('t/1', 'Research', view.team.policy);

      expect(sent, {'name': 'Research', 'policy': policyJson});
      expect(team.policy.network, view.team.policy.network);
    },
  );

  test(
    'members, roles, removal, join and a team invite use their routes',
    () async {
      final api = await signedIn(server);
      final bodies = <String, Object?>{};
      server.routes['GET /v1/teams/t%2F1/members'] = (r, _) => answer(r, 200, {
        'members': [memberJson],
      });
      server.routes['PUT /v1/teams/t%2F1/members/a%2F2'] = (r, body) {
        bodies['role'] = body;
        return answer(r, 200, memberJson);
      };
      server.routes['DELETE /v1/teams/t%2F1/members/a%2F2'] = (r, _) =>
          answer(r, 204, null);
      server.routes['POST /v1/teams/join'] = (r, body) {
        bodies['join'] = body;
        return answer(r, 200, memberJson);
      };
      server.routes['POST /v1/invites'] = (r, body) {
        bodies['invite'] = body;
        return answer(r, 201, {
          'id': 'i1',
          'code': 'secret-code',
          'role': 'member',
          'expires_at': '2026-12-17T09:30:00Z',
          'created_by': 'a1',
          'team_id': 't/1',
          'team_role': 'manager',
        });
      };

      expect((await api.members('t/1')).single.name, 'Bo');
      await api.setRole('t/1', 'a/2', TeamRole.member);
      await api.removeMember('t/1', 'a/2');
      await api.joinTeam('c-1');
      final invite = await api.createInvite(
        const InviteInput(teamRole: TeamRole.manager),
      );

      expect(bodies, {
        'role': {'role': 'member'},
        'join': {'code': 'c-1'},
        'invite': {'role': 'member', 'team_role': 'manager'},
      });
      expect(invite.code, 'secret-code');
      expect(invite.teamRole, TeamRole.manager);
      expect(
        server.seen.skip(1).every((s) => s.endsWith('Bearer access-1')),
        isTrue,
        reason: 'every call after the sign-in carries its token',
      );
    },
  );

  test('a bot answer carries team_id or team_bot_id, never both', () {
    expect(Bot.decode(JsonObject(botJson('b', team: 't'))).teamId, 't');
    expect(Bot.decode(JsonObject(botJson('b', teamBot: 'tb'))).teamBotId, 'tb');
    expect(
      () => Bot.decode(JsonObject(botJson('b', team: 't', teamBot: 'tb'))),
      throwsA(isA<ProtocolException>()),
    );
  });

  test(
    'sharing, the Team Bots, and a chat, first made (201) then found (200)',
    () async {
      final api = await signedIn(server);
      Object? shared;
      var opened = 0;
      server.routes['POST /v1/bots/b1/share'] = (r, body) {
        shared = body;
        return answer(r, 200, botJson('b1', team: 't/1'));
      };
      server.routes['GET /v1/team/bots'] = (r, _) => answer(r, 200, {
        'bots': [botJson('b1', team: 't/1')],
      });
      server.routes['POST /v1/team/bots/b1/chat'] = (r, _) =>
          answer(r, opened++ == 0 ? 201 : 200, botJson('c1', teamBot: 'b1'));

      expect((await api.shareBot('b1', shared: true)).teamId, 't/1');
      expect(shared, {'shared': true});
      expect((await api.teamBots()).single.id, 'b1');
      expect((await api.openTeamBotChat('b1')).teamBotId, 'b1');
      expect((await api.openTeamBotChat('b1')).teamBotId, 'b1');
      expect(opened, 2);
    },
  );

  test(
    'the team skills, a publish and its undoing, and the audit log by page',
    () async {
      final api = await signedIn(server);
      final published = <Object?>[];
      String? auditQuery;
      Map<String, Object?> skillJson(String? team) => {
        'id': 's1',
        'name': 'notes',
        'description': 'Take notes.',
        'instructions': 'Write.',
        'files': <Object?>[],
        'created_at': '2026-12-10T09:30:00Z',
        'updated_at': '2026-12-10T09:30:00Z',
        'team_id': ?team,
      };
      server.routes['GET /v1/team/skills'] = (r, _) => answer(r, 200, {
        'skills': [skillJson('t1')],
      });
      server.routes['POST /v1/skills/s1/publish'] = (r, body) {
        published.add(body);
        final team = (body! as Map<String, Object?>)['team_id']! as String;
        return answer(r, 200, skillJson(team.isEmpty ? null : team));
      };
      server.routes['GET /v1/teams/t1/audit'] = (r, _) {
        auditQuery = r.uri.query;
        return answer(r, 200, {
          'events': [
            {
              'seq': 51,
              'kind': 'team.created',
              'time': '2026-12-10T09:30:00Z',
              'actor': 'account/a1',
              'payload': {'team_id': 't1'},
            },
          ],
        });
      };

      expect((await api.teamSkills()).single.teamId, 't1');
      expect((await api.publishSkill('s1', 't1')).teamId, 't1');
      expect((await api.publishSkill('s1', '')).teamId, isNull);
      expect(published, [
        {'team_id': 't1'},
        {'team_id': ''},
      ]);
      final events = await api.audit('t1', after: 50);
      expect(events.single.seq, 51);
      expect(events.single.kind, 'team.created');
      expect(auditQuery, 'after=50&limit=$auditPage');
    },
  );

  test('the admin lists the teams by id, name and provider, and no one else '
      'may', () async {
    final api = await signedIn(server);
    server.routes['GET /v1/teams'] = (r, _) => answer(r, 200, {
      'teams': [
        {'id': 't/1', 'name': 'Research', 'has_sso_provider': true},
        {'id': 't2', 'name': 'Lab', 'has_sso_provider': false},
      ],
    });

    final teams = await api.teams();
    expect(
      [for (final t in teams) (t.id, t.name, t.hasSsoProvider)],
      [('t/1', 'Research', true), ('t2', 'Lab', false)],
    );

    server.routes['GET /v1/teams'] = (r, _) => answer(r, 403, {
      'code': 'forbidden',
      'message': 'only the instance admin',
    });
    await expectLater(
      api.teams(),
      throwsA(
        isA<ApiException>().having((e) => e.code, 'code', ErrorCode.forbidden),
      ),
    );
  });

  test(
    'the provider form sends the secret, and reads no secret back',
    () async {
      final api = await signedIn(server);
      Object? sent;
      server.routes['PUT /v1/teams/t1/sso'] = (r, body) {
        sent = body;
        return answer(r, 200, {
          'team_id': 't1',
          'issuer': 'https://accounts.example.com',
          'client_id': 'cid',
          'email_domain': 'example.com',
          'updated_at': '2026-12-10T09:30:00Z',
        });
      };
      const input = SsoProviderInput(
        issuer: 'https://accounts.example.com',
        clientId: 'cid',
        clientSecret: 'shh',
        emailDomain: 'example.com',
      );

      final saved = await api.setSso('t1', input);

      expect((sent! as Map)['client_secret'], 'shh');
      expect(saved.emailDomain, 'example.com');
      expect(input.toString(), isNot(contains('shh')));
    },
  );

  test('a sign-in starts with the challenge alone and is finished by the '
      'verifier alone, in the body of the exchange', () async {
    final pkce = Pkce.generate();
    final requests = <String>[];
    Future<void> record(HttpRequest r, Object? body) async {
      requests.add('${r.method} ${r.uri} ${r.headers} ${jsonEncode(body)}');
    }

    server.routes['POST /v1/sso/start'] = (r, body) async {
      await record(r, body);
      await answer(r, 200, {'url': 'https://idp.example/authorize?state=s'});
    };
    server.routes['POST /v1/sso/exchange'] = (r, body) async {
      await record(r, body);
      await answer(r, 201, session(7));
    };

    final page = await const HttpGateway().startSso(
      server.uri,
      email: 'bo@example.com',
      challenge: pkce.challenge,
      returnTo: SsoReturnTo.app,
    );
    await const HttpGateway().exchangeSso(
      server.uri,
      code: 'grant',
      verifier: pkce.verifier,
    );

    expect(page, Uri.parse('https://idp.example/authorize?state=s'));
    expect(requests[0], contains('"client_challenge":"${pkce.challenge}"'));
    expect(requests[0], contains('"return_to":"app"'));
    expect(requests[0], isNot(contains(pkce.verifier)));
    final exchange = requests[1];
    final body = exchange.substring(exchange.lastIndexOf(' {'));
    expect(body, ' {"code":"grant","verifier":"${pkce.verifier}"}');
    expect(
      exchange.substring(0, exchange.length - body.length),
      isNot(contains(pkce.verifier)),
    );
  });

  test('a sign-in page that is not https is refused', () async {
    server.routes['POST /v1/sso/start'] = (r, _) =>
        answer(r, 200, {'url': 'javascript:alert(1)'});
    await expectLater(
      const HttpGateway().startSso(
        server.uri,
        email: 'bo@example.com',
        challenge: Pkce.generate().challenge,
        returnTo: SsoReturnTo.web,
      ),
      throwsA(isA<ProtocolException>()),
    );
  });
}
