#!/bin/bash
# End-to-end test of cross builds for Apple platforms on Linux. It needs `swift` and `llvm-objdump`
# in PATH, and the Swift SDKs that SWIFT_SDK_ARM64 (macOS) and SWIFT_IOS_SDK_ARM64 (iOS) name.
# apple-cross-action sets them up. It uses its own cache and slots folders and removes them.
set -euo pipefail

: "${SWIFT_SDK_ARM64:?is not set}" "${SWIFT_IOS_SDK_ARM64:?is not set}"
src=$(cd "$(dirname "$0")/.." && pwd -P)
work=$(mktemp -d "${TMPDIR:-/tmp}/super-build-e2e.XXXXXX")
trap 'rm -rf "${work:?}"' EXIT
export SUPER_BUILD_CACHE_ROOT=$work/cache SUPER_BUILD_SLOTS_DIR=$work/slots SUPER_BUILD_AUTOCLEAN=false
export SUPER_BUILD_SPM_BUILD_DIR=cache
# apple-cross-action sets SDKROOT to the macOS SDK. SwiftPM then uses it for Package.swift too, which
# runs on Linux, and cannot link it. The Swift SDKs have their own SDK paths.
unset SDKROOT

fail() { echo "FAIL: $*" >&2; exit 1; }
# field FILE NAME: the text value of the first NAME in the JSON in FILE.
field() { sed -n "s/.*\"$2\":\"\([^\"]*\)\".*/\1/p" "$1"; }
# has FILE TEXT...: the JSON in FILE has every text.
has() {
  local file=$1 text
  shift
  for text in "$@"; do
    grep -qF -- "$text" "$file" || fail "no $text in $(cat "$file")"
  done
}
# log FILE: the JSON in FILE and the raw log that it names.
log() { cat "$1" "$(field "$1" raw_log_path)"; }

# SwiftPM needs a `libtool` that makes Apple libraries. The one of Linux does not, and the Swift SDKs
# come without one. LLVM has it under another name.
libtool=$(command -v llvm-libtool-darwin || find /usr/lib/llvm-*/bin -name llvm-libtool-darwin | sort -V | tail -n 1)
[ -n "$libtool" ] || fail "no llvm-libtool-darwin"
mkdir "$work/bin"
ln -s "$libtool" "$work/bin/libtool"
export PATH=$work/bin:$PATH

sb=$work/super-build
(cd "$src" && go build -buildvcs=false -o "$sb" ./cmd/super-build)

pkg=$work/repo
mkdir -p "$pkg/Sources/Demo"
touch "$pkg/.git" # super-build looks for it to find the repository
cat >"$pkg/Package.swift" <<'SWIFT'
// swift-tools-version: 6.0
import PackageDescription
let package = Package(name: "Demo", platforms: [.macOS(.v13), .iOS(.v16)], targets: [.executableTarget(name: "Demo")])
SWIFT
cat >"$pkg/Sources/Demo/main.swift" <<'SWIFT'
import Foundation
print(URL(fileURLWithPath: "/tmp").path)
SWIFT
cd "$pkg"
swift --version
swift sdk list

# The Swift SDKs do not say where the SwiftShims module is, so the compiler cannot build the Swift
# module of the Apple SDK. The swiftc wrapper of apple-cross-action has the same options.
shims=$(field <(swift -print-target-info | sed 's/" *: *"/":"/') runtimeResourcePath)/shims
[ -f "$shims/module.modulemap" ] || fail "no SwiftShims in $shims"
flags=(-Xswiftc -I -Xswiftc "$shims" -Xswiftc -Xcc -Xswiftc -isystem -Xswiftc -Xcc -Xswiftc "$shims")

# The default build system, swiftbuild, looks for the platform folders of an Xcode, and these Swift
# SDKs have none.
# build NAME SDK PLATFORM MACHO: builds with the Swift SDK, checks the JSON result has PLATFORM, and
# that the program is an arm64 Mach-O executable with MACHO in LC_BUILD_VERSION.
build() {
  local name=$1 sdk=$2 platform=$3 macho=$4 out=$work/$1.json scratch program headers found
  "$sb" spm build --build-system native -- --swift-sdk "$sdk" "${flags[@]}" >"$out" || fail "$(log "$out")"
  has "$out" '"ok":true' "\"platform\":\"$platform\""
  scratch=$(field "$out" scratch_path)
  program=$(find "$scratch" -type f -name Demo -perm -u+x | head -n 1)
  [ -n "$program" ] || fail "no program in $scratch"
  headers=$(llvm-objdump --macho --private-headers "$program")
  grep -Eq 'MH_MAGIC_64 +ARM64 .* EXECUTE ' <<<"$headers" || fail "$program is not an arm64 executable: $headers"
  found=$(awk '$1 == "cmd" { build = $2 == "LC_BUILD_VERSION" } build && $1 == "platform" { print $2 }' <<<"$headers")
  [ "$found" = "$macho" ] || fail "$program has platform '$found' in LC_BUILD_VERSION, not '$macho'"
  echo "  ok: $name: --swift-sdk $sdk made an arm64 executable, platform $platform, LC_BUILD_VERSION $found"
  grep -A5 'cmd LC_BUILD_VERSION' <<<"$headers"
  rm -rf "${scratch:?}" # the next build must not find this program
}
build macOS "$SWIFT_SDK_ARM64" macos macos
build iOS "$SWIFT_IOS_SDK_ARM64" ios-device ios

echo 'let wrong: Int = "x"' >>Sources/Demo/main.swift
for sdk in "$SWIFT_SDK_ARM64" "$SWIFT_IOS_SDK_ARM64"; do
  if "$sb" spm build --build-system native -- --swift-sdk "$sdk" "${flags[@]}" >"$work/error.json"; then fail "wrong code compiled for $sdk"; fi
  has "$work/error.json" '"error_code":"build_failed"' '"file":"Sources/Demo/main.swift"' '"line":3'
  echo "  ok: a compile error for $sdk has a file and a line"
done
echo "e2e-cross: PASS"
