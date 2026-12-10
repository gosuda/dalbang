import 'dart:ui' as ui;

import 'package:flutter/gestures.dart';
import 'package:flutter/services.dart';
import 'package:material_ui/material_ui.dart';

import '../api/api.dart';
import '../screen/input.dart';
import '../screen/session.dart';
import '../screen/view.dart';
import '../state/surfaces.dart';
import '../state/workspace.dart';
import 'act.dart';

/// The live view comes in three sizes that share the workspace's one
/// screen session: LiveViewChip in the chat's bar, LiveViewPanel beside the
/// chat or in a sheet under it, and LiveViewScreen, the full screen where
/// the person takes control, which a phone held sideways turns into a
/// takeover of the whole display. "I'm done" shows at every size while the
/// person holds the screen.

/// The shortest side of a display below which it is a phone's.
const phoneSide = 600.0;

/// _statusText is the live view's state in a few words.
String _statusText(Workspace workspace) {
  final screen = workspace.screen;
  return switch (liveOverlay(
    workspace.computer,
    screen.phase,
    problem: workspace.computerProblem,
  )) {
    WakingOverlay() => 'Waking your computer',
    FailedOverlay() => 'Computer failed',
    AsleepOverlay() => 'Computer asleep',
    UnreachableOverlay() => 'Computer unavailable',
    WaitingForScreenOverlay() => 'Waiting for the screen',
    ScreenLostOverlay() => 'Screen disconnected',
    null when screen.held => 'You have control',
    null => 'Watching',
  };
}

/// LiveViewChip is the smallest live view: a status chip that opens the
/// bigger ones, with "I'm done" beside it while the person has control.
class LiveViewChip extends StatelessWidget {
  const LiveViewChip({super.key, required this.workspace, required this.open});

  final Workspace workspace;
  final VoidCallback open;

  @override
  Widget build(BuildContext context) => ListenableBuilder(
    listenable: Listenable.merge([workspace, workspace.screen]),
    builder: (context, _) {
      final waking = workspace.computer?.state.waking ?? false;
      return Row(
        mainAxisSize: MainAxisSize.min,
        children: [
          // On a phone's width the words shorten before anything is cut.
          if (workspace.anyCardWaiting)
            Flexible(
              child: Padding(
                padding: const EdgeInsets.only(right: 8),
                child: Chip(
                  avatar: const Icon(Icons.front_hand_outlined),
                  label: const Text(
                    'Needs your approval',
                    overflow: TextOverflow.ellipsis,
                  ),
                  backgroundColor: Theme.of(context)
                      .colorScheme
                      .tertiaryContainer,
                ),
              ),
            ),
          Flexible(
            child: ActionChip(
              avatar: waking
                  ? const SizedBox.square(
                      dimension: 14,
                      child: CircularProgressIndicator(strokeWidth: 2),
                    )
                  : const Icon(Icons.desktop_windows_outlined),
              label: Text(
                _statusText(workspace),
                overflow: TextOverflow.ellipsis,
              ),
              tooltip: 'Open the live view',
              onPressed: open,
            ),
          ),
          if (workspace.screen.wanted) _DoneButton(screen: workspace.screen),
        ],
      );
    },
  );
}

/// ControlBar keeps "I'm done" on a screen pushed over the live view, such
/// as the files or the settings, while the person holds the screen.
class ControlBar extends StatelessWidget {
  const ControlBar({super.key, required this.screen, required this.child});

  final ScreenSession screen;
  final Widget child;

  @override
  Widget build(BuildContext context) => ListenableBuilder(
    listenable: screen,
    builder: (context, child) => Column(
      crossAxisAlignment: CrossAxisAlignment.stretch,
      children: [
        Expanded(child: child!),
        if (screen.wanted)
          Material(
            color: Theme.of(context).colorScheme.tertiaryContainer,
            child: SafeArea(
              top: false,
              child: Row(
                children: [
                  const Expanded(
                    child: Padding(
                      padding: EdgeInsets.all(12),
                      child: Text('You have control of the computer.'),
                    ),
                  ),
                  _DoneButton(screen: screen),
                ],
              ),
            ),
          ),
      ],
    ),
    child: child,
  );
}

class _DoneButton extends StatelessWidget {
  const _DoneButton({required this.screen, this.focusNode});

  final ScreenSession screen;
  final FocusNode? focusNode;

  @override
  Widget build(BuildContext context) => Padding(
    padding: const EdgeInsets.symmetric(horizontal: 8),
    child: FilledButton(
      focusNode: focusNode,
      onPressed: screen.done,
      child: const Text("I'm done"),
    ),
  );
}

/// LiveViewPanel shows the screen beside the chat, to watch.
class LiveViewPanel extends StatefulWidget {
  const LiveViewPanel({
    super.key,
    required this.workspace,
    required this.fullScreen,
    required this.close,
  });

  final Workspace workspace;
  final VoidCallback fullScreen;
  final VoidCallback close;

  @override
  State<LiveViewPanel> createState() => _LiveViewPanelState();
}

class _LiveViewPanelState extends State<LiveViewPanel> {
  @override
  void initState() {
    super.initState();
    widget.workspace.screen.attach();
  }

  @override
  void dispose() {
    widget.workspace.screen.detach();
    super.dispose();
  }

  @override
  Widget build(BuildContext context) {
    final workspace = widget.workspace;
    return ListenableBuilder(
      listenable: Listenable.merge([workspace, workspace.screen]),
      builder: (context, _) => Column(
        crossAxisAlignment: CrossAxisAlignment.stretch,
        children: [
          Row(
            children: [
              Expanded(
                child: Padding(
                  padding: const EdgeInsets.all(12),
                  child: Text(
                    _statusText(workspace),
                    style: Theme.of(context).textTheme.titleSmall,
                    // The chip bar above a phone's sheet says it in full.
                    maxLines: 1,
                    overflow: TextOverflow.ellipsis,
                  ),
                ),
              ),
              if (workspace.screen.wanted)
                _DoneButton(screen: workspace.screen),
              IconButton(
                tooltip: 'Full screen',
                icon: const Icon(Icons.fullscreen),
                onPressed: widget.fullScreen,
              ),
              IconButton(
                tooltip: 'Close the live view',
                icon: const Icon(Icons.close),
                onPressed: widget.close,
              ),
            ],
          ),
          if (workspace.anyCardWaiting) const _ApprovalStrip(),
          Expanded(
            child: _ScreenArea(workspace: workspace, interactive: false),
          ),
        ],
      ),
    );
  }
}

class _ApprovalStrip extends StatelessWidget {
  const _ApprovalStrip();

  @override
  Widget build(BuildContext context) => ColoredBox(
    color: Theme.of(context).colorScheme.tertiaryContainer,
    child: const Padding(
      padding: EdgeInsets.all(8),
      child: Text('Needs your approval', textAlign: TextAlign.center),
    ),
  );
}

/// LiveViewScreen is the full-screen live view. "Take control" asks for
/// the screen lease; while it is held, the pointer, the keys, one finger and
/// a text field for any language, Korean included, drive the desktop. Two
/// fingers zoom and pan the picture and send nothing. F8 takes the keyboard
/// back to "I'm done". On a phone held sideways the controls move to a rail
/// beside the picture, which takes the rest of the display.
class LiveViewScreen extends StatefulWidget {
  const LiveViewScreen({super.key, required this.workspace});

  final Workspace workspace;

  @override
  State<LiveViewScreen> createState() => _LiveViewScreenState();
}

class _LiveViewScreenState extends State<LiveViewScreen> {
  final _text = TextEditingController();
  final _doneFocus = FocusNode(debugLabel: "I'm done");

  /// Carries the picture, its zoom and its focus from one layout to the
  /// other when the phone turns.
  final _area = GlobalKey();

  /// Whether the takeover shows the type-text field, which would otherwise
  /// cover the bottom of a sideways phone's picture.
  var _typing = false;

  ScreenSession get _screen => widget.workspace.screen;

  @override
  void initState() {
    super.initState();
    _screen.attach();
  }

  @override
  void dispose() {
    _screen.detach();
    _text.dispose();
    _doneFocus.dispose();
    super.dispose();
  }

  void _type() {
    if (typableText(_text.value) case final text?) {
      _screen.type(text);
      _text.clear();
    }
  }

  Widget _screenArea() => _ScreenArea(
    key: _area,
    workspace: widget.workspace,
    interactive: true,
    leave: _doneFocus.requestFocus,
  );

  Widget _control() => _screen.wanted
      ? _DoneButton(screen: _screen, focusNode: _doneFocus)
      : Padding(
          padding: const EdgeInsets.symmetric(horizontal: 8),
          child: FilledButton.tonal(
            onPressed: _screen.phase == ScreenPhase.showing
                ? _screen.takeControl
                : null,
            child: const Text('Take control'),
          ),
        );

  String? get _notice =>
      _screen.phase == ScreenPhase.showing ? _screen.notice : null;

  @override
  Widget build(BuildContext context) {
    final size = MediaQuery.sizeOf(context);
    final takeover = size.width > size.height && size.shortestSide < phoneSide;
    return ListenableBuilder(
      listenable: Listenable.merge([widget.workspace, _screen]),
      builder: (context, _) => takeover ? _takeover(context) : _framed(context),
    );
  }

  Widget _framed(BuildContext context) {
    final workspace = widget.workspace;
    return Scaffold(
      appBar: AppBar(
        title: Text(_statusText(workspace)),
        actions: [_control()],
      ),
      body: Column(
        crossAxisAlignment: CrossAxisAlignment.stretch,
        children: [
          if (workspace.anyCardWaiting) const _ApprovalStrip(),
          if (_notice case final notice?)
            Padding(padding: const EdgeInsets.all(8), child: Text(notice)),
          Expanded(child: _screenArea()),
          if (_screen.held) _TypeText(controller: _text, type: _type),
        ],
      ),
    );
  }

  Widget _takeover(BuildContext context) {
    final workspace = widget.workspace;
    final text = Theme.of(context).textTheme;
    return Scaffold(
      body: SafeArea(
        child: Row(
          crossAxisAlignment: CrossAxisAlignment.stretch,
          children: [
            Expanded(
              child: Column(
                crossAxisAlignment: CrossAxisAlignment.stretch,
                children: [
                  Expanded(child: _screenArea()),
                  if (_screen.held && _typing)
                    _TypeText(controller: _text, type: _type, autofocus: true),
                ],
              ),
            ),
            SizedBox(
              width: 144,
              child: Column(
                crossAxisAlignment: CrossAxisAlignment.stretch,
                // "I'm done" comes right under Back, so a keyboard that
                // leaves the rail only two rows still shows it.
                children: [
                  Row(
                    children: [
                      const BackButton(),
                      const Spacer(),
                      if (_screen.held)
                        IconButton(
                          tooltip: 'Type text',
                          isSelected: _typing,
                          icon: const Icon(Icons.keyboard_outlined),
                          selectedIcon: const Icon(
                            Icons.keyboard_hide_outlined,
                          ),
                          onPressed: () => setState(() => _typing = !_typing),
                        ),
                    ],
                  ),
                  _control(),
                  Expanded(
                    child: SingleChildScrollView(
                      padding: const EdgeInsets.all(8),
                      child: Column(
                        crossAxisAlignment: CrossAxisAlignment.stretch,
                        children: [
                          Text(_statusText(workspace), style: text.titleSmall),
                          if (workspace.anyCardWaiting) ...[
                            const SizedBox(height: 8),
                            const _ApprovalStrip(),
                          ],
                          if (_notice case final notice?) ...[
                            const SizedBox(height: 8),
                            Text(notice, style: text.bodySmall),
                          ],
                        ],
                      ),
                    ),
                  ),
                ],
              ),
            ),
          ],
        ),
      ),
    );
  }
}

/// _TypeText types text into the computer. Return or the Type button sends
/// what the field holds, but never while an input method is composing: a
/// Korean syllable goes out once it is whole. The field holds one line, so
/// a pasted line break is dropped; Return is the send key.
class _TypeText extends StatelessWidget {
  const _TypeText({
    required this.controller,
    required this.type,
    this.autofocus = false,
  });

  final TextEditingController controller;
  final VoidCallback type;
  final bool autofocus;

  @override
  Widget build(BuildContext context) => Padding(
    padding: const EdgeInsets.all(8),
    child: ValueListenableBuilder(
      valueListenable: controller,
      builder: (context, value, _) => Row(
        children: [
          Expanded(
            child: TextField(
              controller: controller,
              autofocus: autofocus,
              decoration: const InputDecoration(
                labelText: 'Type text into the computer',
              ),
              // Given onEditingComplete, Return leaves the composing range
              // in place, so a syllable still composing is not sent, and
              // the keyboard stays up for the next phrase.
              onEditingComplete: type,
            ),
          ),
          IconButton(
            tooltip: 'Type',
            icon: const Icon(Icons.keyboard_return),
            onPressed: typableText(value) == null ? null : type,
          ),
        ],
      ),
    ),
  );
}

/// _ScreenArea draws the screen, or what covers it. When interactive, it
/// takes the pointer, the fingers and the keys under the lease.
class _ScreenArea extends StatefulWidget {
  const _ScreenArea({
    super.key,
    required this.workspace,
    required this.interactive,
    this.leave,
  });

  final Workspace workspace;
  final bool interactive;

  /// Moves the keyboard off the screen when the release key is pressed.
  final VoidCallback? leave;

  @override
  State<_ScreenArea> createState() => _ScreenAreaState();
}

class _ScreenAreaState extends State<_ScreenArea> {
  final _focus = FocusNode(debugLabel: 'Computer screen');
  late final AppLifecycleListener _lifecycle;
  late final _touch = TouchMouse(press: _screen.press, move: _screen.move);
  var _zoom = Zoom.whole;

  /// The fingers on the picture, by pointer, where they are now.
  final _fingers = <int, Offset>{};

  /// Whether the fingers on the picture pinch: from a second finger until
  /// the last one lifts, none of them reaches the desktop.
  var _pinching = false;
  ({Zoom zoom, Offset focal, double span})? _pinch;

  /// Whether a mouse button went down on the picture and is still held, so
  /// the drag reports even off the picture.
  var _dragging = false;

  @override
  void initState() {
    super.initState();
    _lifecycle = AppLifecycleListener(onStateChange: _onLifecycle);
  }

  @override
  void dispose() {
    _lifecycle.dispose();
    _focus.dispose();
    super.dispose();
  }

  /// A key let go after the screen lost focus, to the text field or with the
  /// window, never reaches the screen, so leaving lets go of every key held.
  void _onFocusChange(bool focused) {
    if (!focused) {
      _screen.releaseKeys();
    }
  }

  void _onLifecycle(AppLifecycleState state) {
    if (state != AppLifecycleState.resumed) {
      _screen.releaseKeys();
    }
  }

  ScreenSession get _screen => widget.workspace.screen;

  ui.Image get _image => _screen.canvas.image!;

  Size get _picture => Size(_image.width.toDouble(), _image.height.toDouble());

  Rect get _rect => _zoom.place(_picture, context.size!);

  Pixel? _under(Offset p) => pixelUnder(_rect, _image.width, _image.height, p);

  Pixel _nearest(Offset p) =>
      nearestPixel(_rect, _image.width, _image.height, p);

  static PointerInput _input(Pixel on, int buttons) =>
      PointerInput(on.x, on.y, buttons);

  void _onDown(PointerDownEvent e) {
    _focus.requestFocus();
    final on = _under(e.localPosition);
    if (e.kind != PointerDeviceKind.touch) {
      _dragging = on != null;
      if (on != null) {
        _screen.press(_input(on, buttonsOf(e.buttons)));
      }
      return;
    }
    _fingers[e.pointer] = e.localPosition;
    if (_fingers.length == 1) {
      if (on != null) {
        _touch.land(e.localPosition, on);
      }
      return;
    }
    _touch.abandon();
    _startPinch();
  }

  void _onMove(PointerMoveEvent e) {
    final p = e.localPosition;
    if (e.kind != PointerDeviceKind.touch) {
      if (_dragging) {
        _screen.move(_input(_nearest(p), buttonsOf(e.buttons)));
      }
      return;
    }
    if (!_fingers.containsKey(e.pointer)) {
      return;
    }
    _fingers[e.pointer] = p;
    if (_pinching) {
      _pinchTo();
    } else {
      _touch.slide(p, _nearest(p));
    }
  }

  void _onUp(PointerEvent e) {
    final p = e.localPosition;
    if (e.kind != PointerDeviceKind.touch) {
      if (_dragging) {
        _screen.press(_input(_nearest(p), buttonsOf(e.buttons)));
      }
      _dragging = false;
      return;
    }
    if (_fingers.remove(e.pointer) == null) {
      return;
    }
    if (!_pinching) {
      if (e is PointerUpEvent) {
        _touch.lift(_nearest(p));
      } else {
        _touch.abandon();
      }
    } else if (_fingers.isEmpty) {
      _pinching = false;
      _pinch = null;
    } else if (_fingers.length >= 2) {
      _startPinch();
    }
  }

  void _onHover(PointerHoverEvent e) {
    if (_under(e.localPosition) case final on?) {
      _screen.move(_input(on, 0));
    }
  }

  void _startPinch() {
    _pinching = true;
    final [a, b, ...] = _fingers.values.toList();
    _pinch = (zoom: _zoom, focal: (a + b) / 2, span: (a - b).distance);
  }

  void _pinchTo() {
    final pinch = _pinch;
    if (pinch == null || _fingers.length < 2) {
      return;
    }
    final [a, b, ...] = _fingers.values.toList();
    setState(
      () => _zoom = pinch.zoom.pinched(
        _picture,
        context.size!,
        from: pinch.focal,
        to: (a + b) / 2,
        factor: pinch.span == 0 ? 1 : (a - b).distance / pinch.span,
      ),
    );
  }

  void _onScroll(PointerSignalEvent e) {
    if (e is! PointerScrollEvent || e.scrollDelta.dy == 0) {
      return;
    }
    final on = _under(e.localPosition);
    if (on == null) {
      return;
    }
    final held = buttonsOf(e.buttons);
    final wheel = e.scrollDelta.dy < 0
        ? PointerButtons.wheelUp
        : PointerButtons.wheelDown;
    _screen
      ..press(_input(on, held | wheel))
      ..press(_input(on, held));
  }

  KeyEventResult _onKey(FocusNode _, KeyEvent event) {
    if (_screen.held && event.logicalKey == ScreenSession.releaseKey) {
      if (event is KeyDownEvent) {
        widget.leave?.call();
      }
      return KeyEventResult.handled;
    }
    return _screen.key(event) ? KeyEventResult.handled : KeyEventResult.ignored;
  }

  @override
  Widget build(BuildContext context) {
    final workspace = widget.workspace;
    final overlay = liveOverlay(
      workspace.computer,
      _screen.phase,
      problem: workspace.computerProblem,
    );
    if (overlay != null) {
      return _OverlayView(overlay: overlay, workspace: workspace);
    }
    if (_screen.canvas.image == null) {
      return Center(
        child: Column(
          mainAxisSize: MainAxisSize.min,
          children: [
            Text(_screen.notice ?? 'Not connected.'),
            TextButton(
              onPressed: _screen.retry,
              child: const Text('Reconnect'),
            ),
          ],
        ),
      );
    }
    if (!widget.interactive) {
      // The panel never zooms: the whole picture, fitted.
      return Semantics(
        label: 'Computer screen',
        image: true,
        child: ExcludeSemantics(
          child: FittedBox(
            child: SizedBox.fromSize(
              size: _picture,
              child: CustomPaint(painter: _ScreenPainter(_screen, Zoom.whole)),
            ),
          ),
        ),
      );
    }
    final painted = ClipRect(
      child: CustomPaint(
        size: Size.infinite,
        painter: _ScreenPainter(_screen, _zoom),
      ),
    );
    return Semantics(
      label: 'Computer screen',
      hint: _screen.held
          ? 'Your keys go to the computer. Press F8 to leave the screen.'
          : 'Take control to use the computer.',
      child: Focus(
        focusNode: _focus,
        onKeyEvent: _onKey,
        onFocusChange: _onFocusChange,
        child: Listener(
          behavior: HitTestBehavior.opaque,
          onPointerDown: _onDown,
          onPointerMove: _onMove,
          onPointerUp: _onUp,
          onPointerCancel: _onUp,
          onPointerHover: _onHover,
          onPointerSignal: _onScroll,
          child: painted,
        ),
      ),
    );
  }
}

class _OverlayView extends StatelessWidget {
  const _OverlayView({required this.overlay, required this.workspace});

  final LiveOverlay overlay;
  final Workspace workspace;

  @override
  Widget build(BuildContext context) => Center(
    // A phone's sheet can be shorter than the overlay's words.
    child: SingleChildScrollView(
      padding: const EdgeInsets.all(16),
      child: Column(
        mainAxisSize: MainAxisSize.min,
        children: switch (overlay) {
          WakingOverlay() => const [
            CircularProgressIndicator(),
            SizedBox(height: 12),
            Text('Waking your computer'),
          ],
          FailedOverlay(:final fix) => [
            const Text('Computer failed'),
            Text('Fix: $fix', textAlign: TextAlign.center),
            TextButton(
              onPressed: workspace.busy
                  ? null
                  : () => act(
                      context,
                      workspace.recover,
                      'Could not recover the computer',
                    ),
              child: const Text('Recover'),
            ),
          ],
          UnreachableOverlay(:final problem) => [
            Text(problem, textAlign: TextAlign.center),
            TextButton(
              onPressed: workspace.readComputer,
              child: const Text('Retry'),
            ),
          ],
          AsleepOverlay() => [
            const Text('Your computer is not running.'),
            TextButton(
              onPressed: workspace.busy
                  ? null
                  : () => act(
                      context,
                      workspace.wake,
                      'Could not wake the computer',
                    ),
              child: const Text('Wake'),
            ),
          ],
          ScreenLostOverlay() => [
            if (workspace.screen.notice case final notice?) Text(notice),
            TextButton(
              onPressed: workspace.screen.retry,
              child: const Text('Reconnect'),
            ),
          ],
          WaitingForScreenOverlay(:final retry) => [
            const Text('Waiting for the screen'),
            if (retry)
              TextButton(
                onPressed: workspace.screen.retry,
                child: const Text('Retry'),
              ),
          ],
        },
      ),
    ),
  );
}

/// _ScreenPainter draws the desktop where zoom places it in the view.
class _ScreenPainter extends CustomPainter {
  _ScreenPainter(this.screen, this.zoom) : super(repaint: screen.canvas);

  final ScreenSession screen;
  final Zoom zoom;

  @override
  void paint(Canvas c, Size size) {
    final image = screen.canvas.image;
    if (image != null) {
      final picture = Size(image.width.toDouble(), image.height.toDouble());
      c.drawImageRect(
        image,
        Offset.zero & picture,
        zoom.place(picture, size),
        Paint()..filterQuality = FilterQuality.medium,
      );
    }
  }

  @override
  bool shouldRepaint(_ScreenPainter old) =>
      old.screen != screen || old.zoom != zoom;
}
