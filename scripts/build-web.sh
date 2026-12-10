#!/bin/sh
# Builds the Flutter web client and copies it to internal/in/web/dist/web,
# where go:embed puts it into the dalbang binary. Needs Flutter 3.50.2.
# --web-content-hash puts content hashes in the asset names, which the server
# caches for good, and the plugins' fixed paths are restored after it; --no-web-resources-cdn bundles CanvasKit and the fallback
# font, so the client loads from dalbang's own origin; --csp keeps the
# compiled code free of eval, which the server's Content-Security-Policy
# forbids.
set -eu
cd "$(git rev-parse --show-toplevel)"

dest=internal/in/web/dist/web

(
	cd app
	flutter pub get --enforce-lockfile
	# flutter build web keeps files it did not write, so a stale one would
	# be embedded and served.
	rm -rf build/web
	flutter build web --web-content-hash --no-web-resources-cdn --csp
)
rm -rf "$dest"
cp -R app/build/web "$dest"

# Content hashing renames every asset, but flutter_soloud's init_soloud.js,
# which index.html loads, loads its engine and worker by fixed name, and
# record_web loads its worklet by fixed path. Each file gets its fixed name
# back beside the hashed one, which the asset manifest names.
for f in "$dest"/assets/packages/flutter_soloud/web/* "$dest"/assets/packages/record_web/assets/js/*; do
	fixed=$(printf '%s\n' "$f" | sed -E 's/\.[0-9a-f]{8}(\.[a-z]+)$/\1/')
	if [ "$fixed" != "$f" ]; then
		cp "$f" "$fixed"
	fi
done
