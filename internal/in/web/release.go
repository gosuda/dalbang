//go:build release

package web

import "embed"

// releaseBuild makes a release build, go build -tags release, fail to
// compile unless scripts/build-web.sh has put the Flutter build in dist/web:
// go:embed refuses a pattern that matches no file.
//
//go:embed dist/web/index.html dist/web/flutter_bootstrap.js dist/web/precache_manifest.json dist/web/main.dart.*.js
var releaseBuild embed.FS
