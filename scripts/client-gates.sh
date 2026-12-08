#!/bin/sh
# Runs every gate of the Flutter client in app/: formatting, analysis, tests
# and the web build. CI runs it on pull requests that touch the client.
set -eu
cd "$(git rev-parse --show-toplevel)/app"
# A git hook run from a worktree exports GIT_DIR and GIT_INDEX_FILE. Flutter
# reads its own version through git, so with them set it takes this
# checkout's history for its own, reports version 0.0.0-unknown, and pub
# refuses every package.
unset GIT_DIR GIT_INDEX_FILE GIT_WORK_TREE

flutter pub get --enforce-lockfile
dart format --output=none --set-exit-if-changed lib test
flutter analyze
flutter test
flutter build web
