#!/bin/sh
# Verifies the signature and entitlements of the macOS release bundle that
# client-gates.sh or native CI just built.
set -eu

cd "$(git rev-parse --show-toplevel)/app"
bundle=build/macos/Build/Products/Release/dalbang.app

/usr/bin/codesign --verify --deep --strict "$bundle"
entitlements=$(/usr/bin/codesign -d --entitlements - --xml "$bundle/Contents/MacOS/dalbang" 2>/dev/null)
if printf '%s' "$entitlements" | grep -q '<key>com.apple.security.get-task-allow</key>'; then
	echo 'the macOS release build allows a task inspector' >&2
	exit 1
fi
if ! printf '%s' "$entitlements" | grep -q '<key>com.apple.security.network.server</key><true/>'; then
	echo 'the macOS release build cannot listen for its browser sign-in redirect' >&2
	exit 1
fi
