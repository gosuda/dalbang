#!/bin/sh
# Runs every gate of the Flutter client in app/: formatting, analysis, tests,
# the web build, and the macOS build when the gate itself runs on macOS. CI
# runs it on pull requests that touch the client.
set -eu
cd "$(git rev-parse --show-toplevel)/app"
# A git hook exports GIT_DIR and its kin, which would point the git calls of
# the Flutter SDK, itself a checkout, at this repository and lose its version.
unset $(git rev-parse --local-env-vars)

flutter pub get --enforce-lockfile
dart format --output=none --set-exit-if-changed lib test
flutter analyze
flutter test
# The web build's own platform code runs only in a browser.
flutter test --platform chrome test/state/mcp_returns_web_test.dart
flutter build web
if [ "$(uname -s)" = Darwin ]; then
	flutter build macos --release
	/usr/bin/codesign --verify --deep --strict build/macos/Build/Products/Release/dalbang.app
	entitlements=$(/usr/bin/codesign -d --entitlements - --xml build/macos/Build/Products/Release/dalbang.app/Contents/MacOS/dalbang 2>/dev/null)
	if printf '%s' "$entitlements" | grep -q '<key>com.apple.security.get-task-allow</key>'; then
		echo 'the macOS release build allows a task inspector' >&2
		exit 1
	fi
	if ! printf '%s' "$entitlements" | grep -q '<key>com.apple.security.network.server</key><true/>'; then
		echo 'the macOS release build cannot listen for its browser sign-in redirect' >&2
		exit 1
	fi
fi
