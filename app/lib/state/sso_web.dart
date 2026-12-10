import 'dart:async';
import 'dart:js_interop';

import 'package:web/web.dart' as web;

import 'sso.dart';

SsoReturns ssoReturns() => PageSsoReturns(const _Window(), _Channel());

/// The name of the channel the client's pages hand a return over.
const _channelName = 'dalbang-sso';

final class _Window implements Page {
  const _Window();

  @override
  Uri get address => Uri.parse(web.window.location.href);

  @override
  void replace(Uri address) =>
      web.window.history.replaceState(null, '', address.toString());

  @override
  void close() => web.window.close();
}

final class _Channel implements PageChannel {
  final _channel = web.BroadcastChannel(_channelName);

  @override
  void post(String message) => _channel.postMessage(message.toJS);

  @override
  Stream<String> get messages {
    late final StreamController<String> out;
    void onMessage(web.MessageEvent event) {
      final data = event.data;
      if (data != null && data.isA<JSString>()) {
        out.add((data as JSString).toDart);
      }
    }

    final listener = onMessage.toJS;
    out = StreamController(
      onListen: () => _channel.addEventListener('message', listener),
      onCancel: () => _channel.removeEventListener('message', listener),
    );
    return out.stream;
  }
}
