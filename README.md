# super-build

Build one Xcode project in many git worktrees with one compilation cache.

## The problem

Coding agents work in parallel, and each one needs its own git worktree. Xcode gives each worktree its own DerivedData. So every new worktree compiles the same source again from zero.

Xcode has a [compilation cache](https://developer.apple.com/documentation/xcode-release-notes/xcode-26-release-notes) since version 26. But a second worktree cannot use most of it, because the cache keys contain the absolute paths of the worktree and of the Swift macro binaries.

super-build runs `xcodebuild` with settings that make these keys equal. A new worktree then takes unchanged compile results from the cache. The output is made for agents: short, JSON in a pipe, and every failure has the exact next commands.

## Set up your agent

Run this in your project. It installs super-build and writes `.claude/skills/super-build/SKILL.md`:

```sh
go install github.com/MikeChongCan/super-build/cmd/super-build@latest && "$(go env GOPATH)/bin/super-build" skill install
```

For another agent, pass its skills folder with `--dir`. You can also use the MCP server. It has the same functions as 17 tools:

```sh
claude mcp add super-build -- super-build mcp
```

## Install

super-build needs macOS. Use one of these:

- **Go 1.27 or newer:** `go install github.com/MikeChongCan/super-build/cmd/super-build@latest`. Make sure that `$(go env GOPATH)/bin` is in your `PATH`.
- **Download:** get the archive for `arm64` (Apple silicon) or `amd64` (Intel) and `checksums.txt` from [GitHub Releases](https://github.com/MikeChongCan/super-build/releases). Check the archive before you open it:

  ```sh
  shasum -a 256 -c checksums.txt --ignore-missing
  tar -xzf super-build_0.1.0_darwin_arm64.tar.gz
  ```

  The binaries are not notarized yet. If you download with a browser, macOS blocks the first start. `go install` does not have this problem.
- **Source:** clone this repository and run `go build ./cmd/super-build`.

## Quick start

Build only projects that you trust. A build runs code from the project: scripts, macros and plugins.

```sh
cd MyProject
super-build doctor        # checks Xcode, config and disk
super-build init          # finds the project and writes .super-build.toml
super-build xcode build
super-build xcode test
```

Commit `.super-build.toml`. Then make a second worktree and build there:

```sh
git worktree add ../MyProject-2
cd ../MyProject-2
super-build xcode build   # takes unchanged results from the cache
```

No command asks a question. When something is not clear, for example two schemes and no default, the command stops with exit code 2 and prints one complete command for each choice.

Xcode asks for approval before it runs a new macro or plugin. super-build does not skip this step for you. The error `macro_not_trusted` shows your choices.

## Measured

`scripts/e2e.sh` builds the two small projects in `examples/` with the real `xcodebuild`. Result on an Apple M5 Max (18 cores, 128 GB) with Xcode 27.3, on 2026-12-15:

| Build | Time | Cache hits |
| --- | --- | --- |
| Worktree A, empty cache | 21.4 s | 0 of 332 |
| Worktree B, new DerivedData | 11.7 s | 332 of 332 (100 %) |

The project is one small app with one remote macro package. The source in both worktrees was the same, and SwiftPM had downloaded the packages before. The times change between runs: B took 16.4 s in another run. On a very busy Mac (load average above 70) both builds took about 21 s: the hit rate stayed at 100 %, but this small project has little compile work to save. Your project will have other numbers.

The same script proves that:

- `MARKETING_VERSION` in the config, and the path of the worktree in `Info.plist`, keep the hit rate at 95 % or more;
- two worktrees with different local macros, built at the same time, each get their own macro;
- two worktrees with the same folder name get different DerivedData;
- `cache clean` keeps a folder that super-build did not create.

## How it works

1. **One compilation cache.** All worktrees write to the same cache folder. Each worktree has its own DerivedData.
2. **Equal paths.** super-build maps the worktree to `/^wt` and DerivedData to `/^dd` in the eyes of the compiler. Results show your real paths. For `lldb`, use the command in `paths.lldb_source_map`.
3. **Shared host tools.** A Swift macro is a small program, and its binary is part of the cache key. super-build links macros and plugins into a shared folder, so all worktrees use the same binary. It does this only when all of them come from pinned remote packages, the folders of these packages have no changed or extra files, and every build setting and `xcodebuild` argument is known to be safe. When a local package has a macro or plugin, or when something is unknown, they stay in the worktree. That is correct but can have fewer hits. `host_tools.reason` in the result says why.
4. **Locks.** Two builds in one worktree cannot run at the same time. The second one waits for 3 seconds and then stops with exit code 75. Different worktrees build in parallel.

## Limits

- **macOS only.**
- **Xcode 27 or newer** for the full function. Older versions can build, but the cache can have no effect. Tested with Xcode 27.3.
- **`#filePath`** is `/^wt/…` at run time. A test that opens files next to its source file fails. Set `prefix_mapping = false` for this scheme. The hit rate in other worktrees gets lower.
- **No spaces** in the path of the worktree or the cache. Such a path works only with `prefix_mapping = false`.
- **No index.** Builds do not update the Xcode index. Xcode makes its own index when you open the project.
- **Linking, signing and tests** run in every worktree. Only compile results come from the cache.

## Config

`.super-build.toml` is in the root of the repository. Everything in it is optional except `version`.

```toml
version = 1
default_scheme = "App"

[xcode]
version = "27.3"             # or version_file = ".xcode-version"

[schemes.App]
workspace = "App.xcworkspace" # or project = "App.xcodeproj"
platform = "macos"            # macos, ios-simulator or ios-device
prefix_mapping = true
shared_host_tools = true

[schemes.App.build_settings]
MARKETING_VERSION = "2.0"     # not every setting keeps host tools shared, see below

[schemes.App.launch_env]
APP_LOG_LEVEL = "debug"

[spm]
packages_dir = "Packages"
default_timeout = "15m"
```

Host tools stay shared only with build settings that name no file, for example `SWIFT_VERSION`, `SWIFT_ACTIVE_COMPILATION_CONDITIONS`, `GCC_PREPROCESSOR_DEFINITIONS`, `MARKETING_VERSION` and the code signing settings, and only with plain values: no path, `$`, `@` or `{{worktree}}`. Every other setting still works, also one with a name of your own, but then the worktrees do not share host tools. Put such a setting in your Xcode target instead. super-build gives every build the setting `SUPER_BUILD_WORKTREE` with the path of the worktree. Use `$(SUPER_BUILD_WORKTREE)` in your `Info.plist` or in the settings of your target. This keeps the host tools shared. `build_settings` cannot change the settings that super-build needs for the cache, for example `COMPILATION_CACHE_CAS_PATH`.

`~/.config/super-build/config.toml` has your own limits and trust choices. A project config cannot set them, so a project from a stranger cannot change the security or the disk limits of your Mac.

```toml
[cache]
cas_max_gb = 100      # delete the compilation cache above this size
max_total_gb = 200    # limit for all DerivedData
min_free_gb = 40      # keep this much free disk space
max_idle_days = 14    # delete folders that nobody used for this time

[trust]
skip_macro_validation = false
skip_plugin_validation = false
```

Flags win over `SUPER_BUILD_` variables, then comes the user config, then the default. `--skip-macro-validation=false` also wins over a `true` in the variables or the user config. `super-build schema` prints every command, flag, variable, config key, error code and result field as JSON.

## What it deletes

Everything is in `~/Library/Caches/super-build`. Builds clean old folders there. See the plan first with `super-build cache clean --dry-run`.

super-build deletes a folder only when all of this is true:

- the folder is inside the cache folder;
- super-build created it and wrote its marker file;
- it is a real folder, not a symbolic link, and it is still the same folder that was measured;
- no build uses it, and no build used it after it was measured.

It never deletes a folder that you choose with a variable like `SUPER_BUILD_DERIVED_DATA`. Such a folder must not be inside the folders that super-build manages. It never changes `~/Library/Developer`.

## Credits

The idea comes from an [article by @waylybaye](https://x.com/waylybaye/status/2125881503905460570) about the Xcode compilation cache in many worktrees.

## License

[MIT](LICENSE). To report a security problem, read [SECURITY.md](SECURITY.md). To change the code, read [CONTRIBUTING.md](CONTRIBUTING.md). Chinese: [README.zh-CN.md](README.zh-CN.md).
