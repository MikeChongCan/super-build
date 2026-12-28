---
name: super-build
description: Build, test and run Xcode projects and Swift packages with one compilation cache for all git worktrees. Use it instead of xcodebuild or swift build in a repository with an .xcodeproj, .xcworkspace or Package.swift, and when a build in a new worktree is slow.
---

# super-build

Use `super-build` in place of `xcodebuild`. A second worktree then takes most build results from the cache of the first one. Build only projects that you trust: a build runs code from the project.

## Install

When `super-build` is not found, download the installer, read it, then run it. It takes the latest binary from GitHub Releases, checks the SHA-256, and writes to `~/.local/bin`. To update an installed one, use `super-build update` (`--check` only looks):

```sh
curl -fsSL https://raw.githubusercontent.com/MikeChongCan/super-build/main/install.sh -o "$TMPDIR/super-build-install.sh"
bash "$TMPDIR/super-build-install.sh"
```

## Rules

- Use the CLI. The MCP server is only for agents that have no shell. On Linux or in WSL there is no `xcodebuild`: use `super-build spm build`, `super-build spm test`, and `super-build xtool build` for an iOS app in a Swift package. `paths.app_path` has the app.
- No command waits for input. In a pipe the output is one JSON document on stdout. Progress is on stderr.
- Read `ok`, `error_code`, `message` and `next_steps` first. `next_steps` has exact commands or edits. Do the first one that fits.
- Do not pass `-derivedDataPath`. Each worktree gets its own folder and runs one build at a time. Different worktrees can build at the same time.
- Waiting builds report their place on stderr every 20 seconds. Restarting loses your place. Run `super-build doctor` to see the limits, running builds and queue.
- In the user config under `[builds]`, `extra_builds` allows more builds when the Mac stays quiet. `max_per_project` limits a repository, including CI, when another can take the place. Worktrees count together. Separate clones count separately. Both default to 0 (off), reload while waiting and have no effect with `max_parallel = 0`. For timed tests, `SUPER_BUILD_NO_EXTRA=true` requires a normal place and blocks extra starts while running. Existing builds finish normally. `SUPER_BUILD_NO_PROJECT_LIMIT=true` bypasses the project cap but still counts for other builds. `doctor` shows active opt-outs.
- A build that cannot use super-build: `super-build slot -- ./build.sh` runs any command in the same line. Use `super-build slot --timeout 10m -- ./build.sh` to limit it. Output and exit code pass through. On timeout the command and its children stop and super-build exits with 124.
- `--alone` runs a build while no other build runs. Use it only for tests that fail on a busy Mac because of time limits: it holds all slots. A positive `--timeout` takes priority. Otherwise `spm test` uses the project’s package limit or default test limit. With no applicable limit, `slot`, `spm` and `xcode` use 30 minutes. `--timeout 0` is invalid with `--alone`.
- The owner of a Mac can limit one turn in the line (`max_turn` in the user config, or `SUPER_BUILD_MAX_TURN`). Then a run without a shorter limit stops with `turn_limit` and exit code 76. A `--timeout` above it needs `--reason "why it cannot be split"` (MCP: `reason`), which the others in the line see. It also cuts a longer project limit for `spm test` and the 30 minutes of `--alone`, and the start line says so. CI jobs are not limited. `--timeout` starts when the build has its slot. Your own limit for the command must also have time for the line. To give up earlier, use `--wait-timeout 30m`.
- The complete log is in `paths.raw_log_path`. Read it only when `errors` is not enough.

## Workflow

```sh
super-build doctor                 # once per Mac: Xcode, config, disk
super-build init                   # once per project: writes .super-build.toml
super-build xcode build
super-build xcode test --only-testing AppTests/LoginTests/testLogin
super-build xcode run --stop-after # build, start, read the app log, stop
super-build xcode app-path         # path of the built app
super-build spm test --package-path Packages/Core --filter ParserTests
```

Without a config file, add `--scheme NAME`. Arguments for xcodebuild go after `--`:

```sh
super-build xcode build --scheme App --configuration Release -- -quiet
```

## Results

- `errors`, `failing_tests`, `warnings`: the first ones. `summary` has the totals and the number of omitted ones.
- `cache.hit_rate_pct`: near 100 in a second worktree with the same source.
- `timing.waited_ms`: time in line. `timing.duration_ms` includes it.
- `host_tools.state`: `shared` is the fastest. `isolated` is correct but has a lower hit rate; `reason` says why. When it names a build setting, put that setting in the Xcode target and not in `build_settings` or after `--`. For the worktree path, use `$(SUPER_BUILD_WORKTREE)` in Info.plist or target settings, not `{{worktree}}` in `build_settings`. `unused`: no Swift packages.
- `paths.scratch_path`: set when `[spm] build_dir = "cache"` puts SwiftPM output in the managed cache. Scripts that read `.build` directly need `package` or this field.

## Exit codes

- 0: success
- 2: wrong usage or config, or `ambiguous`: choose one of `candidates`
- 75: `busy`: another run uses the same folder. Wait and run the same command again. `slot_timeout`: no build slot was free within `--wait-timeout`, and nothing was built
- 76: `turn_limit`: this Mac's limit for one turn stopped the command before it finished. This is not a failed build or test. Split the work into steps and join the line again for each, or use `--timeout 90m --reason "why it cannot be split"`. 124: `timeout`: another limit ended. Use a larger limit such as `--timeout 45m`
- other: the code of xcodebuild, swift or the app launcher

## Common problems

- `macro_not_trusted`: Xcode wants approval for a macro or plugin. Ask the user before you use `--skip-macro-validation` or `--skip-plugin-validation`.
- A test cannot open a file and the path starts with `/^wt`: the test uses `#filePath`. Set `prefix_mapping = false` for the scheme in `.super-build.toml`. The hit rate gets lower.
- `xcode run` on a simulator or device: use `--device NAME`. `--destination` works only with `id=`. Before `xcode test` and `xcode run`, simulators are slimmed: background services go off to save memory, and `simulator_slim.disabled` lists them. When push, StoreKit, HealthKit or photos fail only there, add what the app needs to `.super-build.toml`, for example `keep = ["store"]` under `[simulator]` (names: `simslim profiles`). When `hints` says that `simslim` is not installed, ask the user if you may run `brew install mobai-app/tap/simslim`. If the user says no, set `slim = false` under `[simulator]` in `~/.config/super-build/config.toml`.
- `--dry-run` starts no xcodebuild, so it needs `--platform` when the config has none. Arguments like `-skipPackageUpdates` need it too.
- `path_has_space`: move the worktree to a path without spaces.
- Low disk space: `super-build cache status`, then `super-build cache clean`.

## More

- `super-build schema`: every command, flag, error code, result field and config key as JSON.
- `super-build targets list`: schemes, packages, simulators and devices.
- `super-build mcp`: the same functions as an MCP server, for agents without a shell. Use `job_start` there for long builds. `progress` in `job_status` says when a job waits for a build slot. After `job_cancel`, the state is `cancelling` until all processes ended, then `cancelled`.
