import 'dart:async';

import 'package:dalbang/api/api.dart';
import 'package:dalbang/state/mcp_returns.dart';
import 'package:dalbang/state/workspace.dart';
import 'package:dalbang/ui/channels.dart';
import 'package:flutter/services.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:material_ui/material_ui.dart';

import '../fakes.dart';
import '../harness.dart';

VaultItem item(String id, VaultKind kind, List<String> origins) =>
    VaultItem(id: id, name: 'Item $id', kind: kind, origins: origins);

Channel channelOf(
  ChannelSpec spec, {
  String id = 'ch-1',
  String botId = 'bot-1',
  bool enabled = true,
}) => Channel(
  id: id,
  botId: botId,
  spec: spec,
  enabled: enabled,
  state: ChannelState.ready,
);

const slack = SlackSettings(appTokenItem: 'app', botTokenItem: 'bot');
const ada = XAccount(userId: '2244994945', username: 'ada');

void main() {
  late FakeApi api;
  late FakeBrowser browser;
  late StreamController<McpReturn> returns;
  late Workspace workspace;

  setUp(() {
    useMemoryPrefs();
    api = FakeApi()..botList = [scout, other];
    browser = FakeBrowser();
    returns = StreamController.broadcast();
    workspace = Workspace(
      api: api,
      marks: memoryMarks(),
      browser: browser,
      returns: returns.stream,
    );
  });

  tearDown(() async {
    workspace.dispose();
    await returns.close();
  });

  Future<void> open(WidgetTester tester) async {
    tester.view.physicalSize = const Size(1000, 2400);
    tester.view.devicePixelRatio = 1;
    addTearDown(tester.view.reset);
    await workspace.loadBots();
    await workspace.readChannels();
    await tester.pumpWidget(
      MaterialApp(
        home: ChannelsScreen(workspace: workspace, bot: scout),
      ),
    );
    await tester.pumpAndSettle();
  }

  /// The item names a vault picker labelled label offers.
  Future<List<String>> offered(WidgetTester tester, String label) async {
    await tester.tap(
      find.widgetWithText(DropdownButtonFormField<String>, label),
    );
    await tester.pumpAndSettle();
    final names = [
      for (final w in tester.widgetList<DropdownMenuItem<String>>(
        find.byType(DropdownMenuItem<String>),
      ))
        (w.child as Text).data!,
    ];
    return names.toSet().toList();
  }

  Future<void> choose(WidgetTester tester, String name) async {
    await tester.tap(find.text(name).last);
    await tester.pumpAndSettle();
  }

  /// saveSlack picks the app-level token and the bot token in the open Slack
  /// dialog, and saves it.
  Future<void> saveSlack(WidgetTester tester, String app, String bot) async {
    for (final (label, name) in [
      ('App-level token', app),
      ('Bot token', bot),
    ]) {
      await tester.tap(
        find.widgetWithText(DropdownButtonFormField<String>, label),
      );
      await tester.pumpAndSettle();
      await choose(tester, name);
    }
    await tester.tap(find.text('Save'));
    await tester.pumpAndSettle();
  }

  FilledButton save(WidgetTester tester) =>
      tester.widget(find.widgetWithText(FilledButton, 'Save'));

  testWidgets('Slack offers only secure values for slack.com, as two '
      'different items, and adds the channel enabled', (tester) async {
    api.items = [
      item('a', VaultKind.secureValue, ['https://slack.com']),
      item('b', VaultKind.secureValue, ['https://slack.com', 'https://x.com']),
      item('c', VaultKind.secureValue, ['https://example.com']),
      item('d', VaultKind.login, ['https://slack.com']),
      item('e', VaultKind.secureValue, ['https://login.microsoftonline.com']),
    ];
    await open(tester);
    await tester.tap(find.byTooltip('Add Slack'));
    await tester.pumpAndSettle();

    expect(await offered(tester, 'App-level token'), ['Item a', 'Item b']);
    await choose(tester, 'Item a');
    await tester.tap(
      find.widgetWithText(DropdownButtonFormField<String>, 'Bot token'),
    );
    await tester.pumpAndSettle();
    await choose(tester, 'Item a');
    expect(save(tester).onPressed, isNull, reason: 'one item for both');
    expect(
      find.text('The app-level token and the bot token are two items.'),
      findsOneWidget,
    );
    await tester.tap(
      find.widgetWithText(DropdownButtonFormField<String>, 'Bot token'),
    );
    await tester.pumpAndSettle();
    await choose(tester, 'Item b');
    await tester.tap(find.text('Save'));
    await tester.pumpAndSettle();

    expect(api.channelCalls, ['create bot-1 slack']);
    expect(api.channelInputs.single.toJson(), {
      'spec': {'kind': 'slack', 'app_token_item': 'a', 'bot_token_item': 'b'},
      'enabled': true,
    });
    expect(find.text('Ready'), findsOneWidget);
  });

  testWidgets('Teams offers only secrets for Microsoft sign-in, and shows '
      'the messaging endpoint to copy once the channel exists', (tester) async {
    final copied = <String>[];
    tester.binding.defaultBinaryMessenger.setMockMethodCallHandler(
      SystemChannels.platform,
      (call) async {
        if (call.method == 'Clipboard.setData') {
          copied.add((call.arguments as Map)['text'] as String);
        }
        return null;
      },
    );
    addTearDown(
      () => tester.binding.defaultBinaryMessenger.setMockMethodCallHandler(
        SystemChannels.platform,
        null,
      ),
    );
    api.items = [
      item('s', VaultKind.secureValue, ['https://login.microsoftonline.com']),
      item('a', VaultKind.secureValue, ['https://slack.com']),
    ];
    await open(tester);
    expect(find.textContaining('Messaging endpoint'), findsNothing);
    await tester.tap(find.byTooltip('Add Microsoft Teams'));
    await tester.pumpAndSettle();
    await tester.enterText(
      find.widgetWithText(TextField, 'App ID'),
      '0000000A-0000-0000-0000-00000000000B',
    );
    await tester.enterText(
      find.widgetWithText(TextField, 'Tenant ID'),
      '00000000-0000-0000-0000-000000000002',
    );
    expect(await offered(tester, 'Client secret'), ['Item s']);
    await choose(tester, 'Item s');
    await tester.tap(find.text('Save'));
    await tester.pumpAndSettle();

    expect(api.channelInputs.single.toJson(), {
      'spec': {
        'kind': 'teams',
        'app_id': '0000000a-0000-0000-0000-00000000000b',
        'tenant_id': '00000000-0000-0000-0000-000000000002',
        'client_secret_item': 's',
      },
      'enabled': true,
    });
    const endpoint = 'https://dalbang.test/v1/channels/ch-new/teams/activities';
    expect(find.text('Messaging endpoint: $endpoint'), findsOneWidget);
    await tester.tap(find.byTooltip('Copy the messaging endpoint'));
    await tester.pump();
    expect(copied, [endpoint]);
  });

  testWidgets('a mailbox offers only logins for both hosts typed, and sends '
      'every setting, hosts and address in lowercase', (tester) async {
    api.items = [
      item('both', VaultKind.login, [
        'https://imap.example.com',
        'https://smtp.example.com',
      ]),
      item('imap', VaultKind.login, ['https://imap.example.com']),
      item('value', VaultKind.secureValue, [
        'https://imap.example.com',
        'https://smtp.example.com',
      ]),
    ];
    await open(tester);
    await tester.tap(find.byTooltip('Add Mailbox'));
    await tester.pumpAndSettle();
    expect(find.text('Type both hosts to choose the login.'), findsOneWidget);
    await tester.enterText(
      find.widgetWithText(TextField, 'Address'),
      'Scout@Example.com',
    );
    await tester.enterText(
      find.widgetWithText(TextField, 'IMAP host'),
      'IMAP.example.com',
    );
    await tester.enterText(
      find.widgetWithText(TextField, 'SMTP host'),
      'SMTP.Example.com',
    );
    await tester.pump();
    expect(await offered(tester, 'Login'), ['Item both']);
    await choose(tester, 'Item both');
    await tester.tap(find.text('Save'));
    await tester.pumpAndSettle();

    expect(api.channelInputs.single.toJson(), {
      'spec': {
        'kind': 'mailbox',
        'login_item': 'both',
        'address': 'scout@example.com',
        'imap_host': 'imap.example.com',
        'imap_port': 993,
        'smtp_host': 'smtp.example.com',
        'smtp_port': 465,
        'folder': 'INBOX',
      },
      'enabled': true,
    });
  });

  testWidgets('Test on each kind shows ready, or the problem words of each '
      'problem', (tester) async {
    const words = {
      ChannelProblem.credentials: 'the service refused its credentials',
      ChannelProblem.vaultItem: 'a vault item it uses is gone or changed',
      ChannelProblem.unreachable: 'the service could not be reached',
    };
    const kinds = <String, ChannelSpec>{
      'Slack': slack,
      'Microsoft Teams': TeamsSettings(
        appId: '00000000-0000-0000-0000-000000000001',
        tenantId: '00000000-0000-0000-0000-000000000002',
        clientSecretItem: 'secret',
      ),
      'Mailbox': MailboxSettings(
        loginItem: 'login',
        address: 'scout@example.com',
        imapHost: 'imap.example.com',
        imapPort: 993,
        smtpHost: 'smtp.example.com',
        smtpPort: 465,
        folder: 'INBOX',
      ),
      'X': ada,
    };
    api.channelList = [
      for (final MapEntry(key: heading, value: spec) in kinds.entries)
        channelOf(spec, id: heading),
    ];
    await open(tester);
    for (final heading in kinds.keys) {
      final test = find.byTooltip('Test the $heading channel');
      await tester.ensureVisible(test);
      for (final MapEntry(key: problem, value: text) in words.entries) {
        api.testProblems = {heading: problem};
        await tester.tap(test);
        await tester.pumpAndSettle();
        expect(
          find.text('Stopped: $text'),
          findsOneWidget,
          reason: '$heading ${problem.wire}',
        );
      }
      api.testProblems = {};
      await tester.tap(test);
      await tester.pumpAndSettle();
      expect(find.text('Ready'), findsNWidgets(4), reason: heading);
    }
  });

  testWidgets('enabling resends the spec as it is', (tester) async {
    api.channelList = [channelOf(slack)];
    await open(tester);
    await tester.tap(find.byType(Switch));
    await tester.pumpAndSettle();
    expect(api.channelCalls, ['update ch-1 slack']);
    expect(api.channelInputs.single.toJson(), {
      'spec': slack.toJson(),
      'enabled': false,
    });
  });

  testWidgets('a read of the channels begun before a save leaves the saved '
      'settings standing, and the switch sends them', (tester) async {
    api.items = [
      item('app', VaultKind.secureValue, ['https://slack.com']),
      item('bot', VaultKind.secureValue, ['https://slack.com']),
      item('app2', VaultKind.secureValue, ['https://slack.com']),
      item('bot2', VaultKind.secureValue, ['https://slack.com']),
    ];
    api.channelList = [channelOf(slack)];
    await open(tester);

    // A read that begins before the save, and answers after it.
    api.channelGate = Completer();
    final stale = workspace.readChannels();
    await tester.pump();

    await tester.tap(find.byTooltip('Edit the Slack channel'));
    await tester.pumpAndSettle();
    await saveSlack(tester, 'Item app2', 'Item bot2');
    expect(api.channelCalls, ['update ch-1 slack']);

    api.channelGate!.complete();
    await stale;
    await tester.pumpAndSettle();

    await tester.tap(find.byType(Switch));
    await tester.pumpAndSettle();
    expect(api.channelInputs.last.toJson(), {
      'spec': {
        'kind': 'slack',
        'app_token_item': 'app2',
        'bot_token_item': 'bot2',
      },
      'enabled': false,
    });
  });

  testWidgets('a read of the channels begun before a save keeps the channel '
      'the save made', (tester) async {
    api.items = [
      item('app', VaultKind.secureValue, ['https://slack.com']),
      item('bot', VaultKind.secureValue, ['https://slack.com']),
    ];
    await open(tester);

    // A read that begins before the save, and answers after it.
    api.channelGate = Completer();
    final stale = workspace.readChannels();
    await tester.pump();

    await tester.tap(find.byTooltip('Add Slack'));
    await tester.pumpAndSettle();
    await saveSlack(tester, 'Item app', 'Item bot');
    api.channelGate!.complete();
    await stale;
    await tester.pumpAndSettle();

    expect(find.byTooltip('Edit the Slack channel'), findsOneWidget);
  });

  testWidgets('Link X account opens X sign-in in the browser, and its return '
      'finishes the link here', (tester) async {
    final signIn = Uri.parse('https://x.com/i/oauth2/authorize?state=s');
    api.xSignIn = signIn;
    await open(tester);
    // start listens for returns; its polls run on real timers, which the
    // tear-down cancels.
    await tester.runAsync(workspace.start);
    await tester.tap(find.text('Link X account'));
    await tester.pumpAndSettle();
    expect(api.channelCalls, ['linkX bot-1']);
    expect(browser.shown, [signIn]);
    expect(browser.windows.single.closed, isFalse);

    // The callback's page hands the link back; this tab started it, so it
    // finishes it with its session and reads the channels again.
    api.channelList = [channelOf(ada, id: 'ch-x')];
    returns
      ..add(const McpReturn('other', 'h0'))
      ..add(const McpReturn('s', 'h1'));
    await tester.runAsync(pumpEventQueue);
    await tester.pumpAndSettle();
    expect(api.channelCalls, ['linkX bot-1', 'finishX s h1']);
    expect(find.text('Linked as @ada'), findsOneWidget);
  });

  testWidgets('an X link that the gateway refuses to start opens nothing', (
    tester,
  ) async {
    api.xSignIn = Uri.parse('https://x.com/i/oauth2/authorize?state=s');
    api.xLinkRefusal = Exception(
      'This app cannot finish an X link. Open dalbang in a web browser to '
      'link your X account.',
    );
    await open(tester);
    await tester.tap(find.text('Link X account'));
    await tester.pumpAndSettle();
    expect(browser.shown, isEmpty);
    expect(browser.windows.single.closed, isTrue);
    expect(find.textContaining('cannot finish an X link'), findsOneWidget);
  });

  testWidgets('a refused X link closes the window it opened', (tester) async {
    await open(tester);
    await tester.tap(find.text('Link X account'));
    await tester.pumpAndSettle();
    expect(browser.windows.single.closed, isTrue);
    expect(find.textContaining('Could not start the X link'), findsOneWidget);
  });

  testWidgets('a linked X account shows its username, tests, and unlinks by '
      'deletion; nothing edits it', (tester) async {
    api.channelList = [channelOf(ada, id: 'ch-x')];
    await open(tester);
    expect(find.text('Linked as @ada'), findsOneWidget);
    expect(find.byType(Switch), findsNWidgets(0));
    expect(find.byTooltip('Edit the X channel'), findsNothing);
    expect(find.text('Link X account'), findsNothing);

    await tester.tap(find.byTooltip('Test the X channel'));
    await tester.pumpAndSettle();
    await tester.tap(find.text('Unlink'));
    await tester.pumpAndSettle();
    await tester.tap(find.widgetWithText(FilledButton, 'Delete'));
    await tester.pumpAndSettle();

    expect(api.channelCalls, ['test ch-x', 'delete ch-x']);
    expect(api.channelInputs, isEmpty, reason: 'no spec of an X channel sent');
    expect(find.text('Link X account'), findsOneWidget);
  });

  testWidgets("an X account linked to another bot names it, and a link moves "
      'it here', (tester) async {
    api
      ..channelList = [channelOf(ada, id: 'ch-x', botId: 'bot-2')]
      ..xSignIn = Uri.parse('https://x.com/i/oauth2/authorize?state=t');
    await open(tester);
    expect(find.textContaining('@ada reach Other'), findsOneWidget);
    expect(find.text('Unlink'), findsNothing);
    await tester.tap(find.text('Link X account'));
    await tester.pumpAndSettle();
    expect(api.channelCalls, ['linkX bot-1']);
  });
}
