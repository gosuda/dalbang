// Holds the client's decoders to the server's recorded wire:
// cmd/dalbang/native_test.go runs the server through the native app's
// sign-in, a Web Push subscription and an attention, and requires its
// output, with per-run values replaced, to equal this file. A change on
// either side fails one of the two tests.
import 'dart:convert';
import 'dart:io';

import 'package:dalbang/api/api.dart';
import 'package:flutter_test/flutter_test.dart';

void main() {
  final wire = jsonDecode(
    File('test/testdata/wire/native.json').readAsStringSync(),
  ) as Map<String, Object?>;
  JsonObject recorded(String name) =>
      JsonObject(wire[name]! as Map<String, Object?>);

  test('the status offers Web Push with its key, and email', () {
    final status = ServerStatus.decode(recorded('server_status'));
    expect(status.pushKey, '<push_key>');
    expect(status.email, EmailState.available);
  });

  test('the token answer is a session', () {
    final session = Session.decode(recorded('app_sign_in_token'));
    expect(session.accessToken, '<access_token>');
    expect(session.refreshToken, '<refresh_token>');
  });

  test('the subscription the client sends has the fields the server took', () {
    final input = PushSubscriptionInput(
      endpoint: Uri(scheme: 'https', host: 'push.example.com'),
      p256dh: 'p',
      auth: 'a',
    );
    expect(
      _shape(jsonDecode(jsonEncode(input.toJson()))),
      _shape(wire['push_subscription_request']),
    );
  });

  test('attention.raised and attention.ended decode from their frames', () {
    EventPayload? payload(String name) {
      final frame = recorded(name);
      return decodeEventPayload(
        frame.string('kind'),
        frame.integer('kind_version'),
        frame.object('payload'),
      );
    }

    final raised = payload('attention_raised')! as AttentionRaised;
    expect(raised.attentionId, '<attention_id>');
    expect(raised.kind, AttentionKind.approval);
    // The recorded IDs are placeholders, so whether the end names the
    // raised attention is cmd/dalbang/native_test.go's to check.
    expect(payload('attention_ended'), isA<AttentionEnded>());
  });
}

/// _shape is v with every leaf replaced by its type, so two JSON values
/// with the same fields and kinds of value compare equal.
Object? _shape(Object? v) => switch (v) {
  final Map<String, Object?> m => {
    for (final e in m.entries) e.key: _shape(e.value),
  },
  final List<Object?> l => l.map(_shape).toList(),
  _ => v.runtimeType.toString(),
};
