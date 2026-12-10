// The checks of a team policy that the client makes before it saves, keyed
// by the field names docs/api.md gives every policy error, so a check here
// and a refusal from the server show under the same input. The server's
// check is the one that counts.
library;

import '../api/api.dart';

/// The most rules a policy holds.
const maxNetworkRules = 200;

/// The shortest and longest periods a team may keep data for; 0 keeps it.
const minRetentionDays = 30;
const maxRetentionDays = 365;

/// checkPolicy returns the first problem of each policy field, by field.
Map<String, String> checkPolicy(TeamPolicy policy) {
  final problems = <String, String>{};
  final network = policy.network;
  final rules = network.rules;
  final rulesProblem = switch (network.mode) {
    NetworkMode.allowAll when rules.isNotEmpty =>
      'must be empty under allow_all',
    NetworkMode.allowlistOnly when rules.isEmpty =>
      'must name at least one destination under allowlist_only',
    _ when rules.length > maxNetworkRules =>
      'must hold at most $maxNetworkRules rules',
    _ when rules.toSet().length != rules.length => 'must name each rule once',
    _ => rules.map(ruleProblem).nonNulls.firstOrNull,
  };
  if (rulesProblem != null) {
    problems[PolicyField.rules] = rulesProblem;
  }
  for (final (field, days) in [
    (PolicyField.messagesDays, policy.retention.messagesDays),
    (PolicyField.computersDays, policy.retention.computersDays),
  ]) {
    if (days != 0 && (days < minRetentionDays || days > maxRetentionDays)) {
      problems[field] =
          'must be 0 or $minRetentionDays to $maxRetentionDays days';
    }
  }
  return problems;
}

/// ruleProblem says what is wrong with rule, or null for a CIDR prefix
/// with no address bits past its length, or a host name of two or more
/// labels of letters, digits and inner hyphens, under an optional "*.".
String? ruleProblem(String rule) {
  final slash = rule.indexOf('/');
  if (slash >= 0) {
    return _prefixOk(rule.substring(0, slash), rule.substring(slash + 1))
        ? null
        : '$rule must be a CIDR prefix whose address ends at its length, '
              'such as 203.0.113.0/24';
  }
  return _hostName(rule.startsWith('*.') ? rule.substring(2) : rule)
      ? null
      : '$rule must be a CIDR prefix such as 203.0.113.0/24, or a host name '
            'such as example.com or *.example.com';
}

bool _prefixOk(String address, String length) {
  final List<int> bytes;
  try {
    bytes = address.contains(':')
        ? Uri.parseIPv6Address(address)
        : Uri.parseIPv4Address(address);
  } on FormatException {
    return false;
  }
  final bits = int.tryParse(length);
  if (bits == null ||
      '$bits' != length ||
      bits < 0 ||
      bits > bytes.length * 8) {
    return false;
  }
  for (var i = bits; i < bytes.length * 8; i++) {
    if (bytes[i ~/ 8] & (0x80 >> (i % 8)) != 0) {
      return false;
    }
  }
  return true;
}

final _label = RegExp(r'^[A-Za-z0-9](?:[A-Za-z0-9-]{0,61}[A-Za-z0-9])?$');

bool _hostName(String name) {
  final labels = name.split('.');
  return name.length <= 253 &&
      labels.length >= 2 &&
      labels.every(_label.hasMatch);
}
