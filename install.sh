#!/bin/bash
# Installs the super-build binary from GitHub Releases. It asks nothing and needs no sudo.
# Usage: install.sh [VERSION]                 default: the latest release. Example: 0.1.0
#   SUPER_BUILD_INSTALL_DIR=DIR install.sh    default: ~/.local/bin
set -euo pipefail

main() {
  local repo=https://github.com/MikeChongCan/super-build
  local version=${1:-} dir=${SUPER_BUILD_INSTALL_DIR:-$HOME/.local/bin}
  local arch name want got url

  [ "$(uname -s)" = Darwin ] || fail "super-build needs macOS"
  # uname says x86_64 in a Rosetta shell, so ask for the real processor.
  arch=amd64
  [ "$(sysctl -n hw.optional.arm64 2>/dev/null || true)" != 1 ] || arch=arm64

  if [ -z "$version" ]; then
    url=$(fetch -o /dev/null -w '%{url_effective}' "$repo/releases/latest")
    version=${url##*/}
  fi
  version=${version#v}
  [[ $version =~ ^[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$ ]] || fail "not a version: $version"
  name=super-build_${version}_darwin_$arch

  work=$(mktemp -d "${TMPDIR:-/tmp}/super-build-install.XXXXXX")
  trap 'rm -rf "${work:?}"' EXIT
  fetch -o "$work/$name.tar.gz" "$repo/releases/download/v$version/$name.tar.gz"
  fetch -o "$work/checksums.txt" "$repo/releases/download/v$version/checksums.txt"

  want=$(awk -v file="$name.tar.gz" '$2 == file { print $1 }' "$work/checksums.txt")
  got=$(shasum -a 256 "$work/$name.tar.gz" | cut -d ' ' -f 1)
  [ -n "$want" ] && [ "$want" = "$got" ] || fail "wrong checksum for $name.tar.gz; nothing was installed"

  tar -xzf "$work/$name.tar.gz" -C "$work" "$name/super-build"
  mkdir -p "$dir"
  # Copy, then rename: a running super-build keeps its old file.
  install -m 755 "$work/$name/super-build" "$dir/.super-build.$$"
  mv -f "$dir/.super-build.$$" "$dir/super-build"

  echo "Installed super-build $version: $dir/super-build"
  case ":$PATH:" in
    *":$dir:"*) ;;
    *) echo "$dir is not in your PATH. Add this line to ~/.zshrc: export PATH=\"$dir:\$PATH\"" ;;
  esac
}

fetch() { curl --proto '=https' --proto-redir '=https' --retry 3 -fsSL "$@"; }
fail() {
  echo "install: $1" >&2
  exit 1
}

# The last line starts the work, so a download that stopped early does nothing.
main "$@"
