import 'dart:async';

import 'package:dalbang/api/api.dart';

/// FakeGateway records each sign-in and answers with api, or throws
/// failure.
final class FakeGateway implements Gateway {
  FakeGateway(this.api);

  final FakeApi api;
  final calls = <String>[];
  Exception? failure;

  Future<Api> _answer(String call) async {
    calls.add(call);
    if (failure case final failure?) {
      throw failure;
    }
    return api;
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

/// FakeApi serves what a test puts in it and records what the screens ask.
final class FakeApi implements Api {
  var botList = <Bot>[];
  var modelList = <ModelRef>[];
  Exception? createFailure;
  Exception? decideFailure;
  final created = <BotSettings>[];
  final posted = <String>[];
  final stopped = <String>[];
  final decisions = <String>[];
  final watched = <String>[];
  // Synchronous, so an event a test adds is on screen after one pump.
  final events = StreamController<BotEvent>(sync: true);
  final links = <FakeLink>[];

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
    return Bot(
      id: 'bot-new',
      name: settings.name,
      model: settings.model,
      status: BotStatus.active,
    );
  }

  @override
  Future<String> postMessage(String botId, String text) async {
    posted.add('$botId $text');
    return 'task-1';
  }

  @override
  Future<void> stopTask(String taskId) async => stopped.add(taskId);

  @override
  Future<void> decide(String approvalId, Verdict verdict) async {
    decisions.add('$approvalId ${verdict.wire}');
    if (decideFailure case final failure?) {
      throw failure;
    }
  }

  @override
  Stream<BotEvent> watchBot(String botId) {
    watched.add(botId);
    return events.stream;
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
