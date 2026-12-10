import 'package:app_links/app_links.dart';

import 'sso.dart';

SsoReturns ssoReturns() {
  final links = AppLinks();
  return LinkSsoReturns(links.getInitialLink, links.uriLinkStream);
}
