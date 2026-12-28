# Instructions for changing this code

super-build runs `xcodebuild`, `swift` and `xtool` so that git worktrees share one compilation cache. `README.md` explains the idea.

## Checks

Run all of them before you finish. The last one needs Xcode 27 and takes about two minutes.

```sh
gofmt -l .            # must print nothing
go vet ./...
go test ./...
go test -race ./internal/cache ./internal/mcpserver
scripts/e2e.sh
```

After a change that Linux can notice, also run `GOOS=linux go vet ./...`, and `go test ./...` and `scripts/e2e-linux.sh` on Linux with Swift. `XTOOL=1 scripts/e2e-linux.sh` also builds an iOS app and needs xtool with its SDK. `scripts/e2e-cross.sh` cross-builds for macOS and iOS; it needs the Swift SDKs from `.github/workflows/apple-cross.yml`, which accepts the Apple Xcode and SDKs agreement.

Also run `shellcheck install.sh scripts/*.sh` after a change of a script, and `actionlint` after a change of a workflow.

## Code

| Path | Content |
| --- | --- |
| `cmd/super-build` | `main` |
| `internal/cli` | Commands, flags, output format, `schema` |
| `internal/mcpserver` | MCP tools. Each call runs the CLI as a child process |
| `internal/model` | Result JSON, exit codes, error codes |
| `internal/config` | Project config, user config, environment |
| `internal/xcode` | Project discovery, build settings, host tools, `xcodebuild` |
| `internal/spm` | `swift build`, `swift test` and `xtool dev build` |
| `internal/cache` | Cache folders, locks, deletion |
| `internal/slots` | Limit for builds at the same time, and the line for it |
| `internal/logparse` | Parser for the output of `xcodebuild` and `swift` |
| `internal/device` | Start and stop apps on a Mac, simulator or device |
| `internal/skill` | `skill install` |
| `internal/update` | `update`. It runs the `install.sh` that `install.go` embeds |
| `skills/super-build` | The SKILL.md for users of super-build. The binary contains it |
| `install.sh` | Installs the latest release. `README.md` and the skill link to it on `main` |

## Rules

- No command waits for input. When something is ambiguous, return an error with `Candidates`.
- Only JSON or the text result goes to stdout. Progress goes to stderr.
- A new error code goes into `internal/model/errors.go`: the constant and an entry in `ErrorInfos`. A test fails without the entry. Give exact next steps.
- Do not remove or rename a JSON field without a new `schema_version`.
- Read settings only in `internal/config`. Trust options and cache limits never come from the project config.
- All deletion goes through `remove` in `internal/cache/delete.go`. Do not call `os.RemoveAll` on a cache folder in another place.
- Host tools are isolated when anything is unknown. Share them only with a proof, and say the reason. A wrong shared macro makes wrong code without an error.
- A command that compiles or runs tests takes a slot, and starts the build with `Slot.Command`. Then the build itself holds the lock, also when super-build is killed.
- Every `xcodebuild` call has `-scheme` and `-derivedDataPath`. Without them it writes into `~/Library/Developer`.
- Comments say why, not what. No names, private paths or device ids in code, tests or logs. Use `/Users/USER` and `com.example`.
- Documents use short, plain sentences. Claim only what `scripts/e2e.sh` or a test measured.

## Test data

`internal/logparse/testdata/*.log` are logs, and the `.golden.json` files are the expected results. The `real_*` logs come from builds of `examples/`. In a new log, replace the user and temp paths. After a wanted change of the parser, run `go test ./internal/logparse -update` and read the diff.
