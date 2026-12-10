import 'package:material_ui/material_ui.dart';

import '../api/api.dart';

/// The path of the web client's page that an MCP server's authorization
/// server sends the person's browser back to. The server's redirect URI is
/// its public origin with this path.
const mcpSignInPath = '/mcp-sign-in';

/// What an authorization server's redirect brought back: the state and
/// code of a sign-in, or neither when the person or the authorization
/// server refused it.
final class McpSignInReturn {
  const McpSignInReturn({this.state, this.code});

  final String? state;
  final String? code;
}

/// mcpSignInReturnOf reads page, the address the web client was opened at,
/// as a sign-in's return; null for any other page.
McpSignInReturn? mcpSignInReturnOf(Uri page) {
  if (page.path != mcpSignInPath) {
    return null;
  }
  final q = page.queryParameters;
  return q.containsKey('error')
      ? const McpSignInReturn()
      : McpSignInReturn(state: q['state'], code: q['code']);
}

/// McpSignInScreen finishes a sign-in that returned to this page with the
/// session just signed in. The server finishes it only for the account
/// that started it, so the code of someone else's sign-in, opened from a
/// link they sent, never reaches their server.
class McpSignInScreen extends StatefulWidget {
  const McpSignInScreen({
    super.key,
    required this.api,
    required this.returned,
    required this.onDone,
  });

  final Api api;
  final McpSignInReturn returned;
  final VoidCallback onDone;

  @override
  State<McpSignInScreen> createState() => _McpSignInScreenState();
}

class _McpSignInScreenState extends State<McpSignInScreen> {
  String? _title;
  String? _text;

  @override
  void initState() {
    super.initState();
    _finish();
  }

  Future<void> _finish() async {
    final McpSignInReturn(:state, :code) = widget.returned;
    if (state == null || code == null) {
      return _show('Sign-in failed', _failed);
    }
    try {
      final server = await widget.api.finishMcpSignIn(state, code);
      _show(
        'Signed in',
        'The MCP server ${server.name} is signed in, and your bots can use '
            'its tools.',
      );
    } on Exception catch (e) {
      _show('Sign-in failed', _failureText(e));
    }
  }

  static const _failed =
      'The sign-in did not complete. Start it again from the app.';

  static String _failureText(Exception e) => switch (e) {
    ApiException(code: ErrorCode.notFound) =>
      'This sign-in is not one this account started, or it was used '
          'already. Start it again from the app, signed in as the account '
          'that added the server.',
    ApiException(code: ErrorCode.expired) =>
      'The sign-in took more than ten minutes. Start it again from the app.',
    _ => _failed,
  };

  void _show(String title, String text) {
    if (mounted) {
      setState(() {
        _title = title;
        _text = text;
      });
    }
  }

  @override
  Widget build(BuildContext context) {
    final text = _text;
    return Scaffold(
      appBar: AppBar(title: Text(_title ?? 'Signing in')),
      body: Center(
        child: ConstrainedBox(
          constraints: const BoxConstraints(maxWidth: 420),
          child: Padding(
            padding: const EdgeInsets.all(24),
            child: text == null
                ? const CircularProgressIndicator()
                : Column(
                    mainAxisSize: MainAxisSize.min,
                    children: [
                      Text(text),
                      const SizedBox(height: 16),
                      FilledButton(
                        onPressed: widget.onDone,
                        child: const Text('Continue'),
                      ),
                    ],
                  ),
          ),
        ),
      ),
    );
  }
}
