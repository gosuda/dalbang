import 'package:dalbang/api/api.dart';
import 'package:dalbang/ui/vault.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:material_ui/material_ui.dart';

import '../fakes.dart';
import '../secrets.dart';

void main() {
  late FakeApi api;

  setUp(() => api = FakeApi());

  Future<void> open(WidgetTester tester) async {
    await tester.pumpWidget(MaterialApp(home: VaultScreen(vault: api)));
    await tester.pumpAndSettle();
  }

  testWidgets('lists what an item is and where it fills, never a value', (
    tester,
  ) async {
    api.items = const [
      VaultItem(
        id: 'i1',
        name: 'Shop login',
        kind: VaultKind.login,
        origins: ['https://shop.example.com'],
        username: 'ada@example.com',
      ),
      VaultItem(
        id: 'i2',
        name: 'Visa',
        kind: VaultKind.card,
        origins: ['https://shop.example.com'],
        cardLast4: '4242',
      ),
      VaultItem(
        id: 'i3',
        name: 'Deploy key',
        kind: VaultKind.commandVariable,
        envName: 'DEPLOY_KEY',
      ),
    ];
    await open(tester);

    expect(
      find.text('Login · ada@example.com · https://shop.example.com'),
      findsOneWidget,
    );
    expect(
      find.text('Payment card · ending 4242 · https://shop.example.com'),
      findsOneWidget,
    );
    expect(find.text('Command variable · DEPLOY_KEY'), findsOneWidget);
  });

  testWidgets(
    'creates a login with its values, and the fields empty as it sends',
    (tester) async {
      final password = randomSecret();
      await open(tester);
      await tester.tap(find.text('New item'));
      await tester.pumpAndSettle();
      await tester.enterText(
        find.widgetWithText(TextField, 'Name'),
        'Shop login',
      );
      await tester.enterText(
        find.widgetWithText(TextField, 'Origins, one per line'),
        'https://shop.example.com\n\nhttps://pay.example.com',
      );
      await tester.enterText(find.widgetWithText(TextField, 'Username'), 'ada');
      final field = find.widgetWithText(TextField, 'Password');
      expect(tester.widget<TextField>(field).obscureText, isTrue);
      await tester.enterText(field, password);
      await tester.pump();
      await tester.tap(find.text('Save'));
      await tester.pumpAndSettle();

      expect(api.vaultInputs.single.toJson(), {
        'name': 'Shop login',
        'kind': 'login',
        'origins': ['https://shop.example.com', 'https://pay.example.com'],
        'username': 'ada',
        'values': {'password': password},
      });
      expect(find.byType(AlertDialog), findsNothing);
      expect(find.text('Shop login'), findsOneWidget);
      expectNotShown(tester, [password]);
    },
  );

  testWidgets('a refused save keeps the dialog, with its fields emptied', (
    tester,
  ) async {
    final value = randomSecret();
    api.vaultFailure = const ApiException(
      ErrorCode.invalid,
      'must start with https://',
      field: 'origins',
    );
    await tester.pumpWidget(
      MaterialApp(
        home: Scaffold(body: VaultItemDialog(vault: api)),
      ),
    );
    await tester.tap(find.text('Login'));
    await tester.pumpAndSettle();
    await tester.tap(find.text('Secure value').last);
    await tester.pumpAndSettle();
    await tester.enterText(find.widgetWithText(TextField, 'Name'), 'Token');
    await tester.enterText(find.widgetWithText(TextField, 'Value'), value);
    await tester.pump();
    await tester.tap(find.text('Save'));
    await tester.pumpAndSettle();

    expect(find.text('origins: must start with https://'), findsOneWidget);
    expect(find.byType(VaultItemDialog), findsOneWidget);
    expectNotShown(tester, [value]);
  });

  testWidgets('an edit starts with empty values, and sends only those typed', (
    tester,
  ) async {
    api.items = const [
      VaultItem(
        id: 'i1',
        name: 'Visa',
        kind: VaultKind.card,
        origins: ['https://shop.example.com'],
        cardLast4: '4242',
      ),
    ];
    final code = randomSecret();
    await open(tester);
    await tester.tap(find.text('Visa'));
    await tester.pumpAndSettle();

    expect(find.text('Edit Visa'), findsOneWidget);
    expect(find.text('Empty keeps the saved value'), findsWidgets);
    await tester.enterText(
      find.widgetWithText(TextField, 'Security code'),
      code,
    );
    await tester.tap(find.text('Save'));
    await tester.pumpAndSettle();

    expect(api.vaultCalls, ['update i1']);
    expect(api.vaultInputs.single.toJson()['values'], {'security_code': code});
    expect(api.vaultInputs.single.kind, VaultKind.card);
  });

  testWidgets('deletes an item only once the person confirms', (tester) async {
    api.items = const [
      VaultItem(id: 'i1', name: 'Token', kind: VaultKind.secureValue),
    ];
    await open(tester);
    await tester.tap(find.byTooltip('Delete Token'));
    await tester.pumpAndSettle();
    await tester.tap(find.text('Cancel'));
    await tester.pumpAndSettle();
    expect(api.vaultCalls, isEmpty);

    await tester.tap(find.byTooltip('Delete Token'));
    await tester.pumpAndSettle();
    await tester.tap(find.widgetWithText(FilledButton, 'Delete'));
    await tester.pumpAndSettle();
    expect(api.vaultCalls, ['delete i1']);
    expect(find.text('The vault is empty.'), findsOneWidget);
  });

  testWidgets("a server that does not serve the vault says so, with Retry", (
    tester,
  ) async {
    api.vaultFailure = notServed;
    await open(tester);
    expect(find.text('not found'), findsOneWidget);
    api.vaultFailure = null;
    await tester.tap(find.text('Retry'));
    await tester.pumpAndSettle();
    expect(find.text('The vault is empty.'), findsOneWidget);
  });
}
