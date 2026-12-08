import 'dart:async';

import 'package:flutter/foundation.dart';

import '../api/api.dart';
import 'read_marks.dart';

/// One item of a bot's chat.
sealed class FeedEntry {
  const FeedEntry();
}

final class ChatMessage extends FeedEntry {
  const ChatMessage(this.seq, this.posted);

  final int seq;
  final MessagePosted posted;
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

  /// The decision this device sent, kept while the server has not refused
  /// it, so a decision event can tell this device's from another's.
  Decision? sent;
  Refusal? refusal;

  /// Whether the card still waits for a person: no decision, and no
  /// refusal that ends it.
  bool get open => decided == null && refusal == null;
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

/// The event that a notice is about, with the bot it came from.
typedef FeedEventHandler = void Function(BotFeed feed, EventPayload payload);

/// BotFeed holds one bot's chat as its event stream builds it, and the
/// seq of the last event this device showed.
final class BotFeed extends ChangeNotifier {
  BotFeed({
    required this.bot,
    required this._chat,
    required this._vault,
    required this._marks,
    required this._onUnseen,
  });

  Bot bot;
  final ChatApi _chat;
  final VaultApi _vault;
  final ReadMarks _marks;
  final FeedEventHandler _onUnseen;
  StreamSubscription<BotEvent>? _events;
  final _cards = <String, CardEntry>{};
  final _forms = <String, FormEntry>{};
  final entries = <FeedEntry>[];

  /// The latest state of the bot's latest task.
  TaskStateChanged? task;

  /// Why the stream ended for good, or null while it runs.
  Object? ended;

  int _lastSeq = 0;
  int _shownSeq = 0;
  int _lastReplySeq = 0;
  var _inFront = false;
  var _disposed = false;

  /// start reads the device's mark, then follows the bot's events.
  Future<void> start() async {
    _shownSeq = await _marks.shown(bot.id);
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
      case ApprovalRequested():
        final card = CardEntry(payload);
        _cards[payload.approvalId] = card;
        entries.add(card);
      case ApprovalDecided():
        // Only a card's first decision counts.
        final card = _cards[payload.approvalId];
        if (card != null && card.decided == null) {
          card.decided = payload;
        }
      case SecureFormRequested():
        final form = FormEntry(payload);
        _forms[payload.formId] = form;
        entries.add(form);
      case SecureFormClosed():
        final form = _forms[payload.formId];
        if (form != null && form.closed == null) {
          form.closed = payload;
        }
    }
    _lastSeq = event.seq;
    if (_inFront) {
      _markShown();
    } else if (event.seq > _shownSeq) {
      _onUnseen(this, payload);
    }
    notifyListeners();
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
    card.sent = decision;
    notifyListeners();
    try {
      await _chat.decide(card.request.approvalId, decision);
    } on ApiException catch (e) {
      card.sent = null;
      card.refusal = switch (e.code) {
        ErrorCode.conflict => Refusal.decidedElsewhere,
        ErrorCode.expired => Refusal.expired,
        _ => null,
      };
      if (card.refusal == null) {
        rethrow;
      }
    } on Object {
      card.sent = null;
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

  Future<void> _closeForm(FormEntry form, Future<void> Function() send) async {
    form.closedHere = true;
    notifyListeners();
    try {
      await send();
    } on Object {
      form.closedHere = false;
      rethrow;
    } finally {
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
