// What the screens need from a dalbang server. The HTTP implementation is
// http_api.dart; widget tests use fakes.
library;

import 'dart:typed_data';

import 'account_wire.dart';
import 'safety_wire.dart';
import 'screen_wire.dart';
import 'wire.dart';

export 'account_wire.dart';
export 'safety_wire.dart';
export 'screen_wire.dart';
export 'wire.dart';

/// parseServerAddress reads the address a person types, such as
/// https://dalbang.example, as the base every API path resolves against. It
/// returns null for anything but an http or https URL with a host.
Uri? parseServerAddress(String text) {
  final uri = Uri.tryParse(text.trim());
  if (uri == null ||
      !(uri.isScheme('http') || uri.isScheme('https')) ||
      uri.host.isEmpty ||
      uri.hasQuery ||
      uri.hasFragment) {
    return null;
  }
  return uri.path.endsWith('/') ? uri : uri.replace(path: '${uri.path}/');
}

/// Signs in to a server, by one of the three ways docs/api.md offers.
abstract interface class Gateway {
  /// Whether the server's instance has been set up, from GET /v1/server;
  /// null when the server does not say, as one that predates the route.
  Future<bool?> setupClaimed(Uri server);

  Future<Api> signIn(
    Uri server, {
    required String email,
    required String password,
  });

  /// Claims a new instance with the setup token from the operator log.
  Future<Api> setUp(
    Uri server, {
    required String token,
    required String email,
    required String name,
    required String password,
  });

  Future<Api> acceptInvite(
    Uri server, {
    required String code,
    required String email,
    required String name,
    required String password,
  });
}

abstract interface class BotsApi {
  /// The models the deployment offers, in its order.
  Future<List<ModelRef>> models();

  /// The caller's bots, oldest first.
  Future<List<Bot>> bots();

  Future<Bot> createBot(BotSettings settings);
}

abstract interface class ChatApi {
  /// Posts text to a bot and returns the task it joined or started.
  Future<String> postMessage(String botId, String text);

  Future<void> stopTask(String taskId);

  Future<void> decide(String approvalId, Decision decision);

  /// The bot's events from the first, then each new one as it commits. The
  /// stream reconnects on its own, resuming after the last event it gave,
  /// and ends with an ApiException when the bot is gone or the session has
  /// ended.
  Stream<BotEvent> watchBot(String botId);
}

abstract interface class ComputerApi {
  Future<ComputerStatus> computer();

  /// Brings the computer to ready; the answer can take minutes.
  Future<ComputerStatus> wake();

  /// Redoes the step that failed.
  Future<ComputerStatus> recover();
}

abstract interface class ServerApi {
  Future<ServerStatus> serverStatus();

  Future<Usage> usage();
}

abstract interface class RulesApi {
  /// The built-in rules first, then the caller's own, oldest first.
  Future<List<Rule>> rules();

  Future<Rule> createRule(RuleKind kind, RuleScope scope);

  Future<Rule> updateRule(String id, RuleKind kind, RuleScope scope);

  Future<void> deleteRule(String id);
}

abstract interface class VaultApi {
  /// The caller's saved items, by name. No answer carries a value.
  Future<List<VaultItem>> vaultItems();

  Future<VaultItem> createVaultItem(VaultItemInput input);

  Future<VaultItem> updateVaultItem(String id, VaultItemInput input);

  Future<void> deleteVaultItem(String id);

  Future<VaultItem> answerForm(String formId, FormAnswer answer);

  Future<void> declineForm(String formId);
}

abstract interface class FilesApi {
  /// The entries of a directory of the computer, by name.
  Future<List<FileEntry>> listFiles(String dir);

  Future<Uint8List> download(String path);

  /// Writes bytes to path, replacing a regular file there.
  Future<FileEntry> upload(String path, Uint8List bytes);
}

abstract interface class ScreenApi {
  /// Opens the screen socket of the caller's computer.
  ScreenLink openScreen();
}

/// One open screen socket. Closing it releases the lease it holds.
abstract interface class ScreenLink {
  /// The server's frames. The stream ends when the socket closes.
  Stream<ScreenFrame> get frames;

  /// send sends message on the open socket. A message sent while it is not
  /// open is dropped: the socket's lease, which input needs, ends with it.
  void send(ScreenMessage message);

  Future<void> close();
}

/// A signed-in session.
abstract interface class Api
    implements
        BotsApi,
        ChatApi,
        ComputerApi,
        ServerApi,
        RulesApi,
        VaultApi,
        FilesApi,
        ScreenApi {
  /// Ends the session on the server; a session that has ended already
  /// counts as signed out. On any other failure the session stays usable.
  Future<void> signOut();
}
