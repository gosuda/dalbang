#!/bin/sh
# Builds the desktop image for one platform into an OCI archive. The image
# workflow runs it once per architecture, each on a runner of that
# architecture, and the e2e workflow runs it for linux/amd64, so nothing is
# emulated.
#
#   scripts/build-image.sh linux/amd64 dalbang-desktop-amd64.oci.tar
#
# VERSION, CREATED and REVISION label the image. They default to today's date,
# the current time and HEAD; CI passes one VERSION and CREATED to both
# architectures so that a build across midnight cannot label them apart.
set -eu
cd "$(git rev-parse --show-toplevel)"

# Pinned by digest, so the builder cannot change under a build.
buildkit_image=moby/buildkit:v0.35.1@sha256:baf6138eb8c37644800c7c913fba051e840ebb9ba13eaf92d92ef9a1712d0b4c

if [ $# -ne 2 ]; then
	echo "usage: scripts/build-image.sh PLATFORM ARCHIVE" >&2
	exit 2
fi
platform=$1
archive=$2
version=${VERSION:-$(date -u +%Y.%m.%d)}
created=${CREATED:-$(date -u +%FT%TZ)}
revision=${REVISION:-$(git rev-parse HEAD)}

src=.cache/image/src
url=$(sed -n 's/^url: //p' image/UPSTREAM)
commit=$(sed -n 's/^commit: //p' image/UPSTREAM)
rm -rf "$src"
git clone --quiet "$url" "$src"
git -C "$src" checkout --quiet "$commit"
for p in ubuntu-user chromium prune-assets labels-licenses wallpaper; do
	git -C "$src" apply "$PWD/image/$p.patch"
done

builder=$(docker buildx create --driver docker-container --driver-opt "image=$buildkit_image")
trap 'docker buildx rm "$builder" >/dev/null' EXIT
docker buildx build --builder "$builder" --platform "$platform" --provenance=false \
	--build-context licenses=image/licenses \
	--label "org.opencontainers.image.created=$created" \
	--label "org.opencontainers.image.version=$version" \
	--label "org.opencontainers.image.revision=$revision" \
	--output "type=oci,dest=$archive" "$src"
