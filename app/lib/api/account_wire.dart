// The wire types of the computer, the server's status, usage and files, as
// docs/api.md defines them.
library;

import 'wire.dart';

enum ComputerState {
  absent,
  provisioning,
  booting,
  ready,
  hibernated,
  resetting,
  failed,
  destroyed;

  /// Whether the computer is on its way to ready.
  bool get waking => this == provisioning || this == booting;
}

/// The step a failed computer failed in.
enum FailureCause { provisioning, booting, resetting, running }

final class ComputerFailure {
  const ComputerFailure(this.cause, this.fix);

  factory ComputerFailure.decode(JsonObject o) => ComputerFailure(
    o.oneOf('cause', FailureCause.values, (c) => c.name),
    o.string('fix'),
  );

  final FailureCause cause;

  /// What the operator does before a recover.
  final String fix;
}

final class ComputerStatus {
  const ComputerStatus(
    this.state, {
    this.since,
    this.coldBootFallback = false,
    this.failure,
  });

  factory ComputerStatus.decode(JsonObject o) {
    final state = o.oneOf('state', ComputerState.values, (s) => s.name);
    final detail = o.optString('detail');
    if (detail != null && detail != 'cold_boot_fallback') {
      throw ProtocolException('computer detail $detail');
    }
    if ((state == ComputerState.failed) != o.has('failure')) {
      throw ProtocolException('computer state ${state.name} and failure');
    }
    return ComputerStatus(
      state,
      since: o.optTime('since'),
      coldBootFallback: detail != null,
      failure: o.has('failure')
          ? ComputerFailure.decode(o.object('failure'))
          : null,
    );
  }

  final ComputerState state;

  /// When the computer entered state; null for absent.
  final DateTime? since;

  /// The computer woke by a cold boot: files are intact, windows are gone.
  final bool coldBootFallback;

  /// Present exactly when state is failed.
  final ComputerFailure? failure;
}

/// The voice a deployment offers: none, without a speech endpoint; the
/// pipeline through its speech endpoint; or a realtime model on top of it.
enum VoiceSupport {
  none,
  pipeline,
  realtime;

  bool get any => this != none;
}

/// What a deployment offers, and the health of its disk.
final class ServerStatus {
  const ServerStatus({required this.voice, required this.diskNearlyFull});

  /// decode reads voice and realtime together: the server refuses a
  /// realtime model without a speech endpoint, so realtime without voice
  /// breaks docs/api.md.
  factory ServerStatus.decode(JsonObject o) => ServerStatus(
    voice: switch ((_available(o, 'voice'), _available(o, 'realtime'))) {
      (false, false) => VoiceSupport.none,
      (true, false) => VoiceSupport.pipeline,
      (true, true) => VoiceSupport.realtime,
      (false, true) => throw const ProtocolException(
        'realtime available without voice',
      ),
    },
    diskNearlyFull: switch (o.string('disk')) {
      'nearly_full' => true,
      'ok' => false,
      final other => throw ProtocolException('disk $other'),
    },
  );

  static bool _available(JsonObject o, String key) => switch (o.string(key)) {
    'available' => true,
    'unavailable' => false,
    final other => throw ProtocolException('$key $other'),
  };

  final VoiceSupport voice;
  final bool diskNearlyFull;
}

/// The caller's use of models over one calendar month in UTC.
final class Usage {
  const Usage({
    required this.from,
    required this.to,
    required this.input,
    required this.cachedInput,
    required this.output,
    required this.budget,
    required this.reached,
  });

  factory Usage.decode(JsonObject o) {
    final tokens = o.object('tokens');
    return Usage(
      from: o.time('from'),
      to: o.time('to'),
      input: tokens.integer('input'),
      cachedInput: tokens.integer('cached_input'),
      output: tokens.integer('output'),
      budget: o.integer('budget'),
      reached: o.flag('reached'),
    );
  }

  final DateTime from;
  final DateTime to;

  /// Input tokens, cached ones included.
  final int input;
  final int cachedInput;
  final int output;

  /// The monthly token budget; 0 for none.
  final int budget;
  final bool reached;
}

enum FileKind { file, dir, link, other }

final class FileEntry {
  const FileEntry({
    required this.path,
    required this.kind,
    required this.size,
    required this.modTime,
  });

  factory FileEntry.decode(JsonObject o) => FileEntry(
    path: o.string('path'),
    kind: o.oneOf('kind', FileKind.values, (k) => k.name),
    size: o.integer('size'),
    modTime: o.time('mod_time'),
  );

  final String path;
  final FileKind kind;
  final int size;
  final DateTime modTime;

  String get name => path.substring(path.lastIndexOf('/') + 1);
}

/// The two directories of the computer the files routes reach.
const fileRoots = ['/home/ubuntu', '/workspace'];

/// The largest upload the server takes.
const maxUploadBytes = 100 << 20;
