import 'dart:async';
import 'dart:convert';

import 'package:dalbang/api/api.dart';
import 'package:dalbang/state/mcp_returns.dart';
import 'package:dalbang/state/mcp_starts.dart';
import 'package:dalbang/state/workspace.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:shared_preferences/shared_preferences.dart';

import '../fakes.dart';
import '../ui/mcp_test.dart' show github;

/// One tab of the web client, or one process of a native app: a workspace
/// over an API of its own, on the returns that reach the device.
final class _Tab {
  _Tab(Stream<McpReturn> channel, {McpStarts? starts, McpStarts? xStarts}) {
    api.mcpList = [github];
    workspace = Workspace(
      api: api,
      marks: memoryMarks(),
      browser: browser,
      returns: channel,
      starts: starts,
      xStarts: xStarts,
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
      final r = readMcpReturn(
        '{"state":"s1","handoff":"h1"}',
        McpReturnKind.mcpSignIn,
      )!;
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
        expect(
          readMcpReturn(message, McpReturnKind.mcpSignIn),
          isNull,
          reason: message,
        );
      }
    });

    test('never prints the handoff', () {
      expect(
        const McpReturn.mcpSignIn('s1', 'h1').toString(),
        isNot(contains('h1')),
      );
    });
  });

  test('the return of a sign-in this tab started finishes it, with the '
      'handoff, and the servers are read again', () async {
    final first = await tab();
    await first.startSignIn('s1');
    expect(first.browser.shown, [
      Uri.parse('https://auth.example.com/authorize?state=s1'),
    ]);

    channel.add(const McpReturn.mcpSignIn('s1', 'h1'));
    await pumpEventQueue();

    expect(first.finishes, ['finish s1 h1']);
    expect(first.notices, [
      'github is signed in, and your bots can use its tools.',
    ]);
  });

  test('a return is taken up once', () async {
    final first = await tab();
    await first.startSignIn('s1');

    channel.add(const McpReturn.mcpSignIn('s1', 'h1'));
    channel.add(const McpReturn.mcpSignIn('s1', 'h1'));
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

    channel.add(const McpReturn.mcpSignIn('s1', 'h1'));
    await pumpEventQueue();

    expect(first.finishes, ['finish s1 h1']);
    expect(second.finishes, isEmpty);
    expect(idle.finishes, isEmpty);
    expect(second.notices, isEmpty);

    channel.add(const McpReturn.mcpSignIn('s2', 'h2'));
    await pumpEventQueue();

    expect(first.finishes, ['finish s1 h1']);
    expect(second.finishes, ['finish s2 h2']);
    expect(idle.finishes, isEmpty);
  });

  test('a return for a state this tab never started finishes nothing, '
      'whoever posted it', () async {
    final first = await tab();
    await first.startSignIn('s1');

    channel.add(const McpReturn.mcpSignIn('attacker', 'h1'));
    channel.add(const McpReturn.mcpSignIn('s1 ', 'h1'));
    await pumpEventQueue();

    expect(first.finishes, isEmpty);

    channel.add(const McpReturn.mcpSignIn('s1', 'h1'));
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

      channel.add(const McpReturn.mcpSignIn('s1', 'h1'));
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
        ..add(const McpReturn.xLink('x1', 'h1'))
        ..add(const McpReturn.xLink('x1', 'h1'))
        ..add(const McpReturn.mcpSignIn('s1', 'h2'));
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

      channel.add(const McpReturn.xLink('x1', 'h1'));
      await pumpEventQueue();

      expect(first.notices.single, contains(said));
    }
  });

  group('on a native build, whose returns are links', () {
    late StreamController<Uri> links;

    setUp(() => links = StreamController<Uri>.broadcast());
    tearDown(() => links.close());

    Uri link(String state, String handoff) =>
        Uri.parse('dalbang://mcp-sign-in#state=$state&handoff=$handoff');
    Uri xLink(String state, String handoff) =>
        Uri.parse('dalbang://x-link#state=$state&handoff=$handoff');

    test('a sign-in opens in the browser, and the link that returns it '
        'finishes it', () async {
      final first = _Tab(
        LinkMcpReturns(() async => null, links.stream).returns,
        starts: StoredMcpStarts(),
      );
      await first.workspace.start();
      addTearDown(first.workspace.dispose);

      await first.startSignIn('s1');
      links.add(link('s1', 'h1'));
      await pumpEventQueue();

      expect(first.browser.shown, [
        Uri.parse('https://auth.example.com/authorize?state=s1'),
      ]);
      expect(first.finishes, ['finish s1 h1']);
      expect(first.notices, [
        'github is signed in, and your bots can use its tools.',
      ]);
    });

    test('a sign-in outlives the process that started it, and its return '
        'finishes once the next process has loaded its session', () async {
      final before = _Tab(const Stream.empty(), starts: StoredMcpStarts());
      await before.startSignIn('s1');
      before.workspace.dispose();

      // The system ended the app while the person signed in; the link of the
      // return starts a new process, which has no workspace until its stored
      // session has loaded.
      final native = LinkMcpReturns(() async => link('s1', 'h1'), links.stream);
      await pumpEventQueue();

      final after = _Tab(native.returns, starts: StoredMcpStarts());
      addTearDown(after.workspace.dispose);
      expect(after.finishes, isEmpty);

      await after.workspace.start();
      await pumpEventQueue();

      expect(after.finishes, ['finish s1 h1']);
    });

    test('a link for a sign-in that this device did not start, or that '
        'lapsed, finishes nothing', () async {
      await SharedPreferencesAsync().setString(
        'dalbang.mcp_sign_ins',
        jsonEncode({'lapsed': 1}),
      );
      final first = _Tab(
        LinkMcpReturns(() async => null, links.stream).returns,
        starts: StoredMcpStarts(),
      );
      await first.workspace.start();
      addTearDown(first.workspace.dispose);
      await first.startSignIn('s1');

      links
        ..add(link('lapsed', 'h1'))
        ..add(link('attacker', 'h1'))
        ..add(link('s1', 'h1'));
      await pumpEventQueue();

      expect(first.finishes, ['finish s1 h1']);
    });

    test('an X link outlives the process that started it, and its return '
        'finishes once the next process has loaded its session', () async {
      final before = _Tab(
        const Stream.empty(),
        starts: StoredMcpStarts(),
        xStarts: StoredMcpStarts.xLinks(),
      );
      before.api.xSignIn = Uri.parse(
        'https://x.com/i/oauth2/authorize?state=x1',
      );
      await before.workspace.linkX('bot-1');
      before.workspace.dispose();

      // The system ended the app while the person signed in; the link of the
      // return starts a new process, which has no workspace until its stored
      // session has loaded.
      final native = LinkMcpReturns(
        () async => xLink('x1', 'h1'),
        links.stream,
      );
      await pumpEventQueue();

      final after = _Tab(
        native.returns,
        starts: StoredMcpStarts(),
        xStarts: StoredMcpStarts.xLinks(),
      );
      addTearDown(after.workspace.dispose);
      expect(after.api.channelCalls, isEmpty);

      await after.workspace.start();
      await pumpEventQueue();

      expect(after.api.channelCalls, ['finishX x1 h1']);
      expect(after.notices, [
        "Your X account @ada is linked: posts that mention this server's X "
            'account now reach your bot.',
      ]);
    });

    test('an X link return never finishes an MCP sign-in, nor a sign-in '
        'return an X link', () async {
      final first = _Tab(
        LinkMcpReturns(() async => null, links.stream).returns,
        starts: StoredMcpStarts(),
        xStarts: StoredMcpStarts.xLinks(),
      );
      await first.workspace.start();
      addTearDown(first.workspace.dispose);
      first.api.xSignIn = Uri.parse(
        'https://x.com/i/oauth2/authorize?state=x1',
      );
      await first.startSignIn('s1');
      await first.workspace.linkX('bot-1');

      links
        ..add(link('x1', 'wrong'))
        ..add(xLink('s1', 'wrong'))
        ..add(link('s1', 'h1'))
        ..add(xLink('x1', 'h2'));
      await pumpEventQueue();

      expect(first.finishes, ['finish s1 h1']);
      expect(first.api.channelCalls, ['linkX bot-1', 'finishX x1 h2']);
    });

    test('a return that comes after a sign-out finishes nothing, whoever '
        'signs in next', () async {
      final starts = StoredMcpStarts();
      final before = _Tab(const Stream.empty(), starts: starts);
      await before.startSignIn('s1');
      before.workspace.dispose();
      await starts.clear();

      final after = _Tab(
        LinkMcpReturns(() async => link('s1', 'h1'), links.stream).returns,
        starts: StoredMcpStarts(),
      );
      await after.workspace.start();
      addTearDown(after.workspace.dispose);
      await pumpEventQueue();

      expect(after.finishes, isEmpty);
    });
  });

  test('a workspace that is given no returns still opens a sign-in', () async {
    final quiet = _Tab(const Stream.empty());
    await quiet.workspace.start();
    addTearDown(quiet.workspace.dispose);

    await quiet.startSignIn('s1');

    expect(quiet.browser.shown, [
      Uri.parse('https://auth.example.com/authorize?state=s1'),
    ]);
    expect(quiet.finishes, isEmpty);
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
