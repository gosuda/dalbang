import 'package:clock/clock.dart';
import 'package:dalbang/state/mcp_starts.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:shared_preferences/shared_preferences.dart';

import '../fakes.dart';

final t0 = DateTime.utc(2026, 12, 10, 9);

Future<T> at<T>(Duration after, Future<T> Function() body) =>
    withClock(Clock.fixed(t0.add(after)), body);

void main() {
  setUp(useMemoryPrefs);

  for (final (name, open) in <(String, McpStarts Function())>[
    ('memory', MemoryMcpStarts.new),
    ('stored', StoredMcpStarts.new),
  ]) {
    group(name, () {
      test('takes a state it was given, once', () async {
        final starts = open();
        await at(Duration.zero, () => starts.add('s-1'));

        expect(
          await at(const Duration(minutes: 1), () => starts.take('s-1')),
          isTrue,
        );
        expect(
          await at(const Duration(minutes: 1), () => starts.take('s-1')),
          isFalse,
        );
      });

      test('knows no state it was not given', () async {
        expect(await at(Duration.zero, () => open().take('s-1')), isFalse);
      });

      test(
        'forgets a sign-in after the ten minutes the server keeps it',
        () async {
          final starts = open();
          await at(Duration.zero, () => starts.add('s-1'));
          await at(Duration.zero, () => starts.add('s-2'));

          expect(
            await at(
              const Duration(minutes: 9, seconds: 59),
              () => starts.take('s-1'),
            ),
            isTrue,
          );
          expect(
            await at(const Duration(minutes: 10), () => starts.take('s-2')),
            isFalse,
          );
        },
      );
    });
  }

  group('stored', () {
    test('survives the process that started the sign-in', () async {
      await at(Duration.zero, () => StoredMcpStarts().add('s-1'));

      expect(
        await at(
          const Duration(minutes: 2),
          () => StoredMcpStarts().take('s-1'),
        ),
        isTrue,
      );
      expect(
        await at(
          const Duration(minutes: 2),
          () => StoredMcpStarts().take('s-1'),
        ),
        isFalse,
      );
    });

    test('keeps what calls that overlap each give', () async {
      final starts = StoredMcpStarts();
      await at(
        Duration.zero,
        () => Future.wait([
          starts.add('s-1'),
          starts.add('s-2'),
          starts.add('s-3'),
        ]),
      );

      expect(
        await at(
          Duration.zero,
          () => Future.wait([
            starts.take('s-1'),
            starts.take('s-2'),
            starts.take('s-3'),
          ]),
        ),
        [true, true, true],
      );
    });

    test(
      'keeps the last sixteen, and drops the lapsed when another comes',
      () async {
        final starts = StoredMcpStarts();
        await at(Duration.zero, () => starts.add('old'));
        for (var i = 0; i < 17; i++) {
          await at(const Duration(minutes: 11), () => starts.add('s-$i'));
        }

        expect(
          await at(const Duration(minutes: 11), () => starts.take('old')),
          isFalse,
        );
        expect(
          await at(const Duration(minutes: 11), () => starts.take('s-0')),
          isFalse,
        );
        expect(
          await at(const Duration(minutes: 11), () => starts.take('s-1')),
          isTrue,
        );
        expect(
          await at(const Duration(minutes: 11), () => starts.take('s-16')),
          isTrue,
        );
      },
    );

    test(
      'keeps X links apart from MCP sign-ins under the same state',
      () async {
        await at(Duration.zero, () => StoredMcpStarts().add('same'));
        await at(Duration.zero, () => StoredMcpStarts.xLinks().add('same'));

        expect(
          await at(Duration.zero, () => StoredMcpStarts.xLinks().take('same')),
          isTrue,
        );
        expect(
          await at(Duration.zero, () => StoredMcpStarts().take('same')),
          isTrue,
        );
        expect(
          await at(Duration.zero, () => StoredMcpStarts.xLinks().take('same')),
          isFalse,
        );
      },
    );

    test('reads what is no map of times as if nothing were kept', () async {
      await SharedPreferencesAsync().setString('dalbang.mcp_sign_ins', '[1, 2');
      final starts = StoredMcpStarts();

      expect(await at(Duration.zero, () => starts.take('s-1')), isFalse);
      await at(Duration.zero, () => starts.add('s-1'));
      expect(await at(Duration.zero, () => starts.take('s-1')), isTrue);
    });
  });
}
