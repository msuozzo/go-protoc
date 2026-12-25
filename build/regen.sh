#!/usr/bin/env bash
# Regenerates internal/wasm, cmd/protoc/wkt, and third_party/*/LICENSE in a
# container. It builds the builder image from build/Dockerfile when missing,
# then runs it with the repository root mounted at /work.
#
# Usage:
#   build/regen.sh               # build the image if needed, regenerate
#   build/regen.sh --image-only  # (re)build the image only
set -euo pipefail
cd -P -- "$(dirname -- "$0")/.."

image=go-protoc-builder:$(cksum build/Dockerfile | cut -d' ' -f1)
if [[ ${1:-} == --image-only ]] || ! docker image inspect "$image" >/dev/null 2>&1; then
	docker build --platform linux/amd64 -t "$image" build
fi
if [[ ${1:-} == --image-only ]]; then
	exit 0
fi
exec docker run --rm --platform linux/amd64 -v "$PWD:/work" -u "$(id -u):$(id -g)" "$image"
