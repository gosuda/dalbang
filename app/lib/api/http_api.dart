// The API over HTTP and WebSockets, as docs/api.md defines it.
library;

import 'dart:async';
import 'dart:convert';
import 'dart:math';
import 'dart:typed_data';

import 'package:http/http.dart' as http;
import 'package:web_socket_channel/web_socket_channel.dart';

import 'api.dart';
import 'session_keep.dart';

/// The wait before the first reconnect of the events socket; each failed
/// attempt doubles it up to _maxRetryDelay.
const _firstRetryDelay = Duration(seconds: 1);
const _maxRetryDelay = Duration(seconds: 30);

final class HttpGateway implements Gateway {
  const HttpGateway({this.keep, this.mcpReturnsToApp = false});

  /// Where a native build keeps its session between launches; null on the
  /// web, which keeps none.
  final SessionKeep? keep;

  /// Whether the redirect of an MCP sign-in that this client starts links the
  /// app (return_to app), as a native build's does, rather than posts on the
  /// web client's channel (return_to web, which the server assumes).
  final bool mcpReturnsToApp;

  @override
  Future<bool> setupClaimed(Uri server) async {
    final client = http.Client();
    try {
      final answer = await _request(client, 'GET', server.resolve('v1/server'));
      return _object(answer).flag('setup_claimed');
    } finally {
      client.close();
    }
  }

  @override
  Future<Api> signIn(
    Uri server, {
    required String email,
    required String password,
  }) => _open(server, 'v1/sessions', {'email': email, 'password': password});

  @override
  Future<Api> setUp(
    Uri server, {
    required String token,
    required String email,
    required String name,
    required String password,
  }) => _open(server, 'v1/setup', {
    'token': token,
    'email': email,
    'name': name,
    'password': password,
  });

  @override
  Future<Api> acceptInvite(
    Uri server, {
    required String code,
    required String email,
    required String name,
    required String password,
  }) => _open(server, 'v1/invites/accept', {
    'code': code,
    'email': email,
    'name': name,
    'password': password,
  });

  @override
  Future<Uri> startSso(
    Uri server, {
    required String email,
    required String challenge,
    required SsoReturnTo returnTo,
  }) async {
    final client = http.Client();
    try {
      return _providerPage(
        await _request(
          client,
          'POST',
          server.resolve('v1/sso/start'),
          body: {
            'email': email,
            'client_challenge': challenge,
            'return_to': returnTo.name,
          },
        ),
      );
    } finally {
      client.close();
    }
  }

  @override
  Future<Api> exchangeSso(
    Uri server, {
    required String code,
    required String verifier,
  }) => _open(server, 'v1/sso/exchange', {'code': code, 'verifier': verifier});

  @override
  Future<Api> exchangeAppCode(Uri server, AppCode code) async {
    final client = http.Client();
    try {
      final answer = await client.post(
        server.resolve('v1/app-sign-in/token'),
        headers: {'Dalbang-Api': '1'},
        body: {
          'grant_type': 'authorization_code',
          'code': code.code,
          'redirect_uri': code.redirect.text,
          'client_id': appClientId,
          'code_verifier': code.verifier,
        },
      );
      final body = _decode(answer);
      if (answer.statusCode != 200) {
        throw AppSignInFailed(
          body?.optString('error') ?? 'status ${answer.statusCode}',
        );
      }
      return await HttpApi._start(
        server,
        client,
        Session.decode(_object(body)),
        keep,
        returnToApp: mcpReturnsToApp,
      );
    } on Object {
      client.close();
      rethrow;
    }
  }

  @override
  Future<String> confirmEmail(Uri server, String token) async {
    final client = http.Client();
    try {
      final answer = await _request(
        client,
        'POST',
        server.resolve('v1/email-confirmations/confirm'),
        body: {'token': token},
      );
      return _object(answer).string('email');
    } finally {
      client.close();
    }
  }

  /// restore signs in again with the session this device kept, by trading
  /// its refresh token for a new session of the same server. It returns null
  /// when the device kept none, or when the server refuses the token, which
  /// it then forgets. A server that cannot be reached throws, and the kept
  /// session stays for the next launch.
  Future<(Uri, Api)?> restore() async {
    final kept = await keep?.read();
    if (kept == null) {
      return null;
    }
    final client = http.Client();
    try {
      final session = await HttpApi._refreshed(
        client,
        kept.server,
        kept.refreshToken,
        keep,
      );
      final api = await HttpApi._start(
        kept.server,
        client,
        session,
        keep,
        returnToApp: mcpReturnsToApp,
      );
      return (kept.server, api);
    } on ApiException catch (e) {
      client.close();
      if (_endsSession(e)) {
        return null;
      }
      rethrow;
    } on Object {
      client.close();
      rethrow;
    }
  }

  Future<Api> _open(Uri server, String path, Map<String, Object?> body) async {
    final client = http.Client();
    try {
      final session = Session.decode(
        _object(
          await _request(client, 'POST', server.resolve(path), body: body),
        ),
      );
      return await HttpApi._start(
        server,
        client,
        session,
        keep,
        returnToApp: mcpReturnsToApp,
      );
    } on Object {
      client.close();
      rethrow;
    }
  }
}

/// A signed-in session over HTTP. It refreshes its tokens when the server
/// answers expired, one refresh at a time: a refresh token used twice
/// revokes the whole session. A build with a keep saves the refresh token
/// that each refresh brings, before any call uses the new session.
final class HttpApi implements Api {
  HttpApi._(
    this._server,
    this._http,
    this._session,
    this._keep,
    this._returnToApp,
  );

  /// _start is a session that has just begun, which the device keeps.
  static Future<HttpApi> _start(
    Uri server,
    http.Client client,
    Session session,
    SessionKeep? keep, {
    required bool returnToApp,
  }) async {
    final api = HttpApi._(server, client, session, keep, returnToApp);
    await api._keepSession(session);
    return api;
  }

  final Uri _server;
  final http.Client _http;
  final SessionKeep? _keep;
  final bool _returnToApp;
  Session _session;

  /// The query of a request that may start an MCP sign-in: how its redirect
  /// hands the result back. The server's default, web, needs none.
  Map<String, String>? get _signInQuery =>
      _returnToApp ? const {'return_to': 'app'} : null;
  Future<void>? _refreshing;

  @override
  Future<List<ModelRef>> models() async => [
    for (final offer in _object(
      await _call('GET', 'v1/models'),
    ).objects('models'))
      ModelRef.decode(offer.object('model')),
  ];

  @override
  Future<List<Bot>> bots() async => [
    for (final bot in _object(await _call('GET', 'v1/bots')).objects('bots'))
      Bot.decode(bot),
  ];

  @override
  Future<Bot> createBot(BotSettings settings) async =>
      Bot.decode(_object(await _call('POST', 'v1/bots', settings.toJson())));

  @override
  Future<String> postMessage(String botId, String text) async => _object(
    await _call('POST', 'v1/bots/${_segment(botId)}/messages', {'text': text}),
  ).string('task_id');

  @override
  Future<void> stopTask(String taskId) =>
      _call('POST', 'v1/tasks/${_segment(taskId)}/stop');

  @override
  Future<void> decide(String approvalId, Decision decision) => _call(
    'POST',
    'v1/approvals/${_segment(approvalId)}/decision',
    decision.toJson(),
  );

  @override
  Future<ComputerStatus> computer() async =>
      ComputerStatus.decode(_object(await _call('GET', 'v1/computer')));

  @override
  Future<ComputerStatus> wake() async =>
      ComputerStatus.decode(_object(await _call('POST', 'v1/computer/wake')));

  @override
  Future<ComputerStatus> recover() async => ComputerStatus.decode(
    _object(await _call('POST', 'v1/computer/recover')),
  );

  @override
  Future<ServerStatus> serverStatus() async =>
      ServerStatus.decode(_object(await _call('GET', 'v1/server/status')));

  @override
  Future<Usage> usage() async =>
      Usage.decode(_object(await _call('GET', 'v1/usage')));

  @override
  Future<Account> me() async =>
      Account.decode(_object(await _call('GET', 'v1/me')));

  @override
  Future<Account> changeEmail(String email, String password) async =>
      Account.decode(
        _object(
          await _call('PUT', 'v1/me/email', {
            'email': email,
            'password': password,
          }),
        ),
      );

  @override
  Future<void> sendEmailConfirmation() =>
      _call('POST', 'v1/email-confirmations');

  @override
  Future<List<Rule>> rules() async => [
    for (final rule in _object(await _call('GET', 'v1/rules')).objects('rules'))
      Rule.decode(rule),
  ];

  @override
  Future<Rule> createRule(RuleKind kind, RuleScope scope) async => Rule.decode(
    _object(
      await _call('POST', 'v1/rules', {
        'kind': kind.wire,
        'scope': scope.toJson(),
      }),
    ),
  );

  @override
  Future<Rule> updateRule(String id, RuleKind kind, RuleScope scope) async =>
      Rule.decode(
        _object(
          await _call('PUT', 'v1/rules/${_segment(id)}', {
            'kind': kind.wire,
            'scope': scope.toJson(),
          }),
        ),
      );

  @override
  Future<void> deleteRule(String id) =>
      _call('DELETE', 'v1/rules/${_segment(id)}');

  @override
  Future<List<VaultItem>> vaultItems() async => [
    for (final item in _object(
      await _call('GET', 'v1/vault/items'),
    ).objects('items'))
      VaultItem.decode(item),
  ];

  @override
  Future<VaultItem> createVaultItem(VaultItemInput input) async =>
      VaultItem.decode(
        _object(await _call('POST', 'v1/vault/items', input.toJson())),
      );

  @override
  Future<VaultItem> updateVaultItem(String id, VaultItemInput input) async =>
      VaultItem.decode(
        _object(
          await _call('PUT', 'v1/vault/items/${_segment(id)}', input.toJson()),
        ),
      );

  @override
  Future<void> deleteVaultItem(String id) =>
      _call('DELETE', 'v1/vault/items/${_segment(id)}');

  @override
  Future<VaultItem> answerForm(String formId, FormAnswer answer) async =>
      VaultItem.decode(
        _object(
          await _call(
            'POST',
            'v1/secure-forms/${_segment(formId)}/answer',
            answer.toJson(),
          ),
        ),
      );

  @override
  Future<void> declineForm(String formId) =>
      _call('POST', 'v1/secure-forms/${_segment(formId)}/decline');

  @override
  Future<List<FileEntry>> listFiles(String dir) async => [
    for (final entry in _object(
      await _call('GET', 'v1/computer/files', null, {'path': dir}),
    ).objects('entries'))
      FileEntry.decode(entry),
  ];

  @override
  Future<Uint8List> download(String path) async => (await _exchange(
    'GET',
    'v1/computer/files/content',
    _Body.none,
    {'path': path},
  )).bodyBytes;

  @override
  Future<FileEntry> upload(String path, Uint8List bytes) async =>
      FileEntry.decode(
        _object(
          _decode(
            await _exchange(
              'PUT',
              'v1/computer/files/content',
              _Body.bytes(bytes),
              {'path': path},
            ),
          ),
        ),
      );

  @override
  Future<List<MemoryEntry>> memory(String botId) async => [
    for (final entry in _object(
      await _call('GET', 'v1/bots/${_segment(botId)}/memory'),
    ).objects('entries'))
      MemoryEntry.decode(entry),
  ];

  @override
  Future<MemoryEntry> updateMemory(String id, MemoryInput input) async =>
      MemoryEntry.decode(
        _object(
          await _call('PUT', 'v1/memory/${_segment(id)}', input.toJson()),
        ),
      );

  @override
  Future<MemoryEntry> decideMemory(String id, MemoryVerdict verdict) async =>
      MemoryEntry.decode(
        _object(
          await _call('POST', 'v1/memory/${_segment(id)}/decision', {
            'verdict': verdict.name,
          }),
        ),
      );

  @override
  Future<void> deleteMemory(String id) =>
      _call('DELETE', 'v1/memory/${_segment(id)}');

  @override
  Future<List<Routine>> routines(String botId) async => [
    for (final routine in _object(
      await _call('GET', 'v1/bots/${_segment(botId)}/routines'),
    ).objects('routines'))
      Routine.decode(routine),
  ];

  @override
  Future<RoutineSaved> createRoutine(String botId, RoutineInput input) async =>
      RoutineSaved.decode(
        _object(
          await _call(
            'POST',
            'v1/bots/${_segment(botId)}/routines',
            input.toJson(),
          ),
        ),
      );

  @override
  Future<RoutineSaved> updateRoutine(String id, RoutineInput input) async =>
      RoutineSaved.decode(
        _object(
          await _call('PUT', 'v1/routines/${_segment(id)}', input.toJson()),
        ),
      );

  @override
  Future<void> deleteRoutine(String id) =>
      _call('DELETE', 'v1/routines/${_segment(id)}');

  @override
  Future<RoutineRun> testRoutine(String id) async => RoutineRun.decode(
    _object(await _call('POST', 'v1/routines/${_segment(id)}/test')),
  );

  @override
  Future<List<RoutineRun>> runs(String routineId, {int limit = 20}) async => [
    for (final run in _object(
      await _call('GET', 'v1/routines/${_segment(routineId)}/runs', null, {
        'limit': '$limit',
      }),
    ).objects('runs'))
      RoutineRun.decode(run),
  ];

  @override
  Future<List<Skill>> skills() async => [
    for (final skill in _object(
      await _call('GET', 'v1/skills'),
    ).objects('skills'))
      Skill.decode(skill),
  ];

  @override
  Future<Skill> skill(String id) async =>
      Skill.decode(_object(await _call('GET', 'v1/skills/${_segment(id)}')));

  @override
  Future<Skill> createSkill(SkillInput input) async =>
      Skill.decode(_object(await _call('POST', 'v1/skills', input.toJson())));

  @override
  Future<Skill> updateSkill(String id, SkillInput input) async => Skill.decode(
    _object(await _call('PUT', 'v1/skills/${_segment(id)}', input.toJson())),
  );

  @override
  Future<void> deleteSkill(String id) =>
      _call('DELETE', 'v1/skills/${_segment(id)}');

  @override
  Future<List<McpServer>> mcpServers() async => [
    for (final server in _object(
      await _call('GET', 'v1/mcp-servers'),
    ).objects('servers'))
      McpServer.decode(server),
  ];

  @override
  Future<McpConnection> createMcpServer(McpServerInput input) async =>
      McpConnection.decode(
        _object(
          await _call('POST', 'v1/mcp-servers', input.toJson(), _signInQuery),
        ),
      );

  @override
  Future<McpConnection> updateMcpServer(
    String id,
    McpServerInput input,
  ) async => McpConnection.decode(
    _object(
      await _call(
        'PUT',
        'v1/mcp-servers/${_segment(id)}',
        input.toJson(),
        _signInQuery,
      ),
    ),
  );

  @override
  Future<void> deleteMcpServer(String id) =>
      _call('DELETE', 'v1/mcp-servers/${_segment(id)}');

  @override
  Future<McpConnection> connectMcpServer(String id) async =>
      McpConnection.decode(
        _object(
          await _call(
            'POST',
            'v1/mcp-servers/${_segment(id)}/connect',
            null,
            _signInQuery,
          ),
        ),
      );

  @override
  Future<McpServer> finishMcpSignIn(String state, String handoff) async =>
      McpServer.decode(
        _object(
          await _call('POST', 'v1/mcp/oauth/finish', {
            'state': state,
            'handoff': handoff,
          }),
        ).object('server'),
      );

  @override
  Future<void> answerMcpElicitation(
    String id,
    McpAnswerAction action, {
    Map<String, Object?>? content,
  }) => _call('POST', 'v1/mcp-elicitations/${_segment(id)}/answer', {
    'action': action.name,
    'content': ?content,
  });

  @override
  Future<List<Channel>> channels() async => [
    for (final channel in _object(
      await _call('GET', 'v1/channels'),
    ).objects('channels'))
      Channel.decode(channel),
  ];

  @override
  Future<Channel> createChannel(String botId, ChannelInput input) async =>
      Channel.decode(
        _object(
          await _call(
            'POST',
            'v1/bots/${_segment(botId)}/channels',
            input.toJson(),
          ),
        ),
      );

  @override
  Future<Channel> updateChannel(String id, ChannelInput input) async =>
      Channel.decode(
        _object(
          await _call('PUT', 'v1/channels/${_segment(id)}', input.toJson()),
        ),
      );

  @override
  Future<void> deleteChannel(String id) =>
      _call('DELETE', 'v1/channels/${_segment(id)}');

  @override
  Future<Channel> testChannel(String id) async => Channel.decode(
    _object(await _call('POST', 'v1/channels/${_segment(id)}/test')),
  );

  @override
  Future<Uri> linkX(String botId) async {
    if (_returnToApp) {
      throw Exception(
        'This app cannot finish an X link. Open dalbang in a web browser '
        'to link your X account.',
      );
    }
    return signInAddress(
      _object(await _call('POST', 'v1/bots/${_segment(botId)}/x-link'))
          .string('sign_in_url'),
    );
  }

  @override
  Future<Channel> finishXLink(String state, String handoff) async =>
      Channel.decode(
        _object(
          await _call('POST', 'v1/x/oauth/finish', {
            'state': state,
            'handoff': handoff,
          }),
        ),
      );

  @override
  Uri teamsEndpoint(String channelId) =>
      _server.resolve('v1/channels/${_segment(channelId)}/teams/activities');

  @override
  Future<List<PublishedPage>> pages() async => [
    for (final page in _object(await _call('GET', 'v1/pages')).objects('pages'))
      PublishedPage.decode(page),
  ];

  @override
  Future<void> deletePage(String id) =>
      _call('DELETE', 'v1/pages/${_segment(id)}');

  @override
  Future<String> pageDocument(String id) async => utf8.decode(
    (await _exchange('GET', 'p/${_segment(id)}', _Body.none)).bodyBytes,
  );

  @override
  Uri pageAddress(String id) => _server.resolve('p/${_segment(id)}');

  @override
  Stream<BotEvent> watchBot(String botId) =>
      _EventWatch(this, 'v1/bots/${_segment(botId)}/events').events.stream;

  @override
  Future<TeamView> team() async =>
      TeamView.decode(_object(await _call('GET', 'v1/team')));

  @override
  Future<Team> createTeam(String name, String ownerId) async => Team.decode(
    _object(
      await _call('POST', 'v1/teams', {'name': name, 'owner_id': ownerId}),
    ),
  );

  @override
  Future<List<TeamSummary>> teams() async => [
    for (final team in _object(await _call('GET', 'v1/teams')).objects('teams'))
      TeamSummary.decode(team),
  ];

  @override
  Future<Team> setPolicy(String teamId, String name, TeamPolicy policy) async =>
      Team.decode(
        _object(
          await _call('PUT', 'v1/teams/${_segment(teamId)}/policy', {
            'name': name,
            'policy': policy.toJson(),
          }),
        ),
      );

  @override
  Future<List<Member>> members(String teamId) async => [
    for (final member in _object(
      await _call('GET', 'v1/teams/${_segment(teamId)}/members'),
    ).objects('members'))
      Member.decode(member),
  ];

  @override
  Future<Member> setRole(
    String teamId,
    String accountId,
    TeamRole role,
  ) async => Member.decode(
    _object(
      await _call(
        'PUT',
        'v1/teams/${_segment(teamId)}/members/${_segment(accountId)}',
        {'role': role.name},
      ),
    ),
  );

  @override
  Future<void> removeMember(String teamId, String accountId) => _call(
    'DELETE',
    'v1/teams/${_segment(teamId)}/members/${_segment(accountId)}',
  );

  @override
  Future<Member> joinTeam(String code) async => Member.decode(
    _object(await _call('POST', 'v1/teams/join', {'code': code})),
  );

  @override
  Future<Invite> createInvite(InviteInput input) async =>
      Invite.decode(_object(await _call('POST', 'v1/invites', input.toJson())));

  @override
  Future<Bot> shareBot(String botId, {required bool shared}) async =>
      Bot.decode(
        _object(
          await _call('POST', 'v1/bots/${_segment(botId)}/share', {
            'shared': shared,
          }),
        ),
      );

  @override
  Future<List<Bot>> teamBots() async => [
    for (final bot in _object(
      await _call('GET', 'v1/team/bots'),
    ).objects('bots'))
      Bot.decode(bot),
  ];

  @override
  Future<Bot> openTeamBotChat(String teamBotId) async => Bot.decode(
    _object(await _call('POST', 'v1/team/bots/${_segment(teamBotId)}/chat')),
  );

  @override
  Future<List<Skill>> teamSkills() async => [
    for (final skill in _object(
      await _call('GET', 'v1/team/skills'),
    ).objects('skills'))
      Skill.decode(skill),
  ];

  @override
  Future<Skill> publishSkill(String skillId, String teamId) async =>
      Skill.decode(
        _object(
          await _call('POST', 'v1/skills/${_segment(skillId)}/publish', {
            'team_id': teamId,
          }),
        ),
      );

  @override
  Future<List<AuditEvent>> audit(
    String teamId, {
    int after = 0,
    int limit = auditPage,
  }) async => [
    for (final event in _object(
      await _call('GET', 'v1/teams/${_segment(teamId)}/audit', null, {
        'after': '$after',
        'limit': '$limit',
      }),
    ).objects('events'))
      AuditEvent.decode(event),
  ];

  @override
  Future<SsoProvider> setSso(String teamId, SsoProviderInput input) async =>
      SsoProvider.decode(
        _object(
          await _call(
            'PUT',
            'v1/teams/${_segment(teamId)}/sso',
            input.toJson(),
          ),
        ),
      );

  @override
  Future<void> removeSso(String teamId) =>
      _call('DELETE', 'v1/teams/${_segment(teamId)}/sso');

  @override
  Future<Uri> linkSso(String challenge, SsoReturnTo returnTo) async =>
      _providerPage(
        await _call('POST', 'v1/sso/link', {
          'client_challenge': challenge,
          'return_to': returnTo.name,
        }),
      );

  @override
  ScreenLink openScreen() => _ScreenSocket(this);

  @override
  Future<String> transcribe(Uint8List recording) async => _object(
    _decode(
      await _exchange('POST', 'v1/speech/transcriptions', _Body.pcm(recording)),
    ),
  ).string('text');

  @override
  Future<VoiceMemo> postVoiceMemo(String botId, Uint8List recording) async =>
      VoiceMemo.decode(
        _object(
          _decode(
            await _exchange(
              'POST',
              'v1/bots/${_segment(botId)}/voice-memos',
              _Body.pcm(recording),
            ),
          ),
        ),
      );

  @override
  VoiceLink openVoice(String botId, VoiceMode mode) =>
      _VoiceSocket(this, botId, mode);

  @override
  Future<void> acknowledgeAttention(String id) =>
      _call('POST', 'v1/attentions/${_segment(id)}/acknowledge');

  @override
  Future<void> subscribePush(PushSubscriptionInput subscription) =>
      _call('POST', 'v1/push-subscriptions', subscription.toJson());

  @override
  Future<String> createAppCode(AppRedirect redirect, String challenge) async =>
      _object(
        await _call('POST', 'v1/app-sign-in/codes', {
          'redirect_uri': redirect.text,
          'code_challenge': challenge,
        }),
      ).string('code');

  /// signOut ends the session and the one the device kept. A session that
  /// has ended already counts as signed out: revoked, or past its refresh
  /// expiry, when the refresh the DELETE needs answers expired.
  @override
  Future<void> signOut() async {
    await _revoke();
    await _keep?.forget();
    _http.close();
  }

  /// discard forgets the session the device kept for this one, unless the
  /// device kept another since, before it asks the server to end it: a
  /// request that fails then leaves nothing to restore.
  @override
  Future<void> discard() async {
    final kept = await _keep?.read();
    if (kept != null && kept.refreshToken == _session.refreshToken) {
      await _keep?.forget();
    }
    try {
      await _revoke();
    } finally {
      _http.close();
    }
  }

  /// _revoke asks the server to end the session, and counts one that has
  /// ended already as ended.
  Future<void> _revoke() async {
    try {
      await _call('DELETE', 'v1/sessions/current');
    } on ApiException catch (e) {
      if (!_endsSession(e)) {
        rethrow;
      }
    }
  }

  /// _call sends an authenticated request. A 410 expired is either the access
  /// token or, on a decision, the card: the wire does not tell them apart, so
  /// the request is retried once after a refresh. A 401 unauthenticated for a
  /// token another call rotated away meanwhile is retried once with the new
  /// one. A request refused at authentication never ran, so the retry cannot
  /// do anything twice.
  Future<JsonObject?> _call(
    String method,
    String path, [
    Object? json,
    Map<String, String>? query,
  ]) async => _decode(
    await _exchange(
      method,
      path,
      json == null ? _Body.none : _Body.json(json),
      query,
    ),
  );

  /// _exchange sends an authenticated request, retried as _call describes,
  /// and returns its successful answer.
  Future<http.Response> _exchange(
    String method,
    String path,
    _Body body, [
    Map<String, String>? query,
  ]) async {
    final uri = query == null
        ? _server.resolve(path)
        : _server.resolve(path).replace(queryParameters: query);
    final sent = _session;
    try {
      return await _send(_http, method, uri, body, sent.accessToken);
    } on ApiException catch (e) {
      if (e.code == ErrorCode.expired) {
        await _refresh(sent);
      } else if (e.code != ErrorCode.unauthenticated ||
          !await _superseded(sent)) {
        rethrow;
      }
    }
    return _send(_http, method, uri, body, _session.accessToken);
  }

  /// _superseded reports whether the session has changed since sent, once a
  /// refresh on the way has ended. The server forgets a rotated-away access
  /// token, so it refuses one as unauthenticated rather than expired.
  Future<bool> _superseded(Session sent) async {
    // A failed refresh fails the call that started it; here it only leaves
    // the session as it was.
    await _refreshing?.catchError((Object _) {});
    return !identical(_session, sent);
  }

  /// _refresh replaces stale with a new session, unless another call has
  /// replaced it already or is doing so now.
  Future<void> _refresh(Session stale) {
    if (!identical(_session, stale)) {
      return Future.value();
    }
    return _refreshing ??= _rotate(stale)
        .whenComplete(() => _refreshing = null);
  }

  Future<void> _rotate(Session stale) async {
    final next = await _refreshed(_http, _server, stale.refreshToken, _keep);
    await _keepSession(next);
    _session = next;
  }

  /// _refreshed trades refreshToken for a new session of server. A server
  /// that refuses the token has ended the session for good, so the one the
  /// device kept goes with it; any other failure leaves it, since the token
  /// may still hold.
  static Future<Session> _refreshed(
    http.Client client,
    Uri server,
    String refreshToken,
    SessionKeep? keep,
  ) async {
    try {
      return Session.decode(
        _object(
          await _request(
            client,
            'POST',
            server.resolve('v1/sessions/refresh'),
            body: {'refresh_token': refreshToken},
          ),
        ),
      );
    } on ApiException catch (e) {
      if (_endsSession(e)) {
        await keep?.forget();
      }
      rethrow;
    }
  }

  /// _keepSession saves the refresh token of session, which runs before any
  /// call uses it: the server has replaced the token it came from, and a
  /// launch after a crash would otherwise present that dead one.
  Future<void> _keepSession(Session session) async =>
      _keep?.save(KeptSession(_server, session.refreshToken));

  /// _openSocket opens the WebSocket at path and sends the auth message.
  Future<(WebSocketChannel, Session)> _openSocket(
    String path, [
    Map<String, String>? query,
  ]) async {
    final url = _server.resolve(path);
    final channel = WebSocketChannel.connect(
      Uri(
        scheme: url.isScheme('https') ? 'wss' : 'ws',
        host: url.host,
        port: url.port,
        path: url.path,
        queryParameters: query,
      ),
    );
    await channel.ready;
    // Read only now, so a refresh during the handshake is not missed.
    final sent = _session;
    channel.sink.add(
      jsonEncode({'type': 'auth', 'access_token': sent.accessToken}),
    );
    return (channel, sent);
  }
}

/// One bot's event stream, reconnecting after the last event it gave.
final class _EventWatch {
  _EventWatch(this._api, this._path) {
    events = StreamController(onListen: _run, onCancel: _cancel);
  }

  final HttpApi _api;
  final String _path;
  late final StreamController<BotEvent> events;
  int _after = 0;
  WebSocketChannel? _channel;
  bool _cancelled = false;

  Future<void> _run() async {
    var retry = _firstRetryDelay;
    while (!_cancelled) {
      Session? sent;
      ErrorFrame? ending;
      try {
        final (channel, session) = await _api._openSocket(_path, {
          'after': '$_after',
        });
        _channel = channel;
        if (_cancelled) {
          await channel.sink.close();
          break;
        }
        sent = session;
        ending = await _read(channel, () => retry = _firstRetryDelay);
      } on ProtocolException catch (e) {
        _fail(e);
        break;
      } on Exception {
        ending = null;
      }
      if (_cancelled) {
        break;
      }
      final error = ending?.error;
      if (error?.code == ErrorCode.expired &&
          ending?.replyTo == 'auth' &&
          sent != null) {
        try {
          await _api._refresh(sent);
        } on Exception catch (e) {
          _fail(e);
          break;
        }
        continue;
      }
      if (error?.code == ErrorCode.unauthenticated &&
          ending?.replyTo == 'auth' &&
          sent != null &&
          await _api._superseded(sent)) {
        continue;
      }
      if (error != null && !_transient.contains(error.code)) {
        _fail(error);
        break;
      }
      await Future<void>.delayed(retry);
      retry = Duration(
        microseconds: min(
          retry.inMicroseconds * 2,
          _maxRetryDelay.inMicroseconds,
        ),
      );
    }
    await events.close();
  }

  /// The error codes after which a reconnect can succeed.
  static const _transient = {
    ErrorCode.conflict,
    ErrorCode.rateLimited,
    ErrorCode.unavailable,
    ErrorCode.internal,
  };

  /// _read passes on events until the socket ends, and returns the error
  /// frame that ended it, if any.
  Future<ErrorFrame?> _read(
    WebSocketChannel channel,
    void Function() progressed,
  ) async {
    try {
      await for (final message in channel.stream) {
        if (message is! String) {
          throw const ProtocolException(
            'a binary message on the events socket',
          );
        }
        final frame = JsonObject.decode(message);
        switch (frame.string('type')) {
          case 'event':
            final seq = frame.integer('seq');
            if (seq <= _after) {
              throw ProtocolException('event $seq after event $_after');
            }
            _after = seq;
            progressed();
            final payload = decodeEventPayload(
              frame.string('kind'),
              frame.integer('kind_version'),
              frame.object('payload'),
            );
            if (payload != null) {
              events.add(BotEvent(seq, frame.time('time'), payload));
            }
          case 'error':
            return ErrorFrame(
              ApiException.decode(frame),
              frame.optString('reply_to'),
            );
          case final type:
            throw ProtocolException('unknown events frame $type');
        }
      }
      return null;
    } finally {
      await channel.sink.close();
    }
  }

  void _fail(Object error) {
    if (!_cancelled) {
      events.addError(error);
    }
  }

  Future<void> _cancel() async {
    _cancelled = true;
    await _channel?.sink.close();
  }
}

/// A socket that streams the server's frames of type F. An access token
/// refused as expired is refreshed once and the socket opened again, as is
/// one refused as unknown after another call rotated it away; every other
/// ending ends frames.
abstract class _Socket<F> {
  _Socket(this._api, this._path, [this._query]) {
    _frames = StreamController(onListen: _run, onCancel: close);
  }

  final HttpApi _api;
  final String _path;
  final Map<String, String>? _query;
  late final StreamController<F> _frames;
  WebSocketChannel? _channel;
  bool _closed = false;

  Stream<F> get frames => _frames.stream;

  /// decode decodes one message the server sent.
  F decode(Object? message);

  /// errorOf is the error and the reply_to of frame when it is an error
  /// frame, and null for any other frame.
  (ApiException, String?)? errorOf(F frame);

  /// _add sends message on the open socket. A message sent while it is not
  /// open is dropped.
  void _add(Object message) {
    final channel = _channel;
    if (channel == null || _closed) {
      return;
    }
    channel.sink.add(message);
  }

  Future<void> close() async {
    _closed = true;
    await _channel?.sink.close();
  }

  Future<void> _run() async {
    try {
      var refreshed = false;
      while (!_closed) {
        final (channel, sent) = await _api._openSocket(_path, _query);
        _channel = channel;
        if (_closed) {
          await channel.sink.close();
          break;
        }
        final refused = await _read(channel);
        if (refused == null) {
          break;
        }
        final (frame, error) = refused;
        if (error.code == ErrorCode.unauthenticated) {
          if (await _api._superseded(sent)) {
            continue;
          }
          _frames.add(frame);
          break;
        }
        if (refreshed) {
          _frames.add(frame);
          break;
        }
        refreshed = true;
        await _api._refresh(sent);
      }
    } on Exception catch (e) {
      if (!_closed) {
        _frames.addError(e);
      }
    } finally {
      _closed = true;
      await _channel?.sink.close();
      await _frames.close();
    }
  }

  /// _read passes on frames until the socket ends. It returns the error
  /// frame that refused the access token as expired or unknown, with its
  /// error, which it does not pass on.
  Future<(F, ApiException)?> _read(WebSocketChannel channel) async {
    await for (final message in channel.stream) {
      final frame = decode(message);
      if (errorOf(frame) case (final error, 'auth')
          when error.code == ErrorCode.expired ||
              error.code == ErrorCode.unauthenticated) {
        return (frame, error);
      }
      _frames.add(frame);
    }
    return null;
  }
}

final class _ScreenSocket extends _Socket<ScreenFrame> implements ScreenLink {
  _ScreenSocket(HttpApi api) : super(api, 'v1/computer/screen');

  @override
  ScreenFrame decode(Object? message) => switch (message) {
    final Uint8List bytes => ScreenTile.decode(bytes),
    final List<int> bytes => ScreenTile.decode(Uint8List.fromList(bytes)),
    final String text => ScreenFrame.decodeText(text),
    _ => throw ProtocolException(
      'a ${message.runtimeType} on the screen socket',
    ),
  };

  @override
  (ApiException, String?)? errorOf(ScreenFrame frame) => switch (frame) {
    ErrorFrame(:final error, :final replyTo) => (error, replyTo),
    _ => null,
  };

  @override
  void send(ScreenMessage message) => _add(jsonEncode(message.toJson()));
}

/// The voice socket of one bot, in one mode.
final class _VoiceSocket extends _Socket<VoiceFrame> implements VoiceLink {
  _VoiceSocket(HttpApi api, String botId, VoiceMode mode)
    : super(api, 'v1/bots/${_segment(botId)}/voice', {'mode': mode.name});

  final _reader = VoiceFrameReader();

  @override
  VoiceFrame decode(Object? message) => _reader.read(message);

  @override
  (ApiException, String?)? errorOf(VoiceFrame frame) => switch (frame) {
    VoiceError(:final error, :final replyTo) => (error, replyTo),
    _ => null,
  };

  @override
  void sendAudio(Uint8List audio) => _add(audio);

  @override
  void send(VoiceMessage message) => _add(jsonEncode(message.toJson()));
}

String _segment(String id) => Uri.encodeComponent(id);

/// _providerPage reads the provider's page a sign-in start answers, which
/// the client opens in the browser: an https address only, so a server out
/// of step cannot send the person to a page of another kind.
Uri _providerPage(JsonObject? answer) {
  final text = _object(answer).string('url');
  final url = Uri.tryParse(text);
  if (url == null || !url.isScheme('https') || url.host.isEmpty) {
    throw ProtocolException('the sign-in page is not https: $text');
  }
  return url;
}

/// _endsSession reports whether e says the session has ended for good: the
/// server does not know its token, or the token is past its refresh expiry.
bool _endsSession(ApiException e) =>
    e.code == ErrorCode.unauthenticated || e.code == ErrorCode.expired;

JsonObject _object(JsonObject? body) =>
    body ?? (throw const ProtocolException('an answer without a body'));

/// A request body: none, a JSON value, or bytes.
final class _Body {
  const _Body._(this.type, this.bytes);

  _Body.json(Object value)
    : this._('application/json', utf8.encode(jsonEncode(value)));

  const _Body.bytes(Uint8List bytes)
    : this._('application/octet-stream', bytes);

  /// A recording, as Pcm describes it.
  const _Body.pcm(Uint8List bytes) : this._('audio/pcm', bytes);

  static const none = _Body._(null, null);

  final String? type;
  final List<int>? bytes;
}

/// _request sends one request and decodes its answer: a JSON object, null
/// for an answer without a body, or an ApiException.
Future<JsonObject?> _request(
  http.Client client,
  String method,
  Uri uri, {
  Object? body,
}) async => _decode(
  await _send(
    client,
    method,
    uri,
    body == null ? _Body.none : _Body.json(body),
    null,
  ),
);

JsonObject? _decode(http.Response answer) {
  final text = utf8.decode(answer.bodyBytes);
  return text.isEmpty ? null : JsonObject.decode(text);
}

/// _send sends one request and returns its answer when it succeeded, or
/// throws the ApiException of its error body.
Future<http.Response> _send(
  http.Client client,
  String method,
  Uri uri,
  _Body body,
  String? token,
) async {
  final request = http.Request(method, uri)..headers['Dalbang-Api'] = '1';
  if (token != null) {
    request.headers['Authorization'] = 'Bearer $token';
  }
  if (body case _Body(:final type?, :final bytes?)) {
    request.headers['Content-Type'] = type;
    request.bodyBytes = bytes;
  }
  final answer = await http.Response.fromStream(await client.send(request));
  if (answer.statusCode >= 200 && answer.statusCode < 300) {
    return answer;
  }
  try {
    throw ApiException.decode(JsonObject.decode(utf8.decode(answer.bodyBytes)));
  } on ProtocolException {
    throw ApiException(
      ErrorCode.internal,
      'the server answered ${answer.statusCode}',
    );
  }
}
