// How the app shows a page a bot published inside itself. A page's
// document may hold what a tainted turn wrote, so it runs in a sandbox
// without the app's origin, and under the policy the server sends it with.
library;

import 'package:material_ui/material_ui.dart';

import 'page_frame_native.dart'
    if (dart.library.js_interop) 'page_frame_web.dart'
    as platform;

/// The sandbox of a page's frame, the server's: with no flags the document
/// runs no script and has an opaque origin, so it cannot read the app's
/// storage or tokens, call the API as the viewer, or move the app's tab.
const pageSandbox = '';

/// The Content-Security-Policy of /p/{id} in docs/api.md, but for sandbox
/// and frame-ancestors, which a document cannot set for itself: the frame's
/// sandbox attribute stands for the first.
const pagePolicy =
    "default-src 'none'; img-src data: https:; style-src 'unsafe-inline'";

/// framedDocument is html with pagePolicy set before anything of the page,
/// so the page's own markup runs under it. A fetched document has lost the
/// header that carried the policy; a meta element sets it again, and the
/// page can only add to it.
String framedDocument(String html) =>
    '<!DOCTYPE html><meta http-equiv="Content-Security-Policy" '
    'content="$pagePolicy">$html';

/// pageFrame shows a page's document, or is null on a platform that has no
/// sandboxed frame to show it in.
Widget Function(String document)? get pageFrame => platform.pageFrame;
