import 'package:dalbang/native/links.dart';
import 'package:flutter_test/flutter_test.dart';

void main() {
  // N1: a link names a server and a bot, and nothing else opens anything.
  test('a dalbang://open link opens only an origin and a bot', () {
    final opens = <String, (String, String?)>{
      'dalbang://open?server=https://dalbang.example': (
        'https://dalbang.example',
        null,
      ),
      'dalbang://open?server=https%3A%2F%2Fdalbang.example&bot=bot-1': (
        'https://dalbang.example',
        'bot-1',
      ),
      'dalbang://open?bot=b&server=https://dalbang.example:8443': (
        'https://dalbang.example:8443',
        'b',
      ),
      'dalbang://open?server=http://127.0.0.1:8080': (
        'http://127.0.0.1:8080',
        null,
      ),
      'dalbang://open?server=http://localhost:8080&bot=b': (
        'http://localhost:8080',
        'b',
      ),
      'dalbang://open?server=http://[::1]:8080': ('http://[::1]:8080', null),
      'DALBANG://open?server=https://dalbang.example': (
        'https://dalbang.example',
        null,
      ),
    };
    for (final MapEntry(key: text, value: (server, bot)) in opens.entries) {
      final link = parseOpenLink(Uri.parse(text));
      expect(link?.server, Uri.parse(server), reason: text);
      expect(link?.botId, bot, reason: text);
    }
  });

  test('any other link, parameter or server opens nothing', () {
    for (final text in [
      'dalbang://open',
      'dalbang://open?bot=b',
      'dalbang://open/?server=https://dalbang.example',
      'dalbang://open/chat?server=https://dalbang.example',
      'dalbang://other?server=https://dalbang.example',
      'dalbang://open:1?server=https://dalbang.example',
      'dalbang://u@open?server=https://dalbang.example',
      'dalbang://open?server=https://dalbang.example#bot',
      'dalbang://open?server=https://dalbang.example&token=t',
      'dalbang://open?server=https://dalbang.example&sign_in=1',
      'dalbang://open?server=https://a.example&server=https://b.example',
      'dalbang://open?server=https://dalbang.example&bot=a&bot=b',
      'dalbang://open?server=https://dalbang.example&bot=',
      'dalbang://open?server=',
      'dalbang://open?server=http://dalbang.example',
      'dalbang://open?server=http://10.0.0.1:8080',
      'dalbang://open?server=ftp://dalbang.example',
      'dalbang://open?server=https://dalbang.example/',
      'dalbang://open?server=https://dalbang.example/app',
      'dalbang://open?server=https://dalbang.example?x=1',
      'dalbang://open?server=https://dalbang.example%23x',
      'dalbang://open?server=https://u:p@dalbang.example',
      'dalbang://open?server=dalbang.example',
      'org.gosuda.dalbang:/oauth/callback?code=c&state=s',
      'https://dalbang.example/?bot=b',
    ]) {
      expect(parseOpenLink(Uri.parse(text)), isNull, reason: text);
    }
  });

  test('a link names the same server only by its whole origin', () {
    final address = Uri.parse('https://dalbang.example/');
    expect(sameServer(Uri.parse('https://dalbang.example'), address), isTrue);
    for (final other in [
      'http://dalbang.example',
      'https://dalbang.example:8443',
      'https://other.example',
    ]) {
      expect(sameServer(Uri.parse(other), address), isFalse, reason: other);
    }
    expect(
      sameServer(
        Uri.parse('https://dalbang.example'),
        Uri.parse('https://dalbang.example/sub/'),
      ),
      isFalse,
    );
  });
}
