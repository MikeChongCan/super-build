# super-build

让同一个 Xcode 项目的多个 git worktree 共用一份编译缓存。[English](README.md)

## 问题

多个编码 agent 同时工作时，每个都需要自己的 git worktree。Xcode 给每个 worktree 一份单独的 DerivedData，所以每个新 worktree 都要把同样的源码从头编译一遍。

Xcode 从 26 开始有[编译缓存](https://developer.apple.com/documentation/xcode-release-notes/xcode-26-release-notes)，但第二个 worktree 用不上其中的大部分，因为缓存 key 里有 worktree 和 Swift 宏二进制的绝对路径。super-build 调用 `xcodebuild` 时让这些 key 变得一样，新 worktree 就能直接取用没有变化的编译结果。输出为 agent 设计：简短，在管道里是 JSON，每个失败都带有下一步的准确命令。

## 给 agent 安装

在项目里运行这一条命令。它安装 super-build，并写入 `.claude/skills/super-build/SKILL.md`：

```sh
go install github.com/MikeChongCan/super-build/cmd/super-build@latest && "$(go env GOPATH)/bin/super-build" skill install
```

其他 agent 用 `--dir` 指定 skills 目录。也可以用 MCP（17 个工具，功能相同）：

```sh
claude mcp add super-build -- super-build mcp
```

## 安装

- **Go 1.27 或更新：** `go install github.com/MikeChongCan/super-build/cmd/super-build@latest`
- **下载：** 从 [GitHub Releases](https://github.com/MikeChongCan/super-build/releases) 下载压缩包和 `checksums.txt`，先运行 `shasum -a 256 -c checksums.txt --ignore-missing` 再解压。二进制还没有公证（notarize），用浏览器下载时 macOS 会阻止第一次启动。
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

## 实测

`scripts/e2e.sh` 用真实的 `xcodebuild` 构建 `examples/` 里的两个小项目。机器：Apple M5 Max（18 核，128 GB），Xcode 27.3，2026-12-15：

| 构建 | 时间 | 缓存命中 |
| --- | --- | --- |
| worktree A，空缓存 | 21.4 秒 | 0 / 332 |
| worktree B，全新 DerivedData | 11.7 秒 | 332 / 332（100 %） |

这是一个带一个远程宏包的小 app，两个 worktree 的源码相同，SwiftPM 已经下载过依赖包。时间每次不同：另一次运行中 B 用了 16.4 秒。在很忙的 Mac 上（平均负载高于 70），两次构建都用了约 21 秒：命中率仍是 100 %，但这个小项目本来就没有多少编译工作可省。你的项目会有不同的数字。

同一个脚本还证明：本地宏不同的两个 worktree 并行构建时各用各的宏；文件夹同名的 worktree 使用不同的 DerivedData；`cache clean` 不会删除不是 super-build 创建的文件夹。

## 原理

1. 所有 worktree 共用一个编译缓存，各有自己的 DerivedData。
2. 在编译器看来，worktree 的路径是 `/^wt`，DerivedData 的路径是 `/^dd`。结果里显示真实路径。
3. 只有全部宏和插件都来自锁定版本的远程包、这些包的目录里没有改动或多余的文件、而且构建设置和参数都确认安全时，才在 worktree 之间共享它们的二进制。本地包里有宏或插件，或者有任何不确定的地方，就留在各自的 worktree 里。`host_tools.reason` 说明原因。
4. 同一个 worktree 同时只能有一个构建，第二个等 3 秒后以退出码 75 结束。不同 worktree 可以并行。

## 限制

- 只支持 macOS。完整功能需要 Xcode 27 或更新，在 Xcode 27.3 上测试过。
- 运行时 `#filePath` 是 `/^wt/…`，所以用它读取文件的测试会失败。为这个 scheme 设置 `prefix_mapping = false`，代价是其他 worktree 的命中率降低。
- worktree 和缓存的路径不能有空格，除非设置 `prefix_mapping = false`。
- 构建不更新 Xcode 索引。
- 链接、签名和测试在每个 worktree 里都会运行，只有编译结果来自缓存。

## 配置

`.super-build.toml` 放在仓库根目录：默认 scheme、Xcode 版本、平台、构建设置和 SwiftPM。例子见 [README.md](README.md#config)。

`build_settings` 里只有不涉及文件的设置（例如 `SWIFT_VERSION`、`SWIFT_ACTIVE_COMPILATION_CONDITIONS`、`MARKETING_VERSION`、签名设置）并且是普通值时，宏和插件的二进制才会共享。其他设置，包括自定义名字的设置，以及带路径、`$`、`@` 或 `{{worktree}}` 的值也能用，但就不再共享；请把它们写到 Xcode 的 target 里。super-build 每次构建都会传入 `SUPER_BUILD_WORKTREE`（worktree 的路径）：在 `Info.plist` 或 target 的设置里写 `$(SUPER_BUILD_WORKTREE)`，共享不受影响。

`~/.config/super-build/config.toml` 放你自己的磁盘上限（`[cache]`）和信任选项（`[trust]`）。项目配置不能设置这两项。优先级：命令行参数，`SUPER_BUILD_` 环境变量，用户配置，默认值。`super-build schema` 以 JSON 输出全部命令、参数、配置和错误码。

## 删除规则

所有数据都在 `~/Library/Caches/super-build`，构建时会清理旧文件夹。先用 `super-build cache clean --dry-run` 查看计划。只有同时满足这些条件才会删除：在缓存目录里；由 super-build 创建并有标记文件；不是符号链接，而且仍是刚才检查的那个文件夹；没有构建在使用，检查之后也没有构建用过。你用环境变量指定的文件夹永远不会被删除，`~/Library/Developer` 也永远不会被修改。

## 致谢

想法来自 [@waylybaye 的文章](https://x.com/waylybaye/status/2125881503905460570)。

[MIT](LICENSE) 许可证。安全问题见 [SECURITY.md](SECURITY.md)，参与开发见 [CONTRIBUTING.md](CONTRIBUTING.md)。
