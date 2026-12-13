import 'dart:async';

import 'package:dalbang/state/mcp_returns.dart';
import 'package:flutter_test/flutter_test.dart';

Uri link(String fragment) => Uri.parse('dalbang://mcp-sign-in#$fragment');
Uri xLink(String fragment) => Uri.parse('dalbang://x-link#$fragment');

(String, String)? read(Uri link) {
  final r = readMcpLink(link);
  return r == null ? null : (r.state, r.handoff);
}

void main() {
  group('readMcpLink', () {
    test('reads the state and the handoff, in either order', () {
      expect(read(link('state=s-1&handoff=h_1')), ('s-1', 'h_1'));
      expect(read(link('handoff=h_1&state=s-1')), ('s-1', 'h_1'));
    });

    test('reads the slash the shell of Windows normalizes the link to', () {
      expect(read(Uri.parse('dalbang://mcp-sign-in/#state=s-1&handoff=h-1')), (
        's-1',
        'h-1',
      ));
      expect(read(Uri.parse('dalbang://x-link/#state=x-1&handoff=h-1')), (
        'x-1',
        'h-1',
      ));
    });

    test('reads both return hosts as their own kinds', () {
      expect(
        readMcpLink(link('state=s-1&handoff=h-1'))?.kind,
        McpReturnKind.mcpSignIn,
      );
      expect(
        readMcpLink(xLink('state=x-1&handoff=h-1'))?.kind,
        McpReturnKind.xLink,
      );
    });

    test('reads percent-encoded values as they were written', () {
      expect(read(link('state=a%2Fb&handoff=c%3Dd')), ('a/b', 'c=d'));
    });

    for (final (why, address) in [
      ('another scheme', 'https://mcp-sign-in#state=s&handoff=h'),
      ('another host', 'dalbang://open#state=s&handoff=h'),
      ('the sso host', 'dalbang://sso#state=s&handoff=h'),
      ('a path', 'dalbang://mcp-sign-in/x#state=s&handoff=h'),
      ('a deeper path', 'dalbang://mcp-sign-in//x#state=s&handoff=h'),
      (
        'a query in place of the fragment',
        'dalbang://mcp-sign-in?state=s&handoff=h',
      ),
      (
        'a query beside the fragment',
        'dalbang://mcp-sign-in?x=1#state=s&handoff=h',
      ),
      ('user info', 'dalbang://user@mcp-sign-in#state=s&handoff=h'),
      ('a port', 'dalbang://mcp-sign-in:8080#state=s&handoff=h'),
      ('no fragment', 'dalbang://mcp-sign-in'),
      ('an empty fragment', 'dalbang://mcp-sign-in#'),
      ('no handoff', 'dalbang://mcp-sign-in#state=s'),
      ('no state', 'dalbang://mcp-sign-in#handoff=h'),
      ('an empty state', 'dalbang://mcp-sign-in#state=&handoff=h'),
      ('an empty handoff', 'dalbang://mcp-sign-in#state=s&handoff='),
      ('a state twice', 'dalbang://mcp-sign-in#state=s&state=t&handoff=h'),
      ('another field', 'dalbang://mcp-sign-in#state=s&handoff=h&x=1'),
      ('a field with no value', 'dalbang://mcp-sign-in#state=s&handoff'),
      ('a field with no name', 'dalbang://mcp-sign-in#state=s&=h'),
    ]) {
      test(
        'refuses a link with $why',
        () => expect(read(Uri.parse(address)), isNull),
      );
    }
  });

  group('LinkMcpReturns', () {
    late StreamController<Uri> links;

    setUp(() => links = StreamController<Uri>.broadcast());
    tearDown(() => links.close());

    LinkMcpReturns open([Uri? first]) =>
        LinkMcpReturns(() async => first, links.stream);

    test(
      'the link that started the app waits for the first listener',
      () async {
        final returns = open(link('state=s-1&handoff=h-1'));
        await pumpEventQueue();

        expect(
          returns.returns.map((r) => (r.state, r.handoff)),
          emits(('s-1', 'h-1')),
        );
      },
    );

    test(
      'a link that arrives while nobody listens waits too, in order',
      () async {
        final returns = open();
        links
          ..add(link('state=s-1&handoff=h-1'))
          ..add(link('state=s-2&handoff=h-2'));
        await pumpEventQueue();

        expect(
          returns.returns.map((r) => r.state).take(2),
          emitsInOrder(['s-1', 's-2']),
        );
      },
    );

    test(
      'a link that arrives while a listener listens reaches each one',
      () async {
        final returns = open();
        final first = returns.returns.map((r) => r.state).take(1).toList();
        final second = returns.returns.map((r) => r.state).take(1).toList();
        links.add(link('state=s-1&handoff=h-1'));

        expect(await first, ['s-1']);
        expect(await second, ['s-1']);
      },
    );

    test('a return that was kept goes to the first listener only', () async {
      final returns = open(link('state=s-1&handoff=h-1'));
      await pumpEventQueue();

      expect(await returns.returns.first, isA<McpReturn>());
      final later = <McpReturn>[];
      final subscription = returns.returns.listen(later.add);
      await pumpEventQueue();
      await subscription.cancel();

      expect(later, isEmpty);
    });

    test(
      'the same link from the first read and from the stream is one return',
      () async {
        final same = link('state=s-1&handoff=h-1');
        final returns = open(same);
        await pumpEventQueue();
        final heard = <String>[];
        final subscription = returns.returns.listen((r) => heard.add(r.state));
        links.add(same);
        links.add(link('state=s-2&handoff=h-2'));
        await pumpEventQueue();
        await subscription.cancel();

        expect(heard, ['s-1', 's-2']);
      },
    );

    test(
      'a link that is no return is ignored, and each return keeps its kind',
      () async {
        final returns = open(
          Uri.parse('dalbang://open?server=https://dalbang.test'),
        );
        final heard = <String>[];
        final subscription = returns.returns.listen((r) => heard.add(r.state));
        links
          ..add(Uri.parse('dalbang://sso#code=c&sso_challenge=x'))
          ..add(link('state=s'))
          ..add(xLink('state=x-1&handoff=h-0'))
          ..add(link('state=s-1&handoff=h-1'));
        await pumpEventQueue();
        await subscription.cancel();

        expect(heard, ['x-1', 's-1']);
      },
    );

    test(
      'a sign-in and an X link that share state and handoff are two returns',
      () async {
        final returns = open();
        final heard = <McpReturnKind>[];
        final subscription = returns.returns.listen((r) => heard.add(r.kind));
        links
          ..add(link('state=s-1&handoff=h-1'))
          ..add(xLink('state=s-1&handoff=h-1'));
        await pumpEventQueue();
        await subscription.cancel();

        expect(heard, [McpReturnKind.mcpSignIn, McpReturnKind.xLink]);
      },
    );

    test(
      'a platform that cannot say how the app opened still gives the links',
      () async {
        final returns = LinkMcpReturns(
          () async => throw Exception('no plugin'),
          links.stream,
        );
        final heard = <String>[];
        final subscription = returns.returns.listen((r) => heard.add(r.state));
        await pumpEventQueue();
        links.add(link('state=s-1&handoff=h-1'));
        await pumpEventQueue();
        await subscription.cancel();

        expect(heard, ['s-1']);
      },
    );
  });
}
