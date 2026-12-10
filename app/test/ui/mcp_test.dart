import 'dart:async';

import 'package:dalbang/api/api.dart';
import 'package:dalbang/state/mcp_returns.dart';
import 'package:dalbang/state/mcp_starts.dart';
import 'package:dalbang/state/workspace.dart';
import 'package:dalbang/ui/mcp.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:material_ui/material_ui.dart';

import '../fakes.dart';

const github = McpServer(
  id: 'mcp-1',
  name: 'github',
  transport: RemoteTransport(
    RemoteKind.streamableHttp,
    'https://mcp.example.com/mcp',
  ),
  auth: OAuthAuth(['repo', 'read:org']),
  enabled: true,
  state: McpState.ready,
  tools: [
    McpTool('search_issues', 'Finds issues.', Effect.external),
    McpTool('read_file', '', Effect.read),
  ],
);

void main() {
  late FakeApi api;
  late FakeBrowser browser;
  late StreamController<McpReturn> returns;
  late Workspace workspace;

  setUp(() {
    useMemoryPrefs();
    api = FakeApi();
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
    tester.view.physicalSize = const Size(1000, 2000);
    tester.view.devicePixelRatio = 1;
    addTearDown(tester.view.reset);
    await tester.pumpWidget(MaterialApp(home: McpScreen(workspace: workspace)));
    await tester.pumpAndSettle();
  }

  testWidgets('lists each server with its state and its tools with their '
      'effect classes', (tester) async {
    api.mcpList = [
      github,
      const McpServer(
        id: 'mcp-2',
        name: 'files',
        transport: StdioTransport(['npx', 'files-mcp']),
        auth: NoAuth(),
        enabled: false,
        state: McpState.failed,
        problem: 'the computer is asleep',
      ),
    ];
    await open(tester);

    expect(
      find.text('Streamable HTTP: https://mcp.example.com/mcp'),
      findsOneWidget,
    );
    expect(find.text('On your computer: npx files-mcp'), findsOneWidget);
    expect(find.text('Failed: the computer is asleep'), findsOneWidget);
    await tester.tap(find.text('Tools (2)'));
    await tester.pumpAndSettle();
    expect(
      find.text(
        'External: it reaches outside the server, and a tainted turn asks '
        'first\nFinds issues.',
      ),
      findsOneWidget,
    );
    expect(find.text('Read: it only reads'), findsOneWidget);
  });

  testWidgets('enabling resends the transport and auth as they are, so the '
      'sign-in stays', (tester) async {
    api.mcpList = [github];
    await open(tester);
    await tester.tap(find.byType(Switch));
    await tester.pumpAndSettle();

    expect(api.mcpCalls, ['update mcp-1']);
    expect(api.mcpInputs.single.toJson(), {
      'name': 'github',
      'transport': {
        'kind': 'streamable_http',
        'url': 'https://mcp.example.com/mcp',
      },
      'auth': {
        'kind': 'oauth',
        'scopes': ['repo', 'read:org'],
      },
      'enabled': false,
    });
    expect(browser.windows, isEmpty);
  });

  testWidgets('adding an OAuth server opens its window at once and shows the '
      'sign-in there', (tester) async {
    final signIn = Uri.parse('https://auth.example.com/authorize?state=s');
    api.signInUrl = signIn;
    await open(tester);
    await tester.tap(find.text('Add server'));
    await tester.pumpAndSettle();
    await tester.enterText(find.widgetWithText(TextField, 'Name'), 'linear');
    await tester.enterText(
      find.widgetWithText(TextField, 'Server address (https)'),
      'https://mcp.linear.app/sse',
    );
    await tester.tap(find.text('Streamable HTTP'));
    await tester.pumpAndSettle();
    await tester.tap(find.text('SSE').last);
    await tester.pumpAndSettle();
    await tester.tap(find.text('None'));
    await tester.pumpAndSettle();
    await tester.tap(find.text('OAuth sign-in').last);
    await tester.pumpAndSettle();
    await tester.tap(find.text('Save'));
    await tester.pumpAndSettle();

    expect(api.mcpInputs.single.toJson(), {
      'name': 'linear',
      'transport': {'kind': 'sse', 'url': 'https://mcp.linear.app/sse'},
      'auth': {'kind': 'oauth'},
      'enabled': true,
    });
    expect(browser.shown, [signIn]);
    expect(find.text('Needs you to sign in'), findsOneWidget);
    expect(workspace.mcpServers?.single.name, 'linear');
  });

  testWidgets('a stdio server takes no auth, and a bearer token is a secure '
      'value from the vault', (tester) async {
    api.items = const [
      VaultItem(id: 'login-1', name: 'Mail', kind: VaultKind.login),
      VaultItem(
        id: 'value-1',
        name: 'Linear token',
        kind: VaultKind.secureValue,
      ),
    ];
    await open(tester);
    await tester.tap(find.text('Add server'));
    await tester.pumpAndSettle();
    await tester.enterText(find.widgetWithText(TextField, 'Name'), 'linear');
    await tester.enterText(
      find.widgetWithText(TextField, 'Server address (https)'),
      'https://mcp.linear.app/mcp',
    );
    await tester.tap(find.text('None'));
    await tester.pumpAndSettle();
    await tester.tap(find.text('Bearer token from the vault').last);
    await tester.pumpAndSettle();
    await tester.tap(find.widgetWithText(InputDecorator, 'Token'));
    await tester.pumpAndSettle();
    expect(find.text('Mail'), findsNothing);
    await tester.tap(find.text('Linear token').last);
    await tester.pumpAndSettle();
    await tester.tap(find.text('Save'));
    await tester.pumpAndSettle();
    expect(api.mcpInputs.last.toJson()['auth'], {
      'kind': 'bearer',
      'token_item': 'value-1',
    });
    expect(browser.windows, isEmpty);

    await tester.tap(find.text('Add server'));
    await tester.pumpAndSettle();
    await tester.enterText(find.widgetWithText(TextField, 'Name'), 'files');
    await tester.tap(find.text('Streamable HTTP'));
    await tester.pumpAndSettle();
    await tester.tap(find.text('Program on your computer (stdio)').last);
    await tester.pumpAndSettle();
    expect(find.text('Sign-in'), findsNothing);
    await tester.enterText(
      find.widgetWithText(TextField, 'Command, one argument per line'),
      'npx\nfiles-mcp\n',
    );
    await tester.tap(find.text('Save'));
    await tester.pumpAndSettle();
    expect(api.mcpInputs.last.toJson(), {
      'name': 'files',
      'transport': {
        'kind': 'stdio',
        'command': ['npx', 'files-mcp'],
      },
      'auth': {'kind': 'none'},
      'enabled': true,
    });
  });

  testWidgets('Sign in on a server that needs it connects it in the browser, '
      'and a server that needs none closes the window', (tester) async {
    api.mcpList = [
      const McpServer(
        id: 'mcp-1',
        name: 'github',
        transport: RemoteTransport(RemoteKind.sse, 'https://mcp.example.com'),
        auth: OAuthAuth([]),
        enabled: true,
        state: McpState.needsSignIn,
      ),
    ];
    await open(tester);
    await tester.tap(find.text('Sign in'));
    await tester.pumpAndSettle();
    expect(api.mcpCalls, ['connect mcp-1']);
    expect(browser.windows.single.closed, isTrue);
    expect(browser.shown, isEmpty);
  });

  testWidgets('Sign in on a native build opens the sign-in in the system '
      'browser, which a link returns to the app', (tester) async {
    workspace.dispose();
    workspace = Workspace(
      api: api,
      marks: memoryMarks(),
      browser: browser,
      returns: LinkMcpReturns(() async => null, const Stream.empty()).returns,
      starts: StoredMcpStarts(),
    );
    api
      ..signInUrl = Uri.parse('https://auth.example.com/authorize?state=s')
      ..mcpList = [
        const McpServer(
          id: 'mcp-1',
          name: 'github',
          transport: RemoteTransport(RemoteKind.sse, 'https://mcp.example.com'),
          auth: OAuthAuth([]),
          enabled: true,
          state: McpState.needsSignIn,
        ),
      ];
    await open(tester);
    await tester.tap(find.text('Sign in'));
    await tester.pumpAndSettle();

    expect(find.textContaining('cannot finish'), findsNothing);
    expect(browser.shown, [
      Uri.parse('https://auth.example.com/authorize?state=s'),
    ]);
    expect(browser.windows.single.closed, isFalse);
  });

  testWidgets('deletes a server after asking', (tester) async {
    api.mcpList = [github];
    await open(tester);
    await tester.tap(find.text('Delete'));
    await tester.pumpAndSettle();
    await tester.tap(find.widgetWithText(FilledButton, 'Delete'));
    await tester.pumpAndSettle();
    expect(api.mcpCalls, ['delete mcp-1']);
    expect(find.text('No MCP servers yet.'), findsOneWidget);
  });
}
