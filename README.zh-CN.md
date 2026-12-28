# super-build

让同一个 Xcode 项目的多个 git worktree 共用一份编译缓存。[English](README.md)

![之前：普通 xcodebuild，worktree A、B、C 各自从零编译全部代码。之后：super-build，A 写入一份共享编译缓存，B 和 C 从中读取。实测：A 21.4 秒，命中 0/332；B 11.7 秒，命中 332/332。](docs/before-after.zh-CN.svg)

## 问题

多个编码 agent 同时工作时，每个都需要自己的 git worktree。Xcode 给每个 worktree 一份单独的 DerivedData，所以每个新 worktree 都要把同样的源码从头编译一遍。

Xcode 从 26 开始有[编译缓存](https://developer.apple.com/documentation/xcode-release-notes/xcode-26-release-notes)，但第二个 worktree 用不上其中的大部分，因为缓存 key 里有 worktree 和 Swift 宏二进制的绝对路径。super-build 调用 `xcodebuild` 时让这些 key 变得一样，新 worktree 就能直接取用没有变化的编译结果。输出为 agent 设计：简短，在管道里是 JSON，每个失败都带有下一步的准确命令。

## 安装

super-build 是 macOS 和 Linux 上的命令行程序，只有一个二进制文件。Windows 请在 WSL 里使用。这条命令从 [GitHub Releases](https://github.com/MikeChongCan/super-build/releases/latest) 安装最新版：

```sh
curl -fsSL https://raw.githubusercontent.com/MikeChongCan/super-build/main/install.sh | bash
```

[`install.sh`](install.sh) 选择适合你的系统的压缩包，检查 SHA-256，然后写入 `~/.local/bin/super-build`，不需要 `sudo`。

更新请运行 `super-build update`。它用同一个安装脚本，更新你正在使用的 `super-build` 所在的文件夹；已是最新版时什么也不做。`super-build update --check` 只检查，`super-build update 0.10.0` 安装指定版本。0.11.0 之前的版本没有这个命令，请重新运行安装脚本。

其他方式：

- **Go 1.27 或更新：** `go install github.com/MikeChongCan/super-build/cmd/super-build@latest`
- **手动下载：** 从[最新版本](https://github.com/MikeChongCan/super-build/releases/latest)下载压缩包和 `checksums.txt`，先运行 `shasum -a 256 -c checksums.txt --ignore-missing` 再解压。二进制还没有公证（notarize），用浏览器下载时 macOS 会阻止第一次启动；其他方式没有这个问题。
- **源码：** 克隆仓库后运行 `go build ./cmd/super-build`。

## 快速开始

只构建你信任的项目。构建会运行项目里的代码：脚本、宏和插件。

```sh
super-build doctor        # 检查 Xcode、配置和磁盘
super-build init          # 找到项目并写入 .super-build.toml
super-build xcode build
super-build xcode test
```

提交 `.super-build.toml`，然后在第二个 worktree 里运行同样的构建命令。

任何命令都不会等待输入。目标不明确时，命令以退出码 2 结束，并为每个选项给出一条完整命令。Xcode 运行新的宏或插件前需要你批准，super-build 不会替你跳过；错误 `macro_not_trusted` 会列出你的选择。

## 让 agent 帮你设置

在 Claude Code、Codex 或其他编码 agent 里打开你的项目，粘贴这段提示词：

```text
在这个项目里设置 super-build。用它的命令行，不用它的 MCP 服务器。

1. 运行 `super-build version`。如果没有这个命令，把
   https://raw.githubusercontent.com/MikeChongCan/super-build/main/install.sh
   下载到临时文件，先读一遍，再用 bash 运行。它把 GitHub Releases 上最新的二进制安装到
   ~/.local/bin。如果这个目录不在 PATH 里，就用完整路径，并告诉我。
2. Claude Code 运行 `super-build skill install`；其他 agent 用 `--dir` 指定自己的 skills 目录。
   然后阅读它写入的 SKILL.md。
3. 运行 `super-build doctor`，修复它报告的问题。修改这个项目以外的东西之前先问我。
4. 运行 `super-build init`。如果有多个 scheme，问我默认用哪一个。
5. 运行 `super-build xcode build`。失败时按 JSON 里的 `next_steps` 处理。跳过宏或插件的批准之前先问我。
6. 在 AGENTS.md 或 CLAUDE.md 里加一行：用 `super-build` 代替 `xcodebuild`。
7. 告诉我改了哪些文件、构建时间和 `cache.hit_rate_pct`。不要提交。
```

只安装 skill（内容在 [`skills/super-build`](skills/super-build/SKILL.md)），用其中一条：

```sh
super-build skill install                  # 写入 .claude/skills/super-build/SKILL.md
npx skills add MikeChongCan/super-build    # 支持 Claude Code、Codex、Cursor 等
```

agent 能用命令行时，请用命令行。不能用命令行的 agent 可以用 `super-build mcp`，它是功能相同的 MCP 服务器（18 个工具）。

## 实测

`scripts/e2e.sh` 用真实的 `xcodebuild` 构建 `examples/` 里的两个小项目。机器：Apple M5 Max（18 核，128 GB），Xcode 27.3，2026-12-15：

| 构建 | 时间 | 缓存命中 |
| --- | --- | --- |
| worktree A，空缓存 | 21.4 秒 | 0 / 332 |
| worktree B，全新 DerivedData | 11.7 秒 | 332 / 332（100 %） |

这是一个带一个远程宏包的小 app，两个 worktree 的源码相同，SwiftPM 已经下载过依赖包。时间每次不同：另一次运行中 B 用了 16.4 秒。在很忙的 Mac 上（平均负载高于 70），两次构建都用了约 21 秒：命中率仍是 100 %，但这个小项目本来就没有多少编译工作可省。你的项目会有不同的数字。

同一个脚本还证明：本地宏不同的两个 worktree 并行构建时各用各的宏；文件夹同名的 worktree 使用不同的 DerivedData；`cache clean` 不会删除不是 super-build 创建的文件夹；super-build 被杀死后，`xcodebuild` 仍占用构建名额，它结束后名额立即释放。

## 原理

1. 所有 worktree 共用一个编译缓存，各有自己的 DerivedData。
2. 在编译器看来，worktree 的路径是 `/^wt`，DerivedData 的路径是 `/^dd`。结果里显示真实路径。
3. 只有全部宏和插件都来自锁定版本的远程包、这些包的目录里没有改动或多余的文件、而且构建设置和参数都确认安全时，才在 worktree 之间共享它们的二进制。本地包里有宏或插件，或者有任何不确定的地方，就留在各自的 worktree 里。`host_tools.reason` 说明原因。
4. 同一个 worktree 同时只能有一个构建，第二个等 3 秒后以退出码 75 结束。不同 worktree 可以并行，但受下一条的上限约束。
5. 一台 Mac 同时只运行少数几个构建，其他的排队。见[一台 Mac 上的多个构建](#一台-mac-上的多个构建)。

## 一台 Mac 上的多个构建

一个构建就会为每个核心启动一个编译器。很多 agent 和 CI 任务同时构建时，每个构建都会变慢，测试也会只因为超时而失败。所以 super-build 对同一个用户同时只运行少数几个构建，其他的排队等待。

- **哪些算构建：** `xcode build`、`test`、`build-for-testing`、`test-without-building`、`xcode run` 的构建阶段、`spm build` 和 `spm test`。`xcode run` 在构建完成后释放名额，此时 `max_turn` 不再生效。查找和启动 app 以及读取日志仍受显式指定的 `--timeout` 或 `--alone` 默认的 30 分钟时限约束。不通过 super-build 的构建不计入。
- **其他构建：** `super-build slot -- ./build.sh` 先等到名额，再在名额里运行任意命令。没有时间限制时，命令会取代 super-build 进程。设置时间限制时，例如 `super-build slot --timeout 10m -- ./build.sh`，super-build 会转发输入、输出和信号，并返回命令自己的退出码。到达时限时，super-build 会停止命令及其子进程。命令结束时释放名额。super-build 自己的信息只写到 stderr，stdout 只属于命令本身。
- **数量：** 每 8 个核心、每 16 GB 内存各算一个，取两者中较小的，至少 1 个。18 核、128 GB 的 Mac 运行 2 个。这是保守的估计，不是实测结果。可以用用户配置里的 `max_parallel` 或环境变量 `SUPER_BUILD_MAX_PARALLEL` 修改，`0` 表示不限制。
- **Mac 空闲时增加名额：** 在 `[builds]` 下设置 `extra_builds = N`，或使用 `SUPER_BUILD_EXTRA_BUILDS`。默认值 `0` 表示关闭。队列已满时，只有等待进程连续 10 秒观察到以下全部条件，才可能增加最多 N 个名额：一分钟负载低于逻辑核心数的 40%；内存压力正常（`kern.memorystatus_vm_pressure_level = 1`），且 `kern.memorystatus_level` 至少为 40%；每个正在运行的构建都已占用名额至少 90 秒。任何系统值无法读取时，都不算空闲。额外名额按符合条件的构建在队列中的顺序分配。`max_parallel = 0` 时此设置无效。
- **限制单个项目的名额：** 在 `[builds]` 下设置 `max_per_project = N`，或使用 `SUPER_BUILD_MAX_PER_PROJECT`。默认值 `0` 表示关闭。当另一个项目的构建正在等待且可以使用该名额时，同一项目最多占用 N 个名额。如果没有其他项目能使用名额，就不会让名额空着；等待中的项目可以超过 N。项目按 Git 仓库计算：同一仓库的所有 worktree 合并计数，独立克隆则各算一个项目。无法读取 Git 公共目录时，按 worktree 路径区分项目。CI 任务也遵守此上限。`max_parallel = 0` 时此设置无效。
- **单次构建的例外设置。** 限制并行构建数量时，可以为单次构建设置以下环境变量。旧版会忽略它们。`doctor` 会在运行和排队的构建旁标明已启用的例外设置。
  - 对时间敏感的测试可设置 `SUPER_BUILD_NO_EXTRA=true`。正在运行的构建数低于 `max_parallel` 后，测试才能开始。已有构建会正常结束。排在测试后面的构建不能抢先使用额外名额，测试运行期间也不能启动额外构建。其他构建仍可使用普通名额。
  - 发布时可设置 `SUPER_BUILD_NO_PROJECT_LIMIT=true`。项目上限不会让这次构建让位，但计算同一仓库其他构建的可用名额时，仍会计入这次构建。
- **顺序：** 先到先得。CI 任务（设置了 `CI`、`GITLAB_CI` 或 `GITHUB_ACTIONS`）排在比它早到不超过 60 分钟的其他构建前面，但不会超过更早的构建，所以不断到来的 CI 任务不会让一个构建永远等下去。
- **对时间敏感的测试：** 加上 `--alone`，例如 `super-build spm test --alone`。它照常排队，等到没有其他构建在运行时才开始，在它结束之前也不会有其他构建开始。请只给真正需要的测试使用。使用 `--alone` 时，`--timeout` 优先，不能设为 0。省略它时，`spm test` 先用 `[spm.timeouts]` 中的包时限，没有则用项目的 `[spm] default_timeout`。没有适用的时限时，`slot`、`spm` 和 `xcode` 默认限时 30 分钟。
- **这些上限如何配合：** `--alone` 始终保持独占行为；它不会获得额外名额。如果有 `--alone` 构建正在运行或排在当前构建前面，当前构建也不能使用额外名额。项目上限不会改变其他构建与 `--alone` 的先后顺序。等待期间，super-build 会重新读取这两个新设置和 `max_parallel`；`doctor` 会显示两个新上限。因 `max_per_project` 等待时，stderr 会说明原因。与旧版 super-build 共用队列时，只要旧格式的构建正在运行或排在前面，就不增加额外名额。只有双方记录都来自支持项目上限的版本时，构建才会因项目上限越过其他项目的构建，因此混合版本的队列仍能继续运行。
- **每轮时限**适用于占用名额的本地命令。在用户配置的 `[builds]` 下设置 `max_turn = "30m"`。也可以使用整数秒，例如 `max_turn = 1800`。`SUPER_BUILD_MAX_TURN` 会覆盖该设置。设为零或不设置即可关闭。CI 任务和 `max_parallel = 0` 的情况不受此限制。嵌套命令沿用外层的时限。已知限制：比构建活得更久的程序仍带有变量 `SUPER_BUILD_SLOT`，它之后启动的构建会被当作嵌套命令，不受每轮时限约束。
- **省略 `--timeout` 时**，`spm test` 先用项目测试时限，其次是 `--alone` 的 30 分钟，最后是 `max_turn`。如果项目时限或 `--alone` 的时限长于 `max_turn`，会缩短到 `max_turn`：运行照常开始，并在 stderr 的开始信息中说明这一点以及如何获得更多时间。较短的时限保持不变。
- **启用 `max_turn` 时**，显式指定的 `--timeout` 必须大于零。需要更多时间时，可拆分工作并逐步重新排队，或使用 `--timeout 90m --reason "完整集成测试"`。原因最多 200 个字符。排队中的构建和 `doctor` 都会显示原因。接受 `timeout_sec` 的 MCP 工具也接受 `reason`。
- **退出码 76**（`turn_limit`）表示运行因达到 `max_turn` 而中止，尚未完成。仍可查看已有的诊断和测试结果。显式时限，以及未被 `max_turn` 缩短的项目时限和 `--alone` 默认时限到期时仍返回 `timeout` 和退出码 124。
- **等待时会说明：** 立刻在 stderr 输出一行，之后每 20 秒一行：排在第几位、等了多久、正在运行哪些构建。结果里的 `timing.waited_ms` 是排队时间。`super-build doctor` 显示所有正在运行和等待的构建。
- **时间限制：** `--timeout` 从拿到名额时开始计算。`--wait-timeout 30m` 限制排队时间，超过后以错误 `slot_timeout` 和退出码 75 结束。
- **构建被杀死时：** 名额是 `xcodebuild` 或 `swift` 进程持有的内核锁，进程结束就自动释放，不需要清理。如果只有 super-build 被杀死，名额会一直占用到构建结束。比构建活得更久的辅助进程不会占用名额。
- **构建里的构建**（例如在脚本阶段里）使用外层构建的名额。

锁文件在 `~/Library/Application Support/super-build/slots`，与缓存目录的设置无关。`SUPER_BUILD_SLOTS_DIR` 可以指定其他文件夹，只有使用同一个文件夹的构建才共用一个上限。文件夹不能用时，super-build 会给出警告，然后在没有并发限制的情况下运行。`slot -- COMMAND` 仍受 `max_turn` 限制。启用并发限制时，指定了 `--alone` 或正数 `--timeout` 的 `slot` 命令必须拿到名额才能运行。

## 精简模拟器

一个模拟器会启动约 200 个进程，大多数 App 用不到其中的大部分。`xcode test` 和 `xcode run` 使用模拟器之前，会用 [simslim](https://github.com/MobAI-App/simslim) 关闭小组件、壁纸、Siri 等后台服务。用 `simslim measure` 测过一次（iPhone 17 Pro，iOS 27.3，没有运行 App）：从 227 个进程、1.87 GB 降到 74 个进程、601 MB。它节省内存，不会加快编译。

- **安装：** `brew install mobai-app/tap/simslim`。super-build 不会自动安装。没有安装时一切照旧，结果的 `hints` 会提示安装。
- **设置会留在模拟器里**，在 Xcode 里使用时也有效。第一次精简时，模拟器会启动两次，这段时间计入 `--timeout` 和 `max_turn`。`simslim off UDID` 可以还原，但只要没有关闭此功能，下次 `xcode test` 或 `xcode run` 会再次精简。
- **不会重启正在运行的模拟器**，因为可能有人在用。如果它还没有精简，结果里会给出精简命令。
- **保留你自己的选择。** 如果模拟器已经关闭了一部分服务，super-build 只会打开 `keep` 里列出的服务。
- **有些功能在精简后不能用**，例如推送、StoreKit、HealthKit、照片选择器、通用链接和 iCloud。在 `.super-build.toml` 的 `[simulator]` 里用 `keep = ["store"]` 列出 App 需要的服务。`simslim profiles` 显示所有名称，结果里的 `simulator_slim.disabled` 显示已关闭的类别。
- **不包括：** `xcodebuild` 为并行测试创建的克隆，以及没有 `id=` 的 `--destination`。克隆启动时带有全部服务。
- **关闭此功能：** 在用户配置的 `[simulator]` 里设置 `slim = false`，或设置 `SUPER_BUILD_SLIM_SIMULATORS=false`。

## Linux 和 Windows

在 Linux 上，以及 Windows 的 WSL 里，可以用这些命令：

| 命令 | 作用 |
| --- | --- |
| `super-build spm build`、`super-build spm test` | 运行 `PATH` 里的 `swift` |
| `super-build xtool build` | 用 [xtool](https://xtool.sh) 把 Swift 包构建成 iOS App |
| `super-build slot -- COMMAND` | 让其他构建也排同一个队 |

排队、时限、日志和 JSON 结果都与 Mac 上相同。`super-build doctor` 会检查有没有 `swift` 和 `xtool`。结果里的 `paths.app_path` 是构建好的 App；用 `xtool install PATH` 装到 iPhone（需要先运行 `xtool auth`）。

- **先安装 xtool：** [安装](https://xtool.sh)后运行 `xtool setup`。它需要 Swift 6.4，以及你从 Apple 下载的 `Xcode.xip`。super-build 不会安装它们。`xtool build` 在 Mac 上也能用。
- **只支持 Swift 包。** `.xcodeproj` 和 `.xcworkspace` 需要 Mac。
- **没有共享编译缓存。** 每个 worktree 各自编译。本文的命中率只适用于 Mac 上的 `xcode` 命令。
- **文件夹：** 缓存在 `~/.cache/super-build`，名额在 `~/.local/state/super-build/slots`。可以用 `XDG_CACHE_HOME` 和 `XDG_STATE_HOME` 修改。
- **额外名额**（`extra_builds`）要求负载低于核心数的 40%，并且有 40% 的内存可用。

**交叉构建 Apple 平台。** `super-build spm build -- --swift-sdk ID` 使用你已安装的 Swift SDK。配合 apple-cross-action 时，SwiftPM 还需要 `PATH` 里有一个能生成 Apple 库的 `libtool`：像 [`scripts/e2e-cross.sh`](scripts/e2e-cross.sh) 那样，把 LLVM 的 `llvm-libtool-darwin` 链接为 `libtool`；还要 unset action 设置的 `SDKROOT`，否则 `Package.swift` 无法编译。这两步脚本里都有。[Apple cross 工作流](.github/workflows/apple-cross.yml)在 `ubuntu-24.04` runner 上用 [apple-cross-action](https://github.com/ShintoKosei/apple-cross-action) 获得这样的 SDK。它为 macOS arm64 和 iOS arm64 构建一个使用 Foundation 的小程序，检查结果是对应平台的 Mach-O，并检查编译错误带有文件和行号。它不运行程序，也不签名。使用这个 action 即表示接受 [Apple Xcode 和 SDK 协议](https://www.apple.com/legal/sla/docs/xcode.pdf)。

## 限制

- 没有 Mac 就没有 `xcodebuild`，所以 `xcode` 命令和共享编译缓存只能在 macOS 上用。其他系统见 [Linux 和 Windows](#linux-和-windows)。
- 完整功能需要 Xcode 27 或更新，在 Xcode 27.3 上测试过。
- 运行时 `#filePath` 是 `/^wt/…`，所以用它读取文件的测试会失败。为这个 scheme 设置 `prefix_mapping = false`，代价是其他 worktree 的命中率降低。
- worktree 和缓存的路径不能有空格，除非设置 `prefix_mapping = false`。
- 构建不更新 Xcode 索引。
- 链接、签名和测试在每个 worktree 里都会运行，只有编译结果来自缓存。

## 配置

`.super-build.toml` 放在仓库根目录：默认 scheme、Xcode 版本、平台、构建设置和 SwiftPM。例子见 [README.md](README.md#config)。

`build_settings` 里只有不涉及文件的设置（例如 `SWIFT_VERSION`、`SWIFT_ACTIVE_COMPILATION_CONDITIONS`、`MARKETING_VERSION`、签名设置）并且是普通值时，宏和插件的二进制才会共享。其他设置，包括自定义名字的设置，以及带路径、`$`、`@` 或 `{{worktree}}` 的值也能用，但就不再共享；请把它们写到 Xcode 的 target 里。super-build 每次构建都会传入 `SUPER_BUILD_WORKTREE`（worktree 的路径）：在 `Info.plist` 或 target 的设置里写 `$(SUPER_BUILD_WORKTREE)`，共享不受影响。

`~/.config/super-build/config.toml` 放你自己的磁盘上限（`[cache]`）、同时构建的数量（`[builds]`）、信任选项（`[trust]`）和 SwiftPM 输出位置（`[spm] build_dir`）。项目配置不能设置这四项。用户配置里的未知键会发出警告并被忽略，这样旧版本仍能读取新版本的配置；无效值以及 `.super-build.toml` 里的未知键仍是错误。优先级：命令行参数，`SUPER_BUILD_` 环境变量，用户配置，默认值。`super-build schema` 以 JSON 输出全部命令、参数、配置和错误码。

`[spm]` 的 `build_dir`（或环境变量 `SUPER_BUILD_SPM_BUILD_DIR`）支持 `"package"` 和 `"cache"`。默认是 `"package"`，使用 `<package>/.build`。`"cache"` 会把 SwiftPM 构建输出放进受管缓存，磁盘上限和清理规则都会覆盖它。在 `--` 后传入 `--scratch-path`、`--build-path` 或 `--package-path`，或设置 `SUPER_BUILD_DERIVED_DATA` 时，仍使用自定义或包目录。已有的 `.build` 目录不会被删除，super-build 会在 stderr 提示。直接读取 `.build` 的脚本需要 `"package"`，或读取 JSON 结果里的 `paths.scratch_path`。

## 删除规则

默认情况下，所有构建数据都在 `~/Library/Caches/super-build`，构建结束时会在后台清理旧文件夹，最多每 6 小时一次；只有可用空间低于 `min_free_gb` 时，才会在构建前先清理并等待完成。先用 `super-build cache clean --dry-run` 查看计划。只有同时满足这些条件才会删除：在缓存目录里；由 super-build 创建并有标记文件；不是符号链接，而且仍是刚才检查的那个文件夹；没有构建在使用，检查之后也没有构建用过。通过 `SUPER_BUILD_DERIVED_DATA` 等变量指定的自管文件夹不会被删除。默认配置不会修改 `~/Library/Developer`。

要沿用 Xcode 的目录结构，可将 `SUPER_BUILD_XCODE_CACHE_ROOT` 设为 `wt-<克隆目录名>` 和 `CompilationCache.noindex` 的父目录。iOS 会加上 `-ios` 后缀。若其他克隆、项目或平台已使用该名称，或名称含有 `A-Z a-z 0-9 . _ -` 以外的字符，super-build 会使用带哈希后缀的 ASCII 短名称。此设置优先于 `SUPER_BUILD_CACHE_ROOT`，锁和日志存放在该目录下的 `.super-build` 中。新建的缓存目录适用上述清理规则。已有的无标记目录会保留。

此布局默认仍将共享宿主工具保存在 `.super-build/host-tools`。设置 `SUPER_BUILD_XCODE_HOST_TOOLS=true` 后，工具将存放在与 `CompilationCache.noindex` 同级的 `sk-host-tools.noindex` 中。super-build 只管理自己新建的条目。已有的无标记条目即使再次使用，也不会被标记或清理。要使用自动清理，请保留 `SUPER_BUILD_HOST_TOOLS_ROOT` 为空。显式指定的目录由用户自行管理。

`SUPER_BUILD_CAS_LIMIT_BYTES` 优先于以 GiB 为单位的限制。`spm test` 和 `spm build` 可用 `--log PATH` 指定日志文件。

## 致谢

想法来自 [@waylybaye 的文章](https://x.com/waylybaye/status/2125881503905460570)。

[MIT](LICENSE) 许可证。安全问题见 [SECURITY.md](SECURITY.md)，参与开发见 [CONTRIBUTING.md](CONTRIBUTING.md)。
