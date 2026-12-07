#!/bin/sh
# Runs every gate that dalbang's pre-commit hook and CI require.
# "scripts/gates.sh tools" installs the pinned sloplint into .cache/tools first.
set -eu
cd "$(git rev-parse --show-toplevel)"

sloplint_version=0.1.1
sloplint_dir=.cache/tools/sloplint-$sloplint_version
sloplint=$sloplint_dir/sloplint

install_sloplint() {
	case "$(uname -s)-$(uname -m)" in
	Linux-x86_64) target=x86_64-unknown-linux-gnu ;;
	Linux-aarch64) target=aarch64-unknown-linux-gnu ;;
	Darwin-arm64) target=aarch64-apple-darwin ;;
	*)
		echo "gates: no sloplint $sloplint_version release for $(uname -sm)" >&2
		exit 2
		;;
	esac
	archive=sloplint-v$sloplint_version-$target.tar.gz
	url=https://github.com/gosuda/sloplint/releases/download/v$sloplint_version/$archive
	mkdir -p "$sloplint_dir/dl"
	curl -fsSL -o "$sloplint_dir/dl/$archive" "$url"
	curl -fsSL -o "$sloplint_dir/dl/$archive.sha256" "$url.sha256"
	want=$(cut -d' ' -f1 <"$sloplint_dir/dl/$archive.sha256")
	if command -v sha256sum >/dev/null; then
		got=$(sha256sum "$sloplint_dir/dl/$archive" | cut -d' ' -f1)
	else
		got=$(shasum -a 256 "$sloplint_dir/dl/$archive" | cut -d' ' -f1)
	fi
	if [ "$want" != "$got" ]; then
		echo "gates: checksum mismatch for $archive: want $want, got $got" >&2
		exit 2
	fi
	tar -xzf "$sloplint_dir/dl/$archive" -C "$sloplint_dir/dl"
	cp "$(find "$sloplint_dir/dl" -type f -name sloplint -perm -u+x | head -n 1)" "$sloplint"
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
