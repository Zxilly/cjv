// Package resolve finds the toolchain a command should use and makes it
// ready. Active and ActiveTarget select the active toolchain and, according
// to auto_install, install a project's missing toolchain, targets, and
// components. ActiveRuntime pairs that selection with its env.Runtime.
package resolve

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"github.com/Zxilly/cjv/internal/cjverr"
	"github.com/Zxilly/cjv/internal/component"
	"github.com/Zxilly/cjv/internal/config"
	"github.com/Zxilly/cjv/internal/env"
	"github.com/Zxilly/cjv/internal/lifecycle"
	"github.com/Zxilly/cjv/internal/progress"
	"github.com/Zxilly/cjv/internal/toolchain"
)

// AutoInstallFunc is the test seam for auto-install of host toolchains and targets.
var AutoInstallFunc func(ctx context.Context, input string, targets []string) error

// AutoInstallComponentsFunc is the test seam for missing component installs.
var AutoInstallComponentsFunc func(ctx context.Context, input string, components []string) error

type progressKey struct{}
type autoInstallKey struct{}

// WithAutoInstall overrides automatic preparation for one operation.
func WithAutoInstall(ctx context.Context, enabled bool) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, autoInstallKey{}, enabled)
}

// WithProgress lets CLI callers honor their output policy during automatic
// installation. Proxy callers retain the default stderr-only progress sink.
func WithProgress(ctx context.Context, sink progress.Sink) context.Context {
	return context.WithValue(ctx, progressKey{}, progress.Or(sink))
}

func autoInstallProgress(ctx context.Context) progress.Sink {
	if sink, ok := ctx.Value(progressKey{}).(progress.Sink); ok {
		return sink
	}
	return progress.NewText(os.Stderr, os.Stderr)
}

type ActiveToolchain struct {
	Dir        string
	Name       string
	Source     config.OverrideSource
	Targets    []string
	Components []string
}

// Runtime pairs the active toolchain selection with the environment derived
// from it.
type Runtime struct {
	env.Runtime
	Active ActiveToolchain
}

func Active(ctx context.Context, tcOverride string) (ActiveToolchain, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	_, settings, settingsErr := config.LoadDefaultSettings()
	selected, err := toolchain.SelectActive(settings, settingsErr, tcOverride)
	if err != nil {
		return ActiveToolchain{}, err
	}
	if settingsErr != nil {
		slog.Warn("failed to load settings", "error", settingsErr)
	}

	tcName, source, targets, components := selected.Name, selected.Source, selected.Targets, selected.Components
	sink := autoInstallProgress(ctx)
	autoInstall, err := shouldAutoInstall(ctx, settings)
	if err != nil {
		return ActiveToolchain{}, err
	}

	var install func(context.Context) error
	if autoInstall {
		install = func(ctx context.Context) error {
			err := runAutoInstall(ctx, sink, tcName, func(ctx context.Context) error {
				if AutoInstallFunc != nil {
					return AutoInstallFunc(ctx, tcName, targets)
				}
				return lifecycle.Install(ctx, lifecycle.InstallRequest{Toolchain: tcName, Targets: targets}, lifecycle.Options{Progress: sink})
			})
			if err != nil {
				return &cjverr.ToolchainNotInstalledError{Name: tcName, Cause: err}
			}
			return nil
		}
	}

	tcDir, displayName, err := toolchain.PrepareActive(ctx, tcName, install)
	if err != nil {
		return ActiveToolchain{}, err
	}

	if err := ensureTargets(ctx, displayName, tcDir, settings, targets, sink); err != nil {
		return ActiveToolchain{}, err
	}

	if err := ensureComponents(ctx, displayName, tcDir, settings, components, sink); err != nil {
		return ActiveToolchain{}, err
	}

	return ActiveToolchain{
		Dir:        tcDir,
		Name:       displayName,
		Source:     source,
		Targets:    targets,
		Components: components,
	}, nil
}

// ActiveTarget resolves the installed cross-compilation target SDK for the
// given target suffix, layered on the host toolchain selected by tcOverride.
func ActiveTarget(ctx context.Context, tcOverride, target string) (ActiveToolchain, error) {
	host, err := Active(ctx, tcOverride)
	if err != nil {
		return ActiveToolchain{}, err
	}
	if filepath.IsAbs(host.Name) {
		return ActiveToolchain{}, fmt.Errorf("custom toolchain %s has no published targets", host.Name)
	}

	targets, err := toolchain.ReadHostTargets(host.Dir)
	if err != nil {
		return ActiveToolchain{}, err
	}
	tcDir, _, err := targets.FindTarget(target)
	if err != nil {
		return ActiveToolchain{}, err
	}
	return ActiveToolchain{
		Dir:        tcDir,
		Name:       host.Name,
		Source:     host.Source,
		Targets:    []string{target},
		Components: nil,
	}, nil
}

// ActiveRuntime resolves the active toolchain (installing missing requirements
// according to auto_install) and derives its environment.
func ActiveRuntime(ctx context.Context, tcOverride string) (Runtime, error) {
	active, err := Active(ctx, tcOverride)
	if err != nil {
		return Runtime{}, err
	}
	return runtimeFor(active)
}

// ActiveTargetRuntime is ActiveRuntime for a cross-compilation target.
func ActiveTargetRuntime(ctx context.Context, tcOverride, target string) (Runtime, error) {
	active, err := ActiveTarget(ctx, tcOverride, target)
	if err != nil {
		return Runtime{}, err
	}
	return runtimeFor(active)
}

// ActiveRuntimeEnv resolves the active toolchain from context and builds the
// full environment needed to run compiled Cangjie binaries.
func ActiveRuntimeEnv(ctx context.Context, tcOverride string) ([]string, error) {
	rt, err := ActiveRuntime(ctx, tcOverride)
	if err != nil {
		return nil, err
	}
	return rt.ProxyEnv(os.Environ(), 0), nil
}

func runtimeFor(active ActiveToolchain) (Runtime, error) {
	rt, err := env.RuntimeForToolchain(active.Dir, active.Name)
	if err != nil {
		return Runtime{}, err
	}
	return Runtime{Runtime: rt, Active: active}, nil
}

func shouldAutoInstall(ctx context.Context, settings *config.Settings) (bool, error) {
	if enabled, ok := ctx.Value(autoInstallKey{}).(bool); ok {
		return enabled, nil
	}
	return config.ResolveAutoInstall(settings != nil && settings.AutoInstall)
}

func runAutoInstall(ctx context.Context, sink progress.Sink, subject string, fn func(context.Context) error) error {
	sink.Report(progress.Event{Kind: progress.AutoInstalling, Subject: subject})
	if err := fn(ctx); err != nil {
		sink.Report(progress.Event{Kind: progress.AutoInstallFailed, Subject: subject, Err: err})
		return err
	}
	return nil
}

func ensureTargets(ctx context.Context, tcInput, tcDir string, settings *config.Settings, targets []string, sink progress.Sink) error {
	if len(targets) == 0 {
		return nil
	}

	host, err := toolchain.InstalledRelease(tcDir)
	if err != nil {
		return err
	}
	if host.IsCustom() || host.Channel == toolchain.UnknownChannel || host.Version == "" {
		return nil
	}

	owned, err := toolchain.ReadHostTargets(tcDir)
	if err != nil {
		return err
	}
	var missingTargets []string
	var missingNames []string
	for _, target := range targets {
		if _, _, err := owned.FindTarget(target); err != nil {
			var missing *cjverr.ToolchainNotInstalledError
			if !errors.As(err, &missing) {
				return err
			}
			missingTargets = append(missingTargets, target)
			missingNames = append(missingNames, missing.Name)
		}
	}
	if len(missingTargets) == 0 {
		return nil
	}

	autoInstall, err := shouldAutoInstall(ctx, settings)
	if err != nil {
		return err
	}
	if !autoInstall {
		return &cjverr.ToolchainNotInstalledError{Name: missingNames[0]}
	}

	err = runAutoInstall(ctx, sink, strings.Join(missingNames, ", "), func(ctx context.Context) error {
		if AutoInstallFunc != nil {
			return AutoInstallFunc(ctx, tcInput, missingTargets)
		}
		return lifecycle.InstallTargetsForToolchain(ctx, tcInput, missingTargets, lifecycle.Options{Progress: sink})
	})
	if err != nil {
		return &cjverr.ToolchainNotInstalledError{Name: missingNames[0], Cause: err}
	}

	for _, target := range missingTargets {
		if _, _, err := owned.FindTarget(target); err != nil {
			return err
		}
	}
	return nil
}

func ensureComponents(ctx context.Context, tcInput, tcDir string, settings *config.Settings, components []string, sink progress.Sink) error {
	if len(components) == 0 {
		return nil
	}

	parsedNames, err := component.NormalizeList(components)
	if err != nil {
		return err
	}

	var missingNames []component.Name
	for _, n := range parsedNames {
		if !component.IsInstalled(tcDir, n) {
			missingNames = append(missingNames, n)
		}
	}
	if len(missingNames) == 0 {
		return nil
	}

	asStrings := make([]string, len(missingNames))
	for i, n := range missingNames {
		asStrings[i] = string(n)
	}

	autoInstall, err := shouldAutoInstall(ctx, settings)
	if err != nil {
		return err
	}
	if !autoInstall {
		return &cjverr.ComponentNotInstalledError{
			Toolchain: filepath.Base(tcDir),
			Component: asStrings[0],
		}
	}

	err = runAutoInstall(ctx, sink, strings.Join(asStrings, ", "), func(ctx context.Context) error {
		if AutoInstallComponentsFunc != nil {
			return AutoInstallComponentsFunc(ctx, tcInput, asStrings)
		}
		return lifecycle.InstallComponentsForToolchain(ctx, tcInput, asStrings, lifecycle.Options{Progress: sink})
	})
	if err != nil {
		return &cjverr.ComponentNotInstalledError{
			Toolchain: filepath.Base(tcDir),
			Component: asStrings[0],
			Cause:     err,
		}
	}
	for _, n := range missingNames {
		if !component.IsInstalled(tcDir, n) {
			return &cjverr.ComponentNotInstalledError{
				Toolchain: filepath.Base(tcDir),
				Component: string(n),
			}
		}
	}
	return nil
}
