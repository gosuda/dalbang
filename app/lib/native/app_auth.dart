import 'package:flutter_appauth/flutter_appauth.dart';

import '../api/api.dart';
import 'native_sign_in.dart';

/// AppAuthSignIn is the sign-in of the Android, iOS and macOS builds:
/// AppAuth opens the browser, makes the verifier and checks the state, and
/// the browser comes back through the app's own scheme.
final class AppAuthSignIn implements NativeSignIn {
  const AppAuthSignIn();

  /// authorize cannot take the browser back from AppAuth: a cancel leaves
  /// it, and the screen exchanges no code it brings back.
  @override
  Future<AppCode> authorize(Uri server, {required Future<void> cancel}) async {
    final AuthorizationResponse answer;
    try {
      answer = await const FlutterAppAuth().authorize(
        AuthorizationRequest(
          appClientId,
          AppRedirect.scheme.text,
          serviceConfiguration: AuthorizationServiceConfiguration(
            authorizationEndpoint: server.resolve('app-sign-in').toString(),
            tokenEndpoint: server.resolve('v1/app-sign-in/token').toString(),
          ),
          allowInsecureConnections: server.isScheme('http'),
        ),
      );
    } on FlutterAppAuthUserCancelledException {
      throw const AppSignInFailed('access_denied');
    }
    final code = answer.authorizationCode;
    final verifier = answer.codeVerifier;
    if (code == null || verifier == null) {
      throw const AppSignInFailed('invalid_request');
    }
    return AppCode(
      code: code,
      verifier: verifier,
      redirect: AppRedirect.scheme,
    );
  }
}
