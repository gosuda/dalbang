import 'mcp_returns.dart';

/// A native sign-in's return reaches the app only as a dalbang://mcp-sign-in
/// or dalbang://x-link link, and the app reads dalbang://sso and
/// dalbang://open links alone, so no return of an MCP sign-in or an X link
/// reaches a native build.
Stream<McpReturn>? mcpReturns() => null;
