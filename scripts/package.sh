#!/bin/bash
# Usage: scripts/package.sh VERSION OUTDIR     (VERSION has no "v": 0.1.0)
# Builds the release archives for macOS and Linux, each for arm64 and amd64, and checksums.txt, and checks the native binary.
set -euo pipefail

version=${1:?usage: scripts/package.sh VERSION OUTDIR}
out=${2:?usage: scripts/package.sh VERSION OUTDIR}
[[ $version != v* ]] || { echo "package: pass the version without v" >&2; exit 1; }
mkdir -p "$out"
[ -z "$(ls -A "$out")" ] || { echo "package: $out is not empty" >&2; exit 1; }
out=$(cd "$out" && pwd)
cd "$(dirname "$0")/.."

work=$(mktemp -d "${TMPDIR:-/tmp}/super-build-package.XXXXXX")
trap 'rm -rf "${work:?}"' EXIT

go_license=$(go env GOROOT)/LICENSE
[ -f "$go_license" ] || go_license=$(go env GOROOT)/../LICENSE # Homebrew

export CGO_ENABLED=0 COPYFILE_DISABLE=1
for target in darwin_arm64 darwin_amd64 linux_arm64 linux_amd64; do
  export GOOS=${target%_*} GOARCH=${target#*_}
  name=super-build_${version}_$target
  dir=$work/$name
  mkdir -p "$dir/third-party-licenses/go"
  go build -trimpath -ldflags "-s -w -X github.com/MikeChongCan/super-build/internal/version.version=$version" \
    -o "$dir/super-build" ./cmd/super-build
  cp LICENSE README.md "$dir"

  # The binary contains the Go runtime and these modules. Their licenses must come with it.
  cp "$go_license" "$dir/third-party-licenses/go/LICENSE"
  modules=$(go list -deps -f '{{with .Module}}{{if not .Main}}{{.Path}} {{.Dir}}{{end}}{{end}}' ./cmd/super-build | sort -u)
  while read -r module source; do
    texts=$(find "$source" -maxdepth 1 -type f \( -iname 'LICENSE*' -o -iname 'COPYING*' -o -iname 'NOTICE*' \))
    [ -n "$texts" ] || { echo "package: $module has no license file" >&2; exit 1; }
    mkdir -p "$dir/third-party-licenses/$module"
    while read -r text; do
      install -m 644 "$text" "$dir/third-party-licenses/$module/"
    done <<<"$texts"
  done <<<"$modules"

  # No user name of the build machine goes into the archive.
  tar -C "$work" --uid 0 --gid 0 --uname root --gname wheel -czf "$out/$name.tar.gz" "$name"
done
(cd "$out" && shasum -a 256 ./*.tar.gz | sed 's|  \./|  |' >checksums.txt)

native=arm64
[ "$(uname -m)" = arm64 ] || native=amd64
got=$("$work/super-build_${version}_darwin_$native/super-build" version --json | plutil -extract version raw -o - -)
[ "$got" = "$version" ] || { echo "package: the binary says version $got, expected $version" >&2; exit 1; }
echo "packaged super-build $version in $out"
