#!/usr/bin/env bash
# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026 Arturo (AutoHost)
#
# Tags a self-hosted release: the same vX.Y.Z on this repo and on autohost-cloud-lite, both at their main
# as pushed. CI builds both images and then publishes the release with the installer.
#   scripts/release.sh v1.0.0
set -euo pipefail

tag="${1:-}"
[[ "$tag" =~ ^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$ ]] || { echo "usage: $0 vX.Y.Z" >&2; exit 1; }

api_dir="$(cd "$(dirname "$0")/.." && pwd)"
web_dir="${WEB_DIR:-$api_dir/../autohost-cloud-lite}"

for dir in "$api_dir" "$web_dir"; do
  name="$(basename "$dir")"
  git -C "$dir" fetch -q origin main --tags
  [ -z "$(git -C "$dir" status --porcelain)" ] || { echo "$name: the working tree is not clean" >&2; exit 1; }
  [ "$(git -C "$dir" rev-parse --abbrev-ref HEAD)" = main ] || { echo "$name: check out main first" >&2; exit 1; }
  [ "$(git -C "$dir" rev-parse HEAD)" = "$(git -C "$dir" rev-parse origin/main)" ] ||
    { echo "$name: main is not the same as origin/main" >&2; exit 1; }
  ! git -C "$dir" rev-parse -q --verify "refs/tags/$tag" >/dev/null || { echo "$name: $tag already exists" >&2; exit 1; }
done

for dir in "$web_dir" "$api_dir"; do
  git -C "$dir" tag -a "$tag" -m "Release $tag"
  git -C "$dir" push -q origin "$tag"
  echo "Pushed $tag to $(basename "$dir")"
done
echo "CI builds the images; the release with the installer appears once both are published."
