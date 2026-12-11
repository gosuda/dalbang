import 'package:web/web.dart' as web;

import '../state/notifier.dart';
import 'device.dart';

/// device is a web build's: the browser's notifications and the page it
/// was opened at. It takes no links of the dalbang scheme, and signs in
/// on its own page.
Future<Device> device() async => Device(
  notifier: await platformNotifier(),
  links: const Stream.empty(),
  page: LaunchPage(
    Uri.base,
    (url) => web.window.location.replace(url.toString()),
  ),
);
