/// A dalbang://open link: open the app on server, at bot's chat when it
/// names one (docs/api.md, Links).
final class OpenLink {
  const OpenLink(this.server, {this.botId});

  /// The server's origin.
  final Uri server;
  final String? botId;
}

/// parseOpenLink reads link, or returns null for a link that opens
/// nothing: any other scheme, host, path or parameter, a parameter given
/// twice, an empty bot, or a server that is no origin.
OpenLink? parseOpenLink(Uri link) {
  if (!link.isScheme('dalbang') ||
      link.host != 'open' ||
      link.hasPort ||
      link.userInfo.isNotEmpty ||
      link.path.isNotEmpty ||
      link.hasFragment) {
    return null;
  }
  final query = link.queryParametersAll;
  if (query.keys.any((key) => key != 'server' && key != 'bot')) {
    return null;
  }
  final server = switch (query['server']) {
    [final text] => _origin(text),
    _ => null,
  };
  final bot = query['bot'];
  if (server == null ||
      bot != null && (bot.length != 1 || bot.single.isEmpty)) {
    return null;
  }
  return OpenLink(server, botId: bot?.single);
}

/// _origin reads text as an https origin, or an http one on this device's
/// loopback, which a server run on the person's own machine has.
Uri? _origin(String text) {
  final uri = Uri.tryParse(text);
  if (uri == null ||
      uri.host.isEmpty ||
      uri.userInfo.isNotEmpty ||
      uri.path.isNotEmpty ||
      uri.hasQuery ||
      uri.hasFragment) {
    return null;
  }
  final loopback =
      uri.host == 'localhost' ||
      uri.host == '::1' ||
      RegExp(r'^127\.\d{1,3}\.\d{1,3}\.\d{1,3}$').hasMatch(uri.host);
  return uri.isScheme('https') || uri.isScheme('http') && loopback ? uri : null;
}

/// sameServer reports whether link names the server at address, the base
/// the app's API resolves against.
bool sameServer(Uri link, Uri address) =>
    link.origin == address.origin && address.path == '/';
