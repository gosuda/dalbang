import 'dart:async';

import 'package:dalbang/api/api.dart';
import 'package:dalbang/state/sso.dart';

import 'fakes.dart';

const ada = Account(
  id: 'acc-1',
  email: 'ada@example.com',
  name: 'Ada',
  admin: false,
);

final research = Team(
  id: 'team-1',
  name: 'Research',
  policy: const TeamPolicy(),
  createdAt: DateTime.utc(2026, 12, 10),
);

Member member(String id, String name, TeamRole role) => Member(
  accountId: id,
  email: '${name.toLowerCase()}@example.com',
  name: name,
  role: role,
  since: DateTime.utc(2026, 12, 10),
);

/// FakeTeams serves the team routes from what a test puts in it, and
/// records each change the screens ask for.
mixin FakeTeams implements TeamsApi {
  List<Bot> get botList;
  set botList(List<Bot> bots);
  List<Skill> get skillList;
  set skillList(List<Skill> skills);

  /// The skills other members published to the team.
  var teamSkillList = <Skill>[];

  /// The team's audit log, oldest first.
  var auditLog = <AuditEvent>[];

  Account account = ada;

  /// What GET /v1/teams lists, oldest first.
  var teamList = <TeamSummary>[];

  /// What GET /v1/team answers; null answers not_found.
  TeamView? teamView;
  var memberList = <Member>[];
  var teamBotList = <Bot>[];

  /// Each Team Bot's chat, by Team Bot id, which a first open creates.
  var chats = <String, Bot>{};
  final teamCalls = <String>[];

  /// The refusal of the next team change, which then fails once.
  ApiException? teamRefusal;
  final linkChallenges = <String>[];
  final ssoInputs = <SsoProviderInput>[];
  var ssoPage = Uri.parse('https://idp.example/authorize?state=s');

  Future<T> _change<T>(String call, T Function() answer) async {
    teamCalls.add(call);
    if (teamRefusal case final refusal?) {
      teamRefusal = null;
      throw refusal;
    }
    return answer();
  }

  @override
  Future<Account> me() async => account;

  @override
  Future<TeamView> team() async => teamView ?? (throw notServed);

  @override
  Future<Team> createTeam(String name, String ownerId) =>
      _change('create $name $ownerId', () {
        final team = Team(
          id: 'team-new',
          name: name,
          policy: const TeamPolicy(),
          createdAt: DateTime.utc(2026, 12, 10),
        );
        if (ownerId == account.id) {
          teamView = TeamView(
            team,
            member(ownerId, account.name, TeamRole.owner),
          );
        }
        return team;
      });

  @override
  Future<List<TeamSummary>> teams() => _change('teams', () => teamList);

  /// Moves the listed team's flag, as the server's list shows after its
  /// provider was set or removed.
  void _provide(String teamId, {required bool has}) {
    teamList = [
      for (final t in teamList)
        if (t.id == teamId)
          TeamSummary(id: t.id, name: t.name, hasSsoProvider: has)
        else
          t,
    ];
  }

  @override
  Future<Team> setPolicy(String teamId, String name, TeamPolicy policy) =>
      _change('policy $teamId $name ${policy.toJson()}', () {
        final view = teamView!;
        final team = Team(
          id: teamId,
          name: name,
          policy: policy,
          createdAt: view.team.createdAt,
        );
        teamView = TeamView(team, view.membership);
        return team;
      });

  @override
  Future<List<Member>> members(String teamId) async => memberList;

  @override
  Future<Member> setRole(String teamId, String accountId, TeamRole role) =>
      _change('role $accountId ${role.name}', () {
        final m = memberList.firstWhere((m) => m.accountId == accountId);
        final next = member(accountId, m.name, role);
        memberList = [for (final x in memberList) x == m ? next : x];
        return next;
      });

  @override
  Future<void> removeMember(String teamId, String accountId) =>
      _change('remove $accountId', () {
        memberList = [
          for (final m in memberList)
            if (m.accountId != accountId) m,
        ];
        if (accountId == teamView?.membership.accountId) {
          teamView = null;
        }
      });

  @override
  Future<Member> joinTeam(String code) => _change('join $code', () {
    final joined = member(account.id, account.name, TeamRole.member);
    teamView = TeamView(research, joined);
    memberList = [...memberList, joined];
    return joined;
  });

  @override
  Future<Invite> createInvite(InviteInput input) =>
      _change('invite ${input.toJson()}', () {
        return Invite(
          id: 'invite-1',
          code: 'code-${teamCalls.length}',
          expiresAt: DateTime.utc(2026, 12, 17),
          email: input.email.isEmpty ? null : input.email,
          teamRole: input.teamRole,
        );
      });

  @override
  Future<Bot> shareBot(String botId, {required bool shared}) =>
      _change('share $botId $shared', () {
        final bot = botList.firstWhere((b) => b.id == botId);
        final next = Bot(
          id: bot.id,
          name: bot.name,
          model: bot.model,
          status: bot.status,
          teamId: shared ? teamView!.team.id : null,
        );
        botList = [for (final b in botList) b.id == botId ? next : b];
        teamBotList = [
          for (final b in teamBotList)
            if (b.id != botId) b,
          if (shared) next,
        ];
        return next;
      });

  @override
  Future<List<Bot>> teamBots() async =>
      teamView == null ? throw notServed : teamBotList;

  @override
  Future<Bot> openTeamBotChat(String teamBotId) =>
      _change('chat $teamBotId', () {
        final made = chats[teamBotId];
        if (made != null && botList.any((b) => b.id == made.id)) {
          return made;
        }
        final teamBot = teamBotList.firstWhere(
          (b) => b.id == teamBotId,
          orElse: () => throw notServed,
        );
        final chat = Bot(
          id: 'chat-$teamBotId',
          name: teamBot.name,
          model: teamBot.model,
          status: BotStatus.active,
          teamBotId: teamBotId,
        );
        chats[teamBotId] = chat;
        botList = [...botList, chat];
        return chat;
      });

  @override
  Future<List<Skill>> teamSkills() async =>
      teamView == null ? throw notServed : teamSkillList;

  @override
  Future<Skill> publishSkill(String skillId, String teamId) =>
      _change('publish $skillId to "$teamId"', () {
        final skill = skillList.firstWhere((s) => s.id == skillId);
        final next = Skill(
          id: skill.id,
          name: skill.name,
          description: skill.description,
          instructions: skill.instructions,
          files: skill.files,
          teamId: teamId.isEmpty ? null : teamId,
        );
        skillList = [for (final s in skillList) s.id == skillId ? next : s];
        return next;
      });

  @override
  Future<List<AuditEvent>> audit(
    String teamId, {
    int after = 0,
    int limit = auditPage,
  }) async {
    teamCalls.add('audit after $after');
    return [
      for (final e in auditLog)
        if (e.seq > after) e,
    ].take(limit).toList();
  }

  @override
  Future<SsoProvider> setSso(String teamId, SsoProviderInput input) =>
      _change('sso $teamId', () {
        ssoInputs.add(input);
        _provide(teamId, has: true);
        return SsoProvider(
          teamId: teamId,
          issuer: input.issuer,
          clientId: input.clientId,
          emailDomain: input.emailDomain,
        );
      });

  @override
  Future<void> removeSso(String teamId) =>
      _change('sso removed $teamId', () => _provide(teamId, has: false));

  @override
  Future<Uri> linkSso(String challenge, SsoReturnTo returnTo) =>
      _change('link ${returnTo.name}', () {
        linkChallenges.add(challenge);
        return ssoPage;
      });
}

/// FakeSsoReturns hands the screens the returns a test sends.
final class FakeSsoReturns implements SsoReturns {
  FakeSsoReturns({this.returnTo = SsoReturnTo.web, this.first});

  @override
  final SsoReturnTo returnTo;
  final SsoResult? first;
  final _arrivals = StreamController<SsoResult>.broadcast(sync: true);

  @override
  Future<SsoResult?> opened() async => first;

  @override
  Stream<SsoResult> get arrivals => _arrivals.stream;

  void arrive(SsoResult result) => _arrivals.add(result);
}
