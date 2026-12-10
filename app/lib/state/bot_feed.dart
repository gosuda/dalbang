import 'dart:async';

import 'package:flutter/foundation.dart';

import '../api/api.dart';
import 'device_marks.dart';

/// One item of a bot's chat.
sealed class FeedEntry {
  const FeedEntry();
}

final class ChatMessage extends FeedEntry {
  const ChatMessage(this.seq, this.posted);

  final int seq;
  final MessagePosted posted;
}

/// One line of a realtime voice conversation, from any device.
final class TranscriptEntry extends FeedEntry {
  const TranscriptEntry(this.line);

  final VoiceTranscript line;
}

/// Why this device's decision on a card did not count.
enum Refusal {
  /// Another device decided first.
  decidedElsewhere,

  /// The card lapsed, which denied the call.
  expired,
}

/// An approval card and what became of it.
final class CardEntry extends FeedEntry {
  CardEntry(this.request);

  final ApprovalRequested request;

  /// The card's first decision, from any device.
  ApprovalDecided? decided;

  /// Whether this device sent the card's decision, kept while the server
  /// has not refused it, so a decision event can tell this device's from
  /// another's.
  var decidedHere = false;
  Refusal? refusal;

  /// Whether the person denied the card by voice in a conversation on this
  /// device, which the server's decision then confirms as a person's deny.
  var deniedByVoice = false;

  /// Whether the card still waits for a person: no decision, none sent
  /// from this device, none spoken, and no refusal that ends it.
  bool get open =>
      decided == null && refusal == null && !decidedHere && !deniedByVoice;
}

/// A call Auto Review denied, which ran nothing and raised no card.
final class DeniedEntry extends FeedEntry {
  const DeniedEntry(this.denied);

  final ReviewDenied denied;
}

/// A Secure Form request and how it closed.
final class FormEntry extends FeedEntry {
  FormEntry(this.request);

  final SecureFormRequested request;
  SecureFormClosed? closed;

  /// Whether this device sent the answer or the decline.
  var closedHere = false;

  bool get open => closed == null && !closedHere;
}

/// A question an MCP server asked during a call of the bot's, and how it
/// closed.
final class QuestionEntry extends FeedEntry {
  QuestionEntry(this.request);

  final McpElicitationRequested request;
  McpElicitationClosed? closed;

  /// The call whose tool.finished, the task's next, came before any close:
  /// the call ended, so its server stopped asking.
  String? endedByCall;

  /// Whether this device sent the answer.
  var closedHere = false;

  bool get open => closed == null && endedByCall == null && !closedHere;
}

/// A note above a task that a channel's message started. Its sender is
/// the service's words.
final class ChannelTaskEntry extends FeedEntry {
  const ChannelTaskEntry(this.started);

  final ChannelTaskStarted started;
}

/// Takes each event of a bot as it comes, with the bot it came from and
/// whether this device has not shown it.
typedef FeedEventHandler = void Function(
  BotFeed feed,
  BotEvent event, {
  required bool unseen,
});

/// BotFeed holds one bot's chat as its event stream builds it, and the
/// seq of the last event this device showed.
final class BotFeed extends ChangeNotifier {
  BotFeed({
    required this.bot,
    required this._chat,
    required this._vault,
    required this._routinesApi,
    required this._memoryApi,
    required this._mcpApi,
    required this._marks,
    required this._notice,
  });

  Bot bot;
  final ChatApi _chat;
  final VaultApi _vault;
  final RoutinesApi _routinesApi;
  final MemoryApi _memoryApi;
  final McpApi _mcpApi;
  final DeviceMarks _marks;
  var _decidedHere = <String>{};
  final FeedEventHandler _notice;
  StreamSubscription<BotEvent>? _events;
  final _cards = <String, CardEntry>{};
  final _forms = <String, FormEntry>{};
  final _questions = <String, QuestionEntry>{};
  final entries = <FeedEntry>[];

  /// The latest state of the bot's latest task.
  TaskStateChanged? task;

  /// The bot's tasks the events said ended.
  final _endedTasks = <String>{};

  /// taskEnded reports whether the events said task id ended.
  bool taskEnded(String id) => _endedTasks.contains(id);

  /// The bot's routines by id, as the server last listed them. A deleted
  /// routine sends no event, so the list, not the stream, says which
  /// routines exist.
  var _routines = <String, Routine>{};
  final _routineRead = Reread();

  /// Why each routine is paused: as the list last said, then as each
  /// pause event since says.
  final _pauses = <String, PauseCause?>{};

  /// The last run each routine finished that was not skipped, and the
  /// start of each failed one, read from the routine's history. A skipped
  /// run did nothing, so it leaves a failure before it standing.
  final _lastRuns = <String, RoutineRunFinished>{};
  final _runStarts = <String, DateTime>{};

  /// The bot's pending memory entries, as the server last listed them.
  /// An entry deleted while it waits sends no event, so the list, not the
  /// stream, says which entries wait.
  var _pendingMemory = <MemoryEntry>[];
  final _memoryRead = Reread();

  /// The entries the stream says are decided, which a read begun before
  /// the decision still lists as pending.
  final _decidedMemory = <String>{};

  /// The bot's channels, as the workspace knows them from the list of
  /// channels and the stream's state changes since.
  var channels = const <Channel>[];

  /// Why the stream ended for good, or null while it runs.
  Object? ended;

  int _lastSeq = 0;
  int _shownSeq = 0;
  int _lastReplySeq = 0;
  var _inFront = false;
  var _disposed = false;

  /// start reads the device's marks, the bot's routines and pending memory,
  /// then follows the bot's events.
  Future<void> start() async {
    _shownSeq = await _marks.shown(bot.id);
    _decidedHere = await _marks.decided(bot.id);
    await Future.wait([reloadRoutines(), reloadMemory()]);
    if (_disposed) {
      return;
    }
    _events = _chat
        .watchBot(bot.id)
        .listen(
          _onEvent,
          onError: (Object e) {
            ended = e;
            notifyListeners();
          },
        );
  }

  /// Whether the bot said something this device has not shown.
  bool get unread => _lastReplySeq > _shownSeq;

  Iterable<CardEntry> get openCards => _cards.values.where((c) => c.open);

  Iterable<FormEntry> get openForms => _forms.values.where((f) => f.open);

  Iterable<QuestionEntry> get openQuestions =>
      _questions.values.where((q) => q.open);

  /// The question the end of call callId closed, if any.
  QuestionEntry? endedQuestion(String callId) =>
      _questions.values.where((q) => q.endedByCall == callId).firstOrNull;

  /// The name of routine id, or null for one the server does not list.
  String? routineName(String id) => _routines[id]?.name;

  /// The routines a limit paused, each with the limit.
  Iterable<(Routine, PauseCause)> get limitPaused => [
    for (final MapEntry(key: id, value: cause) in _pauses.entries)
      if (_routines[id] case final routine?
          when cause == PauseCause.runLimit || cause == PauseCause.budget)
        (routine, cause!),
  ];

  /// The routines whose last run failed, each with the failure and the
  /// run's start once the history has given it.
  Iterable<(Routine, RunFailure, DateTime?)> get failedRuns => [
    for (final MapEntry(key: id, value: run) in _lastRuns.entries)
      if ((_routines[id], run.outcome) case (
        final routine?,
        RunFailed(:final failure),
      ))
        (routine, failure, _runStarts[run.runId]),
  ];

  /// The memory entries that wait for the owner's decision.
  List<MemoryEntry> get pendingMemory => _pendingMemory;

  /// reloadRoutines reads the bot's routines again. Reads asked for while
  /// one runs make one more read after it.
  Future<void> reloadRoutines() => _routineRead.run(() async {
    final list = await _routinesApi.routines(bot.id);
    _routines = {for (final r in list) r.id: r};
    for (final r in list) {
      _pauses[r.id] = r.pausedBy;
    }
    _notifyUnlessDisposed();
  });

  /// reloadMemory reads the bot's pending memory entries again, coalesced
  /// as reloadRoutines is.
  Future<void> reloadMemory() => _memoryRead.run(() async {
    final entries = await _memoryApi.memory(bot.id);
    _pendingMemory = [
      for (final e in entries)
        if (e.state == MemoryState.pending && !_decidedMemory.contains(e.id)) e,
    ];
    _notifyUnlessDisposed();
  });

  /// decideMemory approves or rejects a pending entry. Whatever the
  /// answer, the entry list is read again, so an entry another device
  /// decided first leaves too.
  Future<void> decideMemory(MemoryEntry entry, MemoryVerdict verdict) async {
    try {
      await _memoryApi.decideMemory(entry.id, verdict);
    } finally {
      await reloadMemory();
    }
  }

  /// Whether the bot's chat is in front of the person on this device.
  bool get inFront => _inFront;

  set inFront(bool value) {
    if (_inFront == value) {
      return;
    }
    _inFront = value;
    if (value) {
      _markShown();
    }
    notifyListeners();
  }

  void _onEvent(BotEvent event) {
    final payload = event.payload;
    switch (payload) {
      case MessagePosted(from: Speaker.assistant):
        entries.add(ChatMessage(event.seq, payload));
        _lastReplySeq = event.seq;
      case MessagePosted():
        entries.add(ChatMessage(event.seq, payload));
      case TaskStateChanged():
        task = payload;
        if (payload.to.ended) {
          _endedTasks.add(payload.taskId);
        }
      case ApprovalRequested():
        final card = CardEntry(payload)
          ..decidedHere = _decidedHere.contains(payload.approvalId);
        _cards[payload.approvalId] = card;
        entries.add(card);
      case ApprovalDecided():
        // Only a card's first decision counts.
        final card = _cards[payload.approvalId];
        if (card != null && card.decided == null) {
          card.decided = payload;
        }
      case ReviewDenied():
        entries.add(DeniedEntry(payload));
      case SecureFormRequested():
        final form = FormEntry(payload)
          ..closedHere = _decidedHere.contains(payload.formId);
        _forms[payload.formId] = form;
        entries.add(form);
      case SecureFormClosed():
        final form = _forms[payload.formId];
        if (form != null && form.closed == null) {
          form.closed = payload;
        }
      case McpElicitationRequested():
        final question = QuestionEntry(payload)
          ..closedHere = _decidedHere.contains(payload.elicitationId);
        _questions[payload.elicitationId] = question;
        entries.add(question);
      case McpElicitationClosed():
        final question = _questions[payload.elicitationId];
        if (question != null &&
            question.closed == null &&
            question.endedByCall == null) {
          question.closed = payload;
        }
      case ToolFinished(:final taskId, :final callId):
        for (final q in _questions.values) {
          if (q.request.taskId == taskId &&
              q.closed == null &&
              q.endedByCall == null) {
            q.endedByCall = callId;
          }
        }
      case RoutinePauseChanged(:final routineId, :final pausedBy):
        _pauses[routineId] = pausedBy;
      case RoutineRunFinished(outcome: RunSkipped()):
        break;
      case RoutineRunFinished(:final routineId, :final runId, :final outcome):
        _lastRuns[routineId] = payload;
        if (outcome is RunFailed) {
          // Deferred, so a replayed history reads only the failures that
          // are still the last run of their routine.
          scheduleMicrotask(() => _readRunStart(routineId, runId));
        }
      case MemoryProposed(:final entryId)
          when !_pendingMemory.any((e) => e.id == entryId):
        unawaited(reloadMemory());
      case MemoryDecided(:final entryId):
        _decidedMemory.add(entryId);
        _pendingMemory = [
          for (final e in _pendingMemory)
            if (e.id != entryId) e,
        ];
      case VoiceTranscript():
        entries.add(TranscriptEntry(payload));
      case ChannelTaskStarted():
        entries.add(ChannelTaskEntry(payload));
      // The workspace keeps the channels' states and the attentions, which
      // span the account.
      case MemoryProposed() ||
          ChannelStateChanged() ||
          AttentionRaised() ||
          AttentionEnded():
    }
    _lastSeq = event.seq;
    final unseen = !_inFront && event.seq > _shownSeq;
    if (_inFront) {
      _markShown();
    }
    final routineId = switch (payload) {
      RoutinePauseChanged(:final routineId) ||
      RoutineRunFinished(:final routineId) => routineId,
      _ => null,
    };
    if (routineId != null && !_routines.containsKey(routineId)) {
      // A routine made since the list was read: its notice needs its name.
      unawaited(
        reloadRoutines().then((_) => _notice(this, event, unseen: unseen)),
      );
    } else {
      _notice(this, event, unseen: unseen);
    }
    notifyListeners();
  }

  /// _readRunStart reads when the failed run runId started, from the
  /// routine's history, while it is still the routine's last run.
  Future<void> _readRunStart(String routineId, String runId) async {
    if (_disposed || _lastRuns[routineId]?.runId != runId) {
      return;
    }
    try {
      for (final run in await _routinesApi.runs(routineId)) {
        if (run.id == runId) {
          _runStarts[runId] = run.startedAt;
          _notifyUnlessDisposed();
        }
      }
    } on Exception {
      // The banner shows without the start until the history answers.
    }
  }

  void _markShown() {
    if (_shownSeq < _lastSeq) {
      _shownSeq = _lastSeq;
      unawaited(_marks.setShown(bot.id, _lastSeq));
    }
  }

  /// decide sends this device's decision on card. A refusal that ends the
  /// card is kept on it; any other failure leaves the card open and throws.
  Future<void> decide(CardEntry card, Decision decision) async {
    final id = card.request.approvalId;
    card.decidedHere = true;
    notifyListeners();
    try {
      await _chat.decide(id, decision);
      await _keepDecided(id);
    } on ApiException catch (e) {
      card.decidedHere = false;
      card.refusal = switch (e.code) {
        ErrorCode.conflict => Refusal.decidedElsewhere,
        ErrorCode.expired => Refusal.expired,
        _ => null,
      };
      if (card.refusal == null) {
        rethrow;
      }
    } on Object {
      card.decidedHere = false;
      rethrow;
    } finally {
      _notifyUnlessDisposed();
    }
  }

  /// answer sends the values of form, which the server seals into the
  /// vault.
  Future<void> answer(FormEntry form, FormAnswer answer) =>
      _closeForm(form, () => _vault.answerForm(form.request.formId, answer));

  Future<void> decline(FormEntry form) =>
      _closeForm(form, () => _vault.declineForm(form.request.formId));

  /// answerQuestion sends this device's answer to question: content, the
  /// form's fields, only with a form's accept.
  Future<void> answerQuestion(
    QuestionEntry question,
    McpAnswerAction action, {
    Map<String, Object?>? content,
  }) async {
    final id = question.request.elicitationId;
    question.closedHere = true;
    notifyListeners();
    try {
      await _mcpApi.answerMcpElicitation(id, action, content: content);
      await _keepDecided(id);
    } on Object {
      question.closedHere = false;
      rethrow;
    } finally {
      _notifyUnlessDisposed();
    }
  }

  Future<void> _closeForm(FormEntry form, Future<void> Function() send) async {
    form.closedHere = true;
    notifyListeners();
    try {
      await send();
      await _keepDecided(form.request.formId);
    } on Object {
      form.closedHere = false;
      rethrow;
    } finally {
      _notifyUnlessDisposed();
    }
  }

  Future<void> _keepDecided(String id) {
    _decidedHere.add(id);
    return _marks.addDecided(bot.id, id);
  }

  /// deniedByVoice marks card approvalId as denied by voice in a
  /// conversation on this device.
  void deniedByVoice(String approvalId) {
    if (_cards[approvalId] case final card?) {
      card.deniedByVoice = true;
      _notifyUnlessDisposed();
    }
  }

  Future<String> post(String text) => _chat.postMessage(bot.id, text);

  Future<void> stop(String taskId) => _chat.stopTask(taskId);

  void _notifyUnlessDisposed() {
    if (!_disposed) {
      notifyListeners();
    }
  }

  @override
  void dispose() {
    _disposed = true;
    unawaited(_events?.cancel());
    super.dispose();
  }
}

/// Reread runs one read at a time: a read asked for while one runs makes
/// one more read after it, so a burst of events costs two reads, not one
/// each. A failed read keeps what the last one gave.
final class Reread {
  Future<void>? _running;
  var _again = false;

  Future<void> run(Future<void> Function() read) {
    if (_running case final running?) {
      _again = true;
      return running;
    }
    return _running = _loop(read).whenComplete(() => _running = null);
  }

  Future<void> _loop(Future<void> Function() read) async {
    do {
      _again = false;
      try {
        await read();
      } on Exception {
        // The next event or screen asks again.
      }
    } while (_again);
  }
}
