import 'dart:async';

import 'package:dalbang/api/api.dart';
import 'package:dalbang/main.dart';
import 'package:dalbang/state/last_server.dart';
import 'package:dalbang/state/mcp_starts.dart';
import 'package:dalbang/ui/shell.dart';
import 'package:dalbang/ui/sign_in.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:material_ui/material_ui.dart';

import '../fakes.dart';
import '../harness.dart';
import '../team_fakes.dart';

void main() {
  final server = Uri.parse('https://dalbang.test/');
  late FakeApi api;
  late FakeGateway gateway;
  late Completer<(Uri, Api)?> restoring;

  setUp(() {
    useMemoryPrefs();
    api = FakeApi()..botList = [scout];
    gateway = FakeGateway(api);
  });

  /// launch starts the app with a restore that a test ends. The completer
  /// belongs to the test's own zone, whose clock pump advances.
  Future<void> launch(
    WidgetTester tester, {
    Stream<Uri> links = const Stream.empty(),
    McpStarts? mcpStarts,
    McpStarts? xStarts,
  }) async {
    restoring = Completer();
    final last = await LastServer.load();
    await last.remember(server);
    await tester.pumpWidget(
      DalbangApp(
        gateway: gateway,
        notifier: FakeNotifier(),
        marks: (_) => memoryMarks(),
        local: FakeLocalFiles(),
        browser: FakeBrowser(),
        voice: FakeVoice().devices,
        ssoReturns: FakeSsoReturns(),
        lastServer: last,
        links: links,
        restoring: restoring.future,
        mcpStarts: mcpStarts,
        xStarts: xStarts,
      ),
    );
  }

  testWidgets('a launch with a kept session opens the shell, with no sign-in '
      'asked', (tester) async {
    await launch(tester);
    restoring.complete((server, api));
    await tester.pumpAndSettle();

    expect(find.byType(Shell), findsOneWidget);
    expect(find.byType(SignInScreen), findsNothing);
    expect(gateway.calls, isEmpty);
  });

  testWidgets('a sign-out forgets the MCP sign-ins and X links this client '
      'started', (tester) async {
    tester.view.physicalSize = const Size(1600, 1000);
    tester.view.devicePixelRatio = 1;
    addTearDown(tester.view.reset);
    final mcpStarts = MemoryMcpStarts();
    final xStarts = MemoryMcpStarts();
    await mcpStarts.add('m-probe');
    await mcpStarts.add('m');
    await xStarts.add('x-probe');
    await xStarts.add('x');
    expect(await mcpStarts.take('m-probe'), isTrue);
    expect(await xStarts.take('x-probe'), isTrue);

    await launch(tester, mcpStarts: mcpStarts, xStarts: xStarts);
    restoring.complete((server, api));
    await tester.pumpAndSettle();
    await tester.tap(find.text('Settings'));
    await tester.pumpAndSettle();
    await tester.tap(find.text('Sign out'));
    await tester.pumpAndSettle();

    expect(find.byType(Shell), findsNothing);
    expect(await mcpStarts.take('m'), isFalse);
    expect(await xStarts.take('x'), isFalse);
  });

  testWidgets('the launch waits for the restore, and shows no sign-in '
      'meanwhile', (tester) async {
    await launch(tester);
    await tester.pump();

    expect(find.byType(CircularProgressIndicator), findsOneWidget);
    expect(find.byType(SignInScreen), findsNothing);
    expect(find.byType(Shell), findsNothing);
  });

  testWidgets('a launch with nothing to restore, or a session the server '
      'refused, asks to sign in at the last server', (tester) async {
    await launch(tester);
    restoring.complete(null);
    await tester.pumpAndSettle();

    expect(find.byType(Shell), findsNothing);
    expect(find.byType(SignInScreen), findsOneWidget);
    expect(find.text('https://dalbang.test/'), findsOneWidget);
  });

  testWidgets('a launch that cannot reach the server asks to sign in', (
    tester,
  ) async {
    await launch(tester);
    restoring.completeError(const ApiException(ErrorCode.unavailable, 'down'));
    await tester.pumpAndSettle();

    expect(find.byType(Shell), findsNothing);
    expect(find.byType(SignInScreen), findsOneWidget);
  });

  testWidgets('a link to another server that starts the app asks before it '
      'leaves the restored session', (tester) async {
    final links = StreamController<Uri>();
    addTearDown(links.close);
    await launch(tester, links: links.stream);
    links.add(Uri.parse('dalbang://open?server=https://other.test&bot=bot-1'));
    await tester.pump();
    restoring.complete((server, api));
    await tester.pumpAndSettle();

    expect(find.text('Open other.test?'), findsOneWidget);
    expect(find.text('This app is connected to dalbang.test.'), findsOneWidget);
    expect(find.byType(Shell), findsOneWidget);
  });
}
