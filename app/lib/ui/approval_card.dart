import 'dart:async';

import 'package:clock/clock.dart';
import 'package:material_ui/material_ui.dart';

import '../api/api.dart';

/// ApprovalCard shows a tool call that waits for a person's consent: what it
/// does, where, and the time left on a card that lapses, with Allow once and
/// Deny until the card is decided or lapses. A card that lapses denies the
/// call; one without an expiry waits until it is decided.
class ApprovalCard extends StatefulWidget {
  const ApprovalCard({
    super.key,
    required this.request,
    required this.decided,
    required this.decide,
  });

  final ApprovalRequested request;

  /// The card's first decision, from any device, or null while undecided.
  final ApprovalDecided? decided;
  final Future<void> Function(Verdict verdict) decide;

  @override
  State<ApprovalCard> createState() => _ApprovalCardState();
}

class _ApprovalCardState extends State<ApprovalCard> {
  Timer? _tick;
  var _busy = false;

  /// What the last decision request learned: a final state the decided
  /// event has not shown yet, or a failure that leaves the card open.
  String? _outcome;
  var _final = false;

  @override
  void initState() {
    super.initState();
    if (widget.request.expiresAt == null) {
      return;
    }
    _tick = Timer.periodic(const Duration(seconds: 1), (_) {
      if (_left! <= Duration.zero) {
        _tick?.cancel();
      }
      setState(() {});
    });
  }

  @override
  void dispose() {
    _tick?.cancel();
    super.dispose();
  }

  /// The time left to decide, or null for a card that does not lapse.
  Duration? get _left => widget.request.expiresAt?.difference(clock.now());

  Future<void> _decide(Verdict verdict) async {
    setState(() {
      _busy = true;
      _outcome = null;
    });
    try {
      await widget.decide(verdict);
    } on ApiException catch (e) {
      final (text, ends) = switch (e.code) {
        ErrorCode.conflict => ('Decided on another device', true),
        ErrorCode.expired => ('Expired, so the call was denied', true),
        _ => (e.toString(), false),
      };
      if (mounted) {
        setState(() {
          _outcome = text;
          _final = ends;
        });
      }
    } on Exception catch (e) {
      if (mounted) {
        setState(() => _outcome = e.toString());
      }
    } finally {
      if (mounted) {
        setState(() => _busy = false);
      }
    }
  }

  @override
  Widget build(BuildContext context) {
    final request = widget.request;
    final decided = widget.decided;
    final left = _left;
    final lapsed = left != null && left <= Duration.zero;
    final open = decided == null && !_final && !lapsed;
    final state = switch (decided) {
      ApprovalDecided(verdict: Verdict.allowOnce) => 'Allowed once',
      ApprovalDecided(verdict: Verdict.alwaysAllow) => 'Always allowed',
      ApprovalDecided(source: DecisionSource.person) => 'Denied',
      ApprovalDecided(source: DecisionSource.expiry) =>
        'Expired, so the call was denied',
      ApprovalDecided(source: DecisionSource.stop) =>
        'Denied: the task was stopped',
      ApprovalDecided(source: DecisionSource.abandoned) =>
        'Denied: the call can no longer run',
      null when lapsed => 'Expired, so the call was denied',
      null when left == null => 'Waiting for your decision',
      null => '${_clockText(left!)} left',
    };
    return Card(
      child: Padding(
        padding: const EdgeInsets.all(16),
        child: Column(
          crossAxisAlignment: CrossAxisAlignment.start,
          children: [
            Text(
              'Approval needed: ${request.tool}',
              style: Theme.of(context).textTheme.titleMedium,
            ),
            const SizedBox(height: 8),
            Text('Action: ${request.action}'),
            Text('Target: ${request.target}'),
            const SizedBox(height: 8),
            Text(decided == null && _final ? _outcome! : state),
            if (open && _outcome != null) Text(_outcome!),
            if (open)
              Padding(
                padding: const EdgeInsets.only(top: 8),
                child: Wrap(
                  spacing: 8,
                  children: [
                    FilledButton(
                      onPressed: _busy
                          ? null
                          : () => _decide(Verdict.allowOnce),
                      child: const Text('Allow once'),
                    ),
                    OutlinedButton(
                      onPressed: _busy ? null : () => _decide(Verdict.deny),
                      child: const Text('Deny'),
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

/// _clockText writes d as m:ss, or h:mm:ss from an hour on.
String _clockText(Duration d) {
  final seconds = (d.inMilliseconds / 1000).ceil();
  String two(int n) => n.toString().padLeft(2, '0');
  final (h, m, s) = (seconds ~/ 3600, seconds ~/ 60 % 60, seconds % 60);
  return h > 0 ? '$h:${two(m)}:${two(s)}' : '$m:${two(s)}';
}
