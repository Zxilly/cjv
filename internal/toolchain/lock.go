package toolchain

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/Zxilly/cjv/internal/config"
	"github.com/Zxilly/cjv/internal/fsops"
)

const (
	homeLockName    = ".lifecycle.lock"
	layoutV2Marker  = ".cjv/layout-v2"
	lifecycleTxName = ".lifecycle.tx"
)

// HomeTx records an in-flight multi-root directory mutation under CJV_HOME so
// crash recovery rolls back uncommitted swaps and finishes deleting committed
// .old backups instead of resurrecting half-deleted directories.
type HomeTx struct {
	path    string
	targets []string
	created []string
}

type lifecycleTxRecord struct {
	Committed bool     `json:"committed"`
	Targets   []string `json:"targets"`
	Created   []string `json:"created,omitempty"`
}

// BeginHomeTx persists and syncs <home>/.lifecycle.tx before mutating any live
// managed directory. Returns (nil, nil) if none of targets reside under managed
// CJV_HOME roots (e.g., private staging directories).
func BeginHomeTx(targets, created []string) (*HomeTx, error) {
	home, err := config.Home()
	if err != nil {
		return nil, nil
	}
	relTargets := normalizeHomeTxPaths(home, targets)
	if len(relTargets) == 0 {
		return nil, nil
	}
	if err := os.MkdirAll(home, 0o755); err != nil {
		return nil, err
	}
	tx := &HomeTx{
		path:    filepath.Join(home, lifecycleTxName),
		targets: relTargets,
		created: normalizeHomeTxPaths(home, created),
	}
	if err := tx.write(false); err != nil {
		return nil, err
	}
	return tx, nil
}

func (tx *HomeTx) Commit() error {
	if tx == nil {
		return nil
	}
	if err := tx.write(true); err != nil {
		// Fallback to in-place overwrite ("committed":true is 1 byte shorter than
		// "committed":false) so commit still succeeds under ENOSPC when creating a
		// sibling temp file fails.
		return tx.writeInPlace(true)
	}
	return nil
}

func (tx *HomeTx) Clear() error {
	if tx == nil {
		return nil
	}
	err := fsops.Retry(func() error { return os.Remove(tx.path) })
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

func (tx *HomeTx) marshal(committed bool) ([]byte, error) {
	data, err := json.Marshal(lifecycleTxRecord{
		Committed: committed,
		Targets:   tx.targets,
		Created:   tx.created,
	})
	if err != nil {
		return nil, err
	}
	return append(data, '\n'), nil
}

func (tx *HomeTx) write(committed bool) error {
	data, err := tx.marshal(committed)
	if err != nil {
		return err
	}
	return fsops.WriteFileAtomic(tx.path, data, 0o600)
}

func (tx *HomeTx) writeInPlace(committed bool) error {
	data, err := tx.marshal(committed)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(tx.path, os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

func normalizeHomeTxPaths(home string, paths []string) []string {
	var out []string
	for _, raw := range paths {
		rel, ok := resolveHomeManagedRel(home, raw)
		if !ok {
			continue
		}
		slash := filepath.ToSlash(rel)
		if !slices.Contains(out, slash) {
			out = append(out, slash)
		}
	}
	return out
}

func resolveHomeManagedRel(home, raw string) (string, bool) {
	var rel string
	if filepath.IsAbs(raw) {
		var err error
		rel, err = filepath.Rel(home, raw)
		if err != nil {
			return "", false
		}
	} else {
		rel = filepath.FromSlash(raw)
	}
	rel = filepath.Clean(rel)
	if !filepath.IsLocal(rel) || rel == "." {
		return "", false
	}
	top, _, hasSep := strings.Cut(filepath.ToSlash(rel), "/")
	if !hasSep {
		return "", false
	}
	switch top {
	case config.ToolchainsSubdir, config.DocsSubdir, config.StdxSubdir, config.HistorySubdir:
		return rel, true
	default:
		return "", false
	}
}

// CheckManagedParents verifies that none of the managed top-level directories
// under home (toolchains, docs, stdx) is a file or symlink/junction.
func CheckManagedParents(home string) error {
	for _, subdir := range []string{config.ToolchainsSubdir, config.DocsSubdir, config.StdxSubdir} {
		path := filepath.Join(home, subdir)
		info, err := os.Lstat(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if !info.IsDir() || fsops.IsLink(info) {
			return fmt.Errorf("managed parent %s must be a real directory", path)
		}
	}
	return nil
}

// HomeLock serializes mutations and recovery in one CJV_HOME.
type HomeLock struct {
	file *os.File
	home string
}

func LockHome(ctx context.Context) (*HomeLock, error) {
	home, err := config.Home()
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(home, 0o755); err != nil {
		return nil, err
	}
	file, err := fsops.LockFile(ctx, filepath.Join(home, homeLockName))
	if err != nil {
		return nil, err
	}
	return &HomeLock{file: file, home: home}, nil
}

func (lock *HomeLock) Close() error {
	if lock == nil || lock.file == nil {
		return nil
	}
	err := lock.file.Close()
	lock.file = nil
	return err
}

// RecoverHome acquires the CJV_HOME mutation lock, cleans abandoned staging
// directories, restores orphaned .old backups, and completes one-time legacy
// channel layout migration.
func RecoverHome() error {
	return RecoverHomeContext(context.Background())
}

func RecoverHomeContext(ctx context.Context) error {
	lock, err := LockHome(ctx)
	if err != nil {
		return err
	}
	defer lock.Close() //nolint:errcheck
	if err := lock.Recover(); err != nil {
		return err
	}
	return lock.MigrateLegacy()
}

// Recover cleans abandoned .staging directories and restores orphaned .old
// backups while the caller holds the home lock.
func (lock *HomeLock) Recover() error {
	if err := CheckManagedParents(lock.home); err != nil {
		return err
	}
	homeRoot, err := os.OpenRoot(lock.home)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer homeRoot.Close() //nolint:errcheck

	retainedBackups, err := recoverLifecycleTx(homeRoot)
	if err != nil {
		return err
	}
	for _, subdir := range []string{config.ToolchainsSubdir, config.DocsSubdir, config.StdxSubdir} {
		if err := recoverSubdir(homeRoot, subdir, retainedBackups); err != nil {
			return err
		}
	}
	if err := recoverNestedComponentDirs(homeRoot, retainedBackups); err != nil {
		return err
	}
	return recoverHistoryStaging(homeRoot)
}

func recoverLifecycleTx(homeRoot *os.Root) (map[string]bool, error) {
	txPath := filepath.Join(homeRoot.Name(), lifecycleTxName)
	data, err := os.ReadFile(txPath)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var rec lifecycleTxRecord
	if err := json.Unmarshal(data, &rec); err != nil {
		slog.Warn("ignoring corrupt lifecycle transaction marker", "path", txPath, "error", err)
		_ = fsops.Retry(func() error { return os.Remove(txPath) })
		return nil, nil
	}

	targets := normalizeHomeTxPaths(homeRoot.Name(), rec.Targets)
	created := make(map[string]bool, len(rec.Created))
	for _, c := range normalizeHomeTxPaths(homeRoot.Name(), rec.Created) {
		created[c] = true
	}

	allClean := true
	if !rec.Committed {
		for i := len(targets) - 1; i >= 0; i-- {
			slash := targets[i]
			rel := filepath.FromSlash(slash)
			if err := checkOwnedAncestors(homeRoot, rel); err != nil {
				return nil, err
			}
			_ = fsops.RemoveOwnedTree(homeRoot, rel+config.StagingSuffix)
			relBackup := rel + config.BackupSuffix
			if _, bErr := homeRoot.Lstat(relBackup); bErr == nil {
				if err := removeOwnedEntry(homeRoot, rel); err != nil {
					slog.Warn("failed to remove uncommitted target during rollback", "path", rel, "error", err)
					allClean = false
					continue
				}
				if err := fsops.RenameRetry(filepath.Join(homeRoot.Name(), relBackup), filepath.Join(homeRoot.Name(), rel)); err != nil {
					slog.Warn("failed to restore backup during transaction rollback", "path", relBackup, "error", err)
					allClean = false
				}
			} else if errors.Is(bErr, os.ErrNotExist) {
				if created[slash] {
					if err := removeOwnedEntry(homeRoot, rel); err != nil {
						slog.Warn("failed to remove newly created uncommitted target", "path", rel, "error", err)
						allClean = false
					}
				}
			} else {
				allClean = false
			}
		}
		if allClean {
			_ = fsops.Retry(func() error { return os.Remove(txPath) })
		}
		return nil, nil
	}

	retained := make(map[string]bool)
	for _, slash := range targets {
		rel := filepath.FromSlash(slash)
		if err := checkOwnedAncestors(homeRoot, rel); err != nil {
			return nil, err
		}
		_ = fsops.RemoveOwnedTree(homeRoot, rel+config.StagingSuffix)
		relBackup := rel + config.BackupSuffix
		relRetired := relBackup + config.StagingSuffix
		_ = fsops.RemoveOwnedTree(homeRoot, relRetired)

		bInfo, bErr := homeRoot.Lstat(relBackup)
		if errors.Is(bErr, os.ErrNotExist) {
			continue
		}
		absBackup := filepath.Join(homeRoot.Name(), relBackup)
		if bErr != nil {
			allClean = false
			retained[absBackup] = true
			continue
		}
		if fsops.IsLink(bInfo) {
			if rmErr := fsops.Retry(func() error { return os.Remove(absBackup) }); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
				slog.Warn("failed to remove committed link backup", "path", absBackup, "error", rmErr)
				allClean = false
				retained[absBackup] = true
			}
			continue
		}
		if rErr := fsops.RenameRetry(absBackup, filepath.Join(homeRoot.Name(), relRetired)); rErr == nil {
			if rmErr := fsops.RemoveOwnedTree(homeRoot, relRetired); rmErr != nil {
				slog.Warn("failed to clean up committed backup", "path", relRetired, "error", rmErr)
			}
		} else if rmErr := fsops.RemoveOwnedTree(homeRoot, relBackup); rmErr != nil {
			slog.Warn("failed to clean up committed backup", "path", absBackup, "error", rmErr)
			allClean = false
			retained[absBackup] = true
		}
	}
	if allClean {
		_ = fsops.Retry(func() error { return os.Remove(txPath) })
	}
	return retained, nil
}

func checkOwnedAncestors(root *os.Root, rel string) error {
	clean := filepath.Clean(rel)
	parts := strings.Split(clean, string(filepath.Separator))
	var prefix string
	for _, part := range parts[:len(parts)-1] {
		prefix = filepath.Join(prefix, part)
		info, err := root.Lstat(prefix)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if !info.IsDir() || fsops.IsLink(info) {
			return fmt.Errorf("managed parent %s must be a real directory", filepath.Join(root.Name(), prefix))
		}
	}
	return nil
}

func removeOwnedEntry(root *os.Root, rel string) error {
	info, err := root.Lstat(rel)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if fsops.IsLink(info) {
		abs := filepath.Join(root.Name(), rel)
		return fsops.Retry(func() error {
			err := os.Remove(abs)
			if errors.Is(err, os.ErrNotExist) {
				return nil
			}
			return err
		})
	}
	return fsops.RemoveOwnedTree(root, rel)
}

func recoverNestedComponentDirs(homeRoot *os.Root, retainedBackups map[string]bool) error {
	docsRoot := filepath.Join(homeRoot.Name(), config.DocsSubdir)
	if entries, err := os.ReadDir(docsRoot); err == nil {
		for _, e := range entries {
			if e.IsDir() && !fsops.IsLinkMode(e.Type()) {
				if err := recoverSubdir(homeRoot, filepath.Join(config.DocsSubdir, e.Name()), retainedBackups); err != nil {
					return err
				}
			}
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}

	tcRoot := filepath.Join(homeRoot.Name(), config.ToolchainsSubdir)
	if entries, err := os.ReadDir(tcRoot); err == nil {
		for _, e := range entries {
			if e.IsDir() && !fsops.IsLinkMode(e.Type()) {
				cjvRel := filepath.Join(config.ToolchainsSubdir, e.Name(), ".cjv")
				if cjvInfo, lerr := homeRoot.Lstat(cjvRel); lerr == nil && cjvInfo.IsDir() && !fsops.IsLink(cjvInfo) {
					if err := recoverSubdir(homeRoot, cjvRel, retainedBackups); err != nil {
						return err
					}
				}
			}
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func recoverSubdir(homeRoot *os.Root, relRoot string, retainedBackups map[string]bool) error {
	info, err := homeRoot.Lstat(relRoot)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	root := filepath.Join(homeRoot.Name(), relRoot)
	if !info.IsDir() || fsops.IsLink(info) {
		return fmt.Errorf("managed parent %s must be a real directory", root)
	}
	entries, err := os.ReadDir(root)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, e := range entries {
		name := e.Name()
		fullPath := filepath.Join(root, name)
		switch {
		case strings.HasSuffix(name, config.StagingSuffix):
			if err := fsops.RemoveOwnedTree(homeRoot, filepath.Join(relRoot, name)); err != nil {
				slog.Warn("failed to clean up staging directory", "path", fullPath, "error", err)
			}
		case strings.HasSuffix(name, config.BackupSuffix):
			if retainedBackups[fullPath] {
				continue
			}
			originalName := strings.TrimSuffix(name, config.BackupSuffix)
			if !filepath.IsLocal(originalName) || originalName == "." {
				continue
			}
			originalPath := filepath.Join(root, originalName)
			if _, err := os.Lstat(originalPath); errors.Is(err, os.ErrNotExist) {
				if err := fsops.RenameRetry(fullPath, originalPath); err != nil {
					slog.Warn("failed to restore toolchain backup", "path", fullPath, "error", err)
				}
			} else {
				slog.Warn("toolchain backup retained alongside existing target", "path", fullPath)
			}
		}
	}
	return nil
}

func recoverHistoryStaging(homeRoot *os.Root) error {
	histRoot := filepath.Join(homeRoot.Name(), config.HistorySubdir)
	info, err := homeRoot.Lstat(config.HistorySubdir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.IsDir() || fsops.IsLink(info) {
		return nil
	}
	owners, err := os.ReadDir(histRoot)
	if err != nil {
		return err
	}
	for _, owner := range owners {
		if !owner.IsDir() || fsops.IsLinkMode(owner.Type()) {
			continue
		}
		name, err := ParseToolchainName(owner.Name())
		if err != nil || name.IsCustom() || name.Channel == UnknownChannel || name.Version != "" || name.Target != "" || name.String() != owner.Name() {
			continue
		}
		ownerDir := filepath.Join(histRoot, owner.Name())
		entries, err := os.ReadDir(ownerDir)
		if err != nil {
			return err
		}
		for _, entry := range entries {
			id, ok := strings.CutSuffix(entry.Name(), config.StagingSuffix)
			if !ok || !config.IsHistoryID(id) {
				continue
			}
			if err := fsops.RemoveOwnedTree(homeRoot, filepath.Join(config.HistorySubdir, owner.Name(), entry.Name())); err != nil {
				return err
			}
		}
	}
	return nil
}

// MigrateLegacy preserves version directories and materializes legacy implicit
// channel selections once, guarded by .cjv/layout-v2.
func (lock *HomeLock) MigrateLegacy() error {
	marker := filepath.Join(lock.home, layoutV2Marker)
	if _, err := os.Stat(marker); err == nil {
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := CheckManagedParents(lock.home); err != nil {
		return err
	}
	homeRoot, err := os.OpenRoot(lock.home)
	if err != nil {
		return err
	}
	defer homeRoot.Close() //nolint:errcheck
	installed, err := ListInstalled()
	if err != nil {
		return err
	}
	latest := make(map[string]ToolchainName)
	versions := make(map[string]ToolchainName)
	for _, name := range installed {
		parsed, err := ParseToolchainName(name)
		if err != nil || parsed.IsCustom() || parsed.Channel == UnknownChannel || parsed.Version == "" {
			continue
		}
		key := ToolchainName{Channel: parsed.Channel, Target: parsed.Target, Host: parsed.Host}.String()
		versions[parsed.String()] = parsed
		if old, ok := latest[key]; !ok || CompareVersions(parsed.Version, old.Version) > 0 {
			latest[key] = parsed
		}
	}
	for key, candidate := range latest {
		if candidate.Target == "" {
			continue
		}
		host, ok := latest[candidate.Channel.String()]
		if !ok {
			continue
		}
		candidate.Version = host.Version
		if matching, ok := versions[candidate.String()]; ok {
			latest[key] = matching
		} else {
			delete(latest, key)
		}
	}
	keys := make([]string, 0, len(latest))
	for key := range latest {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	tcDir := filepath.Join(lock.home, config.ToolchainsSubdir)
	for _, key := range keys {
		dest := filepath.Join(tcDir, key)
		if _, err := os.Lstat(dest); err == nil {
			continue
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if err := migrateInstallation(homeRoot, lock.home, latest[key].String(), key); err != nil {
			return fmt.Errorf("migrate %s: %w", key, err)
		}
	}
	if err := os.MkdirAll(filepath.Dir(marker), 0o755); err != nil {
		return err
	}
	return fsops.WriteFileAtomic(marker, []byte("2\n"), 0o644)
}

func migrateInstallation(homeRoot *os.Root, home, old, identity string) error {
	var placedRel []string
	var stagedRel []string
	defer func() {
		for _, rel := range stagedRel {
			_ = fsops.RemoveOwnedTree(homeRoot, rel)
		}
	}()
	rollback := func(cause error) error {
		for i := len(placedRel) - 1; i >= 0; i-- {
			_ = fsops.RemoveOwnedTree(homeRoot, placedRel[i])
		}
		return cause
	}
	for _, subdir := range []string{config.ToolchainsSubdir, config.DocsSubdir, config.StdxSubdir} {
		src := filepath.Join(home, subdir, old)
		info, err := os.Lstat(src)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return rollback(err)
		}
		destRel := filepath.Join(subdir, identity)
		dest := filepath.Join(home, destRel)
		if _, err := os.Lstat(dest); err == nil {
			return rollback(fmt.Errorf("%s: %w", dest, os.ErrExist))
		} else if !errors.Is(err, os.ErrNotExist) {
			return rollback(err)
		}
		stageRel := config.StagingDir(destRel)
		stage := filepath.Join(home, stageRel)
		stagedRel = append(stagedRel, stageRel)
		if err := fsops.RemoveOwnedTree(homeRoot, stageRel); err != nil {
			return rollback(err)
		}
		source := src
		if subdir == config.ToolchainsSubdir && fsops.IsLink(info) {
			source, err = filepath.EvalSymlinks(src)
			if err != nil {
				return rollback(err)
			}
		}
		if err := fsops.CopyTree(source, stage); err != nil {
			return rollback(err)
		}
		if subdir == config.ToolchainsSubdir {
			if err := WriteInstallation(stage, Installation{Release: old}); err != nil {
				return rollback(err)
			}
		}
		if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
			return rollback(err)
		}
		if err := fsops.RenameRetry(stage, dest); err != nil {
			return rollback(err)
		}
		placedRel = append(placedRel, destRel)
	}
	return nil
}
