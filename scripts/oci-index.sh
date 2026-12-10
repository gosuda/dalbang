#!/bin/sh
# Joins single-platform OCI archives into one archive whose image index lists
# each of them, in the shape that one multi-platform build writes. The image
# workflow builds each architecture on its own runner and joins them here.
#
#   scripts/oci-index.sh dalbang-desktop.oci.tar dalbang-desktop-amd64.oci.tar dalbang-desktop-arm64.oci.tar
#
# Needs GNU tar, jq and sha256sum.
set -eu

if [ $# -lt 3 ]; then
	echo "usage: scripts/oci-index.sh OUT.oci.tar IN.oci.tar IN.oci.tar..." >&2
	exit 2
fi
out=$1
shift

layout=$(mktemp -d)
trap 'rm -rf "$layout"' EXIT
mkdir -p "$layout/blobs/sha256"

# Each input holds one image manifest, with its platform, in index.json. The
# blobs are named by their digests, so a blob the inputs share is one file. The
# index is indented as BuildKit writes it, so its digest is the one that a
# single multi-platform build of the same manifests gets.
descriptors=
for archive in "$@"; do
	index=$(tar -xOf "$archive" index.json)
	descriptor=$(printf '%s' "$index" | jq -ce '
		if (.manifests | length) == 1
			and .manifests[0].mediaType == "application/vnd.oci.image.manifest.v1+json"
			and .manifests[0].platform
		then .manifests[0] | {mediaType, digest, size, platform}
		else error("not an archive of one image with a platform") end')
	tar -xf "$archive" -C "$layout" --skip-old-files --exclude=index.json --exclude=oci-layout
	descriptors="$descriptors$descriptor
"
done

index=$(printf '%s' "$descriptors" | jq -s '
	if (map(.platform) | unique | length) != length then error("two archives for one platform") else . end
	| {schemaVersion: 2, mediaType: "application/vnd.oci.image.index.v1+json", manifests: .}')
sum=$(printf '%s' "$index" | sha256sum | cut -d' ' -f1)
size=$(printf '%s' "$index" | wc -c)
printf '%s' "$index" >"$layout/blobs/sha256/$sum"

printf '%s' '{"imageLayoutVersion":"1.0.0"}' >"$layout/oci-layout"
jq -cn --arg digest "sha256:$sum" --argjson size "$size" '
	{schemaVersion: 2, mediaType: "application/vnd.oci.image.index.v1+json",
		manifests: [{mediaType: "application/vnd.oci.image.index.v1+json", digest: $digest, size: $size}]}' \
	>"$layout/index.json"

tar -cf "$out" -C "$layout" oci-layout index.json blobs
