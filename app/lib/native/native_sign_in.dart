import '../api/api.dart';

/// NativeSignIn signs the app in through the system browser, with dalbang
/// as the authorization server of its own apps (docs/api.md, App sign-in).
/// It returns the code and the verifier, which only the token exchange
/// sends.
abstract interface class NativeSignIn {
  Future<AppCode> authorize(Uri server);
}
