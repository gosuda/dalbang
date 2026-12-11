import '../api/api.dart';

/// NativeSignIn signs the app in through the system browser, with dalbang
/// as the authorization server of its own apps (docs/api.md, App sign-in).
/// It returns the code and the verifier, which only the token exchange
/// sends.
abstract interface class NativeSignIn {
  /// authorize opens the sign-in of server in the browser and waits for
  /// the code it brings back. Once cancel completes, as when the person
  /// gives up or the screen that asked goes away, it stops waiting where
  /// the platform lets it, and fails with AppSignInFailed.
  Future<AppCode> authorize(Uri server, {required Future<void> cancel});
}
