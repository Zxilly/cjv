# Architecture

`cli` parses commands and renders output, `lifecycle` coordinates toolchain and component installations, and lower-level packages own distribution manifests, file ownership, and atomic filesystem updates. Proxy execution (`cjc`, `cjpm`, `cjcompat`, `cjhead`, etc.) resolves the active SDK from the same local installation state without constructing the Cobra CLI command tree.

## Entry point and modules

`cmd/cjv/main.go` initializes `slog` from `CJV_LOG` and dispatches execution based on the invoked executable name (`os.Args[0]`):

- **SDK tool names** (`cjc`, `cjpm`, `cjcompat`, `cjhead`, and others) enter `proxy.Run` directly.
- **`cjv-init` or `cjv-setup` prefixes** launch the interactive installation wizard.
- **All other invocations** enter `cli.Execute`.

| Module | Responsibility |
| --- | --- |
| `cli` | Flat Cobra command tree, per-invocation execution state, localized help, text/JSON rendering, and error envelopes |
| `lifecycle` | Orchestration for SDK, cross-target, component, custom archive/URL installation, update history/rollback, and removal |
| `toolchain` | Declarative `ChannelSpec` table (`lts`, `sts`, `nightly`, `cjcj`), version selectors, host-target bindings, lock-free reads, and `.staging`/`.old` recovery |
| `resolve` | Active toolchain runtime preparation and automatic installation of missing project requirements |
| `component` | Component directory roots, file manifests, shared asset ownership, and local `stdx` links |
| `dist` | Lazy manifest loading (`versions.json`, `nightly.json`, `cjcj.json`), resumable SHA-256 downloads, extraction, and staging lifetime |
| `target` | Platform tuples, SDK/component platform mappings (including `wasm` → `wasm32-wasi`), and the release platform catalog |
| `env`, `sdktools` | SDK runtime environment derivation (including LLVM/Python runtime library paths), `envsetup` formatting, and proxy tool layout |
| `proxy` | Tool proxy forwarding (`proxy.Run`), child subprocess execution (`proxy.RunCmd`), exit codes, and signal propagation |
| `config` | Settings file inheritance (`settings.toml`), `cangjie-sdk.toml` lookup, and `<CJV_HOME>` data layout |
| `selfupdate` | Managed `cjv` binary, proxy links in `<CJV_HOME>/bin`, shell `env` scripts, persistent `PATH` setup, delayed self-uninstall, and GitHub/GitCode self-updates |
| `fsops` | Atomic file writes, safe directory merges/removals, symlinks/junctions, and Windows sharing-violation backoff retries |
| `ohos` | Preparing and self-signing native ELF payloads for OpenHarmony hosts |

Supporting packages provide shared infrastructure across the codebase:

- `progress` defines progress event types and terminal/discard output adapters.
- `i18n` and `cjverr` provide localized message catalogs and structured error codes for JSON envelopes.
- `testutil` supplies mock distribution servers, progress recorders, and Windows registry `PATH` guards; `config/configtest` isolates user and fallback settings files.

## Command state and output

All CLI commands live in a single flat `internal/cli` package. Each call to `cli.Execute` allocates a fresh per-invocation execution struct holding the output renderer, global `+toolchain` selector, scoped environment overrides, and a fresh Cobra command tree. Subcommands pass request structs to domain packages, which emit progress events through `progress.Sink` and return structured data rather than printing directly to `stdout`.

- **Text mode** renders progress via `progress.Text` and prints each command's human-readable summary.
- **JSON mode** discards progress events and emits a single structured JSON document or error envelope to `stdout`.
- **Proxy mode** reserves `stdout` exclusively for the invoked SDK tool, writing automatic installation progress to `stderr`.

The CLI layer renders each error once, and `main` maps `cjverr.ExitCodeError` or general failures to a process exit code. Keep invocation state strictly isolated on the per-execution struct—never store flags, `io.Writer` handles, or JSON mode in package-level global variables.

## Installation, locking, and atomic directory swaps

`lifecycle.OpenDistribution` reads settings, platform definitions, and remote manifests without recovering or scanning local installations, so remote-only queries (`toolchain list-remote`, `check`) do not touch local installation locks.

Local state synchronization uses two focused locks and a lock-free read fast path:

- **Lock-free active lookup (`toolchain.PrepareActive`)** — Read-only proxy and inspection paths (`cjc`, `cjv show active`, `cjv which`, `cjv envsetup`) locate the active directory and read its installation record directly without acquiring OS file locks or writing phase marker files. `PrepareActive` acquires the home mutation lock and runs recovery only when an operation needs to repair or auto-install a missing SDK.
- **Download scratch lock (`<CJV_HOME>/.install.lock`)** — Held by `dist.Preparation` while staging downloads and archive extractions under `downloads/`, keeping network I/O and extraction outside the home mutation lock.
- **Home mutation lock (`<CJV_HOME>/.lifecycle.lock`)** — Held by `toolchain.LockHome` only across local snapshot verification, atomic `.staging`/`.old` root swaps, history retention, and removal.

A managed SDK installation or update proceeds as follows:

1. `dist.Preparation` acquires `.install.lock` and creates a private staging directory.
2. Under `LockHome`, `cjv` recovers any interrupted `.staging`/`.old` swaps, migrates legacy v1 directory names if needed, and snapshots the target installation identity, components, and host-target dependencies.
3. `cjv` releases `LockHome` while resolving manifests, downloading archives, and extracting the host SDK, tracked cross targets, and components into sibling `.staging` directories.
4. `cjv` reacquires `LockHome`, verifies that local state did not change concurrently, and swaps the prepared roots atomically (`<dest>` → `<dest>.old`, `<dest>.staging` → `<dest>`, rolling back moved roots in the group if any rename fails before cleaning `.old`).
5. `selfupdate.Ensure` refreshes `<CJV_HOME>/bin` proxy entry points, and `Preparation` cleans up owned temporary downloads and staging directories.

CLI `install` defaults to `NoUpdate`, preserving an installed release while adding requested targets or components; `update` advances tracked channels (`lts`, `sts`, `nightly`, `cjcj`). `--allow-missing` skips/removes unavailable optional items (retaining legacy `--force`), and `--reinstall` repairs the current release. Nightly resolution searches `nightly.json` history for component/target compatibility and respects `--allow-downgrade`.

If a process crashes mid-swap, the next mutating operation's `toolchain.RecoverHome` pass under `LockHome` deterministically restores any orphaned `<dest>.old` whose `<dest>` is missing and removes leftover `.old` and `.staging` directories. During `uninstall`, SDK directories and links are removed on disk _before_ updating `settings.toml`, naturally preserving user configuration if a directory removal fails (for example, when locked by a Windows working directory).

### Component manifests and path safety

`component` supports `stdx` across `lts`, `sts`, `nightly`, and `cjcj`, and offline HTML documentation (`docs`, `stdx-docs`) across `lts`, `sts`, and `nightly`. Before modifying files, `component` validates owned roots, per-component file manifests, and parent symlinks. Shared mdBook assets claimed by another installed documentation component are retained during single-component removal; removing a linked `stdx` or linked custom SDK unlinks the symlink or Windows junction without traversing into user-owned directories. All archive extraction and tree operations in `dist` and `fsops` reject paths or links escaping owned directories.

## Channels, active toolchains, and runtime environment

`toolchain` defines supported channels (`lts`, `sts`, `nightly`, `cjcj`) through a declarative `ChannelSpec` table specifying each channel's split manifest filename, minimum supported version (`>= 0.0.2` for `cjcj`), bare-version lookup participation (`lts`, `sts`, `nightly` only—`cjcj` is strictly isolated from bare version selectors), checksum requirement, and history compatibility policy.

`toolchain.SelectActive` evaluates explicit CLI selections (`+name`, `--toolchain`), `CJV_TOOLCHAIN`, upward per-directory overrides and `cangjie-sdk.toml` files, and the global default. `run` and `exec` share `resolve.ActiveRuntime` and `proxy.RunCmd`; `which` and `envsetup` inspect installed toolchains without auto-installing.

`env` derives runtime paths from the installed SDK layout—including `runtime/lib/<platform>`, `tools/lib`, `lib/<backend>` on Unix, and bundled `third_party/llvm` and `third_party/python` runtime library/DLL directories shipped by `cjcj` and official SDKs—merging them with `stdx` paths into an explicit base environment. On Unix, tool proxies replace the current process via `execve`; on Windows—and for `cjv run` and `cjv exec`—`proxy.RunCmd` manages child execution, exit codes, and signal forwarding.

## Distribution, settings, and self-management

`dist.Source` lazily loads and caches `versions.json` for `lts`/`sts` alongside split `nightly.json` and `cjcj.json` manifests (falling back to `versions.json` channel entries when split files are absent, filtering `cjcj` to `>= 0.0.2`, and accepting both `mac-*` and `darwin-*` `stdx` platform keys on macOS). Retryable HTTP statuses (`408`, `429`, `5xx`) use a cancellable backoff loop, and SHA-256-verified downloads resume across invocations and populate `<CJV_HOME>/cache/`.

`config.SettingsFile` tracks keys explicitly defined in the user's `settings.toml` (`toml.MetaData.IsDefined`) under `settings.toml.lock` so `Update` writes only user-modified fields while unset fields continue inheriting from system fallback settings.

`selfupdate` unifies binary self-management and shell reachability: `Ensure` manages `<CJV_HOME>/bin/cjv`, proxy tool links, shell `env` scripts, and persistent `PATH` configuration; `Check` and `UpdateManaged` handle GitHub (default) and GitCode (`-tags=mirror`) release updates via a streaming `.new`/`.old` executable swap; and `UninstallHome` safely removes `<CJV_HOME>` (using a retired sibling directory and detached cleanup helper when running from the managed executable on Windows).
