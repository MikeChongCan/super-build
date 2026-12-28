#!/bin/bash
# End-to-end test on Linux with the real swift. With XTOOL=1 it also builds an iOS app, which needs
# xtool and its Darwin SDK. It uses its own cache and config folders and removes them at the end.
set -euo pipefail

src=$(cd "$(dirname "$0")/.." && pwd -P)
work=$(mktemp -d "${TMPDIR:-/tmp}/super-build-e2e.XXXXXX")
trap 'rm -rf "${work:?}"' EXIT
export SUPER_BUILD_CACHE_ROOT=$work/cache SUPER_BUILD_SLOTS_DIR=$work/slots SUPER_BUILD_AUTOCLEAN=false

fail() { echo "FAIL: $*" >&2; exit 1; }
# has FILE TEXT...: the JSON in FILE has every text.
has() {
  local file=$1 text
  shift
  for text in "$@"; do
    grep -qF -- "$text" "$file" || fail "no $text in $(cat "$file")"
  done
}

sb=$work/super-build
(cd "$src" && go build -buildvcs=false -o "$sb" ./cmd/super-build)

pkg=$work/repo
mkdir -p "$pkg/Sources/Demo" "$pkg/Tests/DemoTests"
touch "$pkg/.git" # super-build looks for it to find the repository
cat >"$pkg/Package.swift" <<'SWIFT'
// swift-tools-version: 6.0
import PackageDescription
let package = Package(name: "Demo", targets: [.target(name: "Demo"), .testTarget(name: "DemoTests", dependencies: ["Demo"])])
SWIFT
echo 'public func two() -> Int { 2 }' >"$pkg/Sources/Demo/Demo.swift"
cat >"$pkg/Tests/DemoTests/DemoTests.swift" <<'SWIFT'
import Testing
import XCTest
@testable import Demo
final class OldTests: XCTestCase { func testTwo() { XCTAssertEqual(two(), 2) } }
@Test func newTwo() { #expect(two() == 2) }
SWIFT
cd "$pkg"

"$sb" doctor >"$work/doctor.json" || fail "$(cat "$work/doctor.json")"
has "$work/doctor.json" '"name":"swift","status":"ok"'
"$sb" spm build >"$work/build.json" || fail "$(cat "$work/build.json")"
has "$work/build.json" '"ok":true' '"platform":"linux"'
SUPER_BUILD_SPM_BUILD_DIR=cache "$sb" spm test >"$work/test.json" || fail "$(cat "$work/test.json")"
has "$work/test.json" '"tests_total":2' '"tests_passed":2' '"scratch_path"'
echo "  ok: spm build and spm test"

echo 'public func two() -> Int { 3 }' >Sources/Demo/Demo.swift
if "$sb" spm test >"$work/failed.json"; then fail "a wrong function passed its tests"; fi
has "$work/failed.json" '"error_code":"test_failed"' '"tests_failed":2' '"name":"testTwo"' '"line":4' '"name":"newTwo()"' '"line":5'
echo 'public func two() -> Int { "x" }' >Sources/Demo/Demo.swift
if "$sb" spm build >"$work/error.json"; then fail "wrong code compiled"; fi
has "$work/error.json" '"error_code":"build_failed"' '"file":"Sources/Demo/Demo.swift"' '"line":1'
echo "  ok: failed tests and compiler errors have a file and a line"

if "$sb" xcode build >"$work/xcode.json"; then fail "xcode build worked without a Mac"; fi
has "$work/xcode.json" '"error_code":"platform_unsupported"' 'super-build xtool build'
echo "  ok: xcode build names the other commands"

if [ "${XTOOL:-}" = 1 ]; then
  app=$work/app
  mkdir -p "$app/Sources/Hello"
  touch "$app/.git"
  cat >"$app/Package.swift" <<'SWIFT'
// swift-tools-version: 6.0
import PackageDescription
let package = Package(name: "Hello", platforms: [.iOS(.v17)], products: [.library(name: "Hello", targets: ["Hello"])], targets: [.target(name: "Hello")])
SWIFT
  printf 'version: 1\nbundleID: com.example.Hello\n' >"$app/xtool.yml"
  cat >"$app/Sources/Hello/App.swift" <<'SWIFT'
import SwiftUI
@main struct HelloApp: App { var body: some Scene { WindowGroup { Text("Hello") } } }
SWIFT
  cd "$app"
  "$sb" xtool build >"$work/app.json" || fail "$(cat "$work/app.json" "$(sed -n 's/.*"raw_log_path":"\([^"]*\)".*/\1/p' "$work/app.json")")"
  has "$work/app.json" '"operation":"xtool_build"' '"platform":"ios-device"'
  path=$(sed -n 's/.*"app_path":"\([^"]*\)".*/\1/p' "$work/app.json")
  [ -f "$path/Info.plist" ] && [ -f "$path/Hello" ] || fail "no app at $path"
  echo "  ok: xtool build made $(basename "$path"): $(od -An -tx4 -N8 "$path/Hello")"
fi
echo "e2e-linux: PASS"
