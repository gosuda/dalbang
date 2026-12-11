// N6: the web page that approves an app sign-in names where it sends the
// browser, Cancel sends access_denied, and a refused redirect goes nowhere.
import 'package:dalbang/api/api.dart';
import 'package:dalbang/main.dart';
import 'package:dalbang/native/device.dart';
import 'package:dalbang/ui/app_sign_in.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:material_ui/material_ui.dart';

import '../fakes.dart';
import '../team_fakes.dart' show FakeSsoReturns;

const challenge = 'E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM';

void main() {
  late FakeApi api;
  late List<Uri> left;

  setUp(() {
    useMemoryPrefs();
    api = FakeApi();
    left = [];
  });

  Future<void> show(WidgetTester tester, AppSignInRequest request) async {
    await tester.pumpWidget(
      MaterialApp(
        home: AppSignInScreen(api: api, request: request, leave: left.add),
      ),
    );
  }

  testWidgets('the scheme redirect is named the dalbang app; Allow sends '
      'the code and state to it', (tester) async {
    await show(
      tester,
      const AppSignInRequest(
        AppRedirect.scheme,
        challenge: challenge,
        state: 'st-1',
      ),
    );
    expect(
      find.textContaining('signs in the dalbang app as you'),
      findsOneWidget,
    );
    await tester.tap(find.text('Allow'));
    await tester.pumpAndSettle();
    expect(api.appCodes, ['org.gosuda.dalbang:/oauth/callback $challenge']);
    expect(left, [
      Uri.parse('org.gosuda.dalbang:/oauth/callback?code=code-1&state=st-1'),
    ]);
    expect(find.text('Allow'), findsNothing);
  });

  testWidgets('a loopback redirect is named by its port; Cancel sends '
      'access_denied and makes no code', (tester) async {
    await show(
      tester,
      AppSignInRequest(
        AppRedirect.parse('http://[::1]:61000/oauth/callback')!,
        challenge: challenge,
        state: 'st-2',
      ),
    );
    expect(
      find.textContaining('an app on this computer at port 61000'),
      findsOneWidget,
    );
    await tester.tap(find.text('Cancel'));
    await tester.pumpAndSettle();
    expect(api.appCodes, isEmpty);
    expect(left, [
      Uri.parse(
        'http://[::1]:61000/oauth/callback?error=access_denied&state=st-2',
      ),
    ]);
  });

  Future<FakeGateway> open(WidgetTester tester, String query) async {
    final gateway = FakeGateway(api);
    await tester.pumpWidget(
      DalbangApp(
        gateway: gateway,
        notifier: FakeNotifier(),
        marks: (_) => memoryMarks(),
        local: FakeLocalFiles(),
        browser: FakeBrowser(),
        voice: FakeVoice().devices,
        returns: null,
        ssoReturns: FakeSsoReturns(),
        page: LaunchPage(
          Uri.parse('https://dalbang.test/app-sign-in?$query'),
          left.add,
        ),
      ),
    );
    await tester.pumpAndSettle();
    return gateway;
  }

  testWidgets('a refused redirect_uri goes nowhere, and says so', (
    tester,
  ) async {
    final gateway = await open(
      tester,
      'response_type=code&client_id=dalbang'
      '&redirect_uri=https%3A%2F%2Fevil.example%2Foauth%2Fcallback'
      '&code_challenge=$challenge&code_challenge_method=S256&state=s',
    );
    expect(left, isEmpty);
    expect(gateway.calls, isEmpty);
    expect(find.textContaining('This sign-in link is broken'), findsOneWidget);
    expect(find.text('Allow'), findsNothing);
  });

  testWidgets('another bad parameter sends the app invalid_request at once', (
    tester,
  ) async {
    final gateway = await open(
      tester,
      'response_type=code&client_id=dalbang'
      '&redirect_uri=org.gosuda.dalbang%3A%2Foauth%2Fcallback'
      '&code_challenge=$challenge&code_challenge_method=plain&state=s',
    );
    expect(left, [
      Uri.parse(
        'org.gosuda.dalbang:/oauth/callback?error=invalid_request&state=s',
      ),
    ]);
    expect(gateway.calls, isEmpty);
    expect(api.appCodes, isEmpty);
  });
}
