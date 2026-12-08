import 'dart:async';

import 'package:clock/clock.dart';
import 'package:flutter/foundation.dart';

import '../api/api.dart';

/// LeaseKeeper holds the screen lease for "Take control" and "I'm done".
/// While held, it renews the lease a third of the way to its expiry, and at
/// least every 5 seconds, so a renewal lost to a short stall still leaves
/// time for the next. The interval comes from expires_at, as the lease's
/// length is the server's setting; it is kept at 1 second or more, since a
/// device clock ahead of the server's would otherwise make it zero.
final class LeaseKeeper extends ChangeNotifier {
  LeaseKeeper(this._send);

  static const _maxInterval = Duration(seconds: 5);
  static const _minInterval = Duration(seconds: 1);

  final void Function(ScreenMessage) _send;
  _Lease _lease = _Lease.free;
  Timer? _heartbeat;

  /// The releases sent and not yet answered. The server answers requests in
  /// order, so while one is pending, a grant answers a request sent before
  /// the release, which gives that grant back.
  int _releasing = 0;

  /// Whether input may be sent: the server has granted the lease.
  bool get held => _lease == _Lease.held;

  /// Whether the client has asked for the lease, or holds it.
  bool get wanted => _lease != _Lease.free;

  /// takeControl asks for the lease, taking it from its holder if need be.
  void takeControl() {
    if (wanted) {
      return;
    }
    _send(const AcquireLease());
    _set(_Lease.requested);
  }

  /// done gives the lease back. Input stops at once.
  void done() {
    if (!wanted) {
      return;
    }
    _stopHeartbeat();
    _send(const ReleaseLease());
    _releasing++;
    _set(_Lease.free);
  }

  /// onLease takes the server's answer to acquire, renew or release.
  void onLease(LeaseFrame frame) {
    final expiresAt = frame.expiresAt;
    if (_releasing > 0) {
      if (!frame.held && --_releasing == 0 && !wanted) {
        _drop();
      }
      return;
    }
    if (!frame.held || expiresAt == null) {
      _drop();
      return;
    }
    if (!wanted) {
      return;
    }
    _stopHeartbeat();
    final left = expiresAt.difference(clock.now()) ~/ 3;
    _heartbeat = Timer(
      left < _minInterval
          ? _minInterval
          : (left > _maxInterval ? _maxInterval : left),
      () => _send(const RenewLease()),
    );
    _set(_Lease.held);
  }

  /// onError takes an error frame. Every code but invalid, which names a bad
  /// message, means the lease is gone: taken over, expired, or ended with
  /// the session or the computer.
  void onError(ErrorFrame frame) {
    if (frame.replyTo == 'release' && _releasing > 0) {
      _releasing--;
      if (wanted) {
        return;
      }
    }
    if (frame.error.code != ErrorCode.invalid) {
      _drop();
    }
  }

  /// onClosed takes the end of the socket, which releases its lease and
  /// leaves no request to answer.
  void onClosed() {
    _releasing = 0;
    _drop();
  }

  void _drop() {
    _stopHeartbeat();
    _set(_Lease.free);
  }

  void _stopHeartbeat() {
    _heartbeat?.cancel();
    _heartbeat = null;
  }

  void _set(_Lease lease) {
    if (_lease != lease) {
      _lease = lease;
      notifyListeners();
    }
  }

  @override
  void dispose() {
    _stopHeartbeat();
    super.dispose();
  }
}

enum _Lease { free, requested, held }
