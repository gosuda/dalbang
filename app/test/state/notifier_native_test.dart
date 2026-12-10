import 'package:dalbang/state/notifier.dart';
import 'package:dalbang/state/notifier_native.dart';
import 'package:flutter_test/flutter_test.dart';

void main() {
  test('a tapped notification names its notice and bot, and nothing else', () {
    final opening = openingOf(
      noticePayload(const Notice('card:ap-1', 'Scout', 'Act', botId: 'bot-1')),
    );
    expect((opening?.botId, opening?.noticeId), ('bot-1', 'card:ap-1'));
    expect(
      openingOf(noticePayload(const Notice('computer', 'Failed', ''))),
      isNull,
    );
    expect(openingOf(null), isNull);
  });

  test('openings wait for the app to take them, once', () {
    final openings = Openings();
    var told = 0;
    openings
      ..open(const Opening('bot-1'))
      ..addListener(() => told++)
      ..open(const Opening('bot-2'));
    expect(told, 1);
    expect(openings.take()?.botId, 'bot-2');
    expect(openings.take(), isNull);
  });
}
