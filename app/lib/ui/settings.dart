import 'dart:async';

import 'package:material_ui/material_ui.dart';

import '../api/api.dart';
import '../state/browser.dart';
import '../state/notifier.dart';
import '../state/sso.dart';
import 'approval_card.dart';
import 'email_settings.dart';

/// SettingsScreen shows this month's usage, the approval rules, the link to
/// the team's sign-in provider, and the device's notifications.
class SettingsScreen extends StatefulWidget {
  const SettingsScreen({
    super.key,
    required this.api,
    required this.notifier,
    required this.signOut,
    required this.browser,
    required this.ssoReturns,
    required this.inTeam,
  });

  final Api api;
  final Notifier? notifier;
  final Future<void> Function() signOut;

  /// Where the team's sign-in page opens, and how its return comes back.
  final Browser browser;
  final SsoReturns ssoReturns;

  /// Whether the account is in a team, whose provider it can link to.
  final bool inTeam;

  @override
  State<SettingsScreen> createState() => _SettingsScreenState();
}

class _SettingsScreenState extends State<SettingsScreen> {
  late Future<Usage> _usage = widget.api.usage();
  late final Future<ServerStatus> _status = widget.api.serverStatus();

  /// Whether this browser's push subscription is on; null until read.
  bool? _pushing;
  var _pushBusy = false;
  List<Rule>? _rules;
  String? _rulesError;
  bool? _notifying;

  /// The challenge of the link to the provider this screen started, which
  /// its return names. A link needs no exchange, since the server links the
  /// account when the provider answers, so the verifier is dropped once its
  /// challenge is sent.
  String? _linking;
  String? _linkState;
  late final StreamSubscription<SsoResult> _arrivals;

  @override
  void initState() {
    super.initState();
    _arrivals = widget.ssoReturns.arrivals.listen(_linked);
    _loadRules();
    _readPush();
  }

  Future<void> _readPush() async {
    final on = await widget.notifier?.webPush?.current() != null;
    if (mounted) {
      setState(() => _pushing = on);
    }
  }

  /// _setPush subscribes this browser with the server's key, sending only
  /// the endpoint and keys, or unsubscribes it; the server deletes a
  /// subscription whose push service has forgotten it.
  Future<void> _setPush(WebPush push, String key, bool on) async {
    setState(() => _pushBusy = true);
    try {
      if (!on) {
        await push.unsubscribe();
      } else if (await push.subscribe(key) case final subscription?) {
        await widget.api.subscribePush(subscription);
      }
      await _readPush();
    } on Exception catch (e) {
      if (mounted) {
        ScaffoldMessenger.of(context).showSnackBar(
          SnackBar(content: Text('Could not change push notifications: $e')),
        );
      }
    } finally {
      if (mounted) {
        setState(() => _pushBusy = false);
      }
    }
  }

  @override
  void dispose() {
    unawaited(_arrivals.cancel());
    super.dispose();
  }

  /// _link opens the browser window inside the person's tap, then the
  /// team's sign-in page for a link of this account.
  Future<void> _link() async {
    final window = widget.browser.open();
    setState(() => _linkState = null);
    try {
      final challenge = Pkce.generate().challenge;
      final page = await widget.api.linkSso(
        challenge,
        widget.ssoReturns.returnTo,
      );
      _linking = challenge;
      await window.show(page);
    } on Exception catch (e) {
      window.close();
      _linking = null;
      if (mounted) {
        setState(() => _linkState = 'Could not start the link: $e');
      }
    }
  }

  void _linked(SsoResult result) {
    final linking = _linking;
    if (linking == null || result.challenge != linking) {
      return;
    }
    _linking = null;
    setState(
      () => _linkState = switch (result) {
        SsoGranted() =>
          "Your account is linked to your organisation's sign-in.",
        SsoRefused(error: SsoError.expired) =>
          'The sign-in took too long. Start it again.',
        SsoRefused(error: SsoError.unavailable) =>
          "Your organisation's sign-in could not be reached. Try again later.",
        SsoRefused() =>
          "The link did not complete: your organisation's sign-in must "
              'answer with your own email, verified.',
      },
    );
  }

  Future<void> _loadRules() async {
    setState(() => _rulesError = null);
    try {
      final rules = await widget.api.rules();
      if (mounted) {
        setState(() => _rules = rules);
      }
    } on Exception catch (e) {
      if (mounted) {
        setState(() => _rulesError = e.toString());
      }
    }
  }

  Future<void> _editRule([Rule? rule]) async {
    final draft = await showDialog<RuleDraft>(
      context: context,
      builder: (_) => ScopeDialog(
        title: rule == null ? 'New rule' : 'Edit rule',
        confirm: 'Save',
        kind: rule?.kind ?? RuleKind.askFirst,
        initial: rule?.scope ?? const RuleScope(),
        chooseKind: true,
      ),
    );
    if (draft case (final kind, final scope)) {
      await _run(
        () => rule == null
            ? widget.api.createRule(kind, scope)
            : widget.api.updateRule(rule.id, kind, scope),
        'Could not save the rule',
      );
    }
  }

  Future<void> _run(Future<void> Function() call, String failure) async {
    try {
      await call();
      await _loadRules();
    } on Exception catch (e) {
      if (mounted) {
        ScaffoldMessenger.of(context)
            .showSnackBar(SnackBar(content: Text('$failure: $e')));
      }
    }
  }

  Future<void> _signOut() async {
    try {
      await widget.signOut();
    } on Exception catch (e) {
      if (mounted) {
        ScaffoldMessenger.of(context)
            .showSnackBar(SnackBar(content: Text('Could not sign out: $e')));
      }
    }
  }

  @override
  Widget build(BuildContext context) {
    final notifier = widget.notifier;
    final textTheme = Theme.of(context).textTheme;
    return Scaffold(
      appBar: AppBar(title: const Text('Settings')),
      body: ListView(
        padding: const EdgeInsets.all(16),
        children: [
          Text('Usage this month', style: textTheme.titleLarge),
          FutureBuilder(
            future: _usage,
            builder: (context, snapshot) => switch (snapshot) {
              AsyncSnapshot(:final Usage data) => _UsageView(data),
              AsyncSnapshot(:final Object error) => Row(
                children: [
                  Expanded(child: Text('Cannot load the usage: $error')),
                  TextButton(
                    onPressed: () => setState(() {
                      _usage = widget.api.usage();
                    }),
                    child: const Text('Retry'),
                  ),
                ],
              ),
              _ => const LinearProgressIndicator(),
            },
          ),
          const SizedBox(height: 24),
          Row(
            children: [
              Expanded(child: Text('Rules', style: textTheme.titleLarge)),
              FilledButton.tonalIcon(
                onPressed: _rules == null ? null : _editRule,
                icon: const Icon(Icons.add),
                label: const Text('New rule'),
              ),
            ],
          ),
          const Text(
            'Ask-first rules always ask. Allow rules let a call run unless '
            'Auto Review objects. When both cover a call, Ask first wins.',
          ),
          ..._rulesView(),
          if (widget.inTeam) ...[
            const SizedBox(height: 24),
            Text('Organisation sign-in', style: textTheme.titleLarge),
            ListTile(
              leading: const Icon(Icons.link),
              title: const Text("Link your organisation's sign-in"),
              subtitle: Text(
                _linkState ??
                    'Then you can sign in at your organisation as well as '
                        'with your password.',
              ),
              onTap: _link,
            ),
          ],
          const SizedBox(height: 24),
          Text('Email', style: textTheme.titleLarge),
          EmailSection(api: widget.api),
          const SizedBox(height: 24),
          Text('This device', style: textTheme.titleLarge),
          if (notifier != null)
            SwitchListTile(
              title: const Text('Notifications'),
              subtitle: const Text(
                'Tell me when a bot needs me while its chat is not open.',
              ),
              value: _notifying ?? false,
              onChanged: (_notifying ?? false)
                  ? null
                  : (_) async {
                      final on = await notifier.enable();
                      if (mounted) {
                        setState(() => _notifying = on);
                      }
                    },
            ),
          FutureBuilder(
            future: _status,
            builder: (context, snapshot) => _pushSwitch(snapshot),
          ),
          ListTile(
            leading: const Icon(Icons.logout),
            title: const Text('Sign out'),
            onTap: _signOut,
          ),
        ],
      ),
    );
  }

  /// _pushSwitch is the Web Push toggle, on only where it can work, and
  /// otherwise disabled with the reason.
  Widget _pushSwitch(AsyncSnapshot<ServerStatus> read) {
    final push = widget.notifier?.webPush;
    final status = read.data;
    final key = status?.pushKey;
    final reason = switch ((push, status, key)) {
      (null, _, _) =>
        'Push reaches browsers only. This app notifies while it runs'
            '${_whenItDoesNotRun(status?.email)}.',
      (_, null, _) when read.hasError =>
        'Cannot read whether this server sends push: ${read.error}',
      (_, null, _) => 'Reading what this server offers…',
      (_, _, null) =>
        'This server cannot send push: browsers allow it only to a server '
            'served over https.',
      _ =>
        'Tell me in this browser when a bot needs me, even with no tab '
            'of the app open.',
    };
    final usable = push != null && key != null && _pushing != null;
    return SwitchListTile(
      title: const Text('Push notifications'),
      subtitle: Text(reason),
      value: usable && _pushing!,
      onChanged: usable && !_pushBusy ? (on) => _setPush(push, key, on) : null,
    );
  }

  List<Widget> _rulesView() {
    final rules = _rules;
    if (_rulesError case final error?) {
      return [
        Row(
          children: [
            Expanded(child: Text('Cannot load the rules: $error')),
            TextButton(onPressed: _loadRules, child: const Text('Retry')),
          ],
        ),
      ];
    }
    if (rules == null) {
      return const [LinearProgressIndicator()];
    }
    return [
      for (final kind in RuleKind.values) ...[
        Padding(
          padding: const EdgeInsets.only(top: 12),
          child: Text(
            '${kind == RuleKind.allow ? 'Allow' : 'Ask first'}: '
            '${rules.where((r) => r.kind == kind && !r.builtin).length} of '
            '${Rule.maxOwnPerKind} of your own',
            style: Theme.of(context).textTheme.titleSmall,
          ),
        ),
        for (final rule in rules.where((r) => r.kind == kind))
          ListTile(
            dense: true,
            title: Text(scopeText(rule.scope)),
            subtitle: rule.builtin ? const Text('Built in') : null,
            onTap: rule.builtin ? null : () => _editRule(rule),
            trailing: rule.builtin
                ? const Icon(Icons.lock_outline, semanticLabel: 'Built in')
                : IconButton(
                    tooltip: 'Delete the rule',
                    icon: const Icon(Icons.delete_outline),
                    onPressed: () => _run(
                      () => widget.api.deleteRule(rule.id),
                      'Could not delete the rule',
                    ),
                  ),
          ),
      ],
    ];
  }
}

/// _whenItDoesNotRun is what an app that is no browser tells the person about
/// the time it does not run, which only email reaches.
String _whenItDoesNotRun(EmailState? email) => switch (email) {
  EmailState.available => '; when it does not, the server emails you',
  EmailState.unconfirmed =>
    '; confirm your email address below, and when it does not, the server '
        'emails you',
  _ => '',
};

/// scopeText writes a scope for a person: its tool, effect and target.
String scopeText(RuleScope scope) => [
  scope.tool ?? 'any tool',
  scope.effect == null ? 'any effect' : '${scope.effect!.name} effect',
  switch (scope.target) {
    null => 'any target',
    TargetPattern(:final kind, :final value) => '${kind.name} $value',
  },
].join(' · ');

class _UsageView extends StatelessWidget {
  const _UsageView(this.usage);

  final Usage usage;

  @override
  Widget build(BuildContext context) {
    final used = usage.input + usage.output;
    return Column(
      crossAxisAlignment: CrossAxisAlignment.start,
      children: [
        Text(
          '${usage.input} input tokens, ${usage.cachedInput} of them cached; '
          '${usage.output} output tokens.',
        ),
        if (usage.budget > 0) ...[
          Padding(
            padding: const EdgeInsets.symmetric(vertical: 8),
            child: LinearProgressIndicator(
              value: (used / usage.budget).clamp(0, 1),
              semanticsLabel: 'Budget used',
            ),
          ),
          Text('$used of the ${usage.budget} token budget.'),
        ] else
          const Text('No monthly budget is set.'),
        if (usage.reached)
          Text(
            "This month's token budget is used up. Tasks run again when the "
            'month turns in UTC, or when the operator raises the budget.',
            style: TextStyle(color: Theme.of(context).colorScheme.error),
          ),
      ],
    );
  }
}
