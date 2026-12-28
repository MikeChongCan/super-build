# Changelog

All important changes are in this file. The format is [Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and the versions follow [Semantic Versioning](https://semver.org/).

## [Unreleased]

### Fixed

- `target.platform` of `spm build` and `spm test` names the platform of `--triple` or `--swift-sdk`, for example `ios-device`. Before, a cross build on Linux said `linux`, and on a Mac `macos`. It is left out when the name does not say the platform. CI now cross-builds a Swift package for macOS arm64 and iOS arm64 on Linux.

## [0.11.0] - 2026-12-28

### Added

- `xcode test` and `xcode run` slim the simulator with [simslim](https://github.com/MobAI-App/simslim) before they use it. This turns off background services such as widgets and Siri, so the simulator needs less memory. It is on by default. Set `slim = false` under `[simulator]` in the user config, or `SUPER_BUILD_SLIM_SIMULATORS=false`, to turn it off. A running simulator is never restarted.
- `[simulator] keep` in `.super-build.toml` names the services that an app or its tests need, for example `keep = ["store"]` for push and StoreKit. Older super-build versions reject this key.
- `super-build update` replaces the running binary with the latest release, after a check of its SHA-256. `--check` only looks, and `update X.Y.Z` installs that version. The new error code is `update_failed`.
- super-build runs on Linux, and on Windows in WSL. `spm build`, `spm test` and `slot` work there with the `swift` in `PATH`. The releases have archives for Linux, and `install.sh` and `update` use them. The `xcode` commands and the shared compilation cache still need a Mac.
- `super-build xtool build` builds an iOS app from a Swift package with [xtool](https://xtool.sh), also without a Mac. The MCP tool is `xtool_build`. The new error code `tool_not_found` says that `swift` or `xtool` is missing.
- `simulator_slim` in the result says which services are off. When simslim is not installed, `hints` and `doctor` ask to install it.

### Fixed

- Compiler errors and warnings of `spm build` and `spm test` with Swift 6.4 have their file and line again. Its default build system writes terminal colors to the log, and super-build did not read such lines.

## [0.10.0] - 2026-12-27

### Added

- `[builds] extra_builds` (`SUPER_BUILD_EXTRA_BUILDS`) can add up to N places when load, memory and running-build age stay within the documented thresholds for 10 seconds. It is off by default and does not apply with `max_parallel = 0`.
- `[builds] max_per_project` (`SUPER_BUILD_MAX_PER_PROJECT`) caps one Git repository while another project waits, without leaving a place idle. Worktrees of the same repository count together; separate clones count separately. Both settings reload while builds wait, and `doctor` shows them. `--alone` keeps its exclusive behavior, and mixed-version line records keep making progress.
- Two environment variables apply to a single build. `SUPER_BUILD_NO_EXTRA=true` requires a normal place and prevents extra starts during the build. `SUPER_BUILD_NO_PROJECT_LIMIT=true` exempts the build from the project cap while counting it for others. `doctor` shows active exceptions.

## [0.9.0] - 2026-12-27

### Added

- Set `[builds] max_turn` or `SUPER_BUILD_MAX_TURN` to limit one turn of a local build. Without `--timeout` it also cuts a longer project test limit or `--alone` limit. The run starts, and the start line says so. Shorter limits stay. CI jobs, nested commands and `max_parallel = 0` skip this setting.
- Explicit timeouts above an active `max_turn` require `--reason`. Waiting builds and `doctor` show the limit and reason. MCP tools accept `reason`.
- A run stopped by `max_turn` returns `turn_limit` and exit 76. Other run timeouts keep exit 124.

### Fixed

- Swift Testing results on a Mac with the SF Symbols app. Swift Testing prints other symbols there, and super-build read no test: `tests_total` was 0, `failing_tests` was empty, and a test process that ended too early with exit code 0 passed for a finished one.

## [0.8.0] - 2026-12-26

### Changed

- `--alone` now limits `slot`, `spm` and `xcode` runs to 30 minutes by default. A positive `--timeout` takes precedence, followed by the project’s package or default limit for `spm test`. Waiting for a slot does not count.
- `slot --timeout 10m -- COMMAND` now runs the command with a time limit. On timeout it stops the command and its children and exits with 124.
- An exclusive run keeps every slot until its command ends, also when super-build itself is killed.
- A build that cannot open or lock its slot file at the start now stops with exit 75. Before, it went on without the lock.

## [0.7.1] - 2026-12-26

### Changed

- Unknown keys in `~/.config/super-build/config.toml` no longer stop a build. Known keys still apply, build commands (`xcode`, `spm`, `slot`) print a warning to stderr and include it in `hints`, and `super-build doctor` marks `user_config` as `warn`. Invalid TOML, wrong types, invalid values, and unknown keys in `.super-build.toml` stay errors.

## [0.7.0] - 2026-12-26

### Added

- `[spm] build_dir` in the user config (`"package"` or `"cache"`) and `SUPER_BUILD_SPM_BUILD_DIR`. The default `"package"` uses `<package>/.build`. `"cache"` puts SwiftPM scratch folders into the managed cache, where cleanup and locking cover them, and reports the path in `paths.scratch_path`. Existing `.build` folders are never deleted; super-build prints a note on stderr. Scripts that read `.build` directly need `"package"` or `paths.scratch_path`.

## [0.6.1] - 2026-12-26

### Fixed

- A stopped or timed-out run also ends the processes that the build started outside its own process group. `swift test` does this with the test process, so it went on after a stopped `spm test` and used the processor.

## [0.6.0] - 2026-12-26

### Added

- `--alone` for `xcode`, `spm` and `slot`: the build waits in line as usual, starts when no other build runs, and no other build starts until it ends. It is for tests with time limits, which fail when other builds use the Mac. It works in a line with older versions of super-build too. `max_parallel = 0` has no line, so there it only gives a warning.

## [0.5.4] - 2026-12-26

### Fixed

- A waiting build notices when `[builds] max_parallel` changes. Before, a build that joined the line earlier kept the old limit and held up all builds behind it.

## [0.5.3] - 2026-12-25

### Fixed

- `super-build spm test` fails when a test process ended before all tests ran, also with exit code 0, for example when a test calls `exit(0)`. Before, the run was `ok` and the other tests never ran. It is `test_failed` with exit code 1.

## [0.5.2] - 2026-12-25

### Changed

- A CI job goes before other waiting builds that came up to 60 minutes earlier, before it was 10. One long local run could take the whole time limit of a CI job. The job writes its head start into the line, so versions with another value can wait in the same line.

## [0.5.1] - 2026-12-25

### Fixed

- Swift Testing results: a failed test with several inputs (`with 2 test cases`) is in `failing_tests` and `tests_failed`. It was counted as passed. `ok` and the exit code were correct, because they come from the exit code of the build tool.
- Skipped and cancelled Swift Testing tests are counted in `tests_skipped`, no longer as passed.
- `super-build cache clean` waits up to 5 minutes for a cleanup that a build started in the background, and then fails with `busy`. Before, it did nothing and answered `ok`.
- `failing_tests` has the message of an issue that has inputs or no source location, for example a thrown error.

## [0.5.0] - 2026-12-25

### Added

- `super-build slot -- COMMAND` waits for a build slot and then runs any command in it, for example a CI script that calls `xcodebuild`. The command replaces super-build, so output and exit code are its own.

## [0.4.0] - 2026-12-24

### Added

- Only a few builds and tests run at the same time on one Mac, and the others wait in line. The default is one for every 8 cores and 16 GB of memory, at least 1. Change it with `[builds] max_parallel` in the user config or with `SUPER_BUILD_MAX_PARALLEL`; `0` turns the limit off. CI jobs go before other builds that came up to 10 minutes earlier.
- A waiting build prints its place and the running builds to stderr, at once and then every 20 seconds. `timing.waited_ms` has the time in line, and `progress` in the MCP job state has the last progress line.
- `--wait-timeout` limits the time in line. The new error is `slot_timeout`, with exit code 75.
- `super-build doctor` shows which builds run and which wait.

### Changed

- `--timeout` starts when the build has its slot. Finding the project and the platform before that has its own limit of the same length.

## [0.3.0] - 2026-12-24

### Changed

- Cleanup deletes the folders of a deleted worktree one day after their last use. Before, they stayed until `max_idle_days`, or until the disk or the total size reached its limit. With `max_idle_days = 0` nothing changes.
- Builds do not wait for the routine cleanup anymore. It starts in the background with a low priority when a build ends. A build cleans first only when the disk has less than `min_free_gb`, and only then `xcode build --dry-run` shows a `prune_plan`.
- `cache clean --if-due` does nothing when the last cleanup was less than 6 hours ago and the disk is not low.

### Fixed

- A worktree on a disk that is not mounted no longer counts as deleted.

## [0.2.1] - 2026-12-16

### Fixed

- With `SUPER_BUILD_XCODE_CACHE_ROOT`, set `SUPER_BUILD_XCODE_HOST_TOOLS=true` to store shared host tools in `sk-host-tools.noindex` under the Xcode root. Cleanup can remove stale entries it created there. It keeps unmarked folders and tools in use. Leave `SUPER_BUILD_HOST_TOOLS_ROOT` unset to enable this cleanup. Explicit overrides remain user-managed.

## [0.2.0] - 2026-12-16

### Added

- `SUPER_BUILD_XCODE_CACHE_ROOT` keeps the Xcode folder layout when switching to super-build. Existing folders without an ownership marker stay outside automatic cleanup.
- `SUPER_BUILD_CAS_LIMIT_BYTES` sets an exact compilation cache limit. It takes precedence over the size in GiB.
- `spm test` and `spm build` accept `--log` to save the raw output at a chosen path.
- `cache clean --ensure-cas-dir` prepares the compilation cache after cleanup. A dry run creates nothing.
- `install.sh` installs the latest binary from GitHub Releases and checks its SHA-256.
- The agent skill is in `skills/super-build`, so tools that install skills from a repository find it. It says how to install the binary, and to use the CLI before the MCP server.

### Fixed

- The project builds on Linux, with Linux support for parent process lookup and safe cache folder moves.

## [0.1.0] - 2026-12-15

First version.

- `xcode build`, `test`, `build-for-testing`, `test-without-building`, `run`, `app-path` and `clean` use one compilation cache for all git worktrees.
- Swift macros and package plugins from pinned remote packages are shared between worktrees. All others stay in their own worktree, and the result says why.
- `spm build` and `spm test` for Swift packages.
- `init` writes `.super-build.toml`. `doctor` and `targets list` show the state of the Mac and the project.
- `cache status` and `cache clean`. Only folders that super-build created are deleted.
- `schema` and `skill` for coding agents, and `mcp` with 17 tools.

Changes between the first commit and this release:

### Added

- Every build gets the setting `SUPER_BUILD_WORKTREE` with the path of the worktree. Use `$(SUPER_BUILD_WORKTREE)` in `Info.plist` or in target settings instead of `{{worktree}}` in `build_settings`.
- `--skip-macro-validation`, `--skip-plugin-validation` and `--cache-remarks` accept `=false`. It wins over the environment and the user config. The MCP tools do the same.
- `candidates` can have an `app_path`.

### Changed

- Host tools are shared only when every build setting and every `xcodebuild` argument is on a list of safe ones, every setting has a plain value, and every package manifest uses only names that are known to be safe. All others are isolated, with the reason. Put a setting that is not on the list in the Xcode target.
- Before a shared build, super-build checks with git that the folders of all remote packages have no changed, new or ignored files. It does not keep what it read from a changed folder.
- An environment variable that is empty and one that is not set give different shared host tools.
- Arguments that say how to resolve packages need a known platform, because the search for the platform can resolve packages too.
- MCP jobs have the new state `cancelling`. `cancelled` comes only together with the result. `schema` has the new part `job_schema`.
- A project config cannot set the build settings that super-build needs for the cache.
- `--timeout` is one limit for the complete command, not for each child process.
- `--dry-run` writes nothing and starts no `xcodebuild`. It needs a known platform.
- `xcode run` takes the platform and the `id=` from `--destination`. `--destination` with another platform than `--platform` or the config, or together with `--device`, is an error.
- A scheme with more than one app is `ambiguous`, unless one target has the name of the scheme.
- A command group without a known action ends with exit code 2.
- `spm build` and `spm test` use the only package in `packages_dir` without `--package`.

### Fixed

- The cleanup checks a folder again after it moved it, and skips a folder that a build used in the meantime. It does not follow symbolic links in the trash and lock folders, and deletes shared host tools too when the disk is full.
- `cache clean --dry-run` shows locked folders as skipped.
- Folders of your own inside the managed cache folders are refused, also when the path has other upper and lower case letters.
- `xcode run --stop-after` waits for at most 10 seconds for a simulator that does not answer.
- A second cancel of an MCP job, and the end of the MCP server, wait until the build stopped.
- `xcode app-path` no longer makes a DerivedData folder that the cleanup cannot delete.
