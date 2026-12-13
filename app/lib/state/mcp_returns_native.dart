import 'package:app_links/app_links.dart';

import 'mcp_returns.dart';
import 'mcp_starts.dart';

/// A native sign-in's redirect page links the app (return_to app).
const returnsToApp = true;

/// The dalbang://mcp-sign-in and dalbang://x-link links the system hands
/// the app, the one that started it included. docs/api.md says how a
/// sign-in or link returns.
Stream<McpReturn> mcpReturns() {
  final links = AppLinks();
  return LinkMcpReturns(links.getInitialLink, links.uriLinkStream).returns;
}

/// The sign-ins this app started, kept on the device: a sign-in outlives the
/// process that started it when the system ends the app while the person is
/// in the browser.
McpStarts mcpStarts() => StoredMcpStarts();

/// The X links this app started, kept apart from the MCP sign-ins.
McpStarts xStarts() => StoredMcpStarts.xLinks();
