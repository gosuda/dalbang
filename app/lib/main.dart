import 'package:flutter/foundation.dart';
import 'package:material_ui/material_ui.dart';

import 'api/api.dart';
import 'api/http_api.dart';
import 'ui/bot_list.dart';
import 'ui/chat.dart';
import 'ui/live_view.dart';
import 'ui/sign_in.dart';

void main() => runApp(const DalbangApp(gateway: HttpGateway()));

/// DalbangApp is the client: sign in, then bots, their chats and the
/// computer's live view.
class DalbangApp extends StatelessWidget {
  const DalbangApp({super.key, required this.gateway});

  final Gateway gateway;

  @override
  Widget build(BuildContext context) => MaterialApp(
    title: 'dalbang',
    theme: ThemeData(colorSchemeSeed: Colors.indigo),
    home: _signIn(),
  );

  // The server accepts WebSockets only from its own public origin, so a web
  // build works when that origin serves it, and the page's origin is the
  // address.
  Widget _signIn() => Builder(
    builder: (context) => SignInScreen(
      gateway: gateway,
      initialServer: kIsWeb ? Uri.base.origin : '',
      onSignedIn: (api) => Navigator.of(context)
          .pushReplacement(MaterialPageRoute<void>(builder: (_) => _bots(api))),
    ),
  );

  Widget _bots(Api api) => Builder(
    builder: (context) => BotListScreen(
      bots: api,
      openBot: (bot) => Navigator.of(context).push(
        MaterialPageRoute<void>(
          builder: (context) => ChatScreen(
            chat: api,
            bot: bot,
            openLiveView: () => Navigator.of(context).push(
              MaterialPageRoute<void>(
                builder: (_) => LiveViewScreen(screen: api),
              ),
            ),
          ),
        ),
      ),
      signOut: () async {
        try {
          await api.signOut();
        } on ApiException catch (e) {
          // A session that has ended already needs no sign-out.
          if (e.code != ErrorCode.unauthenticated) {
            rethrow;
          }
        }
        if (context.mounted) {
          await Navigator.of(
            context,
          ).pushReplacement(MaterialPageRoute<void>(builder: (_) => _signIn()));
        }
      },
    ),
  );
}
