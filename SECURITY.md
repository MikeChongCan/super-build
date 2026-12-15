# Security

## Report a problem

Use [private vulnerability reporting](https://github.com/MikeChongCan/super-build/security/advisories/new) on GitHub. Do not open a public issue. Only the newest version gets fixes.

## What super-build protects

- **Trust.** Xcode asks before it runs a new macro or package plugin. super-build skips this only when you say so with a flag, a variable or your user config. `.super-build.toml` cannot do it, and it cannot change your disk limits.
- **Deletion.** super-build deletes only folders in its cache folder that it created itself.
- **Shared tools.** Worktrees share macro and plugin binaries only when all of them come from the same pinned remote packages.

## What it does not protect

- **A build runs code from the project.** Build scripts, macros, plugins and tests have your user rights. `.super-build.toml` can also set build settings and environment variables for the build. Build only projects that you trust.
- **All worktrees of one user share one cache.** Code that runs as your user can change it. Do not use one cache for projects with different trust levels. Set `SUPER_BUILD_CACHE_ROOT` to a separate folder for a project that you trust less.
- The MCP server runs builds for its client. Connect only clients that may run code on your Mac.
