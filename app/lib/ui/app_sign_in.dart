import 'package:material_ui/material_ui.dart';

import '../api/api.dart';

/// AppSignInScreen asks the signed-in person whether to sign in the app
/// that opened this page in the system browser (state table row 29). Allow
/// sends the browser back to the app with a code; Cancel sends it back
/// with access_denied. Neither leaves the redirect the server accepts.
class AppSignInScreen extends StatefulWidget {
  const AppSignInScreen({
    super.key,
    required this.api,
    required this.request,
    required this.leave,
  });

  final AppSignInApi api;
  final AppSignInRequest request;

  /// Sends the browser to an address, leaving the web app.
  final void Function(Uri url) leave;

  @override
  State<AppSignInScreen> createState() => _AppSignInScreenState();
}

class _AppSignInScreenState extends State<AppSignInScreen> {
  var _busy = false;
  var _left = false;
  String? _error;

  /// Who the redirect signs in, in the person's words.
  String get _who => switch (widget.request.redirect.port) {
    null => 'the dalbang app',
    final port => 'an app on this computer at port $port',
  };

  Future<void> _allow() async {
    setState(() {
      _busy = true;
      _error = null;
    });
    try {
      final request = widget.request;
      final code = await widget.api.createAppCode(
        request.redirect,
        request.challenge,
      );
      _leave(request.allowed(code));
    } on Exception catch (e) {
      if (mounted) {
        setState(() => _error = 'Could not sign in the app: $e');
      }
    } finally {
      if (mounted) {
        setState(() => _busy = false);
      }
    }
  }

  void _leave(Uri url) {
    widget.leave(url);
    if (mounted) {
      setState(() => _left = true);
    }
  }

  @override
  Widget build(BuildContext context) {
    final textTheme = Theme.of(context).textTheme;
    return Scaffold(
      appBar: AppBar(title: const Text('dalbang')),
      body: Center(
        child: ConstrainedBox(
          constraints: const BoxConstraints(maxWidth: 420),
          child: ListView(
            padding: const EdgeInsets.all(24),
            shrinkWrap: true,
            children: [
              Text(
                'Sign in the dalbang app on this device?',
                style: textTheme.titleLarge,
              ),
              const SizedBox(height: 12),
              Text(
                'Allow signs in $_who as you. Allow only if you just started '
                'a sign-in in the app.',
              ),
              if (_error case final error?)
                Padding(
                  padding: const EdgeInsets.only(top: 12),
                  child: Text(
                    error,
                    style: TextStyle(
                      color: Theme.of(context).colorScheme.error,
                    ),
                  ),
                ),
              const SizedBox(height: 24),
              if (_left)
                const Text('You can close this tab and go back to the app.')
              else
                Row(
                  mainAxisAlignment: MainAxisAlignment.end,
                  children: [
                    TextButton(
                      onPressed: _busy
                          ? null
                          : () => _leave(widget.request.denied),
                      child: const Text('Cancel'),
                    ),
                    const SizedBox(width: 8),
                    FilledButton(
                      onPressed: _busy ? null : _allow,
                      child: const Text('Allow'),
                    ),
                  ],
                ),
            ],
          ),
        ),
      ),
    );
  }
}

/// AppSignInBrokenScreen says why a sign-in page goes nowhere: its query
/// names no redirect the server accepts.
class AppSignInBrokenScreen extends StatelessWidget {
  const AppSignInBrokenScreen({super.key, required this.reason});

  final String reason;

  @override
  Widget build(BuildContext context) => Scaffold(
    appBar: AppBar(title: const Text('dalbang')),
    body: Center(
      child: Padding(
        padding: const EdgeInsets.all(24),
        child: Text(
          'This sign-in link is broken: $reason. Close this tab and start '
          'the sign-in from the app again.',
        ),
      ),
    ),
  );
}
