import 'dart:async';

import 'package:flutter/gestures.dart';
import 'package:material_ui/material_ui.dart';

import '../api/api.dart';
import '../screen/canvas.dart';
import '../screen/input.dart';
import '../screen/lease.dart';

/// LiveViewScreen shows the computer's screen live. "Take control" asks for
/// the screen lease; while it is held, the pointer, the keys and a text field
/// for any language, Korean included, drive the desktop, and "I'm done"
/// gives it back.
class LiveViewScreen extends StatefulWidget {
  const LiveViewScreen({super.key, required this.screen});

  final ScreenApi screen;

  @override
  State<LiveViewScreen> createState() => _LiveViewScreenState();
}

class _LiveViewScreenState extends State<LiveViewScreen> {
  final _canvas = ScreenCanvas();
  final _keys = KeyTracker();
  final _focus = FocusNode();
  final _text = TextEditingController();
  late final _lease = LeaseKeeper(_send);
  late final _pointer = PointerPacer(_sendInput);
  late final AppLifecycleListener _lifecycle;
  ScreenLink? _link;
  StreamSubscription<ScreenFrame>? _frames;
  String? _notice;

  @override
  void initState() {
    super.initState();
    _lease.addListener(_changed);
    _canvas.addListener(_changed);
    _lifecycle = AppLifecycleListener(onStateChange: _onLifecycle);
    _connect();
  }

  @override
  void dispose() {
    unawaited(_frames?.cancel());
    unawaited(_link?.close());
    _lifecycle.dispose();
    _pointer.dispose();
    _lease.dispose();
    _canvas.dispose();
    _focus.dispose();
    _text.dispose();
    super.dispose();
  }

  void _changed() => setState(() {});

  void _connect() {
    final link = widget.screen.openScreen();
    _link = link;
    _notice = null;
    _frames = link.frames.listen(
      _onFrame,
      onError: (Object e) => setState(() => _notice = 'The screen stopped: $e'),
      onDone: () {
        _lease.onClosed();
        setState(() {
          _link = null;
          _notice ??= 'Disconnected.';
        });
      },
    );
  }

  void _onFrame(ScreenFrame frame) {
    switch (frame) {
      case ScreenResize(:final width, :final height):
        _canvas.resize(width, height);
      case final ScreenTile tile:
        _canvas.addTile(tile).catchError((Object e) {
          if (mounted) {
            setState(() => _notice = 'The screen stopped: $e');
            unawaited(_link?.close());
          }
        });
      case final LeaseFrame lease:
        _lease.onLease(lease);
      case final ErrorFrame error:
        _lease.onError(error);
        setState(
          () => _notice = switch (error) {
            ErrorFrame(
              replyTo: 'acquire' || 'renew' || 'key' || 'pointer' || 'text',
              error: ApiException(code: ErrorCode.forbidden),
            ) =>
              'Someone else has control now.',
            ErrorFrame(error: ApiException(code: ErrorCode.expired)) =>
              'Control lapsed. Take control again.',
            ErrorFrame(:final error) => error.toString(),
          },
        );
    }
  }

  void _send(ScreenMessage message) => _link?.send(message);

  void _sendInput(ScreenMessage message) {
    if (_lease.held) {
      _send(message);
    }
  }

  /// _at is where e points on the desktop. A drag that leaves the view
  /// keeps reporting, so the point is kept on the screen.
  PointerInput _at(PointerEvent e, int buttons) {
    final screen = _canvas.image!;
    return PointerInput(
      e.localPosition.dx.round().clamp(0, screen.width - 1),
      e.localPosition.dy.round().clamp(0, screen.height - 1),
      buttons,
    );
  }

  void _onScroll(PointerSignalEvent e) {
    if (e is! PointerScrollEvent || e.scrollDelta.dy == 0) {
      return;
    }
    final held = buttonsOf(e.buttons);
    final wheel = e.scrollDelta.dy < 0
        ? PointerButtons.wheelUp
        : PointerButtons.wheelDown;
    _pointer
      ..press(_at(e, held | wheel))
      ..press(_at(e, held));
  }

  KeyEventResult _onKey(FocusNode _, KeyEvent event) {
    if (!_lease.held) {
      return KeyEventResult.ignored;
    }
    final input = _keys.onKey(event);
    if (input != null) {
      _send(input);
    }
    return KeyEventResult.handled;
  }

  /// A key let go after the screen lost focus, to the text field or with the
  /// window, never reaches the screen, so leaving lets go of every key held.
  void _onFocusChange(bool focused) {
    if (!focused) {
      _releaseKeys();
    }
  }

  void _onLifecycle(AppLifecycleState state) {
    if (state != AppLifecycleState.resumed) {
      _releaseKeys();
    }
  }

  void _releaseKeys() => _keys.releaseAll().forEach(_sendInput);

  void _type() {
    final value = _text.value;
    if (value.text.isEmpty ||
        value.composing.isValid && !value.composing.isCollapsed) {
      return;
    }
    textChunks(value.text).forEach(_sendInput);
    _text.clear();
  }

  @override
  Widget build(BuildContext context) {
    final image = _canvas.image;
    return Scaffold(
      appBar: AppBar(title: const Text('Computer')),
      body: Column(
        children: [
          Padding(
            padding: const EdgeInsets.all(8),
            child: Row(
              children: [
                Expanded(
                  child: Text(
                    _notice ??
                        (_lease.held ? 'You have control.' : 'Watching.'),
                  ),
                ),
                if (_link == null)
                  TextButton(
                    onPressed: () => setState(_connect),
                    child: const Text('Reconnect'),
                  )
                else if (_lease.wanted)
                  FilledButton(
                    onPressed: _lease.done,
                    child: const Text("I'm done"),
                  )
                else
                  FilledButton.tonal(
                    onPressed: image == null ? null : _lease.takeControl,
                    child: const Text('Take control'),
                  ),
              ],
            ),
          ),
          Expanded(
            child: image == null
                ? Center(
                    child: Text(
                      _link == null
                          ? 'Not connected.'
                          : 'Waiting for the screen…',
                    ),
                  )
                : Focus(
                    focusNode: _focus,
                    onKeyEvent: _onKey,
                    onFocusChange: _onFocusChange,
                    child: FittedBox(
                      child: SizedBox(
                        width: image.width.toDouble(),
                        height: image.height.toDouble(),
                        child: Listener(
                          onPointerDown: (e) {
                            _focus.requestFocus();
                            _pointer.press(_at(e, buttonsOf(e.buttons)));
                          },
                          onPointerUp: (e) =>
                              _pointer.press(_at(e, buttonsOf(e.buttons))),
                          onPointerMove: (e) =>
                              _pointer.move(_at(e, buttonsOf(e.buttons))),
                          onPointerHover: (e) => _pointer.move(_at(e, 0)),
                          onPointerSignal: _onScroll,
                          child: CustomPaint(painter: _ScreenPainter(_canvas)),
                        ),
                      ),
                    ),
                  ),
          ),
          if (_lease.held)
            Padding(
              padding: const EdgeInsets.all(8),
              child: ValueListenableBuilder(
                valueListenable: _text,
                builder: (context, value, _) => Row(
                  children: [
                    Expanded(
                      child: TextField(
                        controller: _text,
                        decoration: const InputDecoration(
                          labelText: 'Type text into the computer',
                        ),
                        onSubmitted: (_) => _type(),
                      ),
                    ),
                    IconButton(
                      tooltip: 'Type',
                      icon: const Icon(Icons.keyboard_return),
                      // Text still being composed, such as a Korean syllable
                      // in an input method, is not typed until committed.
                      onPressed:
                          value.text.isEmpty ||
                              value.composing.isValid &&
                                  !value.composing.isCollapsed
                          ? null
                          : _type,
                    ),
                  ],
                ),
              ),
            ),
        ],
      ),
    );
  }
}

class _ScreenPainter extends CustomPainter {
  _ScreenPainter(this.canvas) : super(repaint: canvas);

  final ScreenCanvas canvas;

  @override
  void paint(Canvas c, Size size) {
    final image = canvas.image;
    if (image != null) {
      c.drawImage(
        image,
        Offset.zero,
        Paint()..filterQuality = FilterQuality.medium,
      );
    }
  }

  @override
  bool shouldRepaint(_ScreenPainter old) => old.canvas != canvas;
}
