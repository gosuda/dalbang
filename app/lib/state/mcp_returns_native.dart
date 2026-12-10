import 'mcp_returns.dart';

/// Native builds register no handler of dalbang:// links, which is how a
/// native sign-in's return reaches the app, so none reaches them.
Stream<McpReturn>? mcpReturns() => null;
