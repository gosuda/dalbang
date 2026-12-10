import 'dart:async';
import 'dart:js_interop';

import 'package:web/web.dart' as web;

import 'mcp_returns.dart';

/// The name of the channel that the landing page of a web sign-in posts its
/// handoff on, which docs/api.md names.
const _channelName = 'dalbang-mcp-sign-in';

/// The returns the landing page posts, while the stream has a listener. A
/// shell listens again after a sign-out on the same stream, so the stream is
/// a broadcast one, which opens the channel again for each first listener.
Stream<McpReturn>? mcpReturns() {
  web.BroadcastChannel? channel;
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
    onListen: () =>
        channel = web.BroadcastChannel(_channelName)
          ..addEventListener('message', listener),
    onCancel: () => channel?.close(),
  );
  return out.stream;
}
