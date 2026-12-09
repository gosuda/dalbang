import 'package:flutter/gestures.dart';
import 'package:flutter/services.dart';
import 'package:material_ui/material_ui.dart';

import '../api/api.dart';
import '../screen/input.dart';
import '../screen/session.dart';
import '../state/surfaces.dart';
import '../state/workspace.dart';
import 'act.dart';

/// The live view comes in three sizes that share the workspace's one
/// screen session: LiveViewChip in the chat's bar, LiveViewPanel beside the
/// chat, and LiveViewScreen, the full screen where the person takes
/// control. "I'm done" shows at every size while the person holds the
/// screen.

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
          if (workspace.anyCardWaiting)
            Padding(
              padding: const EdgeInsets.only(right: 8),
              child: Chip(
                avatar: const Icon(Icons.front_hand_outlined),
                label: const Text('Needs your approval'),
                backgroundColor: Theme.of(context)
                    .colorScheme
                    .tertiaryContainer,
              ),
            ),
          ActionChip(
            avatar: waking
                ? const SizedBox.square(
                    dimension: 14,
                    child: CircularProgressIndicator(strokeWidth: 2),
                  )
                : const Icon(Icons.desktop_windows_outlined),
            label: Text(_statusText(workspace)),
            tooltip: 'Open the live view',
            onPressed: open,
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
/// the screen lease; while it is held, the pointer, the keys and a text
/// field for any language, Korean included, drive the desktop. F8 takes the
/// keyboard back to "I'm done".
class LiveViewScreen extends StatefulWidget {
  const LiveViewScreen({super.key, required this.workspace});

  final Workspace workspace;

  @override
  State<LiveViewScreen> createState() => _LiveViewScreenState();
}

class _LiveViewScreenState extends State<LiveViewScreen> {
  final _text = TextEditingController();
  final _doneFocus = FocusNode(debugLabel: "I'm done");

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
    final value = _text.value;
    if (value.text.isEmpty ||
        value.composing.isValid && !value.composing.isCollapsed) {
      return;
    }
    _screen.type(value.text);
    _text.clear();
  }

  @override
  Widget build(BuildContext context) {
    final workspace = widget.workspace;
    return ListenableBuilder(
      listenable: Listenable.merge([workspace, _screen]),
      builder: (context, _) => Scaffold(
        appBar: AppBar(
          title: Text(_statusText(workspace)),
          actions: [
            if (_screen.wanted)
              _DoneButton(screen: _screen, focusNode: _doneFocus)
            else
              Padding(
                padding: const EdgeInsets.symmetric(horizontal: 8),
                child: FilledButton.tonal(
                  onPressed: _screen.phase == ScreenPhase.showing
                      ? _screen.takeControl
                      : null,
                  child: const Text('Take control'),
                ),
              ),
          ],
        ),
        body: Column(
          crossAxisAlignment: CrossAxisAlignment.stretch,
          children: [
            if (workspace.anyCardWaiting) const _ApprovalStrip(),
            if (_screen.notice case final notice?
                when _screen.canvas.image != null)
              Padding(
                padding: const EdgeInsets.all(8),
                child: Row(
                  children: [
                    Expanded(child: Text(notice)),
                    if (_screen.phase == ScreenPhase.closed)
                      TextButton(
                        onPressed: _screen.retry,
                        child: const Text('Reconnect'),
                      ),
                  ],
                ),
              ),
            Expanded(
              child: _ScreenArea(
                workspace: workspace,
                interactive: true,
                leave: _doneFocus.requestFocus,
              ),
            ),
            if (_screen.held)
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
                        // Text still being composed, such as a Korean
                        // syllable in an input method, is not typed until
                        // committed.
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
      ),
    );
  }
}

/// _ScreenArea draws the screen, or what covers it. When interactive, it
/// takes the pointer and the keys under the lease.
class _ScreenArea extends StatefulWidget {
  const _ScreenArea({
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

  /// _at is where e points on the desktop. A drag that leaves the view
  /// keeps reporting, so the point is kept on the screen.
  PointerInput _at(PointerEvent e, int buttons) {
    final image = _screen.canvas.image!;
    return PointerInput(
      e.localPosition.dx.round().clamp(0, image.width - 1),
      e.localPosition.dy.round().clamp(0, image.height - 1),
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
    _screen
      ..press(_at(e, held | wheel))
      ..press(_at(e, held));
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
    final image = _screen.canvas.image;
    if (overlay != null) {
      return _OverlayView(overlay: overlay, workspace: workspace);
    }
    if (image == null) {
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
    final painted = FittedBox(
      child: SizedBox(
        width: image.width.toDouble(),
        height: image.height.toDouble(),
        child: CustomPaint(painter: _ScreenPainter(_screen)),
      ),
    );
    if (!widget.interactive) {
      return Semantics(
        label: 'Computer screen',
        image: true,
        child: ExcludeSemantics(child: painted),
      );
    }
    return Semantics(
      label: 'Computer screen',
      hint: _screen.held
          ? 'Your keys go to the computer. Press F8 to leave the screen.'
          : 'Take control to use the computer.',
      child: Focus(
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
                _screen.press(_at(e, buttonsOf(e.buttons)));
              },
              onPointerUp: (e) => _screen.press(_at(e, buttonsOf(e.buttons))),
              onPointerMove: (e) => _screen.move(_at(e, buttonsOf(e.buttons))),
              onPointerHover: (e) => _screen.move(_at(e, 0)),
              onPointerSignal: _onScroll,
              child: CustomPaint(painter: _ScreenPainter(_screen)),
            ),
          ),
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
    child: Padding(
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

class _ScreenPainter extends CustomPainter {
  _ScreenPainter(this.screen) : super(repaint: screen.canvas);

  final ScreenSession screen;

  @override
  void paint(Canvas c, Size size) {
    final image = screen.canvas.image;
    if (image != null) {
      c.drawImage(
        image,
        Offset.zero,
        Paint()..filterQuality = FilterQuality.medium,
      );
    }
  }

  @override
  bool shouldRepaint(_ScreenPainter old) => old.screen != screen;
}
