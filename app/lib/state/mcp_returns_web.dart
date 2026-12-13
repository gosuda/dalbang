import 'dart:async';
import 'dart:js_interop';

import 'package:web/web.dart' as web;

import 'mcp_returns.dart';
import 'mcp_starts.dart';

/// A web sign-in's redirect page posts on the channel (return_to web).
const returnsToApp = false;

/// The sign-ins this tab started, which it forgets with the page: another
/// tab of the origin sees every return too, and must not take up this one's.
McpStarts mcpStarts() => MemoryMcpStarts();

/// A web tab remembers its X links only while it stays open, as it does its
/// MCP sign-ins.
McpStarts xStarts() => MemoryMcpStarts();

/// The returns the landing pages post, while the stream has a listener. A
/// shell listens again after a sign-out on the same stream, so the stream is
/// a broadcast one, which opens the channels again for each first listener.
Stream<McpReturn> mcpReturns() {
  var channels = <web.BroadcastChannel>[];
  late final StreamController<McpReturn> out;
  JSFunction listener(McpReturnKind kind) => ((web.MessageEvent event) {
    final data = event.data;
    if (data != null && data.isA<JSString>()) {
      if (readMcpReturn((data as JSString).toDart, kind) case final posted?) {
        out.add(posted);
      }
    }
  }).toJS;
  final mcpListener = listener(McpReturnKind.mcpSignIn);
  final xListener = listener(McpReturnKind.xLink);
  out = StreamController.broadcast(
    onListen: () => channels = [
      web.BroadcastChannel('dalbang-mcp-sign-in')
        ..addEventListener('message', mcpListener),
      web.BroadcastChannel('dalbang-x-link')
        ..addEventListener('message', xListener),
    ],
    onCancel: () {
      for (final channel in channels) {
        channel.close();
      }
    },
  );
  return out.stream;
}
