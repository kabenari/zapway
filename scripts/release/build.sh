#!/usr/bin/env bash
# Builds the release archives into dist/: one per platform, each holding the
# gateway binary, LICENSE, THIRD_PARTY_NOTICES and README.md, plus SHA256SUMS.
# VERSION is required (the tag). The admin UI must already be built (make ui).
set -euo pipefail

cd "$(dirname "${BASH_SOURCE[0]}")/../.."

version=${VERSION:?set VERSION to the release tag, e.g. v0.1.0}
commit=${COMMIT:-$(git rev-parse --short HEAD 2>/dev/null || echo none)}
if [[ ! -f internal/admin/dist/index.html ]]; then
  echo "build: the admin UI is not built; run 'make ui' first" >&2
  exit 1
fi
if command -v sha256sum >/dev/null; then sum=(sha256sum); else sum=(shasum -a 256); fi

mkdir -p dist
rm -f dist/zapway_*.tar.gz dist/SHA256SUMS
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# Keep in step with platforms in scripts/release/notices.
for platform in linux/amd64 linux/arm64 darwin/amd64 darwin/arm64; do
  os=${platform%/*} arch=${platform#*/}
  name=zapway_${version#v}_${os}_${arch}
  mkdir "$work/$name"
  CGO_ENABLED=0 GOOS=$os GOARCH=$arch go build -trimpath \
    -ldflags "-s -w -X main.version=$version -X main.commit=$commit" \
    -o "$work/$name/gateway" ./cmd/gateway
  cp LICENSE THIRD_PARTY_NOTICES README.md "$work/$name/"
  # COPYFILE_DISABLE keeps macOS tar from adding ._ metadata files.
  COPYFILE_DISABLE=1 tar -C "$work" -czf "dist/$name.tar.gz" "$name"
  echo "built dist/$name.tar.gz"
done

(cd dist && "${sum[@]}" zapway_*.tar.gz >SHA256SUMS)
echo "wrote dist/SHA256SUMS"
