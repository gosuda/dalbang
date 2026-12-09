import 'dart:async';
import 'dart:typed_data';

import 'package:clock/clock.dart';
import 'package:dalbang/api/api.dart';
import 'package:dalbang/state/notifier.dart';
import 'package:dalbang/state/device_marks.dart';
import 'package:dalbang/ui/local_files.dart';
import 'package:shared_preferences/shared_preferences.dart';
import 'package:shared_preferences_platform_interface/in_memory_shared_preferences_async.dart';
import 'package:shared_preferences_platform_interface/shared_preferences_async_platform_interface.dart';

/// useMemoryPrefs makes the device's preferences an empty map, so read
/// marks run through their real code without a platform channel.
void useMemoryPrefs() => SharedPreferencesAsyncPlatform.instance =
    InMemorySharedPreferencesAsync.empty();

/// memoryMarks are read marks over the in-memory preferences.
DeviceMarks memoryMarks() =>
    DeviceMarks(Uri.parse('https://dalbang.test/'), SharedPreferencesAsync());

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
}

const notServed = ApiException(ErrorCode.notFound, 'not found');

/// FakeApi serves what a test puts in it and records what the screens ask.
/// Each bot has its own event stream, which a test feeds with emit.
final class FakeApi implements Api {
  var botList = <Bot>[];
  var modelList = <ModelRef>[];
  Exception? createFailure;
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
  var status = const ServerStatus(voice: true, diskNearlyFull: false);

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
  ScreenLink openScreen() {
    final link = FakeLink();
    links.add(link);
    return link;
  }

  @override
  Future<void> signOut() async {}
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
  final shown = <String, Notice>{};
  final dismissed = <String>[];

  @override
  Future<bool> enable() async => true;

  @override
  void show(Notice notice) => shown[notice.id] = notice;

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
