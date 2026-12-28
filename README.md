# super-build

Build one Xcode project in many git worktrees with one compilation cache.

![Before: with plain xcodebuild, worktrees A, B and C each compile everything from zero. After: with super-build, A fills one shared compilation cache, and B and C read from it. Measured: A 21.4 s with 0 of 332 hits, B 11.7 s with 332 of 332 hits.](docs/before-after.svg)

## The problem

Coding agents work in parallel, and each one needs its own git worktree. Xcode gives each worktree its own DerivedData. So every new worktree compiles the same source again from zero.

Xcode has a [compilation cache](https://developer.apple.com/documentation/xcode-release-notes/xcode-26-release-notes) since version 26. But a second worktree cannot use most of it, because the cache keys contain the absolute paths of the worktree and of the Swift macro binaries.

super-build runs `xcodebuild` with settings that make these keys equal. A new worktree then takes unchanged compile results from the cache. The output is made for agents: short, JSON in a pipe, and every failure has the exact next commands.

## Install

super-build is one binary for macOS and Linux. On Windows, use it in [WSL](https://learn.microsoft.com/windows/wsl/install). This installs the latest version from [GitHub Releases](https://github.com/MikeChongCan/super-build/releases/latest):

```sh
curl -fsSL https://raw.githubusercontent.com/MikeChongCan/super-build/main/install.sh | bash
```

[`install.sh`](install.sh) selects the archive for your system, checks its SHA-256 and writes `~/.local/bin/super-build`. It needs no `sudo`.

To update, run `super-build update`. It runs the same installer for the folder of the `super-build` that you use, and does nothing when you have the latest release. `super-build update --check` only looks. `super-build update 0.10.0` installs that version. Versions before 0.11.0 do not have this command: run the installer again.

<details>
<summary>Other ways to install</summary>

- **Other folder or version:** `curl -fsSL https://raw.githubusercontent.com/MikeChongCan/super-build/main/install.sh | SUPER_BUILD_INSTALL_DIR="$HOME/bin" bash -s -- 0.1.0`
- **Go 1.27 or newer:** `go install github.com/MikeChongCan/super-build/cmd/super-build@latest`. Make sure that `$(go env GOPATH)/bin` is in your `PATH`.
- **By hand:** get the archive for your system (`darwin` is macOS) and processor (`arm64` or `amd64`) and `checksums.txt` from the [latest release](https://github.com/MikeChongCan/super-build/releases/latest). Run `shasum -a 256 -c checksums.txt --ignore-missing` before you open the archive. The binaries are not notarized yet, so macOS blocks the first start of a binary that you downloaded with a browser. The other ways do not have this problem.
- **Source:** clone this repository and run `go build ./cmd/super-build`.

</details>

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

## Set up with your agent

Open your project in Claude Code, Codex or another coding agent, and paste this prompt:

```text
Set up super-build in this project. Use its CLI, not its MCP server.

1. Run `super-build version`. If the command is missing, download
   https://raw.githubusercontent.com/MikeChongCan/super-build/main/install.sh
   to a temporary file, read it, then run it with bash. It installs the latest binary from
   GitHub Releases to ~/.local/bin. If that folder is not in PATH, use the full path and tell me.
2. Run `super-build skill install` for Claude Code. For another agent, add `--dir` with its
   skills folder. Then read the SKILL.md that it wrote.
3. Run `super-build doctor` and fix what it reports. Ask me before you change anything outside
   this project.
4. Run `super-build init`. If it finds more than one scheme, ask me which one is the default.
5. Run `super-build xcode build`. If it fails, follow `next_steps` in the JSON. Ask me before you
   skip the approval of a macro or plugin.
6. Add one line to AGENTS.md or CLAUDE.md: use `super-build` in place of `xcodebuild`.
7. Show me the changed files, the build time and `cache.hit_rate_pct`. Do not commit.
```

### Only the skill

The skill is in [`skills/super-build`](skills/super-build/SKILL.md). It tells an agent how to install and use the CLI. Use one of these in your project:

```sh
super-build skill install                  # writes .claude/skills/super-build/SKILL.md
npx skills add MikeChongCan/super-build    # for Claude Code, Codex, Cursor and others
```

### MCP

Use the CLI when your agent has a shell. For an agent without one, `super-build mcp` is an MCP server with the same functions as 18 tools.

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
- `cache clean` keeps a folder that super-build did not create;
- `xcodebuild` keeps its build slot when super-build is killed, and the slot is free when `xcodebuild` is gone.

## How it works

1. **One compilation cache.** All worktrees write to the same cache folder. Each worktree has its own DerivedData.
2. **Equal paths.** super-build maps the worktree to `/^wt` and DerivedData to `/^dd` in the eyes of the compiler. Results show your real paths. For `lldb`, use the command in `paths.lldb_source_map`.
3. **Shared host tools.** A Swift macro is a small program, and its binary is part of the cache key. super-build links macros and plugins into a shared folder, so all worktrees use the same binary. It does this only when all of them come from pinned remote packages, the folders of these packages have no changed or extra files, and every build setting and `xcodebuild` argument is known to be safe. When a local package has a macro or plugin, or when something is unknown, they stay in the worktree. That is correct but can have fewer hits. `host_tools.reason` in the result says why.
4. **Locks.** Two builds in one worktree cannot run at the same time. The second one waits for 3 seconds and then stops with exit code 75. Different worktrees build in parallel, up to the limit in the next point.
5. **Build slots.** Only a few builds run at the same time on one Mac, and the others wait. See [Many builds on one Mac](#many-builds-on-one-mac).

## Many builds on one Mac

One build already starts a compiler for every core. When many agents and CI jobs build at once, every build gets slower, and tests fail only because of time. So super-build runs only a few builds of one user at the same time. The others wait in line.

- **What counts:** `xcode build`, `test`, `build-for-testing`, `test-without-building`, the build step of `xcode run`, `spm build` and `spm test`. For `xcode run`, `max_turn` ends when the build releases its slot. An explicit `--timeout` or the 30-minute `--alone` limit still covers finding and starting the app and reading its logs. Builds that do not use super-build do not count.
- **Other builds:** `super-build slot -- ./build.sh` waits for a slot and then runs any command in it. Without a time limit the command replaces super-build. With a limit, as in `super-build slot --timeout 10m -- ./build.sh`, super-build forwards input, output and signals and returns the command’s exit code. At the limit it stops the command and its children. The slot is free when the command ends. super-build writes its own messages only to stderr, so stdout belongs to the command.
- **How many:** one for every 8 cores and 16 GB of memory, the smaller number of both, and at least 1. A Mac with 18 cores and 128 GB runs 2. This rule is a careful guess and not a measurement. Set your own number with `max_parallel` in the user config or with `SUPER_BUILD_MAX_PARALLEL`. `0` means no limit.
- **Extra places when the Mac is quiet:** set `extra_builds = N` under `[builds]`, or use `SUPER_BUILD_EXTRA_BUILDS`. It is off at `0`. When the line is full, up to N more builds may start if the waiting process has seen all of these conditions without a break for 10 seconds: one-minute load below 40% of the logical core count; normal memory pressure (`kern.memorystatus_vm_pressure_level = 1`) and at least 40% on `kern.memorystatus_level`; and every running build has held its place for at least 90 seconds. If a system value cannot be read, the Mac is not considered quiet. Extra places go to eligible builds in line order. `max_parallel = 0` disables this setting.
- **Limit builds from one project:** set `max_per_project = N` under `[builds]`, or use `SUPER_BUILD_MAX_PER_PROJECT`. It is off at `0`. When a build from another project is waiting and could use a place, a project can use at most N places. This limit does not leave a place empty: if no other project can use it, the waiting project may go above N. Worktrees sharing a Git common directory count as one project. Separate clones count separately. If Git metadata is unavailable, the worktree path identifies the project. CI jobs follow the same limit. `max_parallel = 0` disables this setting.
- **Per-build opt-outs.** Use these environment variables when parallel builds are limited. Older versions ignore them. `doctor` shows active opt-outs for each running or waiting build.
  - For time-sensitive tests, set `SUPER_BUILD_NO_EXTRA=true`. The build waits until fewer than `max_parallel` builds are running. Existing builds finish normally. No extra build can pass it in line or start while it runs. Other builds can still use normal places.
  - For releases, set `SUPER_BUILD_NO_PROJECT_LIMIT=true`. The project limit cannot move this build back in line. It still counts toward the repository’s limit for other builds.
- **Order:** first come, first served. A CI job (`CI`, `GITLAB_CI` or `GITHUB_ACTIONS` is set) goes before other builds that came up to 60 minutes earlier. It does not go before older ones, so a steady flow of CI jobs cannot keep a build waiting forever.
- **Tests with time limits:** add `--alone`, for example `super-build spm test --alone`. The build waits in line, starts when no other build runs, and no other build starts until it ends. Use it only for tests that need it. With `--alone`, a positive `--timeout` takes priority. Without it, `spm test` uses the package limit in `[spm.timeouts]` or the project’s `[spm] default_timeout`. If no limit applies, `slot`, `spm` and `xcode` use 30 minutes. Zero is invalid with `--alone`.
- **How the limits work together:** `--alone` always keeps its exclusive behavior. It never gets an extra place, and no extra place starts while an `--alone` build runs or waits ahead in line. The project limit never moves a build ahead of or behind an `--alone` ticket. Waiting builds reread all three limits. Run `super-build doctor` to see them. A wait caused by `max_per_project` says so on stderr. With older super-build versions in the same line, extra places stay disabled while an older-format build is running or ahead in line. Builds only pass other projects under `max_per_project` when both records come from versions that understand the project limit, so mixed-version lines keep making progress.
- **Turn limits** apply to local commands that take a slot. Set `max_turn = "30m"` under `[builds]` in the user config. A whole number such as `max_turn = 1800` gives seconds. `SUPER_BUILD_MAX_TURN` overrides it. Zero or no setting disables it. CI jobs and runs with `max_parallel = 0` are exempt. Nested commands share the outer turn. Known limit: a program that outlives its build keeps the variable `SUPER_BUILD_SLOT`. A build that it starts later counts as nested and gets no turn limit.
- **Without `--timeout`**, the project test limit applies for `spm test`, then 30 minutes for `--alone`, then `max_turn`. `max_turn` also cuts a longer project or `--alone` limit. The run then starts, and the start line on stderr says so and how to get more time. A shorter limit stays as it is.
- **With `max_turn` active**, an explicit `--timeout` must be positive. To exceed `max_turn`, split the work and rejoin the line for each step, or use `--timeout 90m --reason "full integration test"`. Keep the reason to 200 characters. Waiting builds and `doctor` show it. MCP tools accept `reason` alongside `timeout_sec`.
- **Exit 76** (`turn_limit`) means `max_turn` stopped an unfinished run. Check the partial diagnostics and test results. An explicit timeout, and a project or `--alone` limit that `max_turn` did not cut, return `timeout` with exit 124.
- **A waiting build says so** on stderr, at once and then every 20 seconds: its place, how long it waits, and which builds run. `timing.waited_ms` in the result has the time in line. `super-build doctor` shows all builds that run or wait.
- **Time limits:** `--timeout` starts when the build has its slot. `--wait-timeout 30m` limits the time in line. After it the command stops with the error `slot_timeout` and exit code 75.
- **Killed builds:** the slot is a kernel lock of the `xcodebuild` or `swift` process. It is free when this process ends, and nobody has to clean up. When somebody kills only super-build, the slot stays in use until the build ends. A helper process that lives longer than the build does not keep it.
- **A build inside a build**, for example in a script phase, uses the slot of the outer build.

The locks are in `~/Library/Application Support/super-build/slots`, for all cache folders. `SUPER_BUILD_SLOTS_DIR` selects another folder; only builds with the same folder share a limit. If the folder is unavailable, super-build warns and runs without a parallel build limit. A plain `slot -- COMMAND` still observes `max_turn`. With parallel limits enabled, `slot` requires a working folder for `--alone` or a positive `--timeout`.

## Slim simulators

A simulator starts about 200 processes, and most apps do not need most of them. `xcode test` and `xcode run` turn off background services such as widgets, wallpaper and Siri with [simslim](https://github.com/MobAI-App/simslim) before they use a simulator. In one measurement with `simslim measure` (iPhone 17 Pro, iOS 27.3, no app), a simulator went from 227 processes and 1.87 GB to 74 processes and 601 MB. This saves memory. It does not make the compiler faster.

- **Install:** `brew install mobai-app/tap/simslim`. super-build does not install it. Without it everything works as before, and `hints` in the result asks for it.
- **The change stays** in the simulator, also for Xcode. The first time, the simulator starts twice, and this counts toward `--timeout` and `max_turn`. `simslim off UDID` restores it, but the next `xcode test` or `xcode run` slims it again unless you turn the function off.
- **A running simulator is never restarted**, because somebody can be using it. When it still has all services, the result has the command to slim it.
- **Your own selection stays.** When some services of a simulator are already off, super-build only turns on what `keep` names.
- **Some functions do not work** in a slim simulator, for example push, StoreKit, HealthKit, the photo picker, universal links and iCloud. List what your app needs under `[simulator] keep` in `.super-build.toml`. `simslim profiles` shows all names. `simulator_slim.disabled` in the result shows what is off.
- **Not covered:** the clones that `xcodebuild` makes for parallel tests, and a `--destination` without `id=`. Clones start with all services.
- **Turn it off** with `slim = false` under `[simulator]` in the user config, or with `SUPER_BUILD_SLIM_SIMULATORS=false`.

## Linux and Windows

On Linux, and on Windows in WSL, these commands work:

| Command | What it does |
| --- | --- |
| `super-build spm build`, `super-build spm test` | Runs the `swift` in your `PATH` |
| `super-build xtool build` | Builds an iOS app from a Swift package with [xtool](https://xtool.sh) |
| `super-build slot -- COMMAND` | Runs any other build in the same line |

They have the same slots, time limits, logs and JSON results as on a Mac. `super-build doctor` shows if `swift` and `xtool` are there.

```sh
super-build xtool build                      # paths.app_path in the result has the app
super-build xtool build --configuration release --ipa
xtool install PATH                           # put it on an iPhone; needs xtool auth
```

- **Set up xtool first:** [install it](https://xtool.sh) and run `xtool setup`. It needs Swift 6.4 and an `Xcode.xip` that you download from Apple. super-build does not install them. `xtool build` works on a Mac too.
- **Only Swift packages.** An `.xcodeproj` or `.xcworkspace` needs a Mac.
- **No shared compilation cache.** Each worktree compiles on its own. The hit rates in this document are for `xcode` commands on a Mac.
- **Folders:** the cache is in `~/.cache/super-build`, and the slots are in `~/.local/state/super-build/slots`. `XDG_CACHE_HOME` and `XDG_STATE_HOME` change them.
- **Extra places** (`extra_builds`) need a load below 40% of the cores and 40% of the memory available.

**Cross builds for Apple platforms.** `super-build spm build -- --swift-sdk ID` uses a Swift SDK that you installed. With apple-cross-action, SwiftPM also needs a `libtool` in your `PATH` that makes Apple libraries: link LLVM's `llvm-libtool-darwin` as `libtool`, and unset `SDKROOT`, which the action sets and which breaks the build of `Package.swift`. [`scripts/e2e-cross.sh`](scripts/e2e-cross.sh) does both. The [Apple cross workflow](.github/workflows/apple-cross.yml) gets such SDKs from [apple-cross-action](https://github.com/ShintoKosei/apple-cross-action) on an `ubuntu-24.04` runner. It builds a small Foundation program for macOS arm64 and iOS arm64, checks that each result is a Mach-O for that platform, and checks that a compile error has a file and a line. It does not run or sign the program. To use the action is to accept the [Apple Xcode and SDKs agreement](https://www.apple.com/legal/sla/docs/xcode.pdf).

## Limits

- **Without a Mac** there is no `xcodebuild`, so the `xcode` commands and the shared compilation cache need macOS. See [Linux and Windows](#linux-and-windows) for what works there.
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

[simulator]
keep = ["store"]              # services that the app needs, here push and StoreKit
```

Host tools stay shared only with build settings that name no file, for example `SWIFT_VERSION`, `SWIFT_ACTIVE_COMPILATION_CONDITIONS`, `GCC_PREPROCESSOR_DEFINITIONS`, `MARKETING_VERSION` and the code signing settings, and only with plain values: no path, `$`, `@` or `{{worktree}}`. Every other setting still works, also one with a name of your own, but then the worktrees do not share host tools. Put such a setting in your Xcode target instead. super-build gives every build the setting `SUPER_BUILD_WORKTREE` with the path of the worktree. Use `$(SUPER_BUILD_WORKTREE)` in your `Info.plist` or in the settings of your target. This keeps the host tools shared. `build_settings` cannot change the settings that super-build needs for the cache, for example `COMPILATION_CACHE_CAS_PATH`.

`~/.config/super-build/config.toml` has your own limits and trust choices. A project config cannot set them, so a project from a stranger cannot change the security or the limits of your Mac.

```toml
[cache]
cas_max_gb = 100      # delete the compilation cache above this size
max_total_gb = 200    # limit for all DerivedData
min_free_gb = 40      # keep this much free disk space
max_idle_days = 14    # delete folders that nobody used for this time, or for one day when their worktree is deleted

[builds]
max_parallel = 2      # builds at the same time on this Mac, 0 = no limit
extra_builds = 0      # extra places only when the Mac is quiet
max_per_project = 0   # places per repository while another project waits
max_turn = "30m"      # longest local turn without --reason, 0 = no limit

[trust]
skip_macro_validation = false
skip_plugin_validation = false

[spm]
build_dir = "package" # or "cache" to put SwiftPM scratch folders in the managed cache

[simulator]
slim = true           # turn off simulator services that nobody needs
```

`[spm] build_dir` (or `SUPER_BUILD_SPM_BUILD_DIR`) controls where SwiftPM puts build output. The default is `"package"` (`<package>/.build`). `"cache"` puts SwiftPM scratch folders in the managed cache, so `max_total_gb`, `min_free_gb`, `max_idle_days` and `cache clean` cover them. Passing `--scratch-path`, `--build-path` or `--package-path` after `--`, or setting `SUPER_BUILD_DERIVED_DATA`, keeps the custom or package location. Existing `.build` folders are never deleted; super-build prints a note on stderr. Scripts that read `.build` directly need `"package"` or the `paths.scratch_path` field from the JSON result.

Flags win over `SUPER_BUILD_` variables, then comes the user config, then the default. `--skip-macro-validation=false` also wins over a `true` in the variables or the user config. Unknown keys in `~/.config/super-build/config.toml` give a warning and are ignored, so older versions keep working with a newer config; invalid values and unknown keys in `.super-build.toml` stay errors. `super-build schema` prints every command, flag, variable, config key, error code and result field as JSON.

## What it deletes

By default, all build data is in `~/Library/Caches/super-build`. A build starts the cleanup of old folders in the background when it ends, at most every 6 hours. Only when the disk has less than `min_free_gb`, the build cleans first and waits for it. See the plan first with `super-build cache clean --dry-run`.

super-build deletes a folder only when all of this is true:

- the folder is inside the cache folder;
- super-build created it and wrote its marker file;
- it is a real folder, not a symbolic link, and it is still the same folder that was measured;
- no build uses it, and no build used it after it was measured.

It never deletes a folder that you choose with a variable like `SUPER_BUILD_DERIVED_DATA`. Such a folder must not be inside the folders that super-build manages. The default layout leaves `~/Library/Developer` alone. SwiftPM scratch folders created with `build_dir = "cache"` follow the same cleanup rules.

To reuse an existing Xcode layout, set `SUPER_BUILD_XCODE_CACHE_ROOT` to the parent of `wt-<clone>` and `CompilationCache.noindex`. iOS adds `-ios` to the folder name. If another clone, project or platform already uses that name, or it contains characters outside `A-Z a-z 0-9 . _ -`, super-build uses a short ASCII name with a hash. This option takes precedence over `SUPER_BUILD_CACHE_ROOT`. Locks and logs go in `.super-build` under that parent. New cache folders there follow the cleanup rules above. Existing folders without a marker are used and kept.

By default, shared host tools stay in `.super-build/host-tools` in this layout. Set `SUPER_BUILD_XCODE_HOST_TOOLS=true` to put them in `sk-host-tools.noindex` next to `CompilationCache.noindex`. Only new entries created by super-build are managed. Existing unmarked entries stay unmarked, even after a build uses them. Leave `SUPER_BUILD_HOST_TOOLS_ROOT` unset to use the managed location. Setting it explicitly selects a user-managed folder.

`SUPER_BUILD_CAS_LIMIT_BYTES` takes precedence over the limit in GiB. Use `spm test --log PATH` or `spm build --log PATH` to choose a raw log file.

## Credits

The idea comes from an [article by @waylybaye](https://x.com/waylybaye/status/2125881503905460570) about the Xcode compilation cache in many worktrees.

## License

[MIT](LICENSE). To report a security problem, read [SECURITY.md](SECURITY.md). To change the code, read [CONTRIBUTING.md](CONTRIBUTING.md). Chinese: [README.zh-CN.md](README.zh-CN.md).
