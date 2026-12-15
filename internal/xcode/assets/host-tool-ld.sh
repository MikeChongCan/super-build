#!/bin/zsh
# Linker wrapper for Swift macros and package plugins (product type tool.host-build).
# super-build sets it through ALTERNATE_LINKER_PATH when worktrees share host tools.
#
# The compiler hashes the binary of each macro into the cache key of every module that uses the
# macro. So the binary must be the same in every worktree, but a normal link puts paths of the
# worktree into it in three places:
# - An rpath to $(BUILT_PRODUCTS_DIR)/PackageFrameworks. No build setting can remove it, because
#   settings of package targets win over the command line. The tool is in BUILT_PRODUCTS_DIR, so
#   @loader_path/PackageFrameworks is the same folder.
# - Debug stabs with DerivedData paths. -S drops them. Nobody debugs these tools.
# - LC_UUID, which ld computes from its inputs. -no_uuid drops it.
#
# The output folder is shared, so the script links into a temporary folder and renames the result:
# a build that loads the tool never sees half of a file. The temporary file keeps its name, because
# the ad-hoc signature uses the name as the identifier.
set -euo pipefail

args=(-S -no_uuid)
output=""
while (( $# > 0 )); do
  if [[ "$1" == "-rpath" && $# -ge 2 && "$2" == /*/PackageFrameworks ]]; then
    args+=("-rpath" "@loader_path/PackageFrameworks")
    shift 2
    continue
  fi
  if [[ "$1" == "-o" && $# -ge 2 ]]; then
    output="$2"
    tmp_dir="${output:h}/.link-tmp.$$"
    args+=("-o" "$tmp_dir/${output:t}")
    shift 2
    continue
  fi
  args+=("$1")
  shift
done

if [[ -z "$output" ]]; then
  exec xcrun ld "${args[@]}"
fi
mkdir -p "$tmp_dir"
trap 'rm -rf "$tmp_dir"' EXIT
xcrun ld "${args[@]}"
mv -f "$tmp_dir/${output:t}" "$output"
