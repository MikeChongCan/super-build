# Contributing

Read [AGENTS.md](AGENTS.md) first. It shows the structure of the code, the rules and the check commands. They are the same for people and agents.

1. For a larger change, open an issue first.
2. Make a small change with a test. Update the documents when the behavior changes.
3. Add a line under `[Unreleased]` in `CHANGELOG.md`.
4. Run the checks in `AGENTS.md`, then open a pull request to `main`.

For a bug, add the output of `super-build doctor --json`. Remove private paths and names from it and from logs.

## Release

There is one branch, `main`. A tag on it makes a release.

1. In `CHANGELOG.md`, move the text from `[Unreleased]` to a new section `## [X.Y.Z] - YYYY-MM-DD`. Commit to `main`.
2. Wait until CI is green.
3. `git tag -a vX.Y.Z -m vX.Y.Z`
4. `git push origin vX.Y.Z`
5. Check the release page: four archives, `checksums.txt` and the notes.

A tag like `v0.2.0-rc.1` makes a prerelease. It uses the notes of `0.2.0`.

Never move or reuse a tag. The Go module proxy keeps the first version forever. Fix a bad release with a new patch version.

To test the packaging on your Mac: `scripts/package.sh 0.0.0-test "$(mktemp -d)"`.
