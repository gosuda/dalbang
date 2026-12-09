import 'dart:async';

import 'package:flutter/foundation.dart';
import 'package:flutter/services.dart';

import '../api/api.dart';
import '../state/surfaces.dart';
import 'canvas.dart';
import 'input.dart';
import 'lease.dart';

/// ScreenSession is the one screen socket the live view's three sizes
/// share, so moving between the chip, the side panel and the full screen
/// keeps the screen and the lease. It is open while any view is attached
/// and the computer is ready.
final class ScreenSession extends ChangeNotifier {
  ScreenSession(this._api) {
    _lease = LeaseKeeper(_send)..addListener(notifyListeners);
    _pointer = PointerPacer(_sendInput);
    canvas.addListener(notifyListeners);
  }

  /// The key that takes the keyboard back from the desktop while the
  /// person has control, as a VNC viewer's menu key does. It never reaches
  /// the desktop.
  static final releaseKey = LogicalKeyboardKey.f8;

  final ScreenApi _api;
  final canvas = ScreenCanvas();
  final _keys = KeyTracker();
  late final LeaseKeeper _lease;
  late final PointerPacer _pointer;
  ScreenLink? _link;
  StreamSubscription<ScreenFrame>? _frames;
  var _views = 0;
  var _ready = false;
  var _phase = ScreenPhase.idle;
  var _disposed = false;
  var _quiet = false;

  /// What the last frame or ending said, for the person.
  String? notice;

  ScreenPhase get phase => _phase;

  /// Whether input reaches the desktop: the server granted the lease.
  bool get held => _lease.held;

  /// Whether the person asked for control or has it; "I'm done" shows
  /// while this holds.
  bool get wanted => _lease.wanted;

  /// attach and detach count the views that show the screen. A view
  /// attaches as it enters the tree and detaches as it leaves, while the
  /// tree takes no rebuilds, so the change is told to listeners after.
  void attach() {
    _views++;
    _quiet = true;
    _sync();
    _quiet = false;
    scheduleMicrotask(_notify);
  }

  /// detach closes the socket only after the current frame, so a view that
  /// replaces another, as the full screen does the panel, keeps the lease.
  void detach() {
    _views--;
    scheduleMicrotask(() {
      if (!_disposed) {
        _sync();
      }
    });
  }

  void _notify() {
    if (!_disposed && !_quiet) {
      notifyListeners();
    }
  }

  /// computerReady opens the socket when a view wants it, and closes it
  /// when the computer stops.
  set computerReady(bool ready) {
    if (_ready != ready) {
      _ready = ready;
      if (!ready && _link == null) {
        _phase = ScreenPhase.idle;
      }
      _sync();
    }
  }

  void _sync() {
    final want = _views > 0 && _ready;
    if (want && _link == null && _phase != ScreenPhase.unavailable) {
      _connect();
    } else if (!want && _link != null) {
      _disconnect(ScreenPhase.idle);
    }
  }

  /// retry opens the socket again after it ended.
  void retry() {
    if (_link == null) {
      _phase = ScreenPhase.idle;
      notice = null;
      _sync();
      notifyListeners();
    }
  }

  void _connect() {
    final link = _api.openScreen();
    _link = link;
    _phase = canvas.image == null ? ScreenPhase.waiting : ScreenPhase.showing;
    notice = null;
    var unavailable = false;
    _frames = link.frames.listen(
      (frame) {
        if (frame case ErrorFrame(
          error: ApiException(code: ErrorCode.unavailable),
        )) {
          unavailable = true;
        }
        _onFrame(frame);
      },
      onError: (Object e) {
        notice = 'The screen stopped: $e';
        notifyListeners();
      },
      onDone: () {
        if (identical(_link, link)) {
          _lease.onClosed();
          _link = null;
          _frames = null;
          _phase = unavailable ? ScreenPhase.unavailable : ScreenPhase.closed;
          if (!unavailable) {
            notice ??= 'Disconnected.';
          }
          notifyListeners();
        }
      },
    );
    _notify();
  }

  void _disconnect(ScreenPhase phase) {
    _lease.onClosed();
    unawaited(_frames?.cancel());
    unawaited(_link?.close());
    _frames = null;
    _link = null;
    _phase = phase;
    _notify();
  }

  void _onFrame(ScreenFrame frame) {
    switch (frame) {
      case ScreenResize(:final width, :final height):
        canvas.resize(width, height);
        _phase = ScreenPhase.showing;
      case final ScreenTile tile:
        canvas.addTile(tile).catchError((Object e) {
          notice = 'The screen stopped: $e';
          unawaited(_link?.close());
        });
      case final LeaseFrame lease:
        _lease.onLease(lease);
      case final ErrorFrame error:
        _lease.onError(error);
        notice = switch (error) {
          ErrorFrame(
            replyTo: 'acquire' || 'renew' || 'key' || 'pointer' || 'text',
            error: ApiException(code: ErrorCode.forbidden),
          ) =>
            'Someone else has control now.',
          ErrorFrame(error: ApiException(code: ErrorCode.expired)) =>
            'Control lapsed. Take control again.',
          ErrorFrame(error: ApiException(code: ErrorCode.unavailable)) => null,
          ErrorFrame(:final error) => error.toString(),
        };
    }
    notifyListeners();
  }

  void takeControl() {
    if (_phase == ScreenPhase.showing) {
      _lease.takeControl();
    }
  }

  /// done gives control back; input stops at once.
  void done() => _lease.done();

  void _send(ScreenMessage message) => _link?.send(message);

  void _sendInput(ScreenMessage message) {
    if (_lease.held) {
      _send(message);
    }
  }

  void press(PointerInput at) => _pointer.press(at);

  void move(PointerInput at) => _pointer.move(at);

  /// key sends event to the desktop under the lease, and reports whether
  /// it was taken. The release key is never sent.
  bool key(KeyEvent event) {
    if (!_lease.held || event.logicalKey == releaseKey) {
      return false;
    }
    final input = _keys.onKey(event);
    if (input != null) {
      _send(input);
    }
    return true;
  }

  /// releaseKeys lets go of every key held on the desktop, for when their
  /// key-ups can no longer reach the screen.
  void releaseKeys() => _keys.releaseAll().forEach(_sendInput);

  /// type sends committed text, in chunks the socket takes.
  void type(String text) => textChunks(text).forEach(_sendInput);

  @override
  void dispose() {
    _disposed = true;
    unawaited(_frames?.cancel());
    unawaited(_link?.close());
    _pointer.dispose();
    _lease.dispose();
    canvas.dispose();
    super.dispose();
  }
}
