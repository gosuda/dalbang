import '../api/session_keep.dart';
import '../state/notifier.dart';
import 'device_io.dart'
    if (dart.library.js_interop) 'device_web.dart'
    as platform;
import 'native_sign_in.dart';

/// The page a web build was opened at, which it can leave for another
/// address: the redirect back to an app that signs in.
final class LaunchPage {
  const LaunchPage(this.address, this.leave);

  final Uri address;
  final void Function(Uri url) leave;
}

/// What the device the app runs on gives it.
final class Device {
  const Device({
    required this.notifier,
    required this.links,
    this.appSignIn,
    this.page,
    this.sessions,
  });

  final Notifier notifier;

  /// The dalbang:// links the person opens, the one that started the app
  /// first.
  final Stream<Uri> links;

  /// The browser sign-in of a native build; null on the web, whose page
  /// is the browser.
  final NativeSignIn? appSignIn;

  /// The page of a web build; null on a native one.
  final LaunchPage? page;

  /// Where a native build keeps its session between launches, in the
  /// system's secure storage; null on the web, whose page keeps none.
  final SessionKeep? sessions;
}

Future<Device> platformDevice() => platform.device();
