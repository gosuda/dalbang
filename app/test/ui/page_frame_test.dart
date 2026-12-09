import 'dart:io';

import 'package:dalbang/ui/page_frame.dart';
import 'package:flutter_test/flutter_test.dart';

/// The directives of a Content-Security-Policy, by name.
Map<String, String> directives(String policy) => {
  for (final d in policy.split(';'))
    if (d.trim().isNotEmpty)
      d.trim().split(' ').first: d.trim().split(' ').skip(1).join(' '),
};

/// The policy docs/api.md gives /p/{id}, by directive.
Map<String, String> documentedPolicy() {
  final api = File('../docs/api.md').readAsStringSync();
  final quoted = RegExp(r"`Content-Security-Policy: (sandbox[^`]*)`")
      .firstMatch(api.replaceAll(RegExp(r'\s*\n\s*'), ' '))!
      .group(1)!;
  return directives(quoted);
}

void main() {
  test('the frame sandbox has the flags docs/api.md gives /p/{id}, and none '
      "that gives the page script, the app's origin or its tab", () {
    final tokens = pageSandbox.split(' ').where((t) => t.isNotEmpty).toSet();
    final documented = documentedPolicy()['sandbox']!
        .split(' ')
        .where((t) => t.isNotEmpty);
    expect(tokens, documented.toSet());
    expect(tokens, isNot(contains('allow-scripts')));
    expect(tokens.where((t) => t.contains('same-origin')), isEmpty);
    expect(tokens.where((t) => t.contains('top-navigation')), isEmpty);
    expect(tokens, isNot(contains('allow-forms')));
  });

  test('a framed page runs under the policy docs/api.md gives /p/{id}, set '
      'before any of its own markup', () {
    // The oracle is the policy as docs/api.md writes it, less the two
    // directives a document cannot set itself: the frame's sandbox
    // attribute stands for sandbox, and frame-ancestors binds only headers.
    final documented = documentedPolicy()
      ..remove('sandbox')
      ..remove('frame-ancestors');

    const page = '<p>Hello</p><script>fetch("/v1/me")</script>';
    final framed = framedDocument(page);
    final meta = RegExp(
      r'^<!DOCTYPE html><meta http-equiv="Content-Security-Policy" '
      r'content="([^"]*)">',
    ).firstMatch(framed)!;
    expect(directives(meta.group(1)!), documented);
    expect(framed.substring(meta.end), page);
  });
}
