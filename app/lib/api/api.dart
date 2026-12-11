// What the screens need from a dalbang server. The HTTP implementation is
// http_api.dart; widget tests use fakes.
library;

import 'dart:typed_data';

import 'account_wire.dart';
import 'app_sign_in.dart';
import 'automation_wire.dart';
import 'channel_wire.dart';
import 'library_wire.dart';
import 'safety_wire.dart';
import 'screen_wire.dart';
import 'team_wire.dart';
import 'voice_wire.dart';
import 'wire.dart';

export 'account_wire.dart';
export 'app_sign_in.dart';
export 'automation_wire.dart';
export 'channel_wire.dart';
export 'email_confirmation.dart';
export 'library_wire.dart';
export 'safety_wire.dart';
export 'screen_wire.dart';
export 'team_wire.dart';
export 'voice_wire.dart';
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
  /// Whether the server's instance has been set up, from GET /v1/server.
  Future<bool> setupClaimed(Uri server);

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

  /// Starts a sign-in at the provider of email's domain, bound to the
  /// client's S256 challenge, and returns the provider's page to open.
  Future<Uri> startSso(
    Uri server, {
    required String email,
    required String challenge,
    required SsoReturnTo returnTo,
  });

  /// Trades the grant code of a finished sign-in, and the verifier of the
  /// challenge that started it, for a session.
  Future<Api> exchangeSso(
    Uri server, {
    required String code,
    required String verifier,
  });

  /// Exchanges the code of an app sign-in in the system browser for a
  /// session. It is the one request that carries the code's verifier.
  Future<Api> exchangeAppCode(Uri server, AppCode code);

  /// Follows the link of a confirmation email, which needs no session, and
  /// returns the address it confirmed.
  Future<String> confirmEmail(Uri server, String token);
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

abstract interface class AccountApi {
  /// The caller's account.
  Future<Account> me();

  /// Replaces the caller's address, which is also what the caller signs in
  /// with, given the caller's password. The new address is unconfirmed.
  Future<Account> changeEmail(String email, String password);

  /// Mails the caller's address the link that confirms it.
  Future<void> sendEmailConfirmation();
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

abstract interface class MemoryApi {
  /// The bot's memory entries in every state, oldest first.
  Future<List<MemoryEntry>> memory(String botId);

  /// Replaces an entry's kind and text, which clears its untrusted mark.
  Future<MemoryEntry> updateMemory(String id, MemoryInput input);

  /// Approves or rejects a pending entry; only the first decision stands.
  Future<MemoryEntry> decideMemory(String id, MemoryVerdict verdict);

  Future<void> deleteMemory(String id);
}

abstract interface class RoutinesApi {
  /// The bot's routines, oldest first.
  Future<List<Routine>> routines(String botId);

  Future<RoutineSaved> createRoutine(String botId, RoutineInput input);

  Future<RoutineSaved> updateRoutine(String id, RoutineInput input);

  Future<void> deleteRoutine(String id);

  /// Runs the routine now as a Test, which counts against its limits.
  Future<RoutineRun> testRoutine(String id);

  /// The routine's runs, newest first, at most limit of them.
  Future<List<RoutineRun>> runs(String routineId, {int limit = 20});
}

abstract interface class SkillsApi {
  /// The caller's skills, by name, without their files' content.
  Future<List<Skill>> skills();

  /// One skill, each file with its content.
  Future<Skill> skill(String id);

  Future<Skill> createSkill(SkillInput input);

  /// Replaces the skill, every file included.
  Future<Skill> updateSkill(String id, SkillInput input);

  Future<void> deleteSkill(String id);
}

abstract interface class McpApi {
  /// The caller's MCP servers, by name.
  Future<List<McpServer>> mcpServers();

  /// Adds a server and connects it; a failed connection comes back failed.
  Future<McpConnection> createMcpServer(McpServerInput input);

  Future<McpConnection> updateMcpServer(String id, McpServerInput input);

  Future<void> deleteMcpServer(String id);

  /// Connects the server again, and starts a sign-in when it needs one.
  Future<McpConnection> connectMcpServer(String id);

  /// Finishes the caller's sign-in with the state it started with and the
  /// handoff secret that its redirect's page gave the browser, and returns
  /// the server, connected again.
  Future<McpServer> finishMcpSignIn(String state, String handoff);

  /// Answers an MCP server's question; content, the form's fields, comes
  /// only with a form's accept.
  Future<void> answerMcpElicitation(
    String id,
    McpAnswerAction action, {
    Map<String, Object?>? content,
  });
}

abstract interface class ChannelsApi {
  /// The caller's channels, by bot, then kind.
  Future<List<Channel>> channels();

  /// Adds a channel to the bot and checks it; a failed check comes back
  /// failed.
  Future<Channel> createChannel(String botId, ChannelInput input);

  /// Replaces the channel's settings and checks it again.
  Future<Channel> updateChannel(String id, ChannelInput input);

  /// Deletes the channel; an X channel's deletion unlinks the X account.
  Future<void> deleteChannel(String id);

  /// Signs in to the channel's service with its vault items, sending
  /// nothing, and answers the channel ready or failed.
  Future<Channel> testChannel(String id);

  /// Starts a link of the caller's X account to the bot, and answers the
  /// address of X's sign-in, to open in a browser.
  Future<Uri> linkX(String botId);

  /// Finishes the X link whose callback page handed over state and handoff,
  /// with this session, and answers the X channel it made.
  Future<Channel> finishXLink(String state, String handoff);

  /// The address Bot Framework posts a Teams channel's activities to: the
  /// messaging endpoint of its registration.
  Uri teamsEndpoint(String channelId);
}

abstract interface class PagesApi {
  /// The pages of the caller's bots, oldest first.
  Future<List<PublishedPage>> pages();

  Future<void> deletePage(String id);

  /// The page as the HTML document the server serves, read with the
  /// session's token in its header, never in its address.
  Future<String> pageDocument(String id);

  /// The address a browser opens a link page at.
  Uri pageAddress(String id);
}

/// How many audit events one read asks for, the server's default.
const auditPage = 50;

abstract interface class TeamsApi {
  /// The caller's team and membership; ApiException not_found when the
  /// caller is in no team.
  Future<TeamView> team();

  /// Creates a team with ownerId as its owner, for the instance admin.
  Future<Team> createTeam(String name, String ownerId);

  /// Every team, oldest first, for the instance admin: so that it finds the
  /// team whose sign-in provider it sets, without being in the team.
  Future<List<TeamSummary>> teams();

  /// Replaces the team's name and policy, for its owner.
  Future<Team> setPolicy(String teamId, String name, TeamPolicy policy);

  /// The team's members, oldest first.
  Future<List<Member>> members(String teamId);

  Future<Member> setRole(String teamId, String accountId, TeamRole role);

  /// Removes a member, or lets the caller leave when accountId is its own.
  Future<void> removeMember(String teamId, String accountId);

  /// Puts the caller, in no team, into the team an invite places into.
  Future<Member> joinTeam(String code);

  Future<Invite> createInvite(InviteInput input);

  /// Shares one of the caller's bots with its team, or makes it private.
  Future<Bot> shareBot(String botId, {required bool shared});

  /// The team's Team Bots, oldest first.
  Future<List<Bot>> teamBots();

  /// The caller's chat with a Team Bot, created on first use; the Team Bot
  /// itself for its owner.
  Future<Bot> openTeamBotChat(String teamBotId);

  /// The skills other members published to the caller's team.
  Future<List<Skill>> teamSkills();

  /// Publishes one of the caller's skills to its team, teamId, or makes it
  /// private again when teamId is empty.
  Future<Skill> publishSkill(String skillId, String teamId);

  /// Up to limit events of the team's audit log after seq after, oldest
  /// first, for its owners and managers.
  Future<List<AuditEvent>> audit(
    String teamId, {
    int after = 0,
    int limit = auditPage,
  });

  /// Sets a team's sign-in provider, for the instance admin.
  Future<SsoProvider> setSso(String teamId, SsoProviderInput input);

  Future<void> removeSso(String teamId);

  /// Starts linking the caller to its identity at its team's provider and
  /// returns the provider's page to open.
  Future<Uri> linkSso(String challenge, SsoReturnTo returnTo);
}

abstract interface class AttentionApi {
  /// Tells the server the person saw the attention's subject, which ends
  /// its escalation on every device. It decides nothing.
  Future<void> acknowledgeAttention(String id);
}

abstract interface class PushApi {
  /// Subscribes this session to Web Push; a subscription with the same
  /// endpoint is replaced.
  Future<void> subscribePush(PushSubscriptionInput subscription);
}

abstract interface class AppSignInApi {
  /// Approves the app sign-in the browser shows, for the caller's account,
  /// and returns the code the browser takes back to the app.
  Future<String> createAppCode(AppRedirect redirect, String challenge);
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

abstract interface class VoiceApi {
  /// The words of a recording, for the person to edit before posting them.
  Future<String> transcribe(Uint8List recording);

  /// Posts the words of a recording to a bot, as postMessage posts text.
  Future<VoiceMemo> postVoiceMemo(String botId, Uint8List recording);

  /// Opens a spoken conversation with one of the caller's bots.
  VoiceLink openVoice(String botId, VoiceMode mode);
}

/// One open voice socket.
abstract interface class VoiceLink {
  /// The server's frames. The stream ends when the socket closes.
  Stream<VoiceFrame> get frames;

  /// sendAudio sends the next piece of what the person says: whole
  /// samples, at most Pcm.maxFrameBytes. Audio sent while the socket is not
  /// open is dropped, as is a message.
  void sendAudio(Uint8List audio);

  void send(VoiceMessage message);

  Future<void> close();
}

/// A signed-in session.
abstract interface class Api
    implements
        BotsApi,
        ChatApi,
        ComputerApi,
        ServerApi,
        AccountApi,
        RulesApi,
        VaultApi,
        FilesApi,
        MemoryApi,
        RoutinesApi,
        SkillsApi,
        McpApi,
        ChannelsApi,
        PagesApi,
        TeamsApi,
        AttentionApi,
        PushApi,
        AppSignInApi,
        ScreenApi,
        VoiceApi {
  /// Ends the session on the server; a session that has ended already
  /// counts as signed out. On any other failure the session stays usable.
  Future<void> signOut();

  /// Ends a session that no screen took up, as when the person gave up a
  /// sign-in while its code was exchanged. The device forgets it first,
  /// unless it has kept another session since, so a failure of the request
  /// that asks the server to end it, thrown as signOut throws it, leaves
  /// nothing to restore.
  Future<void> discard();
}
