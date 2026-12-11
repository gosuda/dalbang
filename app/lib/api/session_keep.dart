/// KeptSession is what a native build keeps of its signed-in session: the
/// server and the refresh token that server issued. The access token is never
/// kept: a launch trades the refresh token for a new one.
final class KeptSession {
  const KeptSession(this.server, this.refreshToken);

  final Uri server;
  final String refreshToken;
}

/// SessionKeep is where a native build keeps one session between launches,
/// so that a launch signs in again without the person. No method throws: a
/// device that cannot keep a session keeps none, and the person signs in at
/// each launch.
abstract interface class SessionKeep {
  /// read returns the kept session, or null when none is kept or it cannot
  /// be read.
  Future<KeptSession?> read();

  /// save keeps session in place of any earlier one.
  Future<void> save(KeptSession session);

  /// forget deletes the kept session.
  Future<void> forget();
}
