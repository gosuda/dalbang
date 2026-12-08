#!/bin/sh
# Runs every gate of the Flutter client in app/: formatting, analysis, tests
# and the web build. CI runs it on pull requests that touch the client.
set -eu
cd "$(git rev-parse --show-toplevel)/app"

flutter pub get --enforce-lockfile
dart format --output=none --set-exit-if-changed lib test
flutter analyze
flutter test
flutter build web
