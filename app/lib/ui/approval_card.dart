import 'dart:async';

import 'package:material_ui/material_ui.dart';

import '../api/api.dart';
import '../state/bot_feed.dart';
import '../state/surfaces.dart';

/// ApprovalCard shows a tool call that waits for a person's consent: what it
/// does, where, the vault item it would use, Auto Review's verdict, why the
/// turn is tainted, and the time left on a card that lapses. Allow once,
/// Always allow, when the card offers a scope, and Deny stay until the card
/// is decided, here or elsewhere, or lapses.
class ApprovalCard extends StatefulWidget {
  const ApprovalCard({
    super.key,
    required this.card,
    required this.decide,
    this.inConversation = false,
  });

  final CardEntry card;
  final Future<void> Function(Decision decision) decide;

  /// Whether a voice conversation with the bot is open, in which the person
  /// may deny the card by voice but allow it only by a tap.
  final bool inConversation;

  @override
  State<ApprovalCard> createState() => _ApprovalCardState();
}

class _ApprovalCardState extends State<ApprovalCard> {
  Timer? _tick;
  var _busy = false;

  /// A failure that leaves the card open.
  String? _failure;

  @override
  void initState() {
    super.initState();
    if (widget.card.request.expiresAt == null) {
      return;
    }
    _tick = Timer.periodic(const Duration(seconds: 1), (_) {
      if (timeLeft(widget.card.request.expiresAt)! <= Duration.zero) {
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

  Future<void> _decide(Decision decision) async {
    setState(() {
      _busy = true;
      _failure = null;
    });
    try {
      await widget.decide(decision);
    } on Exception catch (e) {
      if (mounted) {
        setState(() => _failure = e.toString());
      }
    } finally {
      if (mounted) {
        setState(() => _busy = false);
      }
    }
  }

  Future<void> _alwaysAllow(RuleScope offered) async {
    final draft = await showDialog<RuleDraft>(
      context: context,
      builder: (_) => ScopeDialog(
        title: 'Always allow',
        initial: offered,
        kind: RuleKind.allow,
        confirm: 'Always allow',
      ),
    );
    if (draft case (_, final scope)) {
      await _decide(AlwaysAllow(scope));
    }
  }

  @override
  Widget build(BuildContext context) {
    final card = widget.card;
    final request = card.request;
    final left = timeLeft(request.expiresAt);
    final open = card.open;
    final theme = Theme.of(context);
    return Card(
      child: Padding(
        padding: const EdgeInsets.all(16),
        child: Column(
          crossAxisAlignment: CrossAxisAlignment.start,
          children: [
            Text(
              'Approval needed: ${request.tool}',
              style: theme.textTheme.titleMedium,
            ),
            const SizedBox(height: 8),
            Text('Action: ${request.action}'),
            Text('Target: ${request.target}'),
            if (request.vaultItem case final item?) Text('Vault item: $item'),
            if (request.review case final review?)
              Text(
                'Auto Review: ${_reviewText(review.verdict)}. ${review.reason}',
              ),
            if (request.taint case final taint?)
              Text(
                'Read outside content: $taint',
                style: TextStyle(color: theme.colorScheme.error),
              ),
            const SizedBox(height: 8),
            Text(
              _stateText(card, left: left, busy: _busy),
              style: theme.textTheme.labelLarge,
            ),
            if (open && _failure != null) Text(_failure!),
            if (open && widget.inConversation)
              const Padding(
                padding: EdgeInsets.only(top: 8),
                child: Text('Say deny, or tap to allow: voice cannot allow'),
              ),
            if (open)
              Padding(
                padding: const EdgeInsets.only(top: 8),
                child: Wrap(
                  spacing: 8,
                  runSpacing: 8,
                  children: [
                    FilledButton(
                      onPressed: _busy
                          ? null
                          : () => _decide(const AllowOnce()),
                      child: const Text('Allow once'),
                    ),
                    if (request.scope case final scope?)
                      OutlinedButton(
                        onPressed: _busy ? null : () => _alwaysAllow(scope),
                        child: const Text('Always allow…'),
                      ),
                    OutlinedButton(
                      onPressed: _busy ? null : () => _decide(const Deny()),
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

  static String _reviewText(ReviewVerdict verdict) => switch (verdict) {
    ReviewVerdict.allow => 'no objection',
    ReviewVerdict.ask => 'asks you to check',
    ReviewVerdict.deny => 'advises against it',
  };

  /// _stateText says where the card stands: decided by this device or
  /// another, sent from here and not yet confirmed, lapsed, or how long it
  /// still waits. Only the server's decision says a card lapsed: a card
  /// past its expiry by this device's clock, which may run ahead, says it
  /// is expiring and still takes a decision.
  static String _stateText(
    CardEntry card, {
    required Duration? left,
    required bool busy,
  }) {
    final here = card.decidedHere;
    if (card.deniedByVoice) {
      return 'Denied by voice';
    }
    return switch ((card.decided, card.refusal)) {
      (ApprovalDecided(source: DecisionSource.expiry), _) ||
      (null, Refusal.expired) => 'Expired: the action did not run',
      (ApprovalDecided(source: DecisionSource.stop), _) =>
        'Denied: the task was stopped',
      (ApprovalDecided(source: DecisionSource.abandoned), _) =>
        'Denied: the call can no longer run',
      (ApprovalDecided(:final verdict), _) when here => switch (verdict) {
        Verdict.allowOnce => 'Allowed once',
        Verdict.alwaysAllow => 'Always allowed',
        Verdict.deny => 'Denied',
      },
      (ApprovalDecided(:final verdict), _) => switch (verdict) {
        Verdict.allowOnce => 'Allowed on another device',
        Verdict.alwaysAllow => 'Always allowed on another device',
        Verdict.deny => 'Denied on another device',
      },
      (null, Refusal.decidedElsewhere) => 'Decided on another device',
      (null, null) when here && busy => 'Sending your decision…',
      (null, null) when here => 'Your decision was sent',
      (null, null) when left == null => 'Waiting for your decision',
      (null, null) when left! <= Duration.zero => 'Expiring…',
      (null, null) => '${clockText(left!)} left to decide',
    };
  }
}

/// ScopeDialog edits a rule: the tool, the effect and the target, each of
/// which may be left as any, and, when chooseKind holds, its kind. It
/// answers the rule, or null when the person cancels.
class ScopeDialog extends StatefulWidget {
  const ScopeDialog({
    super.key,
    required this.title,
    required this.confirm,
    required this.kind,
    this.initial = const RuleScope(),
    this.chooseKind = false,
  });

  final String title;
  final String confirm;
  final RuleScope initial;

  final RuleKind kind;
  final bool chooseKind;

  @override
  State<ScopeDialog> createState() => _ScopeDialogState();
}

/// What ScopeDialog answers.
typedef RuleDraft = (RuleKind, RuleScope);

class _ScopeDialogState extends State<ScopeDialog> {
  late final _tool = TextEditingController(text: widget.initial.tool ?? '');
  late final _target = TextEditingController(
    text: widget.initial.target?.value ?? '',
  );
  late Effect? _effect = widget.initial.effect;
  late TargetKind? _targetKind = widget.initial.target?.kind;
  late RuleKind _kind = widget.kind;

  @override
  void dispose() {
    _tool.dispose();
    _target.dispose();
    super.dispose();
  }

  RuleScope get _scope {
    final tool = _tool.text.trim();
    final target = _target.text.trim();
    return RuleScope(
      tool: tool.isEmpty ? null : tool,
      effect: _effect,
      target: _targetKind == null || target.isEmpty
          ? null
          : TargetPattern(_targetKind!, target),
    );
  }

  @override
  Widget build(BuildContext context) {
    final scope = _scope;
    final empty =
        scope.tool == null && scope.effect == null && scope.target == null;
    // A target kind without a value would save a rule for any target while
    // the dialog shows one kind.
    final missingTarget = switch (_targetKind) {
      _ when _target.text.trim().isNotEmpty => null,
      TargetKind.domain => 'Enter a domain, or choose Any target.',
      TargetKind.recipient => 'Enter an address, or choose Any target.',
      TargetKind.path => 'Enter a path, or choose Any target.',
      null => null,
    };
    final problem =
        missingTarget ?? (empty ? 'Name a tool, an effect or a target.' : null);
    return AlertDialog(
      title: Text(widget.title),
      content: SizedBox(
        width: 420,
        child: Column(
          mainAxisSize: MainAxisSize.min,
          crossAxisAlignment: CrossAxisAlignment.stretch,
          children: [
            if (widget.chooseKind)
              DropdownButtonFormField<RuleKind>(
                initialValue: _kind,
                decoration: const InputDecoration(labelText: 'Kind'),
                items: const [
                  DropdownMenuItem(value: RuleKind.allow, child: Text('Allow')),
                  DropdownMenuItem(
                    value: RuleKind.askFirst,
                    child: Text('Ask first'),
                  ),
                ],
                onChanged: (k) => setState(() => _kind = k ?? _kind),
              ),
            TextField(
              controller: _tool,
              decoration: const InputDecoration(
                labelText: 'Tool',
                helperText: 'Empty for any tool',
              ),
              onChanged: (_) => setState(() {}),
            ),
            DropdownButtonFormField<Effect?>(
              initialValue: _effect,
              decoration: const InputDecoration(labelText: 'Effect'),
              items: [
                const DropdownMenuItem(child: Text('Any effect')),
                for (final e in Effect.values)
                  DropdownMenuItem(value: e, child: Text(e.name)),
              ],
              onChanged: (e) => setState(() => _effect = e),
            ),
            DropdownButtonFormField<TargetKind?>(
              initialValue: _targetKind,
              decoration: const InputDecoration(labelText: 'Target'),
              items: [
                const DropdownMenuItem(child: Text('Any target')),
                for (final k in TargetKind.values)
                  DropdownMenuItem(value: k, child: Text(k.name)),
              ],
              onChanged: (k) => setState(() => _targetKind = k),
            ),
            if (_targetKind != null)
              TextField(
                controller: _target,
                decoration: InputDecoration(
                  labelText: switch (_targetKind!) {
                    TargetKind.domain => 'Domain, such as example.com',
                    TargetKind.recipient =>
                      'Address, or @domain for every address there',
                    TargetKind.path => 'Path, such as /workspace/reports',
                  },
                ),
                onChanged: (_) => setState(() {}),
              ),
            if (problem != null)
              Padding(
                padding: const EdgeInsets.only(top: 12),
                child: Text(
                  problem,
                  style: TextStyle(color: Theme.of(context).colorScheme.error),
                ),
              ),
          ],
        ),
      ),
      actions: [
        TextButton(
          onPressed: () => Navigator.of(context).pop(),
          child: const Text('Cancel'),
        ),
        FilledButton(
          onPressed: problem != null
              ? null
              : () => Navigator.of(context).pop<RuleDraft>((_kind, _scope)),
          child: Text(widget.confirm),
        ),
      ],
    );
  }
}
