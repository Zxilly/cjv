# 代码架构

`cli` 负责解析命令行参数与渲染输出，`lifecycle` 负责编排工具链和组件的安装与更新，底层模块则分别管理分发清单、文件所有权和原子目录替换。代理执行（如调用 `cjc`、`cjpm`、`cjcompat`、`cjhead`）直接从同一套本地安装状态解析 SDK，绕过 Cobra CLI 命令树。

## 入口与模块职责

`cmd/cjv/main.go` 根据 `CJV_LOG` 初始化 `slog` 日志，并按可执行文件调用名称（`os.Args[0]`）进行分流：

- **SDK 工具名**（`cjc`、`cjpm`、`cjcompat`、`cjhead` 等）直接进入 `proxy.Run`。
- **`cjv-init` / `cjv-setup` 前缀**进入交互式安装向导。
- **其余调用**进入 `cli.Execute`。

| 模块 | 职责 |
| --- | --- |
| `cli` | 扁平化 Cobra 命令树、单次调用执行状态、多语言帮助、文本/JSON 渲染与错误信封输出 |
| `lifecycle` | SDK、交叉目标、组件、自定义归档/URL 安装、更新历史回退和卸载的编排 |
| `toolchain` | 声明式 `ChannelSpec` 通道表（`lts`、`sts`、`nightly`、`cjcj`）、版本选择器、宿主与目标绑定、无锁读取及 `.staging`/`.old` 恢复 |
| `resolve` | 活跃工具链运行环境准备与项目缺失项自动安装 |
| `component` | 组件目录、文件清单、共享静态资源引用检查及本地 `stdx` 链接 |
| `dist` | 按需加载清单（`versions.json`、`nightly.json`、`cjcj.json`）、SHA-256 断点续传、归档解包及暂存生命周期 |
| `target` | 平台 tuple、SDK/组件平台映射（含 `wasm` → `wasm32-wasi`）及发布平台清单 |
| `env`、`sdktools` | SDK 运行时环境推导（含 LLVM/Python 运行时库路径）、`envsetup` 脚本生成和代理工具表 |
| `proxy` | 工具代理转发（`proxy.Run`）、子进程执行（`proxy.RunCmd`）、退出码透传和信号转发 |
| `config` | 用户设置继承（`settings.toml`）、`cangjie-sdk.toml` 查找和 `<CJV_HOME>` 数据目录布局 |
| `selfupdate` | 受管 `cjv` 二进制、`<CJV_HOME>/bin` 代理入口、shell `env` 脚本、持久化 `PATH` 配置、Windows 延迟自卸载及 GitHub/GitCode 自更新 |
| `fsops` | 原子文件写入、安全目录树合并与删除、符号链接/目录联接及 Windows 文件共享冲突退避重试 |
| `ohos` | 为 OpenHarmony 宿主准备原生 ELF 载荷并自签名 |

横切基础模块为全仓库提供共用能力：

- `progress` 定义进度事件类型以及终端/丢弃输出适配器。
- `i18n` 与 `cjverr` 分别提供多语言消息目录和用于 JSON 错误信封的结构化错误码。
- `testutil` 提供模拟分发源、进度记录器及 Windows 注册表 `PATH` 守卫；`config/configtest` 用于隔离用户设置和系统后备设置。

## 命令状态与输出

所有 CLI 命令集中在单一扁平包 `internal/cli` 中。每次调用 `cli.Execute` 都会分配独立的单次执行结构体，持有输出渲染器、全局 `+toolchain` 选择器、作用在当次调用的环境变量覆盖以及全新的 Cobra 命令树。子命令将请求结构交给领域模块，领域模块通过 `progress.Sink` 报告进度事件并返回结构化数据，而不直接向 `stdout` 打印文本：

- **文本模式**由 `progress.Text` 和命令结果的格式化逻辑渲染。
- **JSON 模式**丢弃进度事件，只向 `stdout` 输出单个结构化 JSON 文档或错误信封对象。
- **代理模式**将 `stdout` 完全留给被调用的 SDK 工具，自动补装进度统一写入 `stderr`。

错误由 CLI 层统一渲染一次，`main` 负责将 `cjverr.ExitCodeError` 或一般错误转换为进程退出码。修改 CLI 时请始终将状态保存在单次执行结构体上，切勿把标志、`io.Writer` 或 JSON 模式存回包级全局变量。

## 安装、锁机制与原子目录替换

`lifecycle.OpenDistribution` 仅读取设置、平台定义与远程版本清单，不获取本地锁也不扫描本地安装目录；因此 `toolchain list-remote`、`check` 等远程查询不受本地状态影响。

本地状态同步采用两把职责明确的锁以及无锁读取快速路径：

- **无锁活跃工具链查找（`toolchain.PrepareActive`）** — 只读代理与查询路径（`cjc`、`cjv show active`、`cjv which`、`cjv envsetup`）直接定位安装目录并读取安装记录，不获取操作系统文件锁，也不写入阶段标记文件。仅当需要修复或自动补装缺失的官方 SDK 时，`PrepareActive` 才会获取主目录变更锁并执行恢复。
- **下载暂存锁（`<CJV_HOME>/.install.lock`）** — 由 `dist.Preparation` 在 `downloads/` 下执行下载和解压准备期间持有，使耗时的网络传输和解包保持在主目录变更锁之外。
- **主目录变更锁（`<CJV_HOME>/.lifecycle.lock`）** — 由 `toolchain.LockHome` 仅在本地快照校验、`.staging`/`.old` 原子目录交换、历史快照保存及卸载期间持有。

一次受管 SDK 安装或更新按以下步骤完成：

1. `dist.Preparation` 获取 `.install.lock` 并创建私有暂存目录。
2. 在 `LockHome` 锁内恢复中断遗留的 `.staging`/`.old` 目录，按需迁移旧版 v1 目录命名，并读取目标安装身份、已选组件及宿主-交叉目标依赖快照。
3. 释放 `LockHome`（保留 `.install.lock`），解析远程清单、下载归档，并将宿主 SDK、已跟踪交叉目标和组件准备到目标根目录旁的 `.staging` 目录中。
4. 重新获取 `LockHome`，核对本地状态未被并发修改后执行原子交换（`<dest>` → `<dest>.old`、`<dest>.staging` → `<dest>`；组内任一步重命名失败时回退已移动目录，成功后清理 `.old`）。
5. `selfupdate.Ensure` 刷新 `<CJV_HOME>/bin` 代理入口，`Preparation` 清理本次操作拥有的临时下载和暂存目录。

CLI 的 `install` 默认采用 `NoUpdate`，保留已有发行版并补齐请求的目标或组件；`update` 推进跟踪通道（`lts`、`sts`、`nightly`、`cjcj`）。`--allow-missing` 允许跳过并移除不可用附加项（兼容旧 `--force`），`--reinstall` 修复当前发行版。`nightly` 解析会在 `nightly.json` 历史中查找满足组件和目标的兼容版本，并遵循 `--allow-downgrade`。

若进程在目录交换中途崩溃，下一次变更操作在 `LockHome` 下执行 `toolchain.RecoverHome` 时，会自动将缺失 `<dest>` 对应的孤立 `<dest>.old` 还原，并清理残留的 `.old` 和 `.staging` 目录。执行 `uninstall` 时，会先在磁盘上移除 SDK 目录或链接，再更新 `settings.toml`；若目录移除失败（例如被 Windows 当前工作目录占用），用户配置会自然保持原状。

### 组件文件清单与路径安全

`component` 在 `lts`、`sts`、`nightly`、`cjcj` 上支持 `stdx`，在 `lts`、`sts`、`nightly` 上支持离线 HTML 文档（`docs`、`stdx-docs`）。修改文件前会校验组件根目录、文件清单和父目录符号链接。移除单个文档组件时会保留仍被另一文档组件引用的共享 mdBook 静态资源；移除已链接的本地 `stdx` 或链接自定义 SDK 时只解除符号链接或 Windows 目录联接（junction），绝不进入用户源目录删除文件。`dist` 与 `fsops` 中的所有归档解包与目录树操作均拒绝越出受管目录的路径或链接。

## 通道模型、活跃工具链与运行环境

`toolchain` 通过声明式 `ChannelSpec` 表统一定义 `lts`、`sts`、`nightly`、`cjcj` 通道的拆分清单文件名、最低支持版本（`cjcj` 为 `>= 0.0.2`）、是否参与无前缀裸版本查找（仅 `lts`、`sts`、`nightly` 参与，`cjcj` 与裸版本号严格隔离）、校验和策略及历史兼容搜索策略。

`toolchain.SelectActive` 按优先级评估显式 CLI 选择（`+name`、`--toolchain`）、`CJV_TOOLCHAIN`、逐层目录覆盖与 `cangjie-sdk.toml` 以及全局默认设置。`run` 与 `exec` 共用 `resolve.ActiveRuntime` 和 `proxy.RunCmd`；`which` 与 `envsetup` 只检查已安装工具链，不触发自动安装。

`env` 根据 SDK 磁盘布局推导运行时环境——包括 `runtime/lib/<platform>`、`tools/lib`、Unix 上的 `lib/<backend>`，以及 `cjcj` 和官方 SDK 随包附带的 `third_party/llvm` 与 `third_party/python` 运行时动态库/DLL 目录——并与 `stdx` 变量一并合并到显式传入的基础环境中。Unix 工具代理通过 `execve` 直接替换当前进程；Windows 代理及 `cjv run`、`cjv exec` 共用 `proxy.RunCmd` 管理子进程执行、退出码和信号转发。

## 分发、设置与自管理

`dist.Source` 按需读取并缓存 `lts`/`sts` 的 `versions.json`，以及独立的 `nightly.json` 和 `cjcj.json`（拆分文件不存在时回退查找 `versions.json` 中的通道条目，对 `cjcj` 过滤仅保留 `>= 0.0.2`，并在 macOS 上兼容 `mac-*` 与 `darwin-*` 两种 `stdx` 平台键）。HTTP `408`、`429` 和 `5xx` 响应使用可取消的退避重试；带 SHA-256 的下载支持跨命令断点续传并写入 `<CJV_HOME>/cache/`。

`config.SettingsFile` 在 `settings.toml.lock` 保护下记录用户设置文件中显式定义的键（`toml.MetaData.IsDefined`），使 `Update` 只写入用户修改的字段，未设置字段继续继承系统后备配置。

`selfupdate` 统一负责 `cjv` 自管理与 shell 可达性：`Ensure` 管理 `<CJV_HOME>/bin/cjv`、代理入口、shell `env` 脚本和持久化 `PATH`；`Check` 与 `UpdateManaged` 通过流式 `.new`/`.old` 二进制交换完成 GitHub（默认）和 GitCode（`-tags=mirror`）版本更新；`UninstallHome` 安全移除 `<CJV_HOME>`（Windows 上若当前正在运行受管二进制，则先将其迁移到同级临时目录再由独立进程延迟清理）。
