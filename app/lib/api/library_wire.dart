// The wire types of the account's skills, MCP servers and pages, as
// docs/api.md defines them.
library;

import 'safety_wire.dart';
import 'wire.dart';

/// The most files a skill holds.
const maxSkillFiles = 16;

/// A file of a skill; content is present only on a skill read by its id.
final class SkillFile {
  const SkillFile(this.path, {required this.bytes, this.content});

  factory SkillFile.decode(JsonObject o) => SkillFile(
    o.string('path'),
    bytes: o.integer('bytes'),
    content: o.optString('content'),
  );

  final String path;
  final int bytes;
  final String? content;
}

final class Skill {
  const Skill({
    required this.id,
    required this.name,
    required this.description,
    required this.instructions,
    required this.files,
    this.teamId,
  });

  factory Skill.decode(JsonObject o) => Skill(
    id: o.string('id'),
    name: o.string('name'),
    description: o.string('description'),
    instructions: o.string('instructions'),
    files: [for (final f in o.objects('files')) SkillFile.decode(f)],
    teamId: o.optString('team_id'),
  );

  final String id;
  final String name;
  final String description;
  final String instructions;
  final List<SkillFile> files;

  /// The team the skill is published to; null while it is private.
  final String? teamId;
}

/// A skill as a person writes it. An update replaces every file, so it
/// carries each file the skill keeps.
final class SkillInput {
  const SkillInput({
    required this.name,
    required this.description,
    required this.instructions,
    required this.files,
  });

  final String name;
  final String description;
  final String instructions;

  /// Each file's path and content.
  final List<(String, String)> files;

  Map<String, Object?> toJson() => {
    'name': name,
    'description': description,
    'instructions': instructions,
    'files': [
      for (final (path, content) in files) {'path': path, 'content': content},
    ],
  };
}

/// How the server reaches an MCP server.
sealed class McpTransport {
  const McpTransport();

  factory McpTransport.decode(JsonObject o) => switch (o.string('kind')) {
    'streamable_http' => RemoteTransport(
      RemoteKind.streamableHttp,
      o.string('url'),
    ),
    'sse' => RemoteTransport(RemoteKind.sse, o.string('url')),
    'stdio' => StdioTransport(o.strings('command')),
    final other => throw ProtocolException('MCP transport $other'),
  };

  Map<String, Object?> toJson();
}

enum RemoteKind {
  streamableHttp('streamable_http'),
  sse('sse');

  const RemoteKind(this.wire);

  final String wire;
}

/// A server reached over HTTP at url.
final class RemoteTransport extends McpTransport {
  const RemoteTransport(this.kind, this.url);

  final RemoteKind kind;
  final String url;

  @override
  Map<String, Object?> toJson() => {'kind': kind.wire, 'url': url};
}

/// A program run on the account's computer, without a shell.
final class StdioTransport extends McpTransport {
  const StdioTransport(this.command);

  final List<String> command;

  @override
  Map<String, Object?> toJson() => {'kind': 'stdio', 'command': command};
}

/// How the server signs in to an MCP server.
sealed class McpAuth {
  const McpAuth();

  factory McpAuth.decode(JsonObject o) => switch (o.string('kind')) {
    'none' => const NoAuth(),
    'bearer' => BearerAuth(o.string('token_item')),
    'oauth' => OAuthAuth(o.has('scopes') ? o.strings('scopes') : const []),
    final other => throw ProtocolException('MCP auth $other'),
  };

  Map<String, Object?> toJson();
}

final class NoAuth extends McpAuth {
  const NoAuth();

  @override
  Map<String, Object?> toJson() => {'kind': 'none'};
}

/// A token sent as Authorization: Bearer, from a secure value vault item.
final class BearerAuth extends McpAuth {
  const BearerAuth(this.tokenItem);

  final String tokenItem;

  @override
  Map<String, Object?> toJson() => {'kind': 'bearer', 'token_item': tokenItem};
}

final class OAuthAuth extends McpAuth {
  const OAuthAuth(this.scopes);

  final List<String> scopes;

  @override
  Map<String, Object?> toJson() => {
    'kind': 'oauth',
    if (scopes.isNotEmpty) 'scopes': scopes,
  };
}

enum McpState {
  ready('ready'),
  needsSignIn('needs_sign_in'),
  failed('failed');

  const McpState(this.wire);

  final String wire;
}

/// A tool an MCP server listed, with the effect class its calls take.
final class McpTool {
  const McpTool(this.name, this.description, this.effect);

  factory McpTool.decode(JsonObject o) => McpTool(
    o.string('name'),
    o.optString('description') ?? '',
    o.oneOf('effect', Effect.values, (e) => e.name),
  );

  final String name;
  final String description;
  final Effect effect;
}

final class McpServer {
  const McpServer({
    required this.id,
    required this.name,
    required this.transport,
    required this.auth,
    required this.enabled,
    required this.state,
    this.problem,
    this.tools = const [],
  });

  factory McpServer.decode(JsonObject o) => McpServer(
    id: o.string('id'),
    name: o.string('name'),
    transport: McpTransport.decode(o.object('transport')),
    auth: McpAuth.decode(o.object('auth')),
    enabled: o.flag('enabled'),
    state: o.oneOf('state', McpState.values, (s) => s.wire),
    problem: o.optString('problem'),
    tools: o.has('tools')
        ? [for (final t in o.objects('tools')) McpTool.decode(t)]
        : const [],
  );

  final String id;
  final String name;
  final McpTransport transport;
  final McpAuth auth;
  final bool enabled;
  final McpState state;

  /// How the last connection failed.
  final String? problem;
  final List<McpTool> tools;

  /// The input that keeps every setting but enabled. A change of transport
  /// or auth drops the server's OAuth tokens, so a toggle resends both as
  /// they are.
  McpServerInput withEnabled(bool enabled) => McpServerInput(
    name: name,
    transport: transport,
    auth: auth,
    enabled: enabled,
  );
}

final class McpServerInput {
  const McpServerInput({
    required this.name,
    required this.transport,
    required this.auth,
    required this.enabled,
  });

  final String name;
  final McpTransport transport;
  final McpAuth auth;
  final bool enabled;

  Map<String, Object?> toJson() => {
    'name': name,
    'transport': transport.toJson(),
    'auth': auth.toJson(),
    'enabled': enabled,
  };
}

/// The answer of a server's create, update or connect.
final class McpConnection {
  const McpConnection(this.server, {this.signInUrl});

  factory McpConnection.decode(JsonObject o) => McpConnection(
    McpServer.decode(o.object('server')),
    signInUrl: o.has('sign_in_url')
        ? signInAddress(o.string('sign_in_url'))
        : null,
  );

  final McpServer server;

  /// Where a person signs in, in a browser; null when no sign-in is needed.
  final Uri? signInUrl;
}

/// signInAddress reads the address of an MCP sign-in. It comes from the
/// MCP server's authorization server, a stranger to this one, so the app
/// opens nothing but an https address with a host and no user name.
Uri signInAddress(String text) {
  final uri = Uri.tryParse(text);
  if (uri == null ||
      !uri.isScheme('https') ||
      uri.host.isEmpty ||
      uri.userInfo.isNotEmpty) {
    throw ProtocolException('sign_in_url is not an https address: $text');
  }
  return uri;
}

enum PageFormat { markdown, html }

enum PageAccess { private, account, link }

/// A page a bot published. Its body is read at `/p/<id>`.
final class PublishedPage {
  const PublishedPage({
    required this.id,
    required this.botId,
    required this.title,
    required this.format,
    required this.access,
  });

  factory PublishedPage.decode(JsonObject o) => PublishedPage(
    id: o.string('id'),
    botId: o.string('bot_id'),
    title: o.string('title'),
    format: o.oneOf('format', PageFormat.values, (f) => f.name),
    access: o.oneOf('access', PageAccess.values, (a) => a.name),
  );

  final String id;
  final String botId;
  final String title;
  final PageFormat format;
  final PageAccess access;
}
