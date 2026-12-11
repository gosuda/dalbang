import 'dart:async';
import 'dart:js_interop';

import 'package:web/web.dart' as web;

import 'mcp_returns.dart';
import 'mcp_starts.dart';

/// The names of the channels that the landing pages of a web MCP sign-in and
/// a web X link post their handoffs on, which docs/api.md names.
const _channelNames = ['dalbang-mcp-sign-in', 'dalbang-x-link'];

/// A web sign-in's redirect page posts on the channel (return_to web).
const returnsToApp = false;

/// The sign-ins this tab started, which it forgets with the page: another
/// tab of the origin sees every return too, and must not take up this one's.
McpStarts mcpStarts() => MemoryMcpStarts();

/// The returns the landing pages post, while the stream has a listener. A
/// shell listens again after a sign-out on the same stream, so the stream is
/// a broadcast one, which opens the channels again for each first listener.
Stream<McpReturn> mcpReturns() {
  var channels = <web.BroadcastChannel>[];
  late final StreamController<McpReturn> out;
  final listener = ((web.MessageEvent event) {
    final data = event.data;
    if (data != null && data.isA<JSString>()) {
      if (readMcpReturn((data as JSString).toDart) case final posted?) {
        out.add(posted);
      }
    }
  }).toJS;
  out = StreamController.broadcast(
    onListen: () => channels = [
      for (final name in _channelNames)
        web.BroadcastChannel(name)..addEventListener('message', listener),
    ],
    onCancel: () {
      for (final channel in channels) {
        channel.close();
      }
    },
  );
  return out.stream;
}
