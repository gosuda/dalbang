import 'package:dalbang/api/api.dart';
import 'package:dalbang/ui/pages.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:material_ui/material_ui.dart';

import '../fakes.dart';
import '../harness.dart';

PublishedPage page(String id, PageAccess access) => PublishedPage(
  id: id,
  botId: scout.id,
  title: 'Report $id',
  format: PageFormat.markdown,
  access: access,
);

void main() {
  late FakeApi api;
  late FakeBrowser browser;

  setUp(() {
    api = FakeApi();
    browser = FakeBrowser();
  });

  Future<void> open(WidgetTester tester) async {
    await tester.pumpWidget(
      MaterialApp(
        home: PagesScreen(pages: api, bots: const [scout], browser: browser),
      ),
    );
    await tester.pumpAndSettle();
  }

  IconButton button(WidgetTester tester, String tooltip) => tester.widget(
    find.ancestor(
      of: find.byTooltip(tooltip),
      matching: find.byType(IconButton),
    ),
  );

  testWidgets('lists each page with its bot, format and who reads it', (
    tester,
  ) async {
    api.pageList = [page('A', PageAccess.link), page('B', PageAccess.account)];
    await open(tester);
    expect(
      find.text('Scout · Markdown · Anyone with the link'),
      findsOneWidget,
    );
    expect(
      find.text(
        'Scout · Markdown · Anyone signed in to this server · Opens in the '
        'web app',
      ),
      findsOneWidget,
    );
  });

  testWidgets('on a device, a link page opens in the system browser and a '
      'signed-in page does not, since a browser sends no session', (
    tester,
  ) async {
    api.pageList = [page('A', PageAccess.link), page('B', PageAccess.private)];
    await open(tester);
    await tester.tap(find.byTooltip('Open Report A'));
    await tester.pump();
    expect(browser.shown, [Uri.parse('https://dalbang.test/p/A')]);
    expect(button(tester, 'Open Report B').onPressed, isNull);
  });

  testWidgets('deletes a page after asking', (tester) async {
    api.pageList = [page('A', PageAccess.link)];
    await open(tester);
    await tester.tap(find.byTooltip('Delete Report A'));
    await tester.pumpAndSettle();
    await tester.tap(find.widgetWithText(FilledButton, 'Delete'));
    await tester.pumpAndSettle();
    expect(api.pageCalls, ['delete A']);
    expect(find.text('Your bots have published no pages.'), findsOneWidget);
  });
}
