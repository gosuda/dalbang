import 'package:shared_preferences/shared_preferences.dart';

/// LastServer keeps, on this device, the address of the server the app last
/// signed in to, so a native build asks for an address on its first run
/// only: a later launch, a sign-out or a tapped notification after the
/// system ended the app opens that server's sign-in.
final class LastServer {
  LastServer._(this._prefs, this.address);

  /// load reads the address the device keeps.
  static Future<LastServer> load([SharedPreferencesAsync? prefs]) async {
    final kept = prefs ?? SharedPreferencesAsync();
    return LastServer._(kept, await kept.getString(_key) ?? '');
  }

  static const _key = 'dalbang.last_server';

  final SharedPreferencesAsync _prefs;

  /// The address of the server the app last signed in to; empty before
  /// the first sign-in.
  String address;

  Future<void> remember(Uri server) {
    address = server.toString();
    return _prefs.setString(_key, address);
  }
}
