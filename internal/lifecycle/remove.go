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
	"github.com/Zxilly/cjv/internal/fsops"
	"github.com/Zxilly/cjv/internal/toolchain"
)

// PrepareToolchainRemoval recovers interrupted changes before checking whether
// a toolchain exists.
func PrepareToolchainRemoval(name string) error {
	return PrepareToolchainRemovalContext(context.Background(), name)
}

// PrepareToolchainRemovalContext recovers interrupted changes while honoring ctx
// before checking whether a toolchain exists.
func PrepareToolchainRemovalContext(ctx context.Context, name string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if _, _, err := resolveRemovalTarget(name, false); err != nil {
		return err
	}
	if err := toolchain.RecoverHomeContext(ctx); err != nil {
		return err
	}
	_, dir, err := resolveRemovalTarget(name, true)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return &cjverr.ToolchainNotInstalledError{Name: name}
		}
		return err
	}
	roots, err := component.RootsFor(filepath.Base(dir))
	if err != nil {
		return err
	}
	if _, err := os.Lstat(roots.TcDir); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return &cjverr.ToolchainNotInstalledError{Name: name}
		}
		return err
	}
	return nil
}

// RemoveToolchain retires an owned SDK and its component roots atomically, or
// unlinks a symlink/junction custom SDK without touching its user-owned target,
// then clears or repoints settings references.
func RemoveToolchain(name string) error {
	return RemoveToolchainContext(context.Background(), name)
}

// RemoveToolchainContext retires an owned or linked SDK atomically while
// honoring ctx when acquiring home and settings file locks.
func RemoveToolchainContext(ctx context.Context, name string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := PrepareToolchainRemovalContext(ctx, name); err != nil {
		return err
	}
	lock, err := toolchain.LockHome(ctx)
	if err != nil {
		return err
	}
	defer lock.Close() //nolint:errcheck
	if err := lock.Recover(); err != nil {
		return err
	}
	parsed, dir, err := resolveRemovalTarget(name, true)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return &cjverr.ToolchainNotInstalledError{Name: name}
		}
		return err
	}
	identity := filepath.Base(dir)
	names := []string{identity}
	if !parsed.IsCustom() && parsed.Target == "" {
		info, err := os.Lstat(dir)
		if err != nil {
			return err
		}
		if !fsops.IsLink(info) {
			if host, err := toolchain.ReadHostTargets(dir); err == nil {
				variants, err := host.OwnedTargets()
				if err != nil {
					return err
				}
				names = append(names, variants...)
			} else if _, statErr := os.Lstat(filepath.Join(dir, ".cjv", "toolchain.toml")); statErr == nil || !errors.Is(statErr, os.ErrNotExist) {
				return err
			}
		}
	}
	return removeInstallationsLocked(ctx, names)
}

// resolveRemovalTarget parses name, falling back to an existing single-segment
// directory/link under <CJV_HOME>/toolchains/ when ParseToolchainName returns
// UnsupportedChannelVersionError (e.g. a legacy pre-v0.6.0 custom "cjcj-local").
func resolveRemovalTarget(name string, lookup bool) (toolchain.ToolchainName, string, error) {
	parsed, parseErr := toolchain.ParseToolchainName(name)
	if parseErr != nil {
		var unsupported *cjverr.UnsupportedChannelVersionError
		if !errors.As(parseErr, &unsupported) {
			return toolchain.ToolchainName{}, "", parseErr
		}
		sanitized := strings.TrimRight(strings.TrimSpace(name), "/\\")
		if !isSafeLegacyEntryName(sanitized) {
			return toolchain.ToolchainName{}, "", parseErr
		}
		if !lookup {
			return toolchain.ToolchainName{Custom: sanitized}, "", nil
		}
		dir, actualName, ok, err := findLegacyToolchainEntry(sanitized)
		if err != nil {
			return toolchain.ToolchainName{}, "", err
		}
		if !ok {
			return toolchain.ToolchainName{}, "", parseErr
		}
		return toolchain.ToolchainName{Custom: actualName}, dir, nil
	}
	if !lookup {
		return parsed, "", nil
	}
	dir, err := removalDir(parsed)
	return parsed, dir, err
}

func isSafeLegacyEntryName(name string) bool {
	if name == "" || name == "." || name == ".." || strings.HasPrefix(name, "+") || strings.ContainsAny(name, "/\\") {
		return false
	}
	if !filepath.IsLocal(name) {
		return false
	}
	trimmedScratch := strings.TrimRight(strings.ToLower(name), ". ")
	return !config.IsScratchName(trimmedScratch) && !strings.HasPrefix(trimmedScratch, ".fstx-")
}

func findLegacyToolchainEntry(candidate string) (dir, actualName string, found bool, err error) {
	tcRoot, err := config.ToolchainsDir()
	if err != nil {
		return "", "", false, err
	}
	direct := filepath.Join(tcRoot, candidate)
	if _, lerr := os.Lstat(direct); lerr != nil {
		if errors.Is(lerr, os.ErrNotExist) {
			return "", "", false, nil
		}
		return "", "", false, lerr
	}
	entries, rerr := os.ReadDir(tcRoot)
	if rerr != nil {
		return direct, candidate, true, nil
	}
	for _, e := range entries {
		if e.Name() == candidate && !config.IsScratchName(e.Name()) {
			return filepath.Join(tcRoot, e.Name()), e.Name(), true, nil
		}
	}
	for _, e := range entries {
		if strings.EqualFold(e.Name(), candidate) && !config.IsScratchName(e.Name()) {
			return filepath.Join(tcRoot, e.Name()), e.Name(), true, nil
		}
	}
	return direct, candidate, true, nil
}

func removalDir(name toolchain.ToolchainName) (string, error) {
	if name.IsCustom() || (name.Channel != toolchain.UnknownChannel && name.Version != "" && name.Host == "" && !toolchain.IsVersionSelector(name.Version)) {
		return config.ToolchainDirFor(name.String())
	}
	dir, err := toolchain.FindInstalled(name)
	if errors.Is(err, os.ErrNotExist) && name.Channel != toolchain.UnknownChannel && !toolchain.IsVersionSelector(name.Version) {
		if direct, dErr := config.ToolchainDirFor(name.String()); dErr == nil {
			if _, lErr := os.Lstat(direct); lErr == nil {
				return direct, nil
			}
		}
	}
	return dir, err
}

func removeInstallationsLocked(ctx context.Context, names []string) error {
	home, err := config.Home()
	if err != nil {
		return err
	}
	if err := checkManagedParents(home); err != nil {
		return err
	}
	roots := make([]component.Roots, 0, len(names))
	for _, name := range names {
		member, err := component.RootsFor(name)
		if err != nil {
			return err
		}
		if _, err := os.Lstat(member.TcDir); err != nil {
			return err
		}
		roots = append(roots, member)
	}
	installed, err := toolchain.ListInstalled()
	if err != nil {
		return err
	}
	sf, err := config.DefaultSettingsFile()
	if err != nil {
		return err
	}
	publishSettings := func() error {
		_, err := sf.MutateContext(ctx, func(settings *config.Settings) (config.SettingsUpdate, error) {
			return referencesAfterRemovalsFromInstalled(settings, names, installed), nil
		})
		return err
	}

	if len(roots) == 1 {
		info, err := os.Lstat(roots[0].TcDir)
		if err != nil {
			return err
		}
		if fsops.IsLink(info) {
			for _, side := range []string{roots[0].DocsDir, roots[0].StdxDir} {
				if _, err := os.Lstat(side); err == nil {
					return fmt.Errorf("cannot unlink SDK %s while component root %s exists", names[0], side)
				} else if !errors.Is(err, os.ErrNotExist) {
					return err
				}
			}
			return swapRoots(ctx, []rootChange{{source: "", destination: roots[0].TcDir}}, false, nil, publishSettings)
		}
	}

	var changes []rootChange
	for _, member := range roots {
		for _, path := range []string{member.DocsDir, member.StdxDir, member.TcDir} {
			if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
				continue
			} else if err != nil {
				return err
			}
			changes = append(changes, rootChange{source: "", destination: path})
		}
	}
	return swapRoots(ctx, changes, false, nil, publishSettings)
}

func referencesAfterRemovalsFromInstalled(settings *config.Settings, names, installed []string) config.SettingsUpdate {
	update := config.SettingsUpdate{}
	if slices.Contains(names, settings.DefaultToolchain) {
		next := nextDefaultAfterRemovals(names, installed)
		update.DefaultToolchain = &next
	}
	for dir, tc := range settings.Overrides {
		if slices.Contains(names, tc) {
			if update.OverrideChanges == nil {
				update.OverrideChanges = make(map[string]*string)
			}
			update.OverrideChanges[dir] = nil
		}
	}
	return update
}

func nextDefaultAfterRemovals(names, installed []string) string {
	idx := slices.IndexFunc(installed, func(candidate string) bool {
		parsed, err := toolchain.ParseToolchainName(candidate)
		if slices.Contains(names, candidate) || err != nil || parsed.Target != "" {
			return false
		}
		dir, err := config.ToolchainDirFor(candidate)
		if err != nil {
			return false
		}
		if parsed.IsCustom() {
			info, err := os.Stat(dir)
			return err == nil && info.IsDir()
		}
		_, err = toolchain.ReadInstallation(dir)
		return err == nil
	})
	if idx < 0 {
		return ""
	}
	return installed[idx]
}
