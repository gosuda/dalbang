import 'dart:async';

import 'package:dalbang/api/api.dart';
import 'package:dalbang/state/mcp_returns.dart';
import 'package:dalbang/state/workspace.dart';
import 'package:flutter_test/flutter_test.dart';

import '../fakes.dart';
import '../ui/mcp_test.dart' show github;

/// One tab of the web client: a workspace over an API of its own, on the
/// channel that every tab of the origin shares.
final class _Tab {
  _Tab(Stream<McpReturn>? channel) {
    api.mcpList = [github];
    workspace = Workspace(
      api: api,
      marks: memoryMarks(),
      browser: browser,
      returns: channel,
    );
    workspace.mcpSignInNotices.listen(notices.add);
  }

  final api = FakeApi();
  final browser = FakeBrowser();
  final notices = <String>[];
  late final Workspace workspace;

  /// finishes lists the finishes this tab posted.
  List<String> get finishes => [
    for (final call in api.mcpCalls)
      if (call.startsWith('finish ')) call,
  ];

  /// startSignIn is the person asking this tab to sign in to github, whose
  /// authorization server will send its return back with state.
  Future<void> startSignIn(String state) async {
    api.signInUrl = Uri.parse(
      'https://auth.example.com/authorize?state=$state',
    );
    await workspace.signInMcp(github.id);
  }
}

void main() {
  late StreamController<McpReturn> channel;

  setUp(() {
    useMemoryPrefs();
    channel = StreamController.broadcast();
  });

  tearDown(() => channel.close());

  Future<_Tab> tab() async {
    final tab = _Tab(channel.stream);
    await tab.workspace.start();
    addTearDown(tab.workspace.dispose);
    return tab;
  }

  group('readMcpReturn', () {
    test('reads the state and the handoff the landing page posts', () {
      final r = readMcpReturn('{"state":"s1","handoff":"h1"}')!;
      expect((r.state, r.handoff), ('s1', 'h1'));
    });

    test('reads no other message', () {
      for (final message in [
        'not json',
        '[]',
        '"s1"',
        '{"state":"s1"}',
        '{"handoff":"h1"}',
        '{"state":"","handoff":"h1"}',
        '{"state":"s1","handoff":""}',
        '{"state":1,"handoff":"h1"}',
        '{"state":"s1","handoff":null}',
      ]) {
        expect(readMcpReturn(message), isNull, reason: message);
      }
    });

    test('never prints the handoff', () {
      expect(const McpReturn('s1', 'h1').toString(), isNot(contains('h1')));
    });
  });

  test('the return of a sign-in this tab started finishes it, with the '
      'handoff, and the servers are read again', () async {
    final first = await tab();
    await first.startSignIn('s1');
    expect(first.browser.shown, [
      Uri.parse('https://auth.example.com/authorize?state=s1'),
    ]);

    channel.add(const McpReturn('s1', 'h1'));
    await pumpEventQueue();

    expect(first.finishes, ['finish s1 h1']);
    expect(first.notices, [
      'github is signed in, and your bots can use its tools.',
    ]);
  });

  test('a return is taken up once', () async {
    final first = await tab();
    await first.startSignIn('s1');

    channel.add(const McpReturn('s1', 'h1'));
    channel.add(const McpReturn('s1', 'h1'));
    await pumpEventQueue();

    expect(first.finishes, ['finish s1 h1']);
  });

  test("a second tab ignores another tab's return, and posts nothing the "
      'server would refuse and spend', () async {
    final first = await tab();
    final second = await tab();
    final idle = await tab();
    await first.startSignIn('s1');
    await second.startSignIn('s2');

    channel.add(const McpReturn('s1', 'h1'));
    await pumpEventQueue();

    expect(first.finishes, ['finish s1 h1']);
    expect(second.finishes, isEmpty);
    expect(idle.finishes, isEmpty);
    expect(second.notices, isEmpty);

    channel.add(const McpReturn('s2', 'h2'));
    await pumpEventQueue();

    expect(first.finishes, ['finish s1 h1']);
    expect(second.finishes, ['finish s2 h2']);
    expect(idle.finishes, isEmpty);
  });

  test('a return for a state this tab never started finishes nothing, '
      'whoever posted it', () async {
    final first = await tab();
    await first.startSignIn('s1');

    channel.add(const McpReturn('attacker', 'h1'));
    channel.add(const McpReturn('s1 ', 'h1'));
    await pumpEventQueue();

    expect(first.finishes, isEmpty);

    channel.add(const McpReturn('s1', 'h1'));
    await pumpEventQueue();

    expect(first.finishes, ['finish s1 h1']);
  });

  test('a finish the server refuses says why', () async {
    for (final (failure, said) in [
      (notServed, 'not one this account started'),
      (const ApiException(ErrorCode.expired, 'gone'), 'more than ten minutes'),
      (const ApiException(ErrorCode.unavailable, 'down'), 'did not finish'),
    ]) {
      final first = await tab();
      await first.startSignIn('s1');
      first.api.mcpFailure = failure;

      channel.add(const McpReturn('s1', 'h1'));
      await pumpEventQueue();

      expect(first.notices.single, contains(said));
    }
  });

  test(
    'the return of an X link this tab started finishes it, and an MCP '
    "sign-in's return never finishes a link, nor a link's a sign-in",
    () async {
      final first = await tab();
      first.api.xSignIn = Uri.parse(
        'https://x.com/i/oauth2/authorize?state=x1',
      );
      await first.workspace.linkX('bot-1');
      await first.startSignIn('s1');

      channel
        ..add(const McpReturn('x1', 'h1'))
        ..add(const McpReturn('x1', 'h1'))
        ..add(const McpReturn('s1', 'h2'));
      await pumpEventQueue();

      expect(first.api.channelCalls, ['linkX bot-1', 'finishX x1 h1']);
      expect(first.finishes, ['finish s1 h2']);
      expect(first.notices, [
        "Your X account @ada is linked: posts that mention this server's X "
            'account now reach your bot.',
        'github is signed in, and your bots can use its tools.',
      ]);
    },
  );

  test('an X link the server refuses says why', () async {
    for (final (failure, said) in [
      (notServed, 'not one this account started'),
      (const ApiException(ErrorCode.expired, 'gone'), 'more than ten minutes'),
      (const ApiException(ErrorCode.conflict, 'taken'), 'Another account'),
    ]) {
      final first = await tab();
      first.api
        ..xSignIn = Uri.parse('https://x.com/i/oauth2/authorize?state=x1')
        ..xLinkFailure = failure;
      await first.workspace.linkX('bot-1');

      channel.add(const McpReturn('x1', 'h1'));
      await pumpEventQueue();

      expect(first.notices.single, contains(said));
    }
  });

  test('a platform that hears no return opens no sign-in', () async {
    final deaf = _Tab(null);
    await deaf.workspace.start();
    addTearDown(deaf.workspace.dispose);

    await expectLater(deaf.startSignIn('s1'), throwsException);

    expect(deaf.browser.shown, isEmpty);
    expect(deaf.browser.windows.single.closed, isTrue);
  });

  test('a sign-in address with no state cannot be recognized, so it is '
      'not opened', () async {
    final first = await tab();
    first.api.signInUrl = Uri.parse('https://auth.example.com/authorize');

    await expectLater(
      first.workspace.signInMcp(github.id),
      throwsA(isA<ProtocolException>()),
    );

    expect(first.browser.shown, isEmpty);
    expect(first.browser.windows.single.closed, isTrue);
  });
}
