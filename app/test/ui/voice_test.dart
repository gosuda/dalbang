// The voice conversation, dictation and voice memos as a person uses them,
// over a fake voice socket that speaks the real wire.
import 'dart:async';
import 'dart:typed_data';

import 'package:dalbang/api/api.dart';
import 'package:dalbang/ui/voice.dart';
import 'package:dalbang/voice/devices.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:material_ui/material_ui.dart';

import '../fakes.dart';
import '../harness.dart';
import '../voice/pcm_test.dart' show tone;

void main() {
  late FakeApi api;
  late ShellHarness h;

  setUp(() {
    useMemoryPrefs();
    api = FakeApi()..botList = [scout];
  });

  Future<FakeVoiceLink> talk(WidgetTester tester) async {
    h = ShellHarness(tester, api, FakeNotifier());
    await h.open();
    return h.talk();
  }

  /// speak starts reply id with seconds of audio, as the server would.
  Future<FakeReply> speak(FakeVoiceLink link, String id, int seconds) async {
    await h.say(link, {'type': 'state', 'state': 'speaking'});
    await h.say(link, {'type': 'reply', 'reply_id': id});
    for (var s = 0; s < seconds; s++) {
      await h.say(link, Uint8List(Pcm.bytesPerSecond));
    }
    return h.voice.players.last.replies.last;
  }

  testWidgets('Stop speaking stops the reply and says how much played, never '
      'more than the player received', (tester) async {
    final link = await talk(tester);
    final reply = await speak(link, 'r-1', 1);
    // The player claims more than it was given.
    reply.at = const Duration(seconds: 5);
    await tester.tap(find.text('Stop speaking'));
    await tester.pump();

    expect(reply.stopped, isTrue);
    expect(link.sent.last, {
      'type': 'barge_in',
      'reply_id': 'r-1',
      'played_ms': 1000,
    });

    await h.say(link, {'type': 'silence', 'reply_id': 'r-1'});
    final second = await speak(link, 'r-2', 2);
    second.at = const Duration(milliseconds: 1234);
    await tester.tap(find.text('Stop speaking'));
    await tester.pump();
    expect(link.sent.last, {
      'type': 'barge_in',
      'reply_id': 'r-2',
      'played_ms': 1234,
    });
    await h.close();
  });

  testWidgets('Stop speaking stays while the reply plays after the server '
      'is done with it, and goes once it played out', (tester) async {
    final link = await talk(tester);
    final reply = await speak(link, 'r-1', 2);
    await h.say(link, {'type': 'reply_end', 'reply_id': 'r-1'});
    await h.say(link, {'type': 'state', 'state': 'listening'});
    expect(find.text('Listening'), findsOneWidget);
    expect(find.text('Stop speaking'), findsOneWidget);

    reply.playOut();
    await tester.pump();
    expect(find.text('Stop speaking'), findsNothing);
    await h.close();
  });

  testWidgets('a reply played to its end answers played with all of it, '
      'once', (tester) async {
    final link = await talk(tester);
    final reply = await speak(link, 'r-1', 2);
    await h.say(link, {'type': 'reply_end', 'reply_id': 'r-1'});
    expect(reply.ended, isTrue);
    expect(link.sentTypes, isEmpty);

    reply.playOut();
    await tester.pump();
    await h.say(link, {'type': 'silence', 'reply_id': 'r-1'});
    expect(link.sent, [
      {'type': 'played', 'reply_id': 'r-1', 'played_ms': 2000},
    ]);
    await h.close();
  });

  testWidgets('a reply answered as played out no longer plays: Talk and '
      'speech after it stop nothing', (tester) async {
    final link = await talk(tester);
    final reply = await speak(link, 'r-1', 1);
    await h.say(link, {'type': 'reply_end', 'reply_id': 'r-1'});
    reply.playOut();
    await tester.pump();

    await tester.tap(find.text('Talk'));
    await tester.pump();
    h.voice.microphones.last.say(tone(400, 0.5));
    await tester.pump();
    expect(link.sentTypes, ['played']);
    await h.close();
  });

  testWidgets('a reply waits for the one before it, and Stop speaking stops '
      'both', (tester) async {
    final link = await talk(tester);
    final first = await speak(link, 'r-1', 1);
    await h.say(link, {'type': 'reply_end', 'reply_id': 'r-1'});
    await h.say(link, {'type': 'reply', 'reply_id': 'r-2'});
    await h.say(link, Uint8List(Pcm.bytesPerSecond));
    final player = h.voice.players.last;
    expect(player.replies, hasLength(1), reason: 'r-2 waits for r-1');

    first.at = const Duration(milliseconds: 600);
    await tester.tap(find.text('Stop speaking'));
    await tester.pump();
    expect(player.replies, hasLength(1), reason: 'r-2 never plays');
    expect(link.sent, [
      {'type': 'barge_in', 'reply_id': 'r-1', 'played_ms': 600},
      {'type': 'barge_in', 'reply_id': 'r-2', 'played_ms': 0},
    ]);
    await h.close();
  });

  testWidgets('a reply that waited plays all it was given once the one '
      'before it played out', (tester) async {
    final link = await talk(tester);
    final first = await speak(link, 'r-1', 1);
    await h.say(link, {'type': 'reply_end', 'reply_id': 'r-1'});
    await h.say(link, {'type': 'reply', 'reply_id': 'r-2'});
    await h.say(link, Uint8List(Pcm.bytesPerSecond * 2));
    await h.say(link, {'type': 'reply_end', 'reply_id': 'r-2'});
    first.playOut();
    await tester.pump();

    final second = h.voice.players.last.replies.last;
    expect((second.bytes, second.ended), (Pcm.bytesPerSecond * 2, true));
    second.playOut();
    await tester.pump();
    expect(link.sent, [
      {'type': 'played', 'reply_id': 'r-1', 'played_ms': 1000},
      {'type': 'played', 'reply_id': 'r-2', 'played_ms': 2000},
    ]);
    await h.close();
  });

  testWidgets('a silence stops the reply and answers played where it '
      'stopped', (tester) async {
    final link = await talk(tester);
    final reply = await speak(link, 'r-1', 1);
    reply.at = const Duration(milliseconds: 400);
    await h.say(link, {'type': 'silence', 'reply_id': 'r-1'});

    expect(reply.stopped, isTrue);
    expect(link.sent, [
      {'type': 'played', 'reply_id': 'r-1', 'played_ms': 400},
    ]);
    // Audio the server sent on is out of step after a silence.
    link.say(Uint8List(2));
    await tester.pump();
    expect(find.textContaining('The conversation stopped'), findsOneWidget);
    await h.close();
  });

  testWidgets('pipeline: the microphone goes out only between Talk and Done '
      'talking, which ends the utterance', (tester) async {
    final link = await talk(tester);
    final microphone = h.voice.microphones.last;
    expect(link.mode, VoiceMode.pipeline);
    expect(h.voice.players.last.prepared, isTrue);
    await h.say(link, {'type': 'state', 'state': 'listening'});

    microphone.say(Uint8List(960));
    await tester.tap(find.text('Talk'));
    await tester.pump();
    microphone
      ..say(Uint8List(961))
      ..say(Uint8List(1));
    await tester.tap(find.text('Done talking'));
    await tester.pump();
    microphone.say(Uint8List(960));

    expect([for (final a in link.audio) a.length], [960, 2]);
    expect(link.sentTypes, ['end_of_speech']);
    await h.close();
  });

  testWidgets('pipeline: Talk waits for the socket to open, and the '
      'utterance after it goes out whole', (tester) async {
    final link = await talk(tester);
    final microphone = h.voice.microphones.last;
    final talkButton = find.widgetWithText(FilledButton, 'Talk');
    expect(find.text('Connecting…'), findsOneWidget);
    expect(tester.widget<FilledButton>(talkButton).onPressed, isNull);

    await tester.tap(talkButton);
    await tester.pump();
    microphone.say(Uint8List(960));
    expect(find.text('Done talking'), findsNothing);
    expect(link.audio, isEmpty);
    expect(link.sent, isEmpty);

    await h.say(link, {'type': 'state', 'state': 'listening'});
    expect(tester.widget<FilledButton>(talkButton).onPressed, isNotNull);
    await tester.tap(talkButton);
    await tester.pump();
    microphone
      ..say(Uint8List(480))
      ..say(Uint8List(960));
    await tester.tap(find.text('Done talking'));
    await tester.pump();

    expect([for (final a in link.audio) a.length], [480, 960]);
    expect(link.sentTypes, ['end_of_speech']);
    await h.close();
  });

  testWidgets('a press before the socket opens starts no utterance, which '
      'would reach the server with its start cut off', (tester) async {
    final link = await talk(tester);
    final microphone = h.voice.microphones.last;
    final session = tester.widget<VoicePanel>(find.byType(VoicePanel)).session;

    await session.press();
    microphone.say(Uint8List(960));
    await h.say(link, {'type': 'state', 'state': 'listening'});
    microphone.say(Uint8List(480));

    expect(session.pushing, isFalse);
    expect(find.text('Talk'), findsOneWidget);
    expect(link.audio, isEmpty);
    expect(link.sent, isEmpty);
    await h.close();
  });

  testWidgets('pipeline: an utterance ends at five minutes, as Done talking '
      'ends it, and what follows stays on the device', (tester) async {
    final link = await talk(tester);
    final microphone = h.voice.microphones.last;
    await h.say(link, {'type': 'state', 'state': 'listening'});
    await tester.tap(find.text('Talk'));
    await tester.pump();
    microphone
      ..say(Uint8List(Pcm.maxRecordingBytes - 960))
      ..say(Uint8List(1920))
      ..say(Uint8List(960));
    await tester.pump();

    expect(
      link.audio.fold<int>(0, (sum, a) => sum + a.length),
      Pcm.maxRecordingBytes,
    );
    expect(link.sentTypes, ['end_of_speech']);
    expect(find.text('Talk'), findsOneWidget);

    await tester.tap(find.text('Talk'));
    await tester.pump();
    microphone.say(Uint8List(960));
    expect(link.audio.last.length, 960);
    await h.close();
  });

  testWidgets('realtime: the switch shows with a realtime model, and every '
      'bit heard goes out once the socket is open', (tester) async {
    api.status = const ServerStatus(
      voice: VoiceSupport.realtime,
      diskNearlyFull: false,
    );
    final first = await talk(tester);
    await tester.tap(find.byType(Switch));
    await tester.pump();

    final link = api.voiceLinks.last;
    expect(first.closed, isTrue);
    expect(link.mode, VoiceMode.realtime);
    expect(find.text('Talk'), findsNothing);
    final microphone = h.voice.microphones.last;
    microphone.say(Uint8List(960));
    expect(link.audio, isEmpty, reason: 'the socket is not open yet');

    await h.say(link, {'type': 'state', 'state': 'listening'});
    microphone.say(Uint8List(480));
    expect([for (final a in link.audio) a.length], [480]);
    await h.close();
  });

  testWidgets('speaking over a reply stops it, as Stop speaking does; a '
      'quiet room does not', (tester) async {
    final link = await talk(tester);
    final microphone = h.voice.microphones.last;
    final reply = await speak(link, 'r-1', 1);
    reply.at = const Duration(milliseconds: 250);

    microphone.say(tone(1000, 0.005));
    await tester.pump();
    expect(reply.stopped, isFalse);

    microphone.say(tone(300, 0.3));
    await tester.pump();
    expect(reply.stopped, isTrue);
    expect(link.sent, [
      {'type': 'barge_in', 'reply_id': 'r-1', 'played_ms': 250},
    ]);
    // In pipeline nothing the microphone heard went out without Talk.
    expect(link.audio, isEmpty);
    await h.close();
  });

  testWidgets('Stop now stops the task the conversation follows, while it '
      'runs', (tester) async {
    final link = await talk(tester);
    expect(find.text('Stop now'), findsNothing);
    await h.say(link, {
      'type': 'state',
      'state': 'thinking',
      'task_id': 'task-1',
    });
    await tester.tap(find.text('Stop now'));
    await tester.pump();
    expect(api.stopped, ['task-1']);

    await h.emit(const TaskStateChanged(taskId: 'task-1', to: TaskState.done));
    expect(find.text('Stop now'), findsNothing);
    await h.close();
  });

  testWidgets('voice never allows: nothing but a tap on the card sends an '
      'allow', (tester) async {
    final link = await talk(tester);
    final microphone = h.voice.microphones.last;
    await h.say(link, {'type': 'state', 'state': 'listening'});
    await h.emit(
      const ApprovalRequested(
        approvalId: 'ap-1',
        taskId: 'task-1',
        tool: 'browser',
        action: 'Submit the order form',
        target: 'shop.example.com',
        scope: RuleScope(tool: 'browser'),
      ),
    );
    expect(
      find.text('Say deny, or tap to allow: voice cannot allow'),
      findsOneWidget,
    );

    // Everything a conversation can do, but a tap on the card.
    for (final state in ['listening', 'thinking', 'speaking']) {
      await h.say(link, {'type': 'state', 'state': state, 'task_id': 'task-1'});
    }
    final reply = await speak(link, 'r-1', 1);
    microphone.say(tone(400, 0.5));
    await tester.pump();
    await h.say(link, {'type': 'reply_end', 'reply_id': 'r-1'});
    await h.say(link, {'type': 'denied', 'approval_id': 'ap-other'});
    await tester.tap(find.text('Talk'));
    await tester.pump();
    microphone.say(tone(400, 0.5));
    await tester.tap(find.text('Done talking'));
    await tester.pump();
    expect(reply.stopped, isTrue);

    expect(api.decided, isEmpty);
    for (final message in link.sent) {
      expect(message.keys, isNot(contains('verdict')));
      expect(message['type'], isIn(['end_of_speech', 'barge_in', 'played']));
    }

    await tester.tap(find.text('Allow once'));
    await tester.pump();
    expect(api.decided, [isA<AllowOnce>()]);
    await h.close();
  });

  for (final serverFirst in [false, true]) {
    testWidgets('a denied frame shows Denied by voice, with the server\'s '
        'decision ${serverFirst ? 'before' : 'after'} it', (tester) async {
      final link = await talk(tester);
      await h.emit(
        const ApprovalRequested(
          approvalId: 'ap-1',
          taskId: 'task-1',
          tool: 'browser',
          action: 'Send the email',
          target: 'boss@example.com',
        ),
      );
      const decided = ApprovalDecided(
        approvalId: 'ap-1',
        verdict: Verdict.deny,
        source: DecisionSource.person,
      );
      if (serverFirst) {
        await h.emit(decided);
      }
      await h.say(link, {'type': 'denied', 'approval_id': 'ap-1'});
      if (!serverFirst) {
        await h.emit(decided);
      }
      expect(find.text('Denied by voice'), findsOneWidget);
      expect(find.text('Denied on another device'), findsNothing);
      expect(find.text('Allow once'), findsNothing);
      expect(api.decided, isEmpty);
      await h.close();
    });
  }

  testWidgets('dictation puts the words in the draft, after what is typed', (
    tester,
  ) async {
    h = ShellHarness(tester, api, FakeNotifier());
    api.transcript = 'at seven';
    await h.open();
    await h.select('Scout');
    await tester.enterText(find.byType(TextField), 'Book a table');
    await tester.tap(find.byTooltip('Dictate'));
    await tester.pump();
    h.voice.microphones.last
      ..say(Uint8List(4801))
      ..say(Uint8List(1));
    await tester.tap(find.byTooltip('Stop dictating'));
    await tester.pump();

    expect(api.recordings, ['transcribe 4802']);
    expect(
      tester.widget<TextField>(find.byType(TextField)).controller!.text,
      'Book a table at seven',
    );
    expect(api.posted, isEmpty);
    expect(h.voice.microphones.last.disposed, isTrue);
    await h.close();
  });

  testWidgets('a microphone is taken from the tap: taps while it starts '
      'start nothing, and stopping leaves none recording', (tester) async {
    h = ShellHarness(tester, api, FakeNotifier());
    api.transcript = 'at seven';
    h.voice.microphoneStartup = Completer<void>();
    await h.open();
    await h.select('Scout');
    await tester.tap(find.byTooltip('Dictate'));
    await tester.pump();
    for (final tooltip in [
      'Dictate',
      'Record a voice memo',
      'Talk with Scout',
    ]) {
      await tester.tap(find.byTooltip(tooltip), warnIfMissed: false);
      await tester.pump();
    }
    expect(h.voice.microphones, hasLength(1));

    h.voice.microphoneStartup!.complete();
    await tester.pump();
    h.voice.microphones.last.say(Uint8List(4800));
    await tester.tap(find.byTooltip('Stop dictating'));
    await tester.pump();
    expect(api.recordings, ['transcribe 4800']);
    expect(h.voice.microphones.map((m) => (m.listening, m.disposed)), [
      (false, true),
    ]);
    await h.close();
  });

  testWidgets('a recording being stopped holds the composer: no second '
      'microphone is taken until the first is let go', (tester) async {
    h = ShellHarness(tester, api, FakeNotifier());
    api.transcript = 'at seven';
    h.voice.microphoneStopping = Completer<void>();
    await h.open();
    await h.select('Scout');
    await tester.tap(find.byTooltip('Dictate'));
    await tester.pump();
    h.voice.microphones.last.say(Uint8List(4800));
    await tester.tap(find.byTooltip('Stop dictating'));
    await tester.pump();

    for (final tooltip in [
      'Dictate',
      'Record a voice memo',
      'Talk with Scout',
    ]) {
      await tester.tap(find.byTooltip(tooltip), warnIfMissed: false);
      await tester.pump();
    }
    expect(h.voice.microphones, hasLength(1));
    expect(api.voiceLinks, isEmpty);

    h.voice.microphoneStopping!.complete();
    await tester.pump();
    expect(api.recordings, ['transcribe 4800']);
    expect(h.voice.microphones.map((m) => (m.listening, m.disposed)), [
      (false, true),
    ]);

    // The hold ends with the sending: the next tap records again.
    await tester.tap(find.byTooltip('Record a voice memo'));
    await tester.pump();
    expect(h.voice.microphones, hasLength(2));
    await h.close();
  });

  testWidgets('a microphone that fails to start is let go: the next tap '
      'starts another', (tester) async {
    h = ShellHarness(tester, api, FakeNotifier());
    h.voice
      ..microphoneStartup = Completer<void>()
      ..microphoneFailure = const DeviceException(
        'The microphone is not allowed.',
      );
    await h.open();
    await h.select('Scout');
    await tester.tap(find.byTooltip('Dictate'));
    await tester.pump();
    h.voice.microphoneStartup!.complete();
    await tester.pump();
    expect(
      find.text('Cannot record: The microphone is not allowed.'),
      findsOneWidget,
    );

    h.voice.microphoneFailure = null;
    await tester.tap(find.byTooltip('Dictate'));
    await tester.pump();
    expect(h.voice.microphones, hasLength(2));
    expect(h.voice.microphones.first.disposed, isTrue);
    expect(find.byTooltip('Stop dictating'), findsOneWidget);
    await tester.tap(find.byTooltip('Stop dictating'));
    await tester.pump();
    await h.close();
  });

  testWidgets('a voice memo goes to the bot; an empty one goes nowhere', (
    tester,
  ) async {
    h = ShellHarness(tester, api, FakeNotifier());
    await h.open();
    await h.select('Scout');
    await tester.tap(find.byTooltip('Record a voice memo'));
    await tester.pump();
    h.voice.microphones.last.say(Uint8List(9600));
    await tester.tap(find.byTooltip('Stop and send the voice memo'));
    await tester.pump();
    expect(api.recordings, ['memo bot-1 9600']);

    await tester.tap(find.byTooltip('Record a voice memo'));
    await tester.pump();
    await tester.tap(find.byTooltip('Stop and send the voice memo'));
    await tester.pump();
    expect(api.recordings, ['memo bot-1 9600']);
    expect(find.text('Nothing was recorded.'), findsOneWidget);
    await h.close();
  });

  testWidgets('a microphone that is not allowed says so, in the composer and '
      'in a conversation', (tester) async {
    h = ShellHarness(tester, api, FakeNotifier());
    h.voice.microphoneFailure = const DeviceException(
      'The microphone is not allowed.',
    );
    await h.open();
    await h.select('Scout');
    await tester.tap(find.byTooltip('Dictate'));
    await tester.pump();
    expect(
      find.text('Cannot record: The microphone is not allowed.'),
      findsOneWidget,
    );

    await tester.tap(find.byTooltip('Talk with Scout'));
    await tester.pump();
    expect(find.text('The microphone is not allowed.'), findsOneWidget);
    expect(find.text('Retry'), findsOneWidget);
    expect(api.voiceLinks.last.closed, isTrue);
    await h.close();
  });

  testWidgets('End while Retry waits for the old socket to close opens '
      'nothing again', (tester) async {
    final link = await talk(tester);
    await h.say(link, {
      'type': 'error',
      'code': 'unavailable',
      'message': 'The speech service is not answering.',
    });
    final closing = link.closing = Completer<void>();
    await tester.tap(find.text('Retry'));
    await tester.pump();

    await tester.tap(find.byTooltip('End the conversation'));
    await tester.pump();
    closing.complete();
    await tester.pump();
    await tester.pump();

    expect(api.voiceLinks, [link]);
    expect(h.voice.microphones, hasLength(1));
    expect(h.voice.microphones.single.disposed, isTrue);
    await h.close();
  });

  testWidgets('a conversation the server ends offers Retry, which opens it '
      'again', (tester) async {
    final link = await talk(tester);
    link.hangUp();
    await tester.pump();
    expect(find.text('The conversation ended.'), findsOneWidget);
    await tester.tap(find.text('Retry'));
    await tester.pump();
    expect(api.voiceLinks, hasLength(2));
    expect(find.text('Connecting…'), findsOneWidget);

    await tester.tap(find.byTooltip('End the conversation'));
    await tester.pump();
    expect(api.voiceLinks.last.closed, isTrue);
    expect(h.voice.microphones.last.disposed, isTrue);
    expect(find.text('Connecting…'), findsNothing);
    await h.close();
  });
}
