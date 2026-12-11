import 'package:dalbang/api/api.dart';
import 'package:dalbang/ui/email_confirmation.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:material_ui/material_ui.dart';

import '../fakes.dart';

void main() {
  final server = Uri.parse('https://dalbang.test/');
  late FakeGateway gateway;
  late List<Uri> left;

  setUp(() {
    gateway = FakeGateway(FakeApi());
    left = [];
  });

  Future<void> open(WidgetTester tester, {String? token}) async {
    await tester.pumpWidget(
      MaterialApp(
        home: EmailConfirmationScreen(
          gateway: gateway,
          server: server,
          token: token ?? randomToken(43),
          leave: left.add,
        ),
      ),
    );
    await tester.pumpAndSettle();
  }

  testWidgets('opening the link confirms nothing: only Confirm sends the '
      'token', (tester) async {
    final token = randomToken(43);
    await open(tester, token: token);

    expect(
      find.text('Confirm this email address for dalbang notifications?'),
      findsOneWidget,
    );
    expect(find.textContaining('dalbang at dalbang.test'), findsOneWidget);
    expect(gateway.calls, isEmpty);

    await tester.tap(find.text('Confirm'));
    await tester.pumpAndSettle();

    expect(gateway.calls, ['confirmEmail $server $token']);
    expect(find.text('Confirmed ada@example.com.'), findsOneWidget);
    expect(find.text('Confirm'), findsNothing);

    await tester.tap(find.text('Open dalbang'));
    expect(left, [server]);
  });

  testWidgets('Cancel leaves without confirming', (tester) async {
    await open(tester);

    await tester.tap(find.text('Cancel'));

    expect(left, [server]);
    expect(gateway.calls, isEmpty);
  });

  testWidgets('a link the server refuses says why, and can be tried again', (
    tester,
  ) async {
    for (final (code, said) in [
      (ErrorCode.notFound, 'This link was used already, or is not one.'),
      (
        ErrorCode.expired,
        'This link has lapsed. Ask for a new one in Settings.',
      ),
      (
        ErrorCode.conflict,
        'This link was for an address the account no longer has. Ask for a '
            'new one in Settings.',
      ),
      (
        ErrorCode.invalid,
        'This link is not complete. Open the link in the email again.',
      ),
    ]) {
      gateway.failure = ApiException(code, 'refused');
      await open(tester);
      await tester.tap(find.text('Confirm'));
      await tester.pumpAndSettle();

      expect(find.text(said), findsOneWidget, reason: '$code');
      expect(find.text('Confirm'), findsOneWidget, reason: '$code');
      expect(find.textContaining('Confirmed '), findsNothing, reason: '$code');
    }
  });

  testWidgets('a failure that is no refusal says so', (tester) async {
    gateway.failure = Exception('offline');
    await open(tester);

    await tester.tap(find.text('Confirm'));
    await tester.pumpAndSettle();

    expect(find.textContaining('Could not confirm: '), findsOneWidget);
  });

  testWidgets('a page without a token has nothing to confirm', (tester) async {
    await open(tester, token: '');

    expect(find.text('This link is not complete.'), findsOneWidget);
    expect(find.text('Confirm'), findsNothing);
    expect(gateway.calls, isEmpty);

    await tester.tap(find.text('Open dalbang'));
    expect(left, [server]);
  });
}
