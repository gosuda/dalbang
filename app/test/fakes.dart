import 'dart:async';
import 'dart:convert';
import 'dart:typed_data';

import 'package:clock/clock.dart';
import 'package:dalbang/api/api.dart';
import 'package:dalbang/api/session_keep.dart';
import 'package:dalbang/state/browser.dart';
import 'package:dalbang/state/notifier.dart';
import 'package:dalbang/state/device_marks.dart';
import 'package:dalbang/ui/local_files.dart';
import 'package:dalbang/voice/devices.dart';
import 'package:shared_preferences/shared_preferences.dart';
import 'package:shared_preferences_platform_interface/in_memory_shared_preferences_async.dart';
import 'package:shared_preferences_platform_interface/shared_preferences_async_platform_interface.dart';

import 'team_fakes.dart';

/// useMemoryPrefs makes the device's preferences an empty map, so read
/// marks run through their real code without a platform channel.
void useMemoryPrefs() => SharedPreferencesAsyncPlatform.instance =
    InMemorySharedPreferencesAsync.empty();

/// memoryMarks are read marks over the in-memory preferences.
DeviceMarks memoryMarks() =>
    DeviceMarks(Uri.parse('https://dalbang.test/'), SharedPreferencesAsync());

/// MemoryKeep is a SessionKeep in memory, for a test to look into.
final class MemoryKeep implements SessionKeep {
  MemoryKeep([this.kept]);

  KeptSession? kept;

  /// While set, a save completes only once it does, as a slow keychain
  /// would.
  Future<void>? saving;

  @override
  Future<KeptSession?> read() async => kept;

  @override
  Future<void> save(KeptSession session) async {
    await saving;
    kept = session;
  }

  @override
  Future<void> forget() async => kept = null;
}

/// FakeGateway records each sign-in and answers with api, or throws
/// failure.
final class FakeGateway implements Gateway {
  FakeGateway(this.api);

  final FakeApi api;
  final calls = <String>[];
  Exception? failure;

  /// What GET /v1/server answers.
  var claimed = true;

  Future<Api> _answer(String call) async {
    calls.add(call);
    if (failure case final failure?) {
      throw failure;
    }
    return api;
  }

  @override
  Future<bool> setupClaimed(Uri server) async {
    calls.add('setupClaimed $server');
    return claimed;
  }

  @override
  Future<Api> signIn(
    Uri server, {
    required String email,
    required String password,
  }) => _answer('signIn $server $email $password');

  @override
  Future<Api> setUp(
    Uri server, {
    required String token,
    required String email,
    required String name,
    required String password,
  }) => _answer('setUp $server $token $email $name $password');

  @override
  Future<Api> acceptInvite(
    Uri server, {
    required String code,
    required String email,
    required String name,
    required String password,
  }) => _answer('acceptInvite $server $code $email $name $password');

  /// The provider's page an organisation's sign-in starts at.
  var ssoPage = Uri.parse('https://idp.example/authorize?state=s');

  /// The challenges each organisation sign-in started with, and the
  /// verifiers each exchange sent.
  final challenges = <String>[];
  final verifiers = <String>[];

  @override
  Future<Uri> startSso(
    Uri server, {
    required String email,
    required String challenge,
    required SsoReturnTo returnTo,
  }) async {
    calls.add('startSso $server $email ${returnTo.name}');
    challenges.add(challenge);
    if (failure case final failure?) {
      throw failure;
    }
    return ssoPage;
  }

  @override
  Future<Api> exchangeSso(
    Uri server, {
    required String code,
    required String verifier,
  }) {
    verifiers.add(verifier);
    return _answer('exchangeSso $server $code');
  }

  @override
  Future<Api> exchangeAppCode(Uri server, AppCode code) => _answer(
    'exchangeAppCode $server ${code.code} ${code.verifier} ${code.redirect}',
  );

  /// The address confirmEmail confirms.
  var confirmedEmail = 'ada@example.com';

  @override
  Future<String> confirmEmail(Uri server, String token) async {
    calls.add('confirmEmail $server $token');
    if (failure case final failure?) {
      throw failure;
    }
    return confirmedEmail;
  }
}

const notServed = ApiException(ErrorCode.notFound, 'not found');

/// FakeApi serves what a test puts in it and records what the screens ask.
/// Each bot has its own event stream, which a test feeds with emit.
final class FakeApi with FakeTeams implements Api {
  @override
  var botList = <Bot>[];
  var modelList = <ModelRef>[];
  Exception? createFailure;

  /// What acknowledgeAttention throws, if anything.
  Exception? acknowledgeFailure;
  Exception? decideFailure;
  Exception? formFailure;
  final created = <BotSettings>[];
  final posted = <String>[];
  final stopped = <String>[];
  final decisions = <String>[];
  final decided = <Decision>[];
  final watched = <String>[];
  final links = <FakeLink>[];

  ComputerStatus computerStatus = const ComputerStatus(ComputerState.ready);
  Exception? computerFailure;
  final computerCalls = <String>[];

  /// What wake and recover answer; null answers the current status.
  Completer<ComputerStatus>? change;

  /// What GET /v1/server/status answers.
  var status = const ServerStatus(
    voice: VoiceSupport.pipeline,
    diskNearlyFull: false,
  );

  /// What GET /v1/usage answers, unless usageFailure is set.
  var usageAnswer = Usage(
    from: DateTime.utc(2026, 12),
    to: DateTime.utc(2027),
    input: 0,
    cachedInput: 0,
    output: 0,
    budget: 0,
    reached: false,
  );
  Exception? usageFailure;

  var ruleList = <Rule>[];
  final ruleCalls = <String>[];
  Exception? ruleFailure;

  var items = <VaultItem>[];
  final vaultInputs = <VaultItemInput>[];
  final vaultCalls = <String>[];
  Exception? vaultFailure;
  final answers = <String, FormAnswer>{};
  final declined = <String>[];

  /// Each bot's memory entries, by bot id.
  var memoryEntries = <String, List<MemoryEntry>>{};

  /// While set, a memory read answers what it read only once the gate
  /// completes, as a slow server would.
  Completer<void>? memoryGate;
  final memoryCalls = <String>[];

  /// Each bot's routines, by bot id, and each routine's runs.
  var routineList = <String, List<Routine>>{};
  var runList = <String, List<RoutineRun>>{};
  final routineCalls = <String>[];
  final routineInputs = <RoutineInput>[];

  /// The keys the next create or update of a routine answers.
  var nextKeys = <WebhookKey>[];
  Exception? routineFailure;

  @override
  var skillList = <Skill>[];
  final skillCalls = <String>[];
  final skillInputs = <SkillInput>[];

  var mcpList = <McpServer>[];
  final mcpCalls = <String>[];
  final mcpInputs = <McpServerInput>[];
  Exception? mcpFailure;

  /// What the next create, update or connect of an MCP server answers as
  /// its sign-in.
  Uri? signInUrl;

  /// Each answer to an MCP question: its id, action and content as JSON.
  final mcpAnswers = <String>[];

  var channelList = <Channel>[];

  /// Each channel call: its verb, the channel or bot id, and for a create
  /// or update the spec's kind.
  final channelCalls = <String>[];
  final channelInputs = <ChannelInput>[];

  /// The problem a Test answers for each channel id; a channel absent
  /// from it tests ready.
  var testProblems = <String, ChannelProblem>{};

  /// What an X link answers as X's sign-in.
  Uri? xSignIn;

  /// The attentions acknowledged, in order.
  final acknowledged = <String>[];

  /// The push subscriptions posted, each as its JSON.
  final pushSubscriptions = <Map<String, Object?>>[];

  /// The app sign-in codes made, each as its redirect and challenge.
  final appCodes = <String>[];

  /// What starting an X link throws before the server is asked, as a gateway
  /// that cannot finish one does, if anything.
  Exception? xLinkRefusal;

  /// What finishing an X link throws, if anything; else it answers the X
  /// channel of xLinked.
  Exception? xLinkFailure;
  var xLinked = const XAccount(userId: '2244994945', username: 'ada');

  var pageList = <PublishedPage>[];
  final pageDocs = <String, String>{};
  final pageCalls = <String>[];

  /// What a transcription answers, as the words of every recording; and
  /// what the speech routes fail with instead, while set.
  var transcript = '';
  Exception? speechFailure;

  /// Each recording sent: the route, then its length in bytes.
  final recordings = <String>[];

  /// Each voice socket the client opened.
  final voiceLinks = <FakeVoiceLink>[];

  var dirs = <String, List<FileEntry>>{};
  var contents = <String, Uint8List>{};
  final uploads = <String, Uint8List>{};
  Object? filesFailure;

  // Synchronous, so an event a test adds is on screen after one pump.
  final _streams = <String, StreamController<BotEvent>>{};
  final _seq = <String, int>{};

  /// The stream of botId's events that the current watch reads.
  StreamController<BotEvent> stream(String botId) =>
      _streams.putIfAbsent(botId, () => StreamController(sync: true));

  /// emit sends payload on botId's stream as its next event, committed
  /// now; or as event seq committed at time, which a reconnect replays.
  void emit(String botId, EventPayload payload, {int? seq, DateTime? time}) {
    final next = _seq[botId] = seq ?? (_seq[botId] ?? 0) + 1;
    stream(botId).add(BotEvent(next, time ?? clock.now(), payload));
  }

  @override
  Future<List<ModelRef>> models() async => modelList;

  @override
  Future<List<Bot>> bots() async => botList;

  @override
  Future<Bot> createBot(BotSettings settings) async {
    if (createFailure case final failure?) {
      throw failure;
    }
    created.add(settings);
    final bot = Bot(
      id: 'bot-new',
      name: settings.name,
      model: settings.model,
      status: BotStatus.active,
    );
    botList = [...botList, bot];
    return bot;
  }

  @override
  Future<String> postMessage(String botId, String text) async {
    posted.add('$botId $text');
    return 'task-1';
  }

  @override
  Future<void> stopTask(String taskId) async => stopped.add(taskId);

  @override
  Future<void> decide(String approvalId, Decision decision) async {
    decisions.add('$approvalId ${decision.toJson()['verdict']}');
    decided.add(decision);
    if (decideFailure case final failure?) {
      throw failure;
    }
  }

  @override
  Stream<BotEvent> watchBot(String botId) {
    // A test that opens the shell again watches a fresh stream.
    if (watched.contains(botId)) {
      _streams[botId] = StreamController(sync: true);
    }
    watched.add(botId);
    return stream(botId).stream;
  }

  @override
  Future<ComputerStatus> computer() async {
    computerCalls.add('status');
    if (computerFailure case final failure?) {
      throw failure;
    }
    return computerStatus;
  }

  @override
  Future<ComputerStatus> wake() async {
    computerCalls.add('wake');
    return change?.future ?? computerStatus;
  }

  @override
  Future<ComputerStatus> recover() async {
    computerCalls.add('recover');
    return change?.future ?? computerStatus;
  }

  @override
  Future<ServerStatus> serverStatus() async => status;

  /// What GET /v1/me throws instead of answering account, if anything.
  Exception? accountFailure;

  /// What changeEmail and sendEmailConfirmation throw, if anything.
  Exception? changeFailure;
  Exception? confirmationFailure;

  /// What the screens asked of the email calls, with what they sent.
  final emailCalls = <String>[];

  @override
  Future<Account> me() async {
    if (accountFailure case final failure?) {
      throw failure;
    }
    return account;
  }

  /// changeEmail changes the address as the server does: the new one is
  /// unconfirmed, so a status that said available says unconfirmed.
  @override
  Future<Account> changeEmail(String email, String password) async {
    emailCalls.add('changeEmail $email $password');
    if (changeFailure case final failure?) {
      throw failure;
    }
    status = ServerStatus(
      voice: status.voice,
      diskNearlyFull: status.diskNearlyFull,
      pushKey: status.pushKey,
      email: status.email == EmailState.available
          ? EmailState.unconfirmed
          : status.email,
    );
    return account = Account(
      id: account.id,
      email: email,
      name: account.name,
      admin: account.admin,
    );
  }

  @override
  Future<void> sendEmailConfirmation() async {
    emailCalls.add('sendEmailConfirmation');
    if (confirmationFailure case final failure?) {
      throw failure;
    }
  }

  @override
  Future<Usage> usage() async {
    if (usageFailure case final failure?) {
      throw failure;
    }
    return usageAnswer;
  }

  @override
  Future<List<Rule>> rules() async {
    if (ruleFailure case final failure?) {
      throw failure;
    }
    return ruleList;
  }

  @override
  Future<Rule> createRule(RuleKind kind, RuleScope scope) async {
    ruleCalls.add('create ${kind.wire} ${scope.toJson()}');
    final rule = Rule(id: 'rule-${ruleList.length}', kind: kind, scope: scope);
    ruleList = [...ruleList, rule];
    return rule;
  }

  @override
  Future<Rule> updateRule(String id, RuleKind kind, RuleScope scope) async {
    ruleCalls.add('update $id ${kind.wire} ${scope.toJson()}');
    final rule = Rule(id: id, kind: kind, scope: scope);
    ruleList = [for (final r in ruleList) r.id == id ? rule : r];
    return rule;
  }

  @override
  Future<void> deleteRule(String id) async {
    ruleCalls.add('delete $id');
    ruleList = [
      for (final r in ruleList)
        if (r.id != id) r,
    ];
  }

  @override
  Future<List<VaultItem>> vaultItems() async {
    if (vaultFailure case final failure?) {
      throw failure;
    }
    return items;
  }

  @override
  Future<VaultItem> createVaultItem(VaultItemInput input) async {
    vaultCalls.add('create ${input.name}');
    vaultInputs.add(input);
    if (vaultFailure case final failure?) {
      throw failure;
    }
    final item = VaultItem(
      id: 'item-${items.length}',
      name: input.name,
      kind: input.kind,
      origins: input.origins,
    );
    items = [...items, item];
    return item;
  }

  @override
  Future<VaultItem> updateVaultItem(String id, VaultItemInput input) async {
    vaultCalls.add('update $id');
    vaultInputs.add(input);
    return items.firstWhere((i) => i.id == id);
  }

  @override
  Future<void> deleteVaultItem(String id) async {
    vaultCalls.add('delete $id');
    items = [
      for (final i in items)
        if (i.id != id) i,
    ];
  }

  @override
  Future<VaultItem> answerForm(String formId, FormAnswer answer) async {
    if (formFailure case final failure?) {
      throw failure;
    }
    answers[formId] = answer;
    return VaultItem(id: 'item-form', name: formId, kind: VaultKind.login);
  }

  @override
  Future<void> declineForm(String formId) async {
    if (formFailure case final failure?) {
      throw failure;
    }
    declined.add(formId);
  }

  @override
  Future<List<FileEntry>> listFiles(String dir) async {
    if (filesFailure case final failure?) {
      throw failure;
    }
    return dirs[dir] ?? (throw notServed);
  }

  @override
  Future<Uint8List> download(String path) async =>
      contents[path] ?? (throw notServed);

  @override
  Future<FileEntry> upload(String path, Uint8List bytes) async {
    uploads[path] = bytes;
    return FileEntry(
      path: path,
      kind: FileKind.file,
      size: bytes.length,
      modTime: DateTime.utc(2026, 12, 9),
    );
  }

  @override
  Future<List<MemoryEntry>> memory(String botId) async {
    final read = memoryEntries[botId] ?? const [];
    await memoryGate?.future;
    return read;
  }

  MemoryEntry _replaceEntry(String id, MemoryEntry Function(MemoryEntry) f) {
    for (final MapEntry(key: bot, value: entries) in memoryEntries.entries) {
      for (final (i, e) in entries.indexed) {
        if (e.id == id) {
          final next = f(e);
          memoryEntries[bot] = [...entries]..[i] = next;
          return next;
        }
      }
    }
    throw notServed;
  }

  @override
  Future<MemoryEntry> updateMemory(String id, MemoryInput input) async {
    memoryCalls.add('update $id ${input.kind.wire} ${input.text}');
    return _replaceEntry(
      id,
      (e) => MemoryEntry(
        id: e.id,
        botId: e.botId,
        kind: input.kind,
        text: input.text,
        source: e.source,
        proposedBy: e.proposedBy,
        state: e.state,
      ),
    );
  }

  @override
  Future<MemoryEntry> decideMemory(String id, MemoryVerdict verdict) async {
    memoryCalls.add('decide $id ${verdict.name}');
    return _replaceEntry(id, (e) {
      if (e.state != MemoryState.pending) {
        throw const ApiException(ErrorCode.conflict, 'decided already');
      }
      return MemoryEntry(
        id: e.id,
        botId: e.botId,
        kind: e.kind,
        text: e.text,
        source: e.source,
        proposedBy: e.proposedBy,
        state: verdict == MemoryVerdict.approve
            ? MemoryState.active
            : MemoryState.rejected,
        untrusted: e.untrusted,
      );
    });
  }

  @override
  Future<void> deleteMemory(String id) async {
    memoryCalls.add('delete $id');
    memoryEntries = {
      for (final MapEntry(:key, :value) in memoryEntries.entries)
        key: [
          for (final e in value)
            if (e.id != id) e,
        ],
    };
  }

  @override
  Future<List<Routine>> routines(String botId) async =>
      routineList[botId] ?? const [];

  /// _saveRoutine answers input as routine id of botId, with nextKeys, and
  /// gives each new trigger an id.
  RoutineSaved _saveRoutine(String botId, String id, RoutineInput input) {
    routineInputs.add(input);
    if (routineFailure case final failure?) {
      throw failure;
    }
    var n = 0;
    final routine = Routine(
      id: id,
      botId: botId,
      name: input.name,
      instructions: input.instructions,
      pausedBy: input.paused ? PauseCause.owner : null,
      triggers: [
        for (final t in input.triggers)
          Trigger(
            id: t.id ?? 'trigger-new-${n++}',
            spec: t.spec,
            endpoint: t.spec is WebhookSpec
                ? '/v1/hooks/${t.id ?? 'trigger-new-${n - 1}'}'
                : null,
          ),
      ],
    );
    routineList[botId] = [
      for (final r in routineList[botId] ?? const <Routine>[])
        if (r.id != id) r,
      routine,
    ];
    final keys = nextKeys;
    nextKeys = [];
    return RoutineSaved(routine, keys);
  }

  @override
  Future<RoutineSaved> createRoutine(String botId, RoutineInput input) async {
    routineCalls.add('create ${input.name}');
    return _saveRoutine(botId, 'routine-new', input);
  }

  @override
  Future<RoutineSaved> updateRoutine(String id, RoutineInput input) async {
    routineCalls.add('update $id');
    final botId = routineList.entries
        .firstWhere((e) => e.value.any((r) => r.id == id))
        .key;
    return _saveRoutine(botId, id, input);
  }

  @override
  Future<void> deleteRoutine(String id) async {
    routineCalls.add('delete $id');
    routineList = {
      for (final MapEntry(:key, :value) in routineList.entries)
        key: [
          for (final r in value)
            if (r.id != id) r,
        ],
    };
  }

  @override
  Future<RoutineRun> testRoutine(String id) async {
    routineCalls.add('test $id');
    if (routineFailure case final failure?) {
      throw failure;
    }
    return RoutineRun(
      id: 'run-test',
      routineId: id,
      startedAt: clock.now().toUtc(),
      outcome: const RunRunning(),
    );
  }

  @override
  Future<List<RoutineRun>> runs(String routineId, {int limit = 20}) async =>
      runList[routineId] ?? const [];

  @override
  Future<List<Skill>> skills() async => skillList;

  @override
  Future<Skill> skill(String id) async =>
      skillList.firstWhere((s) => s.id == id, orElse: () => throw notServed);

  Skill _saveSkill(String id, SkillInput input) {
    skillInputs.add(input);
    final skill = Skill(
      id: id,
      name: input.name,
      description: input.description,
      instructions: input.instructions,
      files: [
        for (final (path, content) in input.files)
          SkillFile(path, bytes: content.length, content: content),
      ],
    );
    skillList = [
      for (final s in skillList)
        if (s.id != id) s,
      skill,
    ];
    return skill;
  }

  @override
  Future<Skill> createSkill(SkillInput input) async {
    skillCalls.add('create ${input.name}');
    return _saveSkill('skill-new', input);
  }

  @override
  Future<Skill> updateSkill(String id, SkillInput input) async {
    skillCalls.add('update $id');
    return _saveSkill(id, input);
  }

  @override
  Future<void> deleteSkill(String id) async {
    skillCalls.add('delete $id');
    skillList = [
      for (final s in skillList)
        if (s.id != id) s,
    ];
  }

  @override
  Future<List<McpServer>> mcpServers() async {
    if (mcpFailure case final failure?) {
      throw failure;
    }
    return mcpList;
  }

  McpConnection _saveMcp(String id, McpServerInput input) {
    mcpInputs.add(input);
    final server = McpServer(
      id: id,
      name: input.name,
      transport: input.transport,
      auth: input.auth,
      enabled: input.enabled,
      state: signInUrl == null ? McpState.ready : McpState.needsSignIn,
    );
    mcpList = [
      for (final s in mcpList)
        if (s.id != id) s,
      server,
    ];
    return McpConnection(server, signInUrl: signInUrl);
  }

  @override
  Future<McpConnection> createMcpServer(McpServerInput input) async {
    mcpCalls.add('create ${input.name}');
    return _saveMcp('mcp-new', input);
  }

  @override
  Future<McpConnection> updateMcpServer(String id, McpServerInput input) async {
    mcpCalls.add('update $id');
    return _saveMcp(id, input);
  }

  @override
  Future<void> deleteMcpServer(String id) async {
    mcpCalls.add('delete $id');
    mcpList = [
      for (final s in mcpList)
        if (s.id != id) s,
    ];
  }

  @override
  Future<McpConnection> connectMcpServer(String id) async {
    mcpCalls.add('connect $id');
    return McpConnection(
      mcpList.firstWhere((s) => s.id == id, orElse: () => throw notServed),
      signInUrl: signInUrl,
    );
  }

  @override
  Future<McpServer> finishMcpSignIn(String state, String handoff) async {
    mcpCalls.add('finish $state $handoff');
    if (mcpFailure case final failure?) {
      throw failure;
    }
    return mcpList.isEmpty ? throw notServed : mcpList.first;
  }

  @override
  Future<void> answerMcpElicitation(
    String id,
    McpAnswerAction action, {
    Map<String, Object?>? content,
  }) async {
    mcpAnswers.add(
      '$id ${action.name}${content == null ? '' : ' ${jsonEncode(content)}'}',
    );
  }

  /// While set, a read of the channels answers what it read only once the
  /// gate completes, as a slow server would.
  Completer<void>? channelGate;

  @override
  Future<List<Channel>> channels() async {
    final read = channelList;
    await channelGate?.future;
    return read;
  }

  Channel _saveChannel(String id, String botId, ChannelInput input) {
    channelInputs.add(input);
    final channel = Channel(
      id: id,
      botId: botId,
      spec: input.spec,
      enabled: input.enabled,
      state: ChannelState.ready,
    );
    channelList = [
      for (final c in channelList)
        if (c.id != id) c,
      channel,
    ];
    return channel;
  }

  @override
  Future<Channel> createChannel(String botId, ChannelInput input) async {
    channelCalls.add('create $botId ${input.spec.kind.name}');
    return _saveChannel('ch-new', botId, input);
  }

  @override
  Future<Channel> updateChannel(String id, ChannelInput input) async {
    channelCalls.add('update $id ${input.spec.kind.name}');
    final old = channelList.firstWhere(
      (c) => c.id == id,
      orElse: () => throw notServed,
    );
    return _saveChannel(id, old.botId, input);
  }

  @override
  Future<void> deleteChannel(String id) async {
    channelCalls.add('delete $id');
    channelList = [
      for (final c in channelList)
        if (c.id != id) c,
    ];
  }

  @override
  Future<Channel> testChannel(String id) async {
    channelCalls.add('test $id');
    final problem = testProblems[id];
    final tested = channelList
        .firstWhere((c) => c.id == id, orElse: () => throw notServed)
        .withState(
          problem == null ? ChannelState.ready : ChannelState.failed,
          problem,
        );
    channelList = [for (final c in channelList) c.id == id ? tested : c];
    return tested;
  }

  @override
  Future<Uri> linkX(String botId) async {
    if (xLinkRefusal case final refusal?) {
      throw refusal;
    }
    channelCalls.add('linkX $botId');
    return xSignIn ?? (throw notServed);
  }

  @override
  Future<Channel> finishXLink(String state, String handoff) async {
    channelCalls.add('finishX $state $handoff');
    if (xLinkFailure case final failure?) {
      throw failure;
    }
    return Channel(
      id: 'ch-x',
      botId: 'bot-1',
      spec: xLinked,
      enabled: true,
      state: ChannelState.ready,
    );
  }

  @override
  Uri teamsEndpoint(String channelId) =>
      Uri.parse('https://dalbang.test/v1/channels/$channelId/teams/activities');

  @override
  Future<List<PublishedPage>> pages() async => pageList;

  @override
  Future<void> deletePage(String id) async {
    pageCalls.add('delete $id');
    pageList = [
      for (final p in pageList)
        if (p.id != id) p,
    ];
  }

  @override
  Future<String> pageDocument(String id) async =>
      pageDocs[id] ?? (throw notServed);

  @override
  Uri pageAddress(String id) => Uri.parse('https://dalbang.test/p/$id');

  @override
  ScreenLink openScreen() {
    final link = FakeLink();
    links.add(link);
    return link;
  }

  @override
  Future<String> transcribe(Uint8List recording) async {
    recordings.add('transcribe ${recording.length}');
    if (speechFailure case final failure?) {
      throw failure;
    }
    return transcript;
  }

  @override
  Future<VoiceMemo> postVoiceMemo(String botId, Uint8List recording) async {
    recordings.add('memo $botId ${recording.length}');
    if (speechFailure case final failure?) {
      throw failure;
    }
    return VoiceMemo('task-1', transcript);
  }

  @override
  VoiceLink openVoice(String botId, VoiceMode mode) {
    final link = FakeVoiceLink(botId, mode);
    voiceLinks.add(link);
    return link;
  }

  @override
  Future<void> acknowledgeAttention(String id) async {
    if (acknowledgeFailure case final failure?) {
      throw failure;
    }
    acknowledged.add(id);
  }

  @override
  Future<void> subscribePush(PushSubscriptionInput subscription) async =>
      pushSubscriptions.add(subscription.toJson());

  @override
  Future<String> createAppCode(AppRedirect redirect, String challenge) async {
    appCodes.add('$redirect $challenge');
    return 'code-${appCodes.length}';
  }

  /// Whether the session was signed out.
  var signedOut = false;

  @override
  Future<void> signOut() async => signedOut = true;

  /// Whether the session was discarded.
  var discarded = false;

  @override
  Future<void> discard() async => discarded = true;
}

/// FakeVoiceLink is a voice socket whose server a test plays: each message
/// it says is the wire's, a JSON object or audio bytes, which the real
/// frame reader decodes. It keeps what the client sent, as JSON and audio.
final class FakeVoiceLink implements VoiceLink {
  FakeVoiceLink(this.botId, this.mode);

  final String botId;
  final VoiceMode mode;
  final _reader = VoiceFrameReader();
  final _server = StreamController<VoiceFrame>(sync: true);
  final sent = <Map<String, Object?>>[];
  final audio = <Uint8List>[];
  var closed = false;

  /// What close waits for before it returns, while set.
  Completer<void>? closing;

  /// say sends message as the server would: a JSON object, or the bytes of
  /// a binary frame. A message the reader refuses ends the stream with its
  /// error, as the socket does.
  void say(Object message) {
    try {
      _server.add(
        _reader.read(
          message is Map<String, Object?> ? jsonEncode(message) : message,
        ),
      );
    } on ProtocolException catch (e) {
      _server.addError(e);
    }
  }

  /// hangUp closes the socket from the server's side. The client sees it
  /// as the end of its frames, so it does not wait for the client.
  void hangUp() => unawaited(_server.close());

  /// The types of the JSON messages the client sent, in order.
  List<Object?> get sentTypes => [for (final m in sent) m['type']];

  @override
  Stream<VoiceFrame> get frames => _server.stream;

  @override
  void sendAudio(Uint8List audio) {
    if (!closed) {
      this.audio.add(audio);
    }
  }

  @override
  void send(VoiceMessage message) {
    if (!closed) {
      sent.add(message.toJson());
    }
  }

  @override
  Future<void> close() async {
    closed = true;
    await closing?.future;
  }
}

/// FakeVoice makes the microphones and players of a test, and keeps each
/// it made.
final class FakeVoice {
  final microphones = <FakeMicrophone>[];
  final players = <FakePlayer>[];

  /// What the next microphone's listen fails with, while set.
  Exception? microphoneFailure;

  /// What each microphone's listen waits for before it starts, while set.
  Completer<void>? microphoneStartup;

  /// What each microphone's stop waits for before it returns, while set.
  Completer<void>? microphoneStopping;

  VoiceDevices get devices => VoiceDevices(
    microphone: () {
      final microphone = FakeMicrophone(
        microphoneFailure,
        microphoneStartup,
        microphoneStopping,
      );
      microphones.add(microphone);
      return microphone;
    },
    player: () {
      final player = FakePlayer();
      players.add(player);
      return player;
    },
  );
}

/// FakeMicrophone gives what a test says into it.
final class FakeMicrophone implements Microphone {
  FakeMicrophone(this._failure, this._startup, this._stopping);

  final Exception? _failure;
  final Completer<void>? _startup;
  final Completer<void>? _stopping;
  final _audio = StreamController<Uint8List>(sync: true);
  var listening = false;
  var disposed = false;

  void say(Uint8List chunk) => _audio.add(chunk);

  @override
  Future<Stream<Uint8List>> listen() async {
    await _startup?.future;
    if (_failure case final failure?) {
      throw failure;
    }
    listening = true;
    return _audio.stream;
  }

  /// stop ends the recording. As record's stop does, it returns before
  /// the audio stream ends, which the listener sees as its done event.
  @override
  Future<void> stop() async {
    await _stopping?.future;
    listening = false;
    unawaited(_audio.close());
  }

  @override
  Future<void> dispose() async => disposed = true;
}

/// FakePlayer keeps each reply it played.
final class FakePlayer implements ReplyPlayer {
  final replies = <FakeReply>[];
  var prepared = false;

  @override
  Future<void> prepare() async => prepared = true;

  @override
  Future<PlayingReply> open() async {
    final reply = FakeReply();
    replies.add(reply);
    return reply;
  }
}

/// FakeReply is a reply whose player's position a test sets.
final class FakeReply implements PlayingReply {
  var bytes = 0;
  var ended = false;
  var stopped = false;

  /// What the player says its position is.
  var at = Duration.zero;
  final _done = Completer<void>();

  /// playOut plays the reply to its end, where the player is past all the
  /// audio it was given.
  void playOut() {
    at = Pcm.duration(bytes);
    _done.complete();
  }

  @override
  void add(Uint8List audio) => bytes += audio.length;

  @override
  void end() => ended = true;

  @override
  Future<void> get done => _done.future;

  @override
  Duration get position => at;

  @override
  Future<void> stop() async {
    stopped = true;
    if (!_done.isCompleted) {
      _done.complete();
    }
  }
}

/// FakeLink is a screen socket whose frames a test sends.
final class FakeLink implements ScreenLink {
  final server = StreamController<ScreenFrame>(sync: true);
  final sent = <Map<String, Object?>>[];
  var closed = false;

  @override
  Stream<ScreenFrame> get frames => server.stream;

  @override
  void send(ScreenMessage message) => sent.add(message.toJson());

  @override
  Future<void> close() async => closed = true;
}

/// FakeNotifier keeps the notices on show, by id.
final class FakeNotifier implements Notifier {
  FakeNotifier({this.webPush});

  final shown = <String, Notice>{};
  final dismissed = <String>[];

  /// Every notice shown, replacements included, by id, in order.
  final shownIds = <String>[];

  @override
  final openings = Openings();

  @override
  final FakeWebPush? webPush;

  @override
  Future<bool> enable() async => true;

  @override
  void show(Notice notice) {
    shown[notice.id] = notice;
    shownIds.add(notice.id);
  }

  @override
  void dismiss(String id) {
    dismissed.add(id);
    shown.remove(id);
  }

  /// The notices on show, each as its title and body.
  List<String> get texts => [
    for (final n in shown.values)
      n.body.isEmpty ? n.title : '${n.title}: ${n.body}',
  ];
}

/// FakeWebPush is a browser's push subscription: subscribe gives one when
/// the person allows, with a fresh endpoint and keys.
final class FakeWebPush implements WebPush {
  PushSubscriptionInput? subscription;

  /// Whether the person allows notifications when asked.
  var allows = true;

  /// The keys subscribe was called with.
  final keys = <String>[];

  @override
  Future<PushSubscriptionInput?> current() async => subscription;

  @override
  Future<PushSubscriptionInput?> subscribe(String pushKey) async {
    keys.add(pushKey);
    if (allows) {
      subscription = PushSubscriptionInput(
        endpoint: Uri.parse('https://push.example/${keys.length}'),
        p256dh: 'p256dh-${keys.length}',
        auth: 'auth-${keys.length}',
      );
    }
    return subscription;
  }

  @override
  Future<void> unsubscribe() async => subscription = null;
}

/// FakeLocalFiles answers a pick with picked and keeps what is saved, or
/// throws saveFailure.
final class FakeLocalFiles implements LocalFiles {
  PickedFile? picked;
  final saved = <String, Uint8List>{};
  Object? saveFailure;

  @override
  Future<PickedFile?> pick() async => picked;

  @override
  Future<bool> save(String name, Uint8List bytes) async {
    if (saveFailure case final failure?) {
      throw failure;
    }
    saved[name] = bytes;
    return true;
  }
}

/// FakeBrowser records the windows the app opens and what each shows.
final class FakeBrowser implements Browser {
  final windows = <FakeWindow>[];

  /// The addresses every window showed, in order.
  List<Uri> get shown => [for (final w in windows) ?w.url];

  @override
  BrowserWindow open() {
    final window = FakeWindow();
    windows.add(window);
    return window;
  }
}

final class FakeWindow implements BrowserWindow {
  Uri? url;
  var closed = false;

  @override
  Future<void> show(Uri url) async => this.url = url;

  @override
  void close() => closed = true;
}
