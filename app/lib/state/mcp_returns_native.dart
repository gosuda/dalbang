import 'mcp_returns.dart';

/// A native sign-in's return reaches the app only as a dalbang://mcp-sign-in
/// link, and the app reads dalbang://sso and dalbang://open links alone, so no
/// MCP return reaches a native build.
Stream<McpReturn>? mcpReturns() => null;
