package lifecycle

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/Zxilly/cjv/internal/cjverr"
	"github.com/Zxilly/cjv/internal/component"
	"github.com/Zxilly/cjv/internal/config"
	"github.com/Zxilly/cjv/internal/dist"
	"github.com/Zxilly/cjv/internal/fsops"
	"github.com/Zxilly/cjv/internal/progress"
	"github.com/Zxilly/cjv/internal/toolchain"
)

// ComponentRemoval records successful removals even when other components fail.
type ComponentRemoval struct {
	Removed []component.Name
}

// RemoveComponents stages and swaps component removals atomically, falling back
// to per-component staged removal if one manifest in a multi-component batch fails.
func RemoveComponents(ctx context.Context, identity string, names []component.Name, opts Options) (*ComponentRemoval, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	lock, roots, err := lockComponentRoots(ctx, identity)
	if err != nil {
		return nil, err
	}
	defer lock.Close() //nolint:errcheck
	home, err := config.Home()
	if err != nil {
		return nil, err
	}

	result := &ComponentRemoval{}
	var errs []error
	var selected []component.Name
	for _, name := range names {
		if !component.IsInstalled(roots.TcDir, name) {
			errs = append(errs, &cjverr.ComponentNotInstalledError{Toolchain: identity, Component: string(name)})
			continue
		}
		if !slices.Contains(selected, name) {
			opts.emit(progress.Event{Kind: progress.RemovingComponent, Component: string(name)})
			selected = append(selected, name)
		}
	}
	if len(selected) == 0 {
		return result, errors.Join(errs...)
	}

	if err := publishComponentChanges(ctx, home, identity, component.Roots{}, nil, selected, false); err == nil {
		result.Removed = append(result.Removed, selected...)
		return result, errors.Join(errs...)
	} else if len(selected) == 1 {
		errs = append(errs, err)
		return result, errors.Join(errs...)
	}

	for _, name := range selected {
		if err := publishComponentChanges(ctx, home, identity, component.Roots{}, nil, []component.Name{name}, false); err != nil {
			errs = append(errs, err)
			continue
		}
		result.Removed = append(result.Removed, name)
	}
	return result, errors.Join(errs...)
}

// LinkComponent attaches a user-owned source to an installed SDK while holding
// the home mutation lock.
func LinkComponent(ctx context.Context, identity string, name component.Name, source string, force bool, opts Options) (string, error) {
	lock, roots, err := lockComponentRoots(ctx, identity)
	if err != nil {
		return "", err
	}
	defer lock.Close() //nolint:errcheck
	opts.emit(progress.Event{Kind: progress.InstallingComponent, Component: string(name)})
	return component.Link(roots, name, source, force)
}

func lockComponentRoots(ctx context.Context, identity string) (*toolchain.HomeLock, component.Roots, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if _, err := toolchain.ParseToolchainName(identity); err != nil {
		return nil, component.Roots{}, err
	}
	lock, err := toolchain.LockHome(ctx)
	if err != nil {
		return nil, component.Roots{}, err
	}
	if err := lock.Recover(); err != nil {
		_ = lock.Close()
		return nil, component.Roots{}, err
	}
	roots, err := component.RootsFor(identity)
	if err != nil {
		_ = lock.Close()
		return nil, component.Roots{}, err
	}
	return lock, roots, nil
}

// InstallComponentsForToolchain backs the proxy auto_install path: it resolves
// tcInput to an already-installed toolchain and installs missing components.
func InstallComponentsForToolchain(ctx context.Context, tcInput string, components []string, opts Options) error {
	if len(components) == 0 {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := toolchain.RecoverHomeContext(ctx); err != nil {
		return err
	}
	name, err := toolchain.ParseToolchainName(tcInput)
	if err != nil {
		return err
	}
	installedDir, err := toolchain.FindInstalled(name)
	if err != nil {
		return err
	}
	return InstallComponents(ctx, filepath.Base(installedDir), components, false, opts)
}

// InstallComponents installs components into the installed toolchain named
// resolvedName.
func InstallComponents(ctx context.Context, resolvedName string, components []string, force bool, opts Options) error {
	resolvedTC, err := toolchain.ParseToolchainName(resolvedName)
	if err != nil {
		return err
	}
	if resolvedTC.IsCustom() {
		return &cjverr.ComponentRequiresHostError{Component: strings.Join(components, ", ")}
	}
	d, err := OpenDistribution(opts)
	if err != nil {
		return err
	}
	return installComponents(ctx, d, resolvedName, components, force, opts)
}

func installComponents(ctx context.Context, d *Distribution, resolvedName string, components []string, force bool, opts Options) error {
	if ctx == nil {
		ctx = context.Background()
	}
	parsed, err := component.NormalizeList(components)
	if err != nil {
		return err
	}
	home, err := config.Home()
	if err != nil {
		return err
	}
	downloadsDir, err := config.DownloadsDir()
	if err != nil {
		return err
	}
	preparation, err := dist.BeginPreparation(ctx, downloadsDir)
	if err != nil {
		return err
	}
	defer preparation.Close() //nolint:errcheck

	lock, err := toolchain.LockHome(ctx)
	if err != nil {
		return err
	}
	defer func() {
		if lock != nil {
			_ = lock.Close()
		}
	}()
	if err := lock.Recover(); err != nil {
		return err
	}
	if err := lock.MigrateLegacy(); err != nil {
		return err
	}
	snapshot, err := readInstallationSnapshot(resolvedName)
	if err != nil {
		return err
	}
	if snapshot.record == nil {
		return os.ErrNotExist
	}
	roots := snapshot.roots
	resolvedTC, err := toolchain.ParseToolchainName(snapshot.record.Release)
	if err != nil {
		return err
	}
	if resolvedTC.IsCustom() {
		return &cjverr.ComponentRequiresHostError{Component: strings.Join(components, ", ")}
	}
	tuple := snapshot.record.Tuple
	if tuple == "" {
		tuple = resolvedTC.Target
	}
	if tuple == "" {
		tuple = d.HostTuple
	}
	if err := snapshot.captureMetadata(); err != nil {
		return err
	}
	var selected []component.Name
	for _, c := range parsed {
		if !force && component.IsInstalled(roots.TcDir, c) {
			opts.emit(progress.Event{Kind: progress.ComponentAlreadyInstalled, Toolchain: resolvedName, Component: string(c)})
		} else {
			selected = append(selected, c)
		}
	}
	if len(selected) == 0 {
		return nil
	}
	if err := lock.Close(); err != nil {
		return err
	}
	lock = nil

	stage, err := preparation.TempDir(".cjv-components-*")
	if err != nil {
		return err
	}
	prepared := component.Roots{
		TcDir:   filepath.Join(stage, "sdk"),
		DocsDir: filepath.Join(stage, "docs"),
		StdxDir: filepath.Join(stage, "stdx"),
	}
	for _, c := range selected {
		d.note()
		if err := component.PrepareFromSource(ctx, prepared, resolvedTC, c, tuple, false, d.Source, preparation, opts.sink()); err != nil {
			return err
		}
	}

	lock, err = toolchain.LockHome(ctx)
	if err != nil {
		return err
	}
	if err := lock.Recover(); err != nil {
		return err
	}
	if !snapshot.matches() {
		return fmt.Errorf("toolchain %s changed during component installation; retry", resolvedName)
	}
	if err := publishComponentBatch(ctx, home, resolvedName, prepared, selected, force, opts); err != nil {
		return err
	}
	preparation.Complete()
	return nil
}

func publishComponentBatch(ctx context.Context, home, identity string, prepared component.Roots, names []component.Name, force bool, opts Options) error {
	if err := publishComponentChanges(ctx, home, identity, prepared, names, nil, force); err != nil {
		return err
	}
	for _, name := range names {
		opts.emit(progress.Event{Kind: progress.ComponentInstalled, Toolchain: identity, Component: string(name)})
	}
	return nil
}

func publishComponentChanges(ctx context.Context, home, identity string, prepared component.Roots, added, removed []component.Name, force bool) error {
	if err := checkManagedParents(home); err != nil {
		return err
	}
	roots, err := component.RootsFor(identity)
	if err != nil {
		return err
	}
	staging := component.Roots{
		TcDir:   config.StagingDir(roots.TcDir),
		DocsDir: config.StagingDir(roots.DocsDir),
		StdxDir: config.StagingDir(roots.StdxDir),
	}
	stageDirs := []string{staging.TcDir, staging.DocsDir, staging.StdxDir}
	defer func() {
		for _, dir := range stageDirs {
			_ = fsops.RemoveAllRetry(dir)
		}
	}()
	for _, dir := range stageDirs {
		if err := fsops.RemoveAllRetry(dir); err != nil {
			return err
		}
	}
	if err := component.StagePreparedChanges(roots, prepared, staging, added, removed, force); err != nil {
		return err
	}
	allNames := append(slices.Clone(added), removed...)
	changes, err := componentRootChanges(staging, roots, allNames)
	if err != nil {
		return err
	}
	for i := range changes {
		if changes[i].source != "" {
			if _, err := os.Lstat(changes[i].source); errors.Is(err, os.ErrNotExist) {
				changes[i].source = ""
			} else if err != nil {
				return err
			}
		}
	}
	if err := swapRoots(ctx, changes, false, nil, nil); err != nil {
		return err
	}
	if len(removed) > 0 {
		_ = os.Remove(roots.DocsDir) //nolint:errcheck // non-empty docs root stays
		_ = os.Remove(roots.StdxDir) //nolint:errcheck // non-empty stdx root stays
	}
	return nil
}

func componentRootChanges(staging, roots component.Roots, names []component.Name) ([]rootChange, error) {
	var changes []rootChange
	for _, name := range names {
		spec, err := component.SpecFor(name)
		if err != nil {
			return nil, err
		}
		change := rootChange{spec.InstallRoot(staging), spec.InstallRoot(roots)}
		if !slices.Contains(changes, change) {
			changes = append(changes, change)
		}
	}
	changes = append(changes, rootChange{
		filepath.Join(staging.TcDir, component.MetaDir),
		filepath.Join(roots.TcDir, component.MetaDir),
	})
	return changes, nil
}

func prepareGroupComponents(preparation *dist.Preparation, member *preparedGroupMember, roots component.Roots) ([]rootChange, error) {
	if err := validateInstallation(roots.TcDir, member.release.Tuple); err != nil {
		return nil, err
	}
	base, err := preparation.TempDir(".cjv-component-group-*")
	if err != nil {
		return nil, err
	}
	staging := component.Roots{
		TcDir:   filepath.Join(base, "sdk"),
		DocsDir: filepath.Join(base, "docs"),
		StdxDir: filepath.Join(base, "stdx"),
	}
	var added, removed []component.Name
	for _, intent := range member.intents {
		if !slices.Contains(member.installed.intents, intent) {
			added = append(added, intent.Name)
		}
	}
	for _, intent := range member.installed.intents {
		if !slices.Contains(member.intents, intent) {
			removed = append(removed, intent.Name)
		}
	}
	if err := component.StagePreparedChanges(roots, member.prepared, staging, added, removed, false); err != nil {
		return nil, err
	}
	record := toolchain.Installation{
		Release: member.release.Name,
		Tuple:   member.release.Tuple,
		SHA256:  member.release.SHA256,
	}
	if err := toolchain.WriteInstallation(staging.TcDir, record); err != nil {
		return nil, err
	}
	changes, err := componentRootChanges(staging, roots, append(added, removed...))
	if err != nil {
		return nil, err
	}
	return append(changes, rootChange{
		preparedRecordPath(staging.TcDir),
		preparedRecordPath(roots.TcDir),
	}), nil
}
