import 'dart:convert';

import 'mcp_returns_native.dart'
    if (dart.library.js_interop) 'mcp_returns_web.dart'
    as platform;

/// What the page that the redirect of an MCP sign-in or an X link reached
/// hands over: its state and the one-time secret that finishes it, posted
/// with the session of the account that started it.
final class McpReturn {
  const McpReturn(this.state, this.handoff);

  final String state;
  final String handoff;

  // The secret finishes a sign-in; nothing prints it.
  @override
  String toString() => 'McpReturn';
}

/// readMcpReturn reads the text that the landing page posts on the
/// channel, a JSON object with the state and the handoff; null for any
/// other message, which is no return.
McpReturn? readMcpReturn(String message) {
  try {
    if (jsonDecode(message)
        case {'state': final String state, 'handoff': final String handoff}
        when state.isNotEmpty && handoff.isNotEmpty) {
      return McpReturn(state, handoff);
    }
  } on FormatException {
    // Not JSON: another page's message.
  }
  return null;
}

/// The returns of MCP sign-ins and X links that reach this instance of the
/// client, or null where the platform hears none: the web's arrive over the
/// BroadcastChannels that every page of the server's origin shares, so every
/// tab of the client sees each return, and only the tab that started the
/// sign-in or link may take it up.
Stream<McpReturn>? platformMcpReturns() => platform.mcpReturns();
