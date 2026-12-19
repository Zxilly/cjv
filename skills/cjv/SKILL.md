---
name: cjv
description: "Use cjv to install, select, and troubleshoot Cangjie SDK toolchains, including cangjie-sdk.toml, components, targets, and runtime setup."
---

# cjv

Help users operate cjv and choose commands appropriate to their shell and
requested outcome. Match the user's language.

## Work from current state

- For an existing setup, start with the relevant subset of `cjv --version`,
  `cjv show active`, `cjv toolchain list`, and `cjv show home`.
- Use `cjv doctor --json` for read-only diagnostics and suggested repairs.
  Preview an update with `cjv update --dry-run --json` before explaining its impact.
- Treat the installed `cjv <command> --help` as authoritative. Use the
  [Chinese](https://cjv.zxilly.com/book/user-guide/zh-CN/) or
  [English](https://cjv.zxilly.com/book/user-guide/en/) manual for more detail.
- Match action to authorization: use read-only inspection for explanation and
  diagnosis, and make persistent changes when the user requests them.

## Preserve these semantics

- Use `cjv exec [+toolchain] ...` for commands or compiled programs in the SDK
  runtime environment; `cjv run <toolchain> ...` retains an explicit positional
  toolchain syntax. Both follow `auto_install`. `run --install` opts in and
  conflicts with `--no-auto-install`. `which` and `envsetup` never install SDKs,
  targets, or components. Use `envsetup` when the current shell needs that runtime.
- Automatic selection first honors `CJV_TOOLCHAIN`, then walks upward from the
  current directory considering overrides and `cangjie-sdk.toml`, then falls
  back to `cjv default`. At one directory an override wins, but a nearer project
  file wins over a farther ancestor override.
- A found `cangjie-sdk.toml` is not merged with parent files and must have a
  non-empty `[toolchain].channel` or an absolute `[toolchain].path`, never both.
  A path selects an external SDK and ignores component/target auto-install.
  Use `cjv pin <channel>` to write a concrete release while retaining existing
  component and target declarations; it prefers the installed channel release
  and does not install an SDK. `cjv pin --check` validates the current project's
  pin without writing or using the network. Use `lts`, `sts`, `nightly`, or `cjcj`
  only when tracking a channel is wanted.
- `cjcj` (`cjcj-dev/cjcj` self-hosted Cangjie distribution with generational ZGC
  and LLVM 15) supports releases `>= 0.0.2` only (`cjcj`, `cjcj-0.0.2`, `cjcj-0.0`).
  It always requires an explicit `cjcj` prefix (bare versions like `0.0.2` or `1.0.5`
  never match `cjcj`), supports the `stdx` component and cross targets such as
  `android`, `ohos`, `ios`, and `wasm`, and ships `cjcompat` and `cjhead` in addition
  to standard SDK proxy tools.
- `components` and `targets` in that file apply only when it selected the active
  toolchain. Targets extend the host SDK and use suffixes such as `ohos`, `android`,
  `ios`, or `wasm` rather than full platform tuples.
- `cjv toolchain link` references an existing SDK directory and preserves it.
  Use `cjv toolchain import` for archives or URLs; imported copies are managed
  by cjv and removed when that toolchain is removed. Legacy archive/URL link
  syntax remains accepted but is deprecated.

- Install/update/uninstall accept multiple names. A leading global `+name`
  selects the SDK for management commands; explicit `--toolchain` wins.
  `which --toolchain` and `target list/add/remove` follow this selection.
- `default` installs a missing official SDK before saving the selection unless
  `--no-auto-install` is supplied.
  `check` queries SDK and cjv releases without installing updates.
- Install/update `--allow-missing` permits skipping and removing unavailable
  components or targets. `install` keeps the current release by default; use
  `update` to advance it. Use `install --reinstall` to repair the same SDK while
  retaining selected components and targets. Nightly searches published history without downgrading
  unless `--allow-downgrade` is set. Hosts and tracking targets update together.
  Use `component add --reinstall`, `component link --replace`, and `toolchain import --replace` for
  their respective replacement operations. Legacy `--force` remains accepted.
- Use `component --target <suffix>` for an installed matching cross SDK.
  Global `--quiet/-q` hides progress and `--verbose` enables debug logging;
  `component list --names-only` prints only names regardless of flag position.
  honor an existing `CJV_LOG` value. Version selectors support minor patches,
  dated nightly, and host suffixes only when the manifest publishes them.
- For CI isolation, use both an absolute `CJV_HOME` and `--config <file>` or
  `CJV_CONFIG_FILE`; the data directory alone does not isolate user settings.
  `CJV_FALLBACK_SETTINGS` independently selects administrator fallback settings.
- `--offline` uses existing metadata and verified archives from the same source;
  inspect availability with `cjv cache list --json`. `--no-auto-install` prevents
  implicit installation. Neither flag restricts networking by child programs.
- Inspect saved updates with `cjv toolchain history list <channel>`. Rollback restores
  a verified complete toolchain group; use `cjv toolchain rollback <channel> [snapshot]`
  when requested. History cleanup is separate from cache cleanup.

## Protect and verify state

- `cjv init` and first installation may change `PATH`; mention when a new shell
  or a no-modify option is needed. Redact proxy credentials.
- Before `cjv uninstall`, report that its managed components and docs are also
  removed. Noninteractive and JSON uninstall require explicit `--yes`, including
  `self uninstall`, which removes cjv and all managed SDK data.
- Verify selection with `cjv show active`, resolution with `cjv which cjc`, and
  the SDK with `cjc --version` or `cjv run <toolchain> cjc --version`.
- Prefer `--json` for automation where supported. `run`, `exec`, and `init`
  emit their native output and reject JSON mode; `completion` likewise only
  emits shell code and rejects JSON mode. Summarize persistent changes after execution.
