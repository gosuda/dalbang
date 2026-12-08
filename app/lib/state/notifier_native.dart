import 'notifier.dart';

/// Native builds have no notification channel: desktop notifications and
/// native push need platform packages the native builds have not grounded.
Notifier? notifier() => null;
