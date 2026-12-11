// The service worker tags a push with the notice the page shows for the
// same subject, so the one replaces the other and the page closes both.
import 'dart:io';

import 'package:dalbang/api/api.dart';
import 'package:dalbang/state/surfaces.dart';
import 'package:flutter_test/flutter_test.dart';

void main() {
  test('the service worker tags each kind of push as the page tags its '
      'notice', () {
    final worker = File('web/push/sw.js').readAsStringSync();
    final rows = {
      for (final m in RegExp(
        r"^\s*(\w+): \['(\w+)', '(\w+)'\],$",
        multiLine: true,
      ).allMatches(worker))
        m[1]!: (m[2]!, m[3]!),
    };
    const push = {'subject_id': 'subject-1', 'bot_id': 'bot-1'};

    expect(rows.keys.toSet(), {for (final k in AttentionKind.values) k.wire});
    for (final kind in AttentionKind.values) {
      final (prefix, field) = rows[kind.wire]!;
      expect(
        '$prefix:${push[field]}',
        attentionNoticeId(kind, 'subject-1', 'bot-1'),
        reason: kind.wire,
      );
    }
    expect(worker, contains('tag: noticeTag(push)'));
  });
}
