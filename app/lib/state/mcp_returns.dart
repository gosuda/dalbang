import 'dart:async';
import 'dart:convert';

import 'mcp_returns_native.dart'
    if (dart.library.js_interop) 'mcp_returns_web.dart'
    as platform;
import 'mcp_starts.dart';

/// Which return a redirect handed over.
enum McpReturnKind { mcpSignIn, xLink }

/// What the page that the redirect of an MCP sign-in or an X link reached
/// hands over: its state and the one-time secret that finishes it, posted
/// with the session of the account that started it.
final class McpReturn {
  const McpReturn.mcpSignIn(this.state, this.handoff)
    : kind = McpReturnKind.mcpSignIn;
  const McpReturn.xLink(this.state, this.handoff) : kind = McpReturnKind.xLink;

  final String state;
  final String handoff;
  final McpReturnKind kind;

  // The secret finishes a sign-in; nothing prints it.
  @override
  String toString() => 'McpReturn';
}

/// readMcpReturn reads the text that the landing page posts on the
/// channel, a JSON object with the state and the handoff; null for any
/// other message, which is no return.
McpReturn? readMcpReturn(String message, McpReturnKind kind) {
  try {
    if (jsonDecode(message)
        case {'state': final String state, 'handoff': final String handoff}
        when state.isNotEmpty && handoff.isNotEmpty) {
      return switch (kind) {
        McpReturnKind.mcpSignIn => McpReturn.mcpSignIn(state, handoff),
        McpReturnKind.xLink => McpReturn.xLink(state, handoff),
      };
    }
  } on FormatException {
    // Not JSON: another page's message.
  }
  return null;
}

/// The hosts of the links that a native MCP sign-in or X link returns by,
/// dalbang://mcp-sign-in and dalbang://x-link.
const mcpReturnHost = 'mcp-sign-in';
const xLinkReturnHost = 'x-link';

/// readMcpLink reads the link that the landing page of a native sign-in or
/// X link opens the app with,
/// `dalbang://<host>#state=...&handoff=...`:
/// the fragment holds those two fields, each once and not empty, and the
/// link holds nothing else. Any other link is null, and so is a malformed
/// one. Nothing prints the link, since it carries the secret.
/// A slash for the path is the same link: the shell of Windows hands the
/// handler `dalbang://x-link/#state=...` for `dalbang://x-link#state=...`,
/// since it normalizes the address before it opens it.
McpReturn? readMcpLink(Uri link) {
  if (!link.isScheme('dalbang') ||
      (link.host != mcpReturnHost && link.host != xLinkReturnHost) ||
      link.hasPort ||
      link.userInfo.isNotEmpty ||
      (link.path.isNotEmpty && link.path != '/') ||
      link.hasQuery ||
      !link.hasFragment) {
    return null;
  }
  final fields = <String, String>{};
  try {
    for (final pair in link.fragment.split('&')) {
      final at = pair.indexOf('=');
      final name = at < 0 ? '' : Uri.decodeComponent(pair.substring(0, at));
      if (name.isEmpty || fields.containsKey(name)) {
        return null;
      }
      fields[name] = Uri.decodeComponent(pair.substring(at + 1));
    }
  } on Object {
    return null;
  }
  if (fields case {'state': final String state, 'handoff': final String handoff}
      when fields.length == 2 && state.isNotEmpty && handoff.isNotEmpty) {
    return link.host == xLinkReturnHost
        ? McpReturn.xLink(state, handoff)
        : McpReturn.mcpSignIn(state, handoff);
  }
  return null;
}

/// LinkMcpReturns are the native app's: the dalbang://mcp-sign-in and
/// dalbang://x-link links the system hands it, the one that started the app
/// first. They listen from
/// their creation and keep the returns that nobody listens for yet, so one
/// that arrives while the app loads its stored session waits for the
/// workspace, which listens once that session is in. Each return is given
/// once, however many times the system hands over its link.
final class LinkMcpReturns {
  LinkMcpReturns(Future<Uri?> Function() initial, Stream<Uri> links) {
    links.listen(_arrived);
    unawaited(_startedWith(initial));
  }

  /// The most returns kept for a first listener, and the most remembered as
  /// given.
  static const _most = 8;
  static const _remembered = 32;

  final _seen = <(McpReturnKind, String, String)>{};
  final _waiting = <McpReturn>[];
  final _listeners = <MultiStreamController<McpReturn>>[];

  /// The returns, to every listener from its listen on; those kept go to
  /// the first one.
  Stream<McpReturn> get returns => Stream.multi((listener) {
    _listeners.add(listener);
    listener.onCancel = () => _listeners.remove(listener);
    _waiting
      ..forEach(listener.add)
      ..clear();
  }, isBroadcast: true);

  Future<void> _startedWith(Future<Uri?> Function() initial) async {
    try {
      if (await initial() case final first?) {
        _arrived(first);
      }
    } on Object {
      // A platform that cannot say how the app was opened still gives the
      // links that arrive.
    }
  }

  void _arrived(Uri link) {
    final r = readMcpLink(link);
    if (r == null || !_seen.add((r.kind, r.state, r.handoff))) {
      return;
    }
    if (_seen.length > _remembered) {
      _seen.remove(_seen.first);
    }
    if (_listeners.isEmpty) {
      _waiting.add(r);
      if (_waiting.length > _most) {
        _waiting.removeAt(0);
      }
      return;
    }
    for (final listener in List.of(_listeners)) {
      listener.add(r);
    }
  }
}

/// The returns of MCP sign-ins and X links that reach this instance of the
/// client: the web's arrive over the BroadcastChannels that every page of the
/// server's origin shares, so every tab of the client sees each return, and
/// only the tab that started the sign-in or link may take it up; a native
/// app's arrive as links.
Stream<McpReturn> platformMcpReturns() => platform.mcpReturns();

/// Where this instance of the client remembers the sign-ins it started.
McpStarts platformMcpStarts() => platform.mcpStarts();

/// Where this instance of the client remembers the X links it started.
McpStarts platformXStarts() => platform.xStarts();

/// Whether the redirect of a sign-in of this client links the app, as
/// return_to app asks, rather than posting on the web's channel.
const returnsToApp = platform.returnsToApp;
