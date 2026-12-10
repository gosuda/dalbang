import 'dart:js_interop';

import 'package:material_ui/material_ui.dart';
import 'package:web/web.dart' as web;

import 'page_frame.dart';

Widget Function(String document)? get pageFrame => _frame;

Widget _frame(String document) => HtmlElementView.fromTagName(
  tagName: 'iframe',
  onElementCreated: (element) {
    final frame = element as web.HTMLIFrameElement;
    frame
      ..setAttribute('sandbox', pageSandbox)
      ..setAttribute('referrerpolicy', 'no-referrer')
      ..srcdoc = framedDocument(document).toJS;
    frame.style
      ..border = 'none'
      ..width = '100%'
      ..height = '100%';
  },
);
