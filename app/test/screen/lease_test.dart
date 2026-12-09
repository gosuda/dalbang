import 'package:clock/clock.dart';
import 'package:dalbang/api/api.dart';
import 'package:dalbang/screen/lease.dart';
import 'package:fake_async/fake_async.dart';
import 'package:flutter_test/flutter_test.dart';

/// The types of the messages a keeper sent, in order.
List<String> typesOf(List<ScreenMessage> sent) => [
  for (final m in sent) m.toJson()['type']! as String,
];

LeaseFrame heldFor(Duration d) =>
    LeaseFrame(held: true, expiresAt: clock.now().add(d));

void main() {
  test(
    'a held lease renews a third of the way to its expiry, at most 5 s apart',
    () {
      fakeAsync((time) {
        final sent = <ScreenMessage>[];
        final lease = LeaseKeeper(sent.add)..takeControl();
        expect(typesOf(sent), ['acquire']);
        expect(lease.held, isFalse);

        // A 15 s lease, the server's default: a third is the 5 s cap.
        lease.onLease(heldFor(const Duration(seconds: 15)));
        expect(lease.held, isTrue);
        time.elapse(const Duration(milliseconds: 4999));
        expect(typesOf(sent), ['acquire']);
        time.elapse(const Duration(milliseconds: 1));
        expect(typesOf(sent), ['acquire', 'renew']);

        // A server set to 6 s leases: renew after 2 s.
        lease.onLease(heldFor(const Duration(seconds: 6)));
        time.elapse(const Duration(milliseconds: 1999));
        expect(typesOf(sent), ['acquire', 'renew']);
        time.elapse(const Duration(milliseconds: 1));
        expect(typesOf(sent), ['acquire', 'renew', 'renew']);

        // A 60 s lease still renews every 5 s.
        lease.onLease(heldFor(const Duration(seconds: 60)));
        time.elapse(const Duration(seconds: 5));
        expect(typesOf(sent), ['acquire', 'renew', 'renew', 'renew']);
      });
    },
  );

  test('an expiry that the device clock puts in the past renews after 1 s', () {
    fakeAsync((time) {
      final sent = <ScreenMessage>[];
      final lease = LeaseKeeper(sent.add)..takeControl();
      lease.onLease(
        LeaseFrame(
          held: true,
          expiresAt: clock.now().subtract(const Duration(seconds: 30)),
        ),
      );
      time.elapse(const Duration(milliseconds: 999));
      expect(typesOf(sent), ['acquire']);
      time.elapse(const Duration(milliseconds: 1));
      expect(typesOf(sent), ['acquire', 'renew']);
    });
  });

  test("I'm done releases the lease and stops the heartbeat", () {
    fakeAsync((time) {
      final sent = <ScreenMessage>[];
      final lease = LeaseKeeper(sent.add)..takeControl();
      lease
        ..onLease(heldFor(const Duration(seconds: 15)))
        ..done();
      expect(lease.held, isFalse);
      time.elapse(const Duration(minutes: 1));
      expect(typesOf(sent), ['acquire', 'release']);

      // The server's answer to acquire, crossing the release, grants nothing.
      lease.onLease(heldFor(const Duration(seconds: 15)));
      expect(lease.held, isFalse);
      time.elapse(const Duration(minutes: 1));
      expect(typesOf(sent), ['acquire', 'release']);
    });
  });

  test(
    'a lost lease stops the heartbeat: takeover, lapse, release or close',
    () {
      final endings = <String, void Function(LeaseKeeper)>{
        'forbidden on renew': (l) => l.onError(
          const ErrorFrame(
            ApiException(ErrorCode.forbidden, 'forbidden'),
            'renew',
          ),
        ),
        'expired on input': (l) => l.onError(
          const ErrorFrame(ApiException(ErrorCode.expired, 'expired'), 'key'),
        ),
        'computer left ready': (l) => l.onError(
          const ErrorFrame(ApiException(ErrorCode.conflict, 'conflict'), null),
        ),
        'released': (l) => l.onLease(const LeaseFrame(held: false)),
        'socket closed': (l) => l.onClosed(),
      };
      for (final MapEntry(key: name, value: end) in endings.entries) {
        fakeAsync((time) {
          final sent = <ScreenMessage>[];
          final lease = LeaseKeeper(sent.add)..takeControl();
          lease.onLease(heldFor(const Duration(seconds: 15)));
          end(lease);
          expect(lease.held, isFalse, reason: name);
          expect(lease.wanted, isFalse, reason: name);
          time.elapse(const Duration(minutes: 1));
          expect(typesOf(sent), ['acquire'], reason: name);
        });
      }
    },
  );

  test(
    'taking control again before the release is answered holds the new lease',
    () {
      fakeAsync((time) {
        final sent = <ScreenMessage>[];
        final lease = LeaseKeeper(sent.add)..takeControl();
        lease
          ..onLease(heldFor(const Duration(seconds: 15)))
          ..done()
          ..takeControl();
        expect(typesOf(sent), ['acquire', 'release', 'acquire']);

        // The server answers the release, then the new acquire, in order.
        lease.onLease(const LeaseFrame(held: false));
        expect(lease.wanted, isTrue);
        lease.onLease(heldFor(const Duration(seconds: 15)));
        expect(lease.held, isTrue);
        time.elapse(const Duration(seconds: 5));
        expect(typesOf(sent), ['acquire', 'release', 'acquire', 'renew']);
      });
    },
  );

  test('a grant that crosses a release is not taken for the next request', () {
    fakeAsync((time) {
      final sent = <ScreenMessage>[];
      final lease = LeaseKeeper(sent.add)..takeControl();
      lease
        ..done()
        ..takeControl();

      // The answer to the first acquire, which the release gives back.
      lease.onLease(heldFor(const Duration(seconds: 15)));
      expect(lease.held, isFalse);
      lease.onLease(const LeaseFrame(held: false));
      expect(lease.held, isFalse);
      lease.onLease(heldFor(const Duration(seconds: 15)));
      expect(lease.held, isTrue);
    });
  });

  test('an invalid message leaves the lease held and beating', () {
    fakeAsync((time) {
      final sent = <ScreenMessage>[];
      final lease = LeaseKeeper(sent.add)..takeControl();
      lease
        ..onLease(heldFor(const Duration(seconds: 15)))
        ..onError(
          const ErrorFrame(
            ApiException(ErrorCode.invalid, 'too long', field: 'text'),
            'text',
          ),
        );
      expect(lease.held, isTrue);
      time.elapse(const Duration(seconds: 5));
      expect(typesOf(sent), ['acquire', 'renew']);
    });
  });
}
