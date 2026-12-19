package selfupdate

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/Zxilly/cjv/internal/config"
	"github.com/Zxilly/cjv/internal/fsops"
	"github.com/Zxilly/cjv/internal/i18n"
	"github.com/Zxilly/cjv/internal/sdktools"
)

const (
	markerStart = "# cjv (managed by cjv, do not edit)"
	markerEnd   = "# cjv end"
)

// Policy selects how far Ensure goes when making cjv reachable from the shell.
// The zero value establishes a missing managed binary and the proxy links.
type Policy struct {
	ManagedLockHeld    bool
	ForceManagedBinary bool
	EnvScripts         bool
	ConfigurePath      bool
}

// Ensure establishes the managed binary and proxy links under CJV_HOME/bin,
// then writes env scripts and persistent PATH entries when policy requests them.
func Ensure(ctx context.Context, policy Policy) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if !policy.ManagedLockHeld {
		lock, err := LockManaged(ctx)
		if err != nil {
			return err
		}
		defer lock.Close() //nolint:errcheck
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	CleanupOldBinaries()
	if policy.ForceManagedBinary {
		if _, err := ForceUpdateManagedExecutable(); err != nil {
			return err
		}
	} else if _, err := EnsureManagedExecutable(); err != nil {
		return err
	}
	if err := sdktools.CreateAllProxyLinks(); err != nil {
		return err
	}
	if policy.EnvScripts {
		if err := writeHomeEnvScripts(); err != nil {
			slog.Warn("failed to write env scripts", "error", err)
		}
	}
	if policy.ConfigurePath {
		ConfigurePath()
	}
	return nil
}

// ConfigurePath adds CJV_HOME/bin to the user's persistent PATH (Windows
// registry HKCU\Environment\Path, or POSIX/fish shell profile marker blocks).
// CJV_NO_PATH_SETUP=1 skips modification.
func ConfigurePath() {
	if os.Getenv(config.EnvNoPathSetup) == "1" {
		return
	}

	binDir, err := config.BinDir()
	if err != nil {
		return
	}

	var pathErr error
	if runtime.GOOS == "windows" {
		if err := addPathToWindowsRegistry(binDir); err != nil {
			slog.Warn("failed to add PATH to Windows registry", "error", err)
			pathErr = err
		}
	} else {
		posix, fish := ShellConfigPaths()
		for _, rc := range posix {
			if err := addPathToShellConfig(rc, binDir); err != nil {
				slog.Warn("failed to add PATH to shell config", "file", rc, "error", err)
				pathErr = err
			}
		}
		if fish != "" {
			if err := addPathToFishConfig(fish, binDir); err != nil {
				slog.Warn("failed to add PATH to fish config", "file", fish, "error", err)
				pathErr = err
			}
		}
	}

	if pathErr != nil {
		fmt.Fprintf(os.Stderr, "\n%s\n", i18n.T("PathConfigWarning", i18n.MsgData{"BinDir": binDir}))
	}
}

// RemovePath undoes ConfigurePath: it drops cjv marker blocks from shell
// profiles on Unix, or CJV_HOME/bin from the Windows registry PATH.
func RemovePath() {
	if runtime.GOOS != "windows" {
		posix, fish := ShellConfigPaths()
		for _, rc := range posix {
			if err := removePathFromShellConfig(rc); err != nil {
				slog.Warn("failed to clean PATH from shell config", "path", rc, "error", err)
			}
		}
		if fish != "" {
			if err := removePathFromShellConfig(fish); err != nil {
				slog.Warn("failed to clean PATH from shell config", "path", fish, "error", err)
			}
		}
		return
	}

	binDir, err := config.BinDir()
	if err != nil {
		slog.Warn("failed to determine bin directory", "error", err)
	} else if err := removePathFromWindowsRegistry(binDir); err != nil {
		slog.Warn("failed to clean PATH from registry", "error", err)
	}
}

// ShellConfigPaths returns the POSIX shell profile files and optional fish
// config file path (empty when ~/.config/fish does not exist).
func ShellConfigPaths() (posix []string, fish string) {
	homeDir, err := os.UserHomeDir()
	if err != nil {
		return nil, ""
	}
	for _, rc := range []string{".profile", ".bashrc", ".zshrc", ".zprofile", ".mkshrc"} {
		posix = append(posix, filepath.Join(homeDir, rc))
	}
	fishDir := filepath.Join(homeDir, ".config", "fish")
	if _, err := os.Stat(fishDir); err == nil {
		fish = filepath.Join(fishDir, "config.fish")
	}
	return posix, fish
}

func writeHomeEnvScripts() error {
	home, err := config.Home()
	if err != nil {
		return err
	}
	binDir, err := config.BinDir()
	if err != nil {
		return err
	}
	return writeEnvScripts(home, binDir)
}

func writeEnvScripts(homeDir, binDir string) error {
	if runtime.GOOS == "windows" {
		if err := writePowerShellEnvScript(filepath.Join(homeDir, "env.ps1")); err != nil {
			return err
		}
		return writeBatEnvScript(filepath.Join(homeDir, "env.bat"))
	}
	return writePosixEnvScript(filepath.Join(homeDir, "env"), binDir)
}

func posixDoubleQuote(value string) string {
	escaped := strings.ReplaceAll(value, `\`, `\\`)
	escaped = strings.ReplaceAll(escaped, `"`, `\"`)
	escaped = strings.ReplaceAll(escaped, `$`, `\$`)
	escaped = strings.ReplaceAll(escaped, "`", "\\`")
	return `"` + escaped + `"`
}

func writePosixEnvScript(path, binDir string) error {
	quotedBinDir := posixDoubleQuote(binDir)
	content := fmt.Sprintf(`#!/bin/sh
# cjv shell setup (managed by cjv, do not edit)
case ":${PATH}:" in
    *:%s:*)
        ;;
    *)
        export PATH=%s:"$PATH"
        ;;
esac
`, quotedBinDir, quotedBinDir)
	return fsops.WriteFileAtomic(path, []byte(content), 0o644)
}

// writePowerShellEnvScript derives bin from $PSScriptRoot so the file stays pure
// ASCII (safe under legacy non-UTF-8 PowerShell 5.1 code pages on CJK usernames).
func writePowerShellEnvScript(path string) error {
	const content = `# cjv shell setup (managed by cjv, do not edit)
$cjvBin = Join-Path $PSScriptRoot 'bin'
if (-not ($env:PATH -split [IO.Path]::PathSeparator | Where-Object { $_ -eq $cjvBin })) {
    $env:PATH = "$cjvBin$([IO.Path]::PathSeparator)$env:PATH"
}
`
	return fsops.WriteFileAtomic(path, []byte(content), 0o644)
}

// writeBatEnvScript derives bin from %~dp0 so the file stays pure ASCII.
func writeBatEnvScript(path string) error {
	const content = `@echo off
rem cjv shell setup (managed by cjv, do not edit)
set "cjvBin=%~dp0bin"
set "cjvFound="
for %%P in ("%PATH:;=" "%") do (
    if /I "%%~P"=="%cjvBin%" set "cjvFound=1"
)
if not defined cjvFound (
    set "PATH=%cjvBin%;%PATH%"
)
`
	return fsops.WriteFileAtomic(path, []byte(content), 0o644)
}

func filePermOrDefault(path string, fallback os.FileMode) os.FileMode {
	info, err := os.Stat(path)
	if err != nil {
		return fallback
	}
	return info.Mode().Perm()
}

func addBlockToShellConfig(configPath, block string) error {
	content, err := os.ReadFile(configPath)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	str := string(content)
	perm := filePermOrDefault(configPath, 0o644)
	if startIdx := strings.Index(str, markerStart); startIdx != -1 {
		relEnd := strings.Index(str[startIdx:], markerEnd)
		if relEnd == -1 {
			return fmt.Errorf("cjv block in %s has start marker but is missing end marker; please remove it manually", configPath)
		}
		endIdx := startIdx + relEnd + len(markerEnd)
		if endIdx < len(str) && str[endIdx] == '\n' {
			endIdx++
		}
		replacement := strings.TrimPrefix(block, "\n")
		updated := str[:startIdx] + replacement + str[endIdx:]
		if updated == str {
			return nil
		}
		return fsops.WriteFileAtomic(configPath, []byte(updated), perm)
	}
	return fsops.WriteFileAtomic(configPath, []byte(str+block), perm)
}

func addPathToShellConfig(configPath, binDir string) error {
	block := fmt.Sprintf("\n%s\nexport PATH='%s':\"$PATH\"\n%s\n", markerStart, strings.ReplaceAll(binDir, "'", "'\\''"), markerEnd)
	return addBlockToShellConfig(configPath, block)
}

func addPathToFishConfig(configPath, binDir string) error {
	block := fmt.Sprintf("\n%s\nfish_add_path -g '%s'\n%s\n", markerStart, strings.ReplaceAll(binDir, "'", "\\'"), markerEnd)
	return addBlockToShellConfig(configPath, block)
}

func removePathFromShellConfig(configPath string) error {
	content, err := os.ReadFile(configPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}

	str := string(content)
	changed := false
	for {
		startIdx := strings.Index(str, markerStart)
		if startIdx == -1 {
			break
		}
		endIdx := strings.Index(str[startIdx:], markerEnd)
		if endIdx == -1 {
			return fmt.Errorf("cjv block in %s has start marker but is missing end marker; please remove it manually", configPath)
		}
		endIdx = startIdx + endIdx + len(markerEnd)
		if startIdx > 0 && str[startIdx-1] == '\n' {
			startIdx--
		}
		if endIdx < len(str) && str[endIdx] == '\n' {
			endIdx++
		}
		str = str[:startIdx] + str[endIdx:]
		changed = true
	}

	if !changed {
		return nil
	}
	perm := filePermOrDefault(configPath, 0o644)
	return fsops.WriteFileAtomic(configPath, []byte(str), perm)
}
