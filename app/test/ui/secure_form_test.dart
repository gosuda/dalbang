import 'dart:convert';

import 'package:dalbang/api/api.dart';
import 'package:flutter/services.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:material_ui/material_ui.dart';

import '../fakes.dart';
import '../harness.dart';
import '../secrets.dart';

void main() {
  late FakeApi api;
  late ShellHarness h;

  setUp(() {
    useMemoryPrefs();
    api = FakeApi()..botList = [scout, other];
  });

  Future<void> openScout(WidgetTester tester) async {
    h = ShellHarness(tester, api, FakeNotifier());
    await h.open();
    await h.select('Scout');
  }

  SecureFormRequested request(VaultKind kind) => SecureFormRequested(
    formId: 'form-1',
    taskId: 'task-1',
    kind: kind,
    name: 'Shop login',
    reason: 'The shop asks me to sign in.',
    origins: const ['https://shop.example.com'],
  );

  Future<void> openForm(WidgetTester tester) async {
    await tester.tap(find.text('Open form'));
    await tester.pumpAndSettle();
  }

  testWidgets('a value pastes in, and never copies out', (tester) async {
    final value = randomSecret();
    String? copied;
    tester.binding.defaultBinaryMessenger.setMockMethodCallHandler(
      SystemChannels.platform,
      (call) async => switch (call.method) {
        'Clipboard.getData' => {'text': value},
        'Clipboard.hasStrings' => {'value': true},
        'Clipboard.setData' => () {
          copied = (call.arguments as Map)['text'] as String?;
        }(),
        _ => null,
      },
    );
    addTearDown(
      () => tester.binding.defaultBinaryMessenger.setMockMethodCallHandler(
        SystemChannels.platform,
        null,
      ),
    );
    await openScout(tester);
    await h.emit(request(VaultKind.login));
    await openForm(tester);

    final field = find.widgetWithText(TextField, 'Password');
    await tester.tap(field);
    await tester.pump();
    Future<void> chord(LogicalKeyboardKey key) async {
      await tester.sendKeyDownEvent(LogicalKeyboardKey.control);
      await tester.sendKeyEvent(key);
      await tester.sendKeyUpEvent(LogicalKeyboardKey.control);
      await tester.pump();
    }

    await chord(LogicalKeyboardKey.keyV);
    expect(tester.widget<TextField>(field).controller!.text, value);

    await chord(LogicalKeyboardKey.keyA);
    await chord(LogicalKeyboardKey.keyC);
    expect(copied, isNull);
    await h.close();
  });

  testWidgets('a login form sends the typed values, which never show again', (
    tester,
  ) async {
    final semantics = tester.ensureSemantics();
    final password = randomSecret();
    await openScout(tester);
    await h.emit(request(VaultKind.login));
    await openForm(tester);

    final field = find.widgetWithText(TextField, 'Password');
    expect(tester.widget<TextField>(field).obscureText, isTrue);
    expect(
      tester
          .widget<FilledButton>(find.widgetWithText(FilledButton, 'Send'))
          .onPressed,
      isNull,
      reason: 'a login needs its password',
    );
    await tester.enterText(find.widgetWithText(TextField, 'Username'), 'ada');
    await tester.enterText(field, password);
    await tester.pump();
    await tester.tap(find.text('Save in the vault for later tasks'));
    await tester.tap(find.widgetWithText(FilledButton, 'Send'));
    await tester.pumpAndSettle();

    final answer = api.answers['form-1']!;
    expect(answer.toJson(), {
      'username': 'ada',
      'values': {'password': password},
      'save': false,
    });
    expect(find.text('Sent to the vault'), findsNothing);
    await h.emit(
      const SecureFormClosed(
        formId: 'form-1',
        taskId: 'task-1',
        outcome: FormOutcome.submitted,
      ),
    );
    expect(find.text('Sent to the vault'), findsOneWidget);
    expectNotShown(tester, [password]);
    expect(answer.toString(), isNot(contains(password)));
    await h.close();
    semantics.dispose();
  });

  testWidgets(
    'a card form needs the number and expiry, and sends every field',
    (tester) async {
      final values = {for (final f in VaultKind.card.fields) f: randomSecret()};
      await openScout(tester);
      await h.emit(request(VaultKind.card));
      await openForm(tester);
      expect(find.widgetWithText(TextField, 'Username'), findsNothing);

      for (final MapEntry(key: field, value: value) in values.entries) {
        final label = {
          'number': 'Card number',
          'expiry': 'Expiry (MM/YY)',
          'security_code': 'Security code',
          'holder': 'Name on the card',
          'billing_address': 'Billing address',
        }[field]!;
        await tester.enterText(find.widgetWithText(TextField, label), value);
      }
      await tester.pump();
      await tester.tap(find.widgetWithText(FilledButton, 'Send'));
      await tester.pumpAndSettle();

      expect(api.answers['form-1']!.toJson()['values'], values);
      expectNotShown(tester, values.values);
      await h.close();
    },
  );

  testWidgets('a failed answer leaves the form open, and shows no value', (
    tester,
  ) async {
    final value = randomSecret();
    api.formFailure = ApiException(ErrorCode.invalid, 'values.value: too long');
    await openScout(tester);
    await h.emit(request(VaultKind.secureValue));
    await openForm(tester);
    await tester.enterText(find.widgetWithText(TextField, 'Value'), value);
    await tester.pump();
    await tester.tap(find.widgetWithText(FilledButton, 'Send'));
    await tester.pumpAndSettle();

    expect(find.textContaining('The form was not sent'), findsOneWidget);
    expect(find.text('Open form'), findsOneWidget);
    expectNotShown(tester, [value]);
    await h.close();
  });

  testWidgets('Decline declines, and the prompt says so', (tester) async {
    await openScout(tester);
    await h.emit(request(VaultKind.login));
    await tester.tap(find.text('Decline'));
    await tester.pump();
    expect(api.declined, ['form-1']);
    await h.emit(
      const SecureFormClosed(
        formId: 'form-1',
        taskId: 'task-1',
        outcome: FormOutcome.declined,
      ),
    );
    expect(find.text('Declined'), findsOneWidget);
    expect(find.text('Open form'), findsNothing);
    await h.close();
  });

  test('a Secret never prints and never encodes on its own', () {
    final value = randomSecret();
    final secret = Secret(value);
    expect('$secret', isNot(contains(value)));
    expect(
      () => jsonEncode(secret),
      throwsA(isA<JsonUnsupportedObjectError>()),
    );
    expect(
      () => jsonEncode({'v': secret}),
      throwsA(isA<JsonUnsupportedObjectError>()),
    );
    final input = VaultItemInput(
      name: 'Key',
      kind: VaultKind.commandVariable,
      envName: 'API_KEY',
      values: {'value': secret},
    );
    expect('$input', isNot(contains(value)));
    expect(input.toJson()['values'], {'value': value});
  });
}
