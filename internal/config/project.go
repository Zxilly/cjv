package config

import (
	"bytes"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/BurntSushi/toml"
	"github.com/Zxilly/cjv/internal/cjverr"
	sdktarget "github.com/Zxilly/cjv/internal/target"
)

const ToolchainFileName = "cangjie-sdk.toml"

type ToolchainFileContent struct {
	Toolchain ToolchainSection `toml:"toolchain"`
}

type ToolchainSection struct {
	Channel    string   `toml:"channel"`
	Path       string   `toml:"path,omitempty"`
	Components []string `toml:"components,omitempty"`
	Targets    []string `toml:"targets,omitempty"`
}

func ParseToolchainFile(path string) (*ToolchainFileContent, error) {
	var tc ToolchainFileContent
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	meta, err := toml.NewDecoder(bytes.NewReader(data)).Decode(&tc)
	if err != nil {
		return nil, err
	}
	if tc.Toolchain.Path != "" {
		if tc.Toolchain.Channel != "" {
			return nil, fmt.Errorf("toolchain.channel and toolchain.path are mutually exclusive")
		}
		if !filepath.IsAbs(tc.Toolchain.Path) {
			return nil, fmt.Errorf("toolchain.path must be absolute")
		}
	}
	for _, key := range meta.Undecoded() {
		slog.Warn("unrecognized key in toolchain file", "path", path, "key", key)
	}
	return &tc, nil
}

// NormalizePath returns a canonical absolute path for consistent comparison.
// On Windows, this uppercases the volume letter to avoid case mismatches.
func NormalizePath(p string) string {
	abs, err := filepath.Abs(p)
	if err != nil {
		slog.Warn("failed to resolve absolute path, using original", "path", p, "error", err)
		return p
	}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		abs = resolved
	}
	if runtime.GOOS == "windows" && len(abs) >= 2 && abs[1] == ':' {
		abs = strings.ToUpper(abs[:1]) + abs[1:]
	}
	return filepath.Clean(abs)
}

type OverrideSource int

const (
	SourceUnknown       OverrideSource = iota
	SourceEnv                          // CJV_TOOLCHAIN env var
	SourceOverride                     // directory override
	SourceToolchainFile                // cangjie-sdk.toml
	SourceDefault                      // default toolchain
)

func (s OverrideSource) String() string {
	switch s {
	case SourceEnv:
		return "environment (CJV_TOOLCHAIN)"
	case SourceOverride:
		return "directory override"
	case SourceToolchainFile:
		return "cangjie-sdk.toml"
	case SourceDefault:
		return "default toolchain"
	default:
		return "unknown"
	}
}

type ToolchainConfig struct {
	Name       string
	Source     OverrideSource
	Targets    []string
	Components []string
}

// ResolveToolchain resolves the active toolchain by priority chain.
func ResolveToolchain(settings *Settings, cwd string) (string, OverrideSource, error) {
	resolved, err := ResolveToolchainConfig(settings, cwd)
	if err != nil {
		return "", SourceUnknown, err
	}
	return resolved.Name, resolved.Source, nil
}

// ResolveToolchainConfig resolves the active toolchain and any additive targets
// and components from cangjie-sdk.toml.
func ResolveToolchainConfig(settings *Settings, cwd string) (ToolchainConfig, error) {
	if env := os.Getenv(EnvToolchain); env != "" {
		return ToolchainConfig{Name: env, Source: SourceEnv}, nil
	}

	dir := NormalizePath(cwd)
	for {
		if tc, ok := settings.Overrides[dir]; ok {
			return ToolchainConfig{Name: tc, Source: SourceOverride}, nil
		}

		candidate := filepath.Join(dir, ToolchainFileName)
		tc, parseErr := ParseToolchainFile(candidate)
		if parseErr != nil && !errors.Is(parseErr, os.ErrNotExist) {
			return ToolchainConfig{}, fmt.Errorf("failed to parse %s: %w", candidate, parseErr)
		}
		if parseErr == nil {
			if tc.Toolchain.Path != "" {
				return ToolchainConfig{Name: filepath.Clean(tc.Toolchain.Path), Source: SourceToolchainFile}, nil
			}
			if tc.Toolchain.Channel != "" {
				targets, err := sdktarget.NormalizeList(tc.Toolchain.Targets)
				if err != nil {
					return ToolchainConfig{}, fmt.Errorf("%s: %w", candidate, err)
				}
				return ToolchainConfig{
					Name:       tc.Toolchain.Channel,
					Source:     SourceToolchainFile,
					Targets:    targets,
					Components: tc.Toolchain.Components,
				}, nil
			}
			return ToolchainConfig{}, fmt.Errorf("%s: toolchain.channel is empty; please specify a channel (e.g. lts, sts, nightly, cjcj)", candidate)
		}

		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}

	if settings.DefaultToolchain != "" {
		return ToolchainConfig{Name: settings.DefaultToolchain, Source: SourceDefault}, nil
	}

	return ToolchainConfig{}, &cjverr.NoToolchainConfiguredError{}
}
