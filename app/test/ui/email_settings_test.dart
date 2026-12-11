import 'package:dalbang/api/api.dart';
import 'package:dalbang/ui/email_settings.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:material_ui/material_ui.dart';

import '../fakes.dart';

void main() {
  late FakeApi api;

  setUp(() => api = FakeApi());

  ServerStatus statusOf(EmailState email) => ServerStatus(
    voice: VoiceSupport.pipeline,
    diskNearlyFull: false,
    email: email,
  );

  Future<void> open(WidgetTester tester, EmailState email) async {
    api.status = statusOf(email);
    await tester.pumpWidget(
      MaterialApp(
        home: Scaffold(
          body: SingleChildScrollView(child: EmailSection(api: api)),
        ),
      ),
    );
    await tester.pumpAndSettle();
  }

  testWidgets('an address nobody confirmed says so, and Send confirmation '
      'mails the link', (tester) async {
    await open(tester, EmailState.unconfirmed);

    expect(find.text('ada@example.com'), findsOneWidget);
    expect(
      find.textContaining('Not confirmed: dalbang sends no notification email'),
      findsOneWidget,
    );
    expect(find.textContaining('Sent to'), findsNothing);

    await tester.tap(find.text('Send confirmation'));
    await tester.pumpAndSettle();

    expect(api.emailCalls, ['sendEmailConfirmation']);
    expect(
      find.text('Sent to ada@example.com. Open the link in it within an hour.'),
      findsOneWidget,
    );
  });

  testWidgets('a confirmed address says so, and offers no confirmation', (
    tester,
  ) async {
    await open(tester, EmailState.available);

    expect(find.textContaining('Confirmed. dalbang emails'), findsOneWidget);
    expect(find.text('Send confirmation'), findsNothing);
    expect(find.text('Change address'), findsOneWidget);
  });

  testWidgets('a server that cannot mail says so, and offers no confirmation', (
    tester,
  ) async {
    await open(tester, EmailState.unavailable);

    expect(
      find.text('This server sends no notification email.'),
      findsOneWidget,
    );
    expect(find.text('Send confirmation'), findsNothing);
  });

  for (final (code, said) in [
    (
      ErrorCode.rateLimited,
      'A confirmation went out already. Open the link in it, or ask again in '
          'an hour.',
    ),
    (
      ErrorCode.unavailable,
      'The server could not send the email. Check the address, or try again '
          'later.',
    ),
    (ErrorCode.conflict, 'This address is confirmed already.'),
  ]) {
    testWidgets('a confirmation the server refuses with $code says why', (
      tester,
    ) async {
      api.confirmationFailure = ApiException(code, 'refused');
      await open(tester, EmailState.unconfirmed);

      await tester.tap(find.text('Send confirmation'));
      await tester.pumpAndSettle();

      expect(find.text(said), findsOneWidget);
      expect(find.textContaining('Sent to'), findsNothing);
    });
  }

  testWidgets('changing the address asks for the password, and leaves the new '
      'address unconfirmed', (tester) async {
    await open(tester, EmailState.available);
    final password = randomToken(20);

    await tester.tap(find.text('Change address'));
    await tester.pumpAndSettle();
    await tester.enterText(
      find.widgetWithText(TextField, 'New email'),
      ' ada@lovelace.example ',
    );
    await tester.enterText(
      find.widgetWithText(TextField, 'Password'),
      password,
    );
    await tester.tap(find.text('Change'));
    await tester.pumpAndSettle();

    expect(api.emailCalls, ['changeEmail ada@lovelace.example $password']);
    expect(find.text('ada@lovelace.example'), findsOneWidget);
    expect(find.textContaining('Not confirmed'), findsOneWidget);
    expect(find.text('Send confirmation'), findsOneWidget);
  });

  testWidgets('a change the server refuses keeps the dialog, with its '
      'reason', (tester) async {
    await open(tester, EmailState.available);

    for (final (refusal, said) in [
      (
        const ApiException(ErrorCode.invalid, 'no', field: 'password'),
        'That is not your password.',
      ),
      (
        const ApiException(ErrorCode.invalid, 'no', field: 'email'),
        'That is not an email address.',
      ),
      (
        const ApiException(ErrorCode.conflict, 'no'),
        'Another account has this address.',
      ),
      (
        const ApiException(ErrorCode.rateLimited, 'no'),
        'Too many wrong passwords. Try again in a while.',
      ),
      (
        const ApiException(
          ErrorCode.ssoDomain,
          'addresses in this domain belong to the single sign-on at '
          'https://idp.example: sign in with it instead',
        ),
        'addresses in this domain belong to the single sign-on at '
            'https://idp.example: sign in with it instead',
      ),
      (
        const ApiException(
          ErrorCode.ssoDomain,
          "this account's address follows its single sign-on provider: "
          'change it there',
        ),
        "this account's address follows its single sign-on provider: "
            'change it there',
      ),
    ]) {
      api.changeFailure = refusal;
      await tester.tap(find.text('Change address'));
      await tester.pumpAndSettle();
      await tester.tap(find.text('Change'));
      await tester.pumpAndSettle();

      expect(find.text(said), findsOneWidget, reason: said);
      expect(find.text('Change address'), findsWidgets, reason: said);

      await tester.tap(find.text('Cancel'));
      await tester.pumpAndSettle();
    }

    expect(find.text('ada@example.com'), findsOneWidget);
  });

  testWidgets('Cancel changes nothing', (tester) async {
    await open(tester, EmailState.available);

    await tester.tap(find.text('Change address'));
    await tester.pumpAndSettle();
    await tester.tap(find.text('Cancel'));
    await tester.pumpAndSettle();

    expect(api.emailCalls, isEmpty);
    expect(find.text('ada@example.com'), findsOneWidget);
  });

  testWidgets('an address that cannot be read says so, and Retry reads it '
      'again', (tester) async {
    api.accountFailure = const ApiException(ErrorCode.unavailable, 'down');
    await open(tester, EmailState.unconfirmed);

    expect(find.text('Cannot read your email address: down'), findsOneWidget);

    api.accountFailure = null;
    await tester.tap(find.text('Retry'));
    await tester.pumpAndSettle();

    expect(find.text('ada@example.com'), findsOneWidget);
  });
}
