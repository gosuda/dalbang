import 'dart:math';

import 'package:flutter/rendering.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:material_ui/material_ui.dart';

final _random = Random.secure();

/// randomSecret makes a value no code under test could hold by chance:
/// letters, digits and Hangul, made fresh on every run.
String randomSecret() {
  const alphabet = 'abcdefghijkmnpqrstuvwxyzABCDEFGHJKLMNPQRSTUVWXYZ23456789';
  final buffer = StringBuffer('s');
  for (var i = 0; i < 18; i++) {
    buffer.write(alphabet[_random.nextInt(alphabet.length)]);
  }
  buffer.writeCharCode(0xAC00 + _random.nextInt(11172));
  return buffer.toString();
}

/// shownTexts is every string the screen holds for a person: the text of
/// every Text, RichText and editable field, and every label, value, hint
/// and tooltip in the semantics tree.
List<String> shownTexts(WidgetTester tester) {
  final texts = <String>[
    for (final e in find.byType(RichText).evaluate())
      (e.widget as RichText).text.toPlainText(),
    for (final e in find.byType(EditableText).evaluate())
      (e.widget as EditableText).controller.text,
  ];
  void visit(SemanticsNode node) {
    final data = node.getSemanticsData();
    texts.addAll([data.label, data.value, data.hint, data.tooltip]);
    node.visitChildren((child) {
      visit(child);
      return true;
    });
  }

  for (final view in tester.binding.renderViews) {
    if (view.owner?.semanticsOwner?.rootSemanticsNode case final root?) {
      visit(root);
    }
  }
  return texts;
}

/// expectNotShown checks that no shown string holds any of secrets.
void expectNotShown(WidgetTester tester, Iterable<String> secrets) {
  final shown = shownTexts(tester);
  for (final secret in secrets) {
    expect(
      shown.where((text) => text.contains(secret)),
      isEmpty,
      reason: 'a typed value is still on screen',
    );
  }
}
