// The policy rules of docs/api.md, as cases written from the document.
import 'package:dalbang/api/api.dart';
import 'package:dalbang/state/policy_check.dart';
import 'package:flutter_test/flutter_test.dart';

TeamPolicy policy(
  NetworkMode mode, [
  List<String> rules = const [],
  int messages = 0,
  int computers = 0,
]) => TeamPolicy(
  network: NetworkPolicy(mode, rules),
  retention: Retention(messagesDays: messages, computersDays: computers),
);

void main() {
  test(
    'a rule is a prefix whose address ends at its length, or a host name',
    () {
      const valid = [
        '203.0.113.0/24',
        '0.0.0.0/0',
        '198.51.100.7/32',
        '2001:db8::/32',
        'example.com',
        '*.example.com',
        'a-b.example.org',
        'EXAMPLE.com',
      ];
      const invalid = [
        '203.0.113.1/24',
        '203.0.113.0/33',
        '203.0.113.0/024',
        '2001:db8::1/32',
        '203.0.113.0/',
        'example',
        '*.com',
        '-a.example.com',
        'a-.example.com',
        'exa_mple.com',
        'example..com',
        '*example.com',
        'https://example.com',
        '',
      ];
      for (final rule in valid) {
        expect(ruleProblem(rule), isNull, reason: rule);
      }
      for (final rule in invalid) {
        expect(ruleProblem(rule), isNotNull, reason: rule);
      }
    },
  );

  test('each mode takes the rules the document says, under network.rules', () {
    expect(checkPolicy(policy(NetworkMode.allowAll)), isEmpty);
    expect(checkPolicy(policy(NetworkMode.allowAll, ['example.com'])).keys, [
      'network.rules',
    ]);
    expect(checkPolicy(policy(NetworkMode.allowlistOnly)).keys, [
      'network.rules',
    ]);
    expect(checkPolicy(policy(NetworkMode.denyListed)), isEmpty);
    expect(checkPolicy(policy(NetworkMode.defaultsAndAllowlist)), isEmpty);
    expect(
      checkPolicy(policy(NetworkMode.denyListed, ['a.com', 'a.com'])).keys,
      ['network.rules'],
    );
    final most = [for (var i = 0; i < 200; i++) 'host$i.example.com'];
    expect(checkPolicy(policy(NetworkMode.allowlistOnly, most)), isEmpty);
    expect(
      checkPolicy(policy(NetworkMode.allowlistOnly, [...most, 'one.more.com']))
          .keys,
      ['network.rules'],
    );
  });

  test('each retention period is 0 or 30 to 365 days, under its own field', () {
    for (final days in [0, 30, 90, 365]) {
      expect(
        checkPolicy(policy(NetworkMode.allowAll, const [], days, days)),
        isEmpty,
        reason: '$days',
      );
    }
    for (final days in [-1, 1, 29, 366]) {
      expect(checkPolicy(policy(NetworkMode.allowAll, const [], days)).keys, [
        'retention.messages_days',
      ], reason: '$days');
      expect(
        checkPolicy(policy(NetworkMode.allowAll, const [], 0, days)).keys,
        ['retention.computers_days'],
        reason: '$days',
      );
    }
  });
}
