#!/bin/sh
# Runs every gate that dalbang's pre-commit hook and CI require.
# "scripts/gates.sh tools" installs the pinned sloplint into .cache/tools first.
# The SHA-256 of each sloplint archive is pinned here rather than read from the
# release, so an archive replaced together with its checksum file still fails.
set -eu
cd "$(git rev-parse --show-toplevel)"

sloplint_version=0.1.1
sloplint_dir=.cache/tools/sloplint-$sloplint_version
sloplint=$sloplint_dir/sloplint

install_sloplint() {
	case "$(uname -s)-$(uname -m)" in
	Linux-x86_64)
		target=x86_64-unknown-linux-gnu
		want=d247c056553c7799a6ac2981afa53a556b6bf0a1453661616b0225ac0bf7d086
		;;
	Linux-aarch64)
		target=aarch64-unknown-linux-gnu
		want=705c3df0b757a907cab3fa9d964b83f4d36b00764d02add09c3d69f9a5fed042
		;;
	Darwin-arm64)
		target=aarch64-apple-darwin
		want=111171af5efbf2e5ed6e6f1d768eb415408370f564d89f060e96b51e7af8c329
		;;
	*)
		echo "gates: no sloplint $sloplint_version release for $(uname -sm)" >&2
		exit 2
		;;
	esac
	archive=sloplint-v$sloplint_version-$target.tar.gz
	url=https://github.com/gosuda/sloplint/releases/download/v$sloplint_version/$archive
	# A fresh directory for each install, so the binary can only come from
	# the archive checked below, never from a file an earlier install left.
	mkdir -p "$sloplint_dir"
	dl=$(mktemp -d "$sloplint_dir/dl.XXXXXX")
	trap 'rm -rf "$dl"' EXIT
	curl -fsSL -o "$dl/$archive" "$url"
	if command -v sha256sum >/dev/null; then
		got=$(sha256sum "$dl/$archive" | cut -d' ' -f1)
	else
		got=$(shasum -a 256 "$dl/$archive" | cut -d' ' -f1)
	fi
	if [ "$want" != "$got" ]; then
		echo "gates: checksum mismatch for $archive: gates.sh pins $want, the download has $got" >&2
		exit 2
	fi
	tar -xzf "$dl/$archive" -C "$dl"
	cp "$(find "$dl" -type f -name sloplint -perm -u+x | head -n 1)" "$sloplint"
}

if [ "${1:-}" = tools ]; then
	install_sloplint
fi
if [ ! -x "$sloplint" ]; then
	echo "gates: sloplint $sloplint_version is missing; run: scripts/gates.sh tools" >&2
	exit 2
fi

go vet ./...
go test -race -count=1 ./...
go tool govulncheck ./...
go tool gglint run -format agent ./...
"$sloplint" check --format agent
