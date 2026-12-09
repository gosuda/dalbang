import 'dart:async';

import 'package:material_ui/material_ui.dart';

import '../api/api.dart';
import '../state/browser.dart';
import 'act.dart';
import 'loaded.dart';
import 'page_frame.dart';

/// PagesScreen lists the pages the account's bots published, opens and
/// deletes them.
class PagesScreen extends StatefulWidget {
  const PagesScreen({
    super.key,
    required this.pages,
    required this.bots,
    required this.browser,
  });

  final PagesApi pages;

  /// The account's bots, which name each page's bot.
  final List<Bot> bots;
  final Browser browser;

  @override
  State<PagesScreen> createState() => _PagesScreenState();
}

class _PagesScreenState extends State<PagesScreen> {
  final _list = Loaded<List<PublishedPage>>();

  @override
  void initState() {
    super.initState();
    unawaited(_load());
  }

  Future<void> _load() =>
      _list.read(widget.pages.pages, () => mounted ? setState(() {}) : null);

  /// _open shows the page in a sandboxed frame where the platform has one.
  /// Elsewhere a link page opens in the system browser, under the policy
  /// the server serves it with; a private or account page cannot, since a
  /// browser sends no session.
  VoidCallback? _open(PublishedPage page) {
    if (pageFrame case final frame?) {
      return () => Navigator.of(context).push(
        MaterialPageRoute<void>(
          builder: (_) =>
              _PageView(pages: widget.pages, page: page, frame: frame),
        ),
      );
    }
    if (page.access != PageAccess.link) {
      return null;
    }
    final window = widget.browser.open;
    return () => act(
      context,
      () => window().show(widget.pages.pageAddress(page.id)),
      'Could not open ${page.title}',
    );
  }

  Future<void> _delete(PublishedPage page) async {
    if (await confirmDelete(context, page.title) && mounted) {
      await act(
        context,
        () => widget.pages.deletePage(page.id),
        'Could not delete ${page.title}',
      );
      await _load();
    }
  }

  @override
  Widget build(BuildContext context) => Scaffold(
    appBar: AppBar(title: const Text('Pages')),
    body: LoadedView(
      loaded: _list,
      retry: _load,
      builder: (pages) => pages.isEmpty
          ? const Center(child: Text('Your bots have published no pages.'))
          : ListView(children: [for (final page in pages) _tile(page)]),
    ),
  );

  Widget _tile(PublishedPage page) {
    final open = _open(page);
    final bot = widget.bots.where((b) => b.id == page.botId).firstOrNull;
    return ListTile(
      title: Text(page.title),
      subtitle: Text(
        [
          ?bot?.name,
          switch (page.format) {
            PageFormat.markdown => 'Markdown',
            PageFormat.html => 'HTML',
          },
          accessText(page.access),
          if (open == null) 'Opens in the web app',
        ].join(' · '),
      ),
      trailing: Wrap(
        children: [
          IconButton(
            tooltip: 'Open ${page.title}',
            icon: const Icon(Icons.open_in_new),
            onPressed: open,
          ),
          IconButton(
            tooltip: 'Delete ${page.title}',
            icon: const Icon(Icons.delete_outline),
            onPressed: () => _delete(page),
          ),
        ],
      ),
    );
  }
}

String accessText(PageAccess access) => switch (access) {
  PageAccess.private => 'Only you',
  PageAccess.account => 'Anyone signed in to this server',
  PageAccess.link => 'Anyone with the link',
};

/// _PageView reads a page's document with the session's token and shows it
/// in a sandboxed frame.
class _PageView extends StatefulWidget {
  const _PageView({
    required this.pages,
    required this.page,
    required this.frame,
  });

  final PagesApi pages;
  final PublishedPage page;
  final Widget Function(String document) frame;

  @override
  State<_PageView> createState() => _PageViewState();
}

class _PageViewState extends State<_PageView> {
  final _document = Loaded<String>();

  @override
  void initState() {
    super.initState();
    unawaited(_load());
  }

  Future<void> _load() => _document.read(
    () => widget.pages.pageDocument(widget.page.id),
    () => mounted ? setState(() {}) : null,
  );

  @override
  Widget build(BuildContext context) => Scaffold(
    appBar: AppBar(title: Text(widget.page.title)),
    body: LoadedView(loaded: _document, retry: _load, builder: widget.frame),
  );
}
