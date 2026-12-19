package component

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"slices"

	"github.com/Zxilly/cjv/internal/cjverr"
	"github.com/Zxilly/cjv/internal/config"
	"github.com/Zxilly/cjv/internal/dist"
	"github.com/Zxilly/cjv/internal/fsops"
	"github.com/Zxilly/cjv/internal/progress"
	sdktarget "github.com/Zxilly/cjv/internal/target"
	"github.com/Zxilly/cjv/internal/toolchain"
)

// InstallFromSource downloads and unpacks a component for the given toolchain.
func InstallFromSource(ctx context.Context, roots Roots, tc toolchain.ToolchainName, name Name, tuple, downloadsDir string, force bool, source *dist.Source, sink progress.Sink) error {
	preparation, err := dist.BeginPreparation(ctx, downloadsDir)
	if err != nil {
		return err
	}
	defer preparation.Close() //nolint:errcheck
	if err := PrepareFromSource(ctx, roots, tc, name, tuple, force, source, preparation, sink); err != nil {
		return err
	}
	preparation.Complete()
	return nil
}

// PrepareFromSource downloads and installs a component using the caller's Preparation.
func PrepareFromSource(ctx context.Context, roots Roots, tc toolchain.ToolchainName, name Name, tuple string, force bool, source *dist.Source, preparation *dist.Preparation, sink progress.Sink) error {
	sink = progress.Or(sink)
	spec, err := SpecFor(name)
	if err != nil {
		return err
	}
	if !spec.SupportsChannel(tc.Channel) {
		return &cjverr.ComponentNotAvailableForChannelError{
			Component: string(spec.Name),
			Channel:   tc.Channel.String(),
		}
	}
	if !tc.Channel.SupportsVersion(tc.Version) {
		chSpec, _ := tc.Channel.Spec()
		return &cjverr.UnsupportedChannelVersionError{
			Channel:    tc.Channel.String(),
			Version:    tc.Version,
			MinVersion: chSpec.MinVersion,
		}
	}

	alreadyInstalled := IsInstalled(roots.TcDir, name)
	if !force && alreadyInstalled {
		return &cjverr.ComponentAlreadyInstalledError{
			Toolchain: filepath.Base(roots.TcDir),
			Component: string(name),
		}
	}

	platform := ""
	if name == Stdx {
		platform, err = stdxPlatform(tuple)
		if err != nil {
			return err
		}
	}
	asset, err := source.ResolveComponent(ctx, tc.Channel, tc.Version, string(name), platform)
	if err != nil {
		return err
	}
	if parsed, err := url.Parse(asset.URL); err != nil || parsed.Path == "" {
		return fmt.Errorf("invalid component asset URL: %s", asset.URL)
	}

	sink.Report(progress.Event{Kind: progress.FetchingComponent, Toolchain: tc.String(), Component: string(name)})
	archivePath, err := preparation.Download(ctx, asset.URL, asset.SHA256, "", sink)
	if err != nil {
		return err
	}
	sink.Report(progress.Event{Kind: progress.InstallingComponent, Toolchain: tc.String(), Component: string(name)})

	return preparation.RejectArchive(archivePath, stageAndInstall(ctx, roots, spec, name, archivePath, force, alreadyInstalled))
}

// InstallFromArchive installs a component from a local archive file on disk.
func InstallFromArchive(ctx context.Context, roots Roots, name Name, archivePath string, force bool) error {
	spec, err := SpecFor(name)
	if err != nil {
		return err
	}
	alreadyInstalled := IsInstalled(roots.TcDir, name)
	if !force && alreadyInstalled {
		return &cjverr.ComponentAlreadyInstalledError{
			Toolchain: filepath.Base(roots.TcDir),
			Component: string(name),
		}
	}
	return stageAndInstall(ctx, roots, spec, name, archivePath, force, alreadyInstalled)
}

// Link points a linkable component install root at a user-supplied directory
// by creating per-child symlinks (or junctions on Windows).
func Link(roots Roots, name Name, sourcePath string, force bool) (string, error) {
	spec, err := SpecFor(name)
	if err != nil {
		return "", err
	}
	if !spec.Linkable {
		return "", &cjverr.ComponentLinkNotSupportedError{Component: string(name)}
	}

	absSource, err := filepath.Abs(sourcePath)
	if err != nil {
		return "", &cjverr.ComponentLinkInvalidPathError{Reason: err.Error()}
	}
	if err := validateLinkSource(absSource, spec.LinkChildren); err != nil {
		return "", err
	}

	alreadyInstalled := IsInstalled(roots.TcDir, name)
	if !force && alreadyInstalled {
		return "", &cjverr.ComponentAlreadyInstalledError{
			Toolchain: filepath.Base(roots.TcDir),
			Component: string(name),
		}
	}

	err = replaceComponent(roots, spec, name, force && alreadyInstalled, spec.LinkChildren, "", func(stageDest string) error {
		if err := os.MkdirAll(stageDest, 0o755); err != nil {
			return err
		}
		for _, rel := range spec.LinkChildren {
			target := filepath.Join(absSource, rel)
			linkPath := filepath.Join(stageDest, rel)
			if _, lerr := os.Lstat(linkPath); lerr == nil {
				if rerr := os.RemoveAll(linkPath); rerr != nil {
					return fmt.Errorf("remove existing %s: %w", linkPath, rerr)
				}
			}
			if err := fsops.SymlinkOrJunction(target, linkPath); err != nil {
				return fmt.Errorf("create link %s -> %s: %w", linkPath, target, err)
			}
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	return absSource, nil
}

func validateLinkSource(absSource string, children []string) error {
	info, err := os.Stat(absSource)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return &cjverr.ComponentLinkInvalidPathError{Reason: fmt.Sprintf("path does not exist: %s", absSource)}
		}
		return err
	}
	if !info.IsDir() {
		return &cjverr.ComponentLinkInvalidPathError{Reason: fmt.Sprintf("not a directory: %s", absSource)}
	}
	for _, sub := range children {
		subPath := filepath.Join(absSource, sub)
		subInfo, err := os.Stat(subPath)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return &cjverr.ComponentLinkInvalidPathError{Reason: fmt.Sprintf("missing required subdir %q under %s", sub, absSource)}
			}
			return err
		}
		if !subInfo.IsDir() {
			return &cjverr.ComponentLinkInvalidPathError{Reason: fmt.Sprintf("%q is not a directory under %s", sub, absSource)}
		}
	}
	return nil
}

func stageAndInstall(ctx context.Context, roots Roots, spec Spec, name Name, archivePath string, force, alreadyInstalled bool) error {
	if err := checkEditRoots(roots, []Name{name}); err != nil {
		return err
	}
	destDir := spec.InstallRoot(roots)
	if err := os.MkdirAll(filepath.Dir(destDir), 0o755); err != nil {
		return err
	}
	extractDir, err := os.MkdirTemp(filepath.Dir(destDir), ".cjv-extract-*"+config.StagingSuffix)
	if err != nil {
		return err
	}
	defer fsops.RemoveAllRetry(extractDir) //nolint:errcheck

	paths, err := dist.ExtractFlattened(ctx, archivePath, extractDir, spec.StripTopLevel)
	if err != nil {
		return err
	}
	if len(paths) == 0 {
		return fmt.Errorf("component %q archive contained no files", name)
	}

	return replaceComponent(roots, spec, name, force && alreadyInstalled, paths, extractDir, func(stageDest string) error {
		_, err := fsops.MoveTree(extractDir, stageDest)
		return err
	})
}

// replaceComponent builds the updated component root and metadata inside sibling
// staging directories and swaps them atomically into place, leaving live roots
// completely untouched if extraction, merge, or index writing fails.
func replaceComponent(roots Roots, spec Spec, name Name, replaceExisting bool, paths []string, mergeSource string, place func(stageDest string) error) error {
	if err := checkReplacement(roots, name, replaceExisting, mergeSource); err != nil {
		return err
	}
	destDir := spec.InstallRoot(roots)
	if err := os.MkdirAll(filepath.Dir(destDir), 0o755); err != nil {
		return err
	}
	scratch, err := os.MkdirTemp(filepath.Dir(destDir), ".cjv-comp-stage-*"+config.StagingSuffix)
	if err != nil {
		return err
	}
	defer fsops.RemoveAllRetry(scratch) //nolint:errcheck

	stageRoots := Roots{
		TcDir:   filepath.Join(scratch, "tc"),
		DocsDir: filepath.Join(scratch, "docs"),
		StdxDir: filepath.Join(scratch, "stdx"),
	}
	if err := copyExisting(metaPath(roots.TcDir), metaPath(stageRoots.TcDir)); err != nil {
		return err
	}
	if err := copyExisting(destDir, spec.InstallRoot(stageRoots)); err != nil {
		return err
	}
	if replaceExisting {
		if err := Remove(stageRoots, name); err != nil {
			return err
		}
	}
	if err := place(spec.InstallRoot(stageRoots)); err != nil {
		return err
	}
	if err := WriteManifest(stageRoots.TcDir, name, paths); err != nil {
		return err
	}

	metaDir := metaPath(roots.TcDir)
	targets := []string{destDir, metaDir}
	var created []string
	for _, target := range targets {
		if err := fsops.RemoveAllRetry(config.StagingDir(target)); err != nil {
			return err
		}
		if err := fsops.RemoveAllRetry(config.BackupDir(target)); err != nil {
			return err
		}
		if _, statErr := os.Lstat(target); errors.Is(statErr, os.ErrNotExist) {
			created = append(created, target)
		} else if statErr != nil {
			return statErr
		}
	}
	tx, err := toolchain.BeginHomeTx(targets, created)
	if err != nil {
		return err
	}

	rollbackDest, cleanupDest, err := swapOptionalDir(spec.InstallRoot(stageRoots), destDir)
	if err != nil {
		_ = tx.Clear()
		return err
	}
	_, cleanupMeta, err := swapOptionalDir(metaPath(stageRoots.TcDir), metaDir)
	if err != nil {
		rbErr := rollbackDest()
		if rbErr == nil {
			_ = tx.Clear()
		}
		return errors.Join(err, rbErr)
	}
	if err := tx.Commit(); err != nil {
		slog.Warn("failed to commit component transaction marker", "error", err)
	}
	if errors.Join(cleanupDest(), cleanupMeta()) == nil {
		_ = tx.Clear()
	}
	return nil
}

func swapOptionalDir(stageSrc, liveDst string) (rollback func() error, cleanup func() error, err error) {
	if err := os.MkdirAll(filepath.Dir(liveDst), 0o755); err != nil {
		return nil, nil, err
	}
	nextPath := config.StagingDir(liveDst)
	prevPath := config.BackupDir(liveDst)
	if err := fsops.RemoveAllRetry(nextPath); err != nil {
		return nil, nil, err
	}
	if err := fsops.RemoveAllRetry(prevPath); err != nil {
		return nil, nil, err
	}

	srcExists := false
	if _, statErr := os.Lstat(stageSrc); statErr == nil {
		srcExists = true
		if err := fsops.RenameRetry(stageSrc, nextPath); err != nil {
			if err := fsops.CopyTree(stageSrc, nextPath); err != nil {
				_ = fsops.RemoveAllRetry(nextPath)
				return nil, nil, err
			}
		}
	} else if !errors.Is(statErr, os.ErrNotExist) {
		return nil, nil, statErr
	}

	hadLive := false
	if _, statErr := os.Lstat(liveDst); statErr == nil {
		hadLive = true
		if err := fsops.RenameRetry(liveDst, prevPath); err != nil {
			_ = fsops.RemoveAllRetry(nextPath)
			return nil, nil, err
		}
	} else if !errors.Is(statErr, os.ErrNotExist) {
		_ = fsops.RemoveAllRetry(nextPath)
		return nil, nil, statErr
	}

	if srcExists {
		if err := fsops.RenameRetry(nextPath, liveDst); err != nil {
			_ = fsops.RemoveAllRetry(nextPath)
			var rbErr error
			if hadLive {
				rbErr = fsops.RenameRetry(prevPath, liveDst)
			}
			return nil, nil, errors.Join(err, rbErr)
		}
	}

	rollback = func() error {
		var rmErr, renErr error
		if err := fsops.RemoveAllRetry(liveDst); err != nil && !errors.Is(err, os.ErrNotExist) {
			rmErr = fmt.Errorf("rollback remove %s: %w", liveDst, err)
		}
		if hadLive {
			if err := fsops.RenameRetry(prevPath, liveDst); err != nil {
				renErr = fmt.Errorf("rollback restore %s: %w", liveDst, err)
			}
		}
		return errors.Join(rmErr, renErr)
	}
	cleanup = func() error {
		if !hadLive {
			return nil
		}
		retired := prevPath + config.StagingSuffix
		if rErr := fsops.RenameRetry(prevPath, retired); rErr == nil {
			if rmErr := fsops.RemoveAllRetry(retired); rmErr != nil {
				slog.Warn("failed to clean up component backup", "path", retired, "error", rmErr)
			}
			return nil
		}
		if rmErr := fsops.RemoveAllRetry(prevPath); rmErr != nil {
			slog.Warn("failed to clean up component backup", "path", prevPath, "error", rmErr)
			return rmErr
		}
		return nil
	}
	return rollback, cleanup, nil
}

// StagePreparedBatch builds replacements in empty private staging roots.
func StagePreparedBatch(roots, prepared, staging Roots, names []Name, force bool) error {
	return StagePreparedChanges(roots, prepared, staging, names, nil, force)
}

// StagePreparedChanges prepares added and removed components inside staging roots.
func StagePreparedChanges(roots, prepared, staging Roots, added, removed []Name, force bool) error {
	names := append(slices.Clone(added), removed...)
	if err := checkEditRoots(roots, names); err != nil {
		return err
	}
	if err := checkEditRoots(staging, names); err != nil {
		return err
	}
	if err := copyExisting(metaPath(roots.TcDir), metaPath(staging.TcDir)); err != nil {
		return err
	}
	var copied []string
	for _, name := range names {
		spec, err := SpecFor(name)
		if err != nil {
			return err
		}
		source := spec.InstallRoot(roots)
		if !slices.Contains(copied, source) {
			if err := copyExisting(source, spec.InstallRoot(staging)); err != nil {
				return err
			}
			copied = append(copied, source)
		}
	}
	for _, name := range removed {
		if err := Remove(staging, name); err != nil {
			return err
		}
	}
	for _, name := range added {
		if err := installPrepared(staging, prepared, name, force); err != nil {
			return err
		}
	}
	return nil
}

func installPrepared(roots, prepared Roots, name Name, force bool) error {
	spec, err := SpecFor(name)
	if err != nil {
		return err
	}
	alreadyInstalled := IsInstalled(roots.TcDir, name)
	if alreadyInstalled && !force {
		return &cjverr.ComponentAlreadyInstalledError{Toolchain: filepath.Base(roots.TcDir), Component: string(name)}
	}
	paths, err := ReadManifest(prepared.TcDir, name)
	if err != nil {
		return err
	}
	if err := checkReplacement(roots, name, alreadyInstalled && force, spec.InstallRoot(prepared)); err != nil {
		return err
	}
	if alreadyInstalled && force {
		if err := Remove(roots, name); err != nil {
			return err
		}
	}
	if _, err := fsops.MoveTree(spec.InstallRoot(prepared), spec.InstallRoot(roots)); err != nil {
		return err
	}
	return WriteManifest(roots.TcDir, name, paths)
}

func copyExisting(source, dest string) error {
	info, err := os.Lstat(source)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if fsops.IsLink(info) {
		return fmt.Errorf("component root must not be a symlink: %s", source)
	}
	return fsops.CopyTree(source, dest)
}

func checkReplacement(roots Roots, name Name, replaceExisting bool, source string) error {
	if err := checkEditRoots(roots, []Name{name}); err != nil {
		return err
	}
	var removed []string
	if replaceExisting {
		var err error
		removed, err = removalPaths(roots, name)
		if err != nil {
			return err
		}
	}
	if source != "" {
		spec, err := SpecFor(name)
		if err != nil {
			return err
		}
		return checkMerge(source, spec.InstallRoot(roots), removed)
	}
	return nil
}

func checkEditRoots(roots Roots, names []Name) error {
	if err := checkOwnedDirectories(roots.TcDir, metaPath(roots.TcDir)); err != nil {
		return err
	}
	for _, name := range names {
		spec, err := SpecFor(name)
		if err != nil {
			return err
		}
		anchor := roots.StdxDir
		if spec.Location.Anchor == AnchorDocs {
			anchor = roots.DocsDir
		}
		if err := checkOwnedDirectories(anchor, spec.InstallRoot(roots)); err != nil {
			return err
		}
	}
	return nil
}

func checkOwnedDirectories(anchor, path string) error {
	anchor, path = filepath.Clean(anchor), filepath.Clean(path)
	for {
		info, err := os.Lstat(path)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if err == nil && fsops.IsLink(info) {
			return fmt.Errorf("component root must not be a symlink: %s", path)
		}
		if path == anchor {
			return nil
		}
		parent := filepath.Dir(path)
		if parent == path {
			return fmt.Errorf("component path %s escapes its root %s", path, anchor)
		}
		path = parent
	}
}

func removalPaths(roots Roots, name Name) ([]string, error) {
	if err := checkEditRoots(roots, []Name{name}); err != nil {
		return nil, err
	}
	paths, err := ReadManifest(roots.TcDir, name)
	if err != nil {
		return nil, err
	}
	spec, err := SpecFor(name)
	if err != nil {
		return nil, err
	}
	root := filepath.Clean(spec.InstallRoot(roots))
	for _, path := range paths {
		local := filepath.FromSlash(path)
		if !filepath.IsLocal(local) || filepath.Clean(local) == "." {
			return nil, fmt.Errorf("component manifest path escapes its root: %s", path)
		}
		for parent := filepath.Dir(filepath.Join(root, local)); parent != root; parent = filepath.Dir(parent) {
			info, err := os.Lstat(parent)
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil {
				return nil, err
			}
			if fsops.IsLink(info) {
				return nil, fmt.Errorf("component replacement would traverse manifest parent symlink: %s", parent)
			}
		}
	}
	keep, err := otherComponentClaims(roots, name)
	if err != nil {
		return nil, err
	}
	var removed []string
	for _, path := range paths {
		if !keep[filepath.Clean(filepath.FromSlash(path))] {
			removed = append(removed, path)
		}
	}
	return removed, nil
}

func checkMerge(source, dest string, removed []string) error {
	removedPaths := make(map[string]bool, len(removed))
	for _, path := range removed {
		removedPaths[filepath.Clean(filepath.FromSlash(path))] = true
	}
	return filepath.WalkDir(source, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil || !entry.IsDir() {
			return walkErr
		}
		rel, err := filepath.Rel(source, path)
		if err != nil {
			return err
		}
		if removedPaths[rel] {
			return filepath.SkipDir
		}
		destination := filepath.Join(dest, rel)
		info, err := os.Lstat(destination)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if fsops.IsLink(info) {
			return fmt.Errorf("component replacement would traverse untracked symlink: %s", destination)
		}
		return nil
	})
}

func stdxPlatform(tuple string) (string, error) {
	if tuple == "" {
		return "", fmt.Errorf("stdx requires a host tuple")
	}
	return sdktarget.StdxPlatformForTuple(tuple)
}
