# Changelog

All important changes are in this file. The format is [Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and the versions follow [Semantic Versioning](https://semver.org/).

## [Unreleased]

## [0.1.0] - 2026-12-15

First version.

- `xcode build`, `test`, `build-for-testing`, `test-without-building`, `run`, `app-path` and `clean` use one compilation cache for all git worktrees.
- Swift macros and package plugins from pinned remote packages are shared between worktrees. All others stay in their own worktree, and the result says why.
- `spm build` and `spm test` for Swift packages.
- `init` writes `.super-build.toml`. `doctor` and `targets list` show the state of the Mac and the project.
- `cache status` and `cache clean`. Only folders that super-build created are deleted.
- `schema` and `skill` for coding agents, and `mcp` with 17 tools.
