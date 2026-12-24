#!/bin/bash
# End-to-end test with the real xcodebuild. It uses its own cache folder, its own user config and
# temporary git worktrees, and removes all of them at the end.
#
# Needs Xcode 27 and, for the first download of the packages, a network connection.
# KEEP=1 keeps the temporary folder.
set -euo pipefail

src=$(cd "$(dirname "$0")/.." && pwd -P)
# Xcode writes /private/var in some files and /var in others. Start from the real path.
# Two steps: when mktemp fails, the script stops here, and cleanup never gets another folder.
work=$(mktemp -d "${TMPDIR:-/tmp}/super-build-e2e.XXXXXX")
work=$(cd "${work:?}" && pwd -P)
xcodebuild= # a stopped process of step 7
cleanup() {
  local code=$?
  [ -z "$xcodebuild" ] || kill -KILL "$xcodebuild" 2>/dev/null || true
  if [ "${KEEP:-}" = 1 ]; then
    echo "kept: $work"
  else
    rm -rf "${work:?}"
  fi
  if [ "$code" -eq 0 ]; then echo "e2e: PASS"; else echo "e2e: FAIL (exit $code)"; fi
}
trap cleanup EXIT

# Settings of the caller must not change the test.
while IFS='=' read -r name _; do
  case $name in SUPER_BUILD_*) unset "$name" ;; esac
done < <(env)
export SUPER_BUILD_CACHE_ROOT=$work/cache XDG_CONFIG_HOME=$work/config
# The examples are part of this repository, so their macros are trusted here.
export SUPER_BUILD_SKIP_MACRO_VALIDATION=true
# The cleanup before a build looks at the free disk space of this machine. Only step 6 tests cleanup.
export SUPER_BUILD_AUTOCLEAN=false
# Its own line for builds, so other builds on this machine do not change the test. Step 3 needs two.
export SUPER_BUILD_SLOTS_DIR=$work/slots SUPER_BUILD_MAX_PARALLEL=2

sb=$work/super-build
(cd "$src" && go build -o "$sb" ./cmd/super-build)

fail() { echo "FAIL: $*" >&2; exit 1; }
pass() { echo "  ok: $*"; }
field() { plutil -extract "$2" raw -o - "$1"; }

# run OUT WORKTREE [arguments]: runs a super-build command and keeps its JSON in OUT.
run() {
  local out=$1 tree=$2
  shift 2
  if ! (cd "$tree" && "$sb" "$@" >"$out" 2>"$out.log"); then
    cat "$out" "$out.log" >&2
    return 1
  fi
}

# report LABEL OUT prints the measured values of one build.
report() {
  echo "  $1: $(($(field "$2" timing.duration_ms) / 100 * 100)) ms, hits $(field "$2" cache.hits), misses $(field "$2" cache.misses)," \
    "hit rate $(printf %.0f "$(field "$2" cache.hit_rate_pct)") %, host tools $(field "$2" host_tools.state)"
}

# repo EXAMPLE TREE...: a git repository with the example and its worktrees, all in a folder named "app".
repo() {
  local dir=$work/$1 tree
  mkdir -p "$dir/main"
  cp -R "$src/examples/$1/." "$dir/main"
  git -C "$dir/main" init -q
  git -C "$dir/main" add -A
  git -C "$dir/main" -c user.name=e2e -c user.email=e2e@example.com -c commit.gpgsign=false commit -qm example
  for tree in "${@:2}"; do
    mkdir -p "$dir/$tree"
    git -C "$dir/main" worktree add -q --detach "$dir/$tree/app"
  done
}

app_value() { "$(field "$1" paths.products_dir)/$2.app/Contents/MacOS/$2" --print; }

echo "$(sysctl -n machdep.cpu.brand_string), $(sysctl -n hw.ncpu) cores, $(xcodebuild -version | paste -sd' ' -)"

echo "1. A second worktree takes its build from the cache"
repo RemoteMacroApp a b c d
remote=$work/RemoteMacroApp
run "$work/ra.json" "$remote/a/app" xcode build
report "worktree A, empty cache" "$work/ra.json"
run "$work/rb.json" "$remote/b/app" xcode build
report "worktree B, cold       " "$work/rb.json"
[ "$(field "$work/ra.json" cache.hits)" = 0 ] || fail "the cache was not empty at the start"
[ "$(field "$work/rb.json" cache.hit_rate_pct | cut -d. -f1)" -ge 95 ] || fail "the hit rate in worktree B is below 95 %"
for x in ra rb; do
  [ "$(field "$work/$x.json" host_tools.state)" = shared ] || fail "host tools are not shared: $(field "$work/$x.json" host_tools.reason)"
  [ "$(app_value "$work/$x.json" RemoteMacroApp)" = "RemoteMacroApp value=42" ] || fail "the app printed a wrong value"
done
[ "$(field "$work/ra.json" host_tools.dir)" = "$(field "$work/rb.json" host_tools.dir)" ] || fail "the worktrees use different host tools"
pass "hit rate 95 % or more, shared host tools, both apps work"
for tree in a b; do
  [ -z "$(git -C "$remote/$tree/app" status --porcelain)" ] || fail "a build changed files in worktree $tree"
done
pass "no build changed a file in the worktrees"
run "$work/rw.json" "$remote/b/app" xcode build
echo "  worktree B, second build: $(field "$work/rw.json" timing.duration_ms) ms, of which $(field "$work/rw.json" timing.phases_ms.checkouts) ms check the package checkouts"

echo "2. A plain build setting and the worktree path in Info.plist keep the hit rate"
for tree in c d; do
  cat >"$remote/$tree/app/.super-build.toml" <<'T'
version = 1

[schemes.RemoteMacroApp.build_settings]
MARKETING_VERSION = "9.9"
T
  sed -i '' "s|GENERATE_INFOPLIST_FILE = YES;|&INFOPLIST_KEY_NSHumanReadableCopyright = \"\$(SUPER_BUILD_WORKTREE) \$(MARKETING_VERSION)\";|" \
    "$remote/$tree/app/RemoteMacroApp.xcodeproj/project.pbxproj"
  run "$work/r$tree.json" "$remote/$tree/app" xcode build
  report "worktree $tree" "$work/r$tree.json"
  [ "$(field "$work/r$tree.json" host_tools.state)" = shared ] || fail "host tools are not shared: $(field "$work/r$tree.json" host_tools.reason)"
  plist=$(field "$work/r$tree.json" paths.products_dir)/RemoteMacroApp.app/Contents/Info.plist
  [ "$(field "$plist" NSHumanReadableCopyright)" = "$remote/$tree/app 9.9" ] || fail "Info.plist has: $(field "$plist" NSHumanReadableCopyright)"
done
[ "$(field "$work/rd.json" cache.hit_rate_pct | cut -d. -f1)" -ge 95 ] || fail "the hit rate in worktree d is below 95 %"
[ "$(field "$work/rc.json" host_tools.dir)" != "$(field "$work/ra.json" host_tools.dir)" ] || fail "the build setting is not part of the key"
pass "hit rate 95 % or more, each Info.plist has the path of its own worktree"

echo "3. Different local macros do not mix"
repo LocalMacroApp a b
local=$work/LocalMacroApp
pids=()
for tree in a b; do
  sed -i '' "s/\"original\"/\"from-$tree\"/" "$local/$tree/app/LocalMacros/Sources/LocalMacrosPlugin/LocalMacrosPlugin.swift"
  run "$work/l$tree.json" "$local/$tree/app" xcode build &
  pids+=($!)
done
for pid in "${pids[@]}"; do wait "$pid" || fail "a parallel build failed"; done
for tree in a b; do
  report "worktree $tree, parallel" "$work/l$tree.json"
  [ "$(field "$work/l$tree.json" host_tools.state)" = isolated ] || fail "host tools with a local macro are not isolated"
  value=$(app_value "$work/l$tree.json" LocalMacroApp)
  [ "$value" = "LocalMacroApp value=from-$tree" ] || fail "worktree $tree printed: $value"
  changed=$(git -C "$local/$tree/app" status --porcelain)
  [ "$changed" = " M LocalMacros/Sources/LocalMacrosPlugin/LocalMacrosPlugin.swift" ] || fail "a build changed files: $changed"
done
pass "each app has the macro of its own worktree, host tools isolated"

echo "4. Worktrees with the same folder name have their own DerivedData"
dd_a=$(field "$work/ra.json" paths.derived_data)
dd_b=$(field "$work/rb.json" paths.derived_data)
[ "$dd_a" != "$dd_b" ] || fail "both worktrees use $dd_a"
pass "$(basename "$dd_a") and $(basename "$dd_b")"

echo "5. #filePath"
if (cd "$remote/a/app" && "$sb" xcode test >"$work/mapped.json" 2>"$work/mapped.log"); then
  fail "the #filePath test passed with prefix mapping; update the documentation"
fi
[ "$(field "$work/mapped.json" error_code)" = test_failed ] || { cat "$work/mapped.json" >&2; fail "expected test_failed"; }
grep -q '/^wt/Tests/Fixtures' "$(field "$work/mapped.json" paths.raw_log_path)" || fail "the test failed for another reason"
pass "with prefix mapping the test sees /^wt and fails"
cat >"$remote/a/app/.super-build.toml" <<'T'
version = 1

[schemes.RemoteMacroApp]
prefix_mapping = false
T
old=$work/cache/dd/old
mkdir -p "$old"
echo '{"tool":"super-build","kind":"dd","name":"old","worktree":""}' >"$old/.super-build-owner"
touch -t 202001010000 "$old/.super-build-owner"
export SUPER_BUILD_AUTOCLEAN=true SUPER_BUILD_MIN_FREE_GB=0
run "$work/unmapped.json" "$remote/a/app" xcode test || fail "the #filePath test failed with prefix_mapping = false"
export SUPER_BUILD_AUTOCLEAN=false
unset SUPER_BUILD_MIN_FREE_GB
[ "$(field "$work/unmapped.json" summary.tests_passed)" -ge 1 ] || fail "no test ran"
pass "with prefix_mapping = false the test passes"
for _ in $(seq 100); do [ -e "$old" ] || break; sleep 0.2; done
[ ! -e "$old" ] || fail "the build did not start the cleanup in the background"
pass "the build started the cleanup in the background"

echo "6. cache clean deletes only folders that super-build created"
mkdir -p "$work/cache/dd/not-ours"
echo keep >"$work/cache/dd/not-ours/file"
for dir in "$work/cache/dd/not-ours" "$dd_a" "$dd_b"; do
  touch -t 202001010000 "$dir"
  [ ! -e "$dir/.super-build-owner" ] || touch -t 202001010000 "$dir/.super-build-owner"
done
# No limit for the free space: on a full disk the cleanup also deletes the compilation cache, as it should.
run "$work/clean.json" "$remote/a/app" cache clean --max-idle-days 1 --min-free-gb 0
[ -f "$work/cache/dd/not-ours/file" ] || fail "cache clean deleted a folder without a marker"
[ ! -e "$dd_a" ] && [ ! -e "$dd_b" ] || fail "cache clean kept old DerivedData"
[ -d "$work/cache/cas/compilation-cache" ] || fail "cache clean deleted the compilation cache"
pass "the folder without a marker is still there, the old DerivedData is gone"

echo "7. The slot belongs to xcodebuild, also when super-build is killed"
export SUPER_BUILD_MAX_PARALLEL=1
doctor() { (cd "$remote/c/app" && "$sb" doctor --json >"$work/doctor.json") || true; }
rm -rf "$(field "$work/rc.json" paths.derived_data)" # so that the build takes some time
(cd "$remote/c/app" && exec "$sb" xcode build >"$work/killed.json" 2>"$work/killed.log") &
holder=$!
for _ in $(seq 600); do
  # The first xcodebuild only resolves packages. Wait for the build itself.
  if grep -q 'super-build: xcodebuild build' "$work/killed.log" 2>/dev/null; then
    xcodebuild=$(pgrep -P "$holder" -x xcodebuild | head -1 || true)
    [ -z "$xcodebuild" ] || break
  fi
  kill -0 "$holder" 2>/dev/null || fail "the build ended before the test could stop it: $(cat "$work/killed.log")"
  sleep 0.1
done
[ -n "$xcodebuild" ] || fail "xcodebuild did not start"
kill -KILL "$holder"
wait "$holder" 2>/dev/null || true
# Now it cannot finish during the test. Not before the kill: macOS ends a stopped process when its parent ends.
kill -STOP "$xcodebuild"
doctor
[ "$(field "$work/doctor.json" doctor.slots.running.0.pid)" = "$xcodebuild" ] || fail "xcodebuild does not hold the slot: $(cat "$work/doctor.json")"
if (cd "$remote/d/app" && "$sb" xcode build --wait-timeout 1s >"$work/waited.json" 2>"$work/waited.log"); then
  fail "a second build started while xcodebuild was alive"
fi
[ "$(field "$work/waited.json" error_code)" = slot_timeout ] || fail "expected slot_timeout: $(cat "$work/waited.json")"
grep -q 'waiting for a build slot: place 1 of 1 in line' "$work/waited.log" || fail "the build did not say that it waits"
pass "xcodebuild keeps the slot after kill -9 of super-build, and the next build waits"
kill -KILL "$xcodebuild"
for _ in $(seq 50); do kill -0 "$xcodebuild" 2>/dev/null || break; sleep 0.1; done
xcodebuild=
doctor
[ "$(field "$work/doctor.json" doctor.slots.running)" = 0 ] || fail "the slot is not free: $(cat "$work/doctor.json")"
pass "the slot is free when xcodebuild is gone"
