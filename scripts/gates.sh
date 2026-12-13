#!/bin/sh
# Runs every gate that dalbang's pre-commit hook and CI require.
# "scripts/gates.sh tools" installs the pinned sloplint into .cache/tools first.
# The SHA-256 of each sloplint archive is pinned here rather than read from the
# release, so an archive replaced together with its checksum file still fails.
set -eu
cd "$(git rev-parse --show-toplevel)"

sloplint_version=0.1.3
sloplint_dir=.cache/tools/sloplint-$sloplint_version
sloplint=$sloplint_dir/sloplint

install_sloplint() {
	case "$(uname -s)-$(uname -m)" in
	Linux-x86_64)
		target=x86_64-unknown-linux-gnu
		want=318b4faa0c5018b09089a62d79714bfb48e9cced947e9129e3c60d38086ce77b
		;;
	Linux-aarch64)
		target=aarch64-unknown-linux-gnu
		want=8a1d18ae22f4b422286fac871eeb0a2f04a12dd28601df24b3b6f1a267389f8d
		;;
	Darwin-arm64)
		target=aarch64-apple-darwin
		want=cc7a02161f41721ab48cd65493276df124b5560a86bcb95cab2e9eb56d9239b5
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
(
	cross_dir=$(mktemp -d "${TMPDIR:-/tmp}/dalbang-gates.XXXXXX")
	trap 'rm -rf "$cross_dir"' EXIT
	GOOS=linux GOARCH=amd64 go build -o "$cross_dir/dalbang-linux" ./cmd/dalbang
	GOOS=linux GOARCH=amd64 go test -c -o "$cross_dir/dalbang-linux.test" ./cmd/dalbang
	GOOS=darwin GOARCH=arm64 go build -o "$cross_dir/dalbang-darwin" ./cmd/dalbang
)
go tool govulncheck ./...
go tool gglint run -format agent ./...
"$sloplint" check --root . --config sloplint.toml --format agent
