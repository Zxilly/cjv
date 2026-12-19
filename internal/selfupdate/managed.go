package selfupdate

import (
	"context"
	"errors"
	"fmt"
	"io"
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

var renameUpdateFile = os.Rename

// LockManaged serializes recovery, binary replacement, and proxy refresh across
// self-update and init. The lock lives outside bin so replacing bin cannot
// create a second lock inode while a process is waiting.
func LockManaged(ctx context.Context) (*os.File, error) {
	home, err := config.Home()
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(home, 0o755); err != nil {
		return nil, err
	}
	return fsops.LockFile(ctx, filepath.Join(home, ".self-update.lock"))
}

// ManagedExecutablePath returns the cjv binary managed under CJV_HOME/bin.
// It is anchored to the installed bin directory rather than the currently
// running executable path, so update/uninstall always target the managed copy.
func ManagedExecutablePath() (string, error) {
	binDir, err := config.BinDir()
	if err != nil {
		return "", err
	}

	managed := filepath.Join(binDir, sdktools.CjvBinaryName())
	if _, err := os.Stat(managed); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", fmt.Errorf("managed cjv binary not found at %s", managed)
		}
		return "", fmt.Errorf("failed to access managed cjv binary %s: %w", managed, err)
	}

	return managed, nil
}

// EnsureManagedExecutable bootstraps the managed cjv binary under CJV_HOME/bin
// from the currently running executable when it is missing.
func EnsureManagedExecutable() (string, error) {
	binDir, err := config.BinDir()
	if err != nil {
		return "", err
	}

	managed := filepath.Join(binDir, sdktools.CjvBinaryName())
	if _, err := os.Stat(managed); err == nil {
		return managed, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("failed to access managed cjv binary %s: %w", managed, err)
	}

	return copyCurrentExeTo(binDir, managed)
}

// ForceUpdateManagedExecutable copies the currently running executable to
// CJV_HOME/bin, overwriting any existing binary. Used by `cjv init` to
// ensure the managed binary is up-to-date during (re)installation.
func ForceUpdateManagedExecutable() (string, error) {
	binDir, err := config.BinDir()
	if err != nil {
		return "", err
	}

	managed := filepath.Join(binDir, sdktools.CjvBinaryName())
	if _, err := os.Stat(managed); err == nil {
		currentExe, err := os.Executable()
		if err == nil {
			resolvedCurrent, _ := filepath.EvalSymlinks(currentExe)
			resolvedManaged, _ := filepath.EvalSymlinks(managed)
			if resolvedCurrent == resolvedManaged {
				return managed, nil
			}
		}
	}

	return copyCurrentExeTo(binDir, managed)
}

func copyCurrentExeTo(binDir, dst string) (string, error) {
	currentExe, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("failed to locate current cjv executable: %w", err)
	}
	info, err := os.Stat(currentExe)
	if err != nil {
		return "", fmt.Errorf("failed to stat current cjv executable %s: %w", currentExe, err)
	}
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		return "", err
	}

	mode := info.Mode().Perm()
	tmp, err := os.CreateTemp(binDir, "."+filepath.Base(dst)+"-*")
	if err != nil {
		return "", fmt.Errorf("failed to create temporary managed cjv binary: %w", err)
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath) //nolint:errcheck
	if err := tmp.Close(); err != nil {
		return "", errors.Join(err, os.Remove(tmpPath))
	}

	if err := fsops.CopyFile(currentExe, tmpPath, mode); err != nil {
		return "", fmt.Errorf("failed to install managed cjv binary %s: %w", dst, err)
	}
	if err := os.Chmod(tmpPath, mode); err != nil {
		return "", fmt.Errorf("failed to set permissions on managed cjv binary %s: %w", tmpPath, err)
	}
	if err := replaceManagedExecutableFile(tmpPath, dst); err != nil {
		return "", fmt.Errorf("failed to replace managed cjv binary %s: %w", dst, err)
	}
	return dst, nil
}

// applyExecutableUpdate streams update into .<name>.new, moves targetPath to
// .<name>.old, and promotes .<name>.new. On Windows a running executable can be
// renamed even though it cannot be removed until the old process exits.
func applyExecutableUpdate(update io.Reader, targetPath string, mode os.FileMode) error {
	if mode == 0 {
		mode = 0o755
	}

	dir := filepath.Dir(targetPath)
	name := filepath.Base(targetPath)
	newPath := filepath.Join(dir, "."+name+".new")
	oldPath := filepath.Join(dir, "."+name+".old")

	f, err := os.OpenFile(newPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	if _, err := io.Copy(f, update); err != nil {
		_ = f.Close()
		_ = os.Remove(newPath)
		return fmt.Errorf("write replacement executable: %w", err)
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(newPath)
		return fmt.Errorf("close replacement executable: %w", err)
	}

	_ = os.Remove(oldPath)
	if err := renameUpdateFile(targetPath, oldPath); err != nil {
		return fmt.Errorf("backup current executable: %w", err)
	}
	if err := renameUpdateFile(newPath, targetPath); err != nil {
		promotionErr := fmt.Errorf("promote replacement executable: %w", err)
		if rollbackErr := renameUpdateFile(oldPath, targetPath); rollbackErr != nil {
			return errors.Join(promotionErr, fmt.Errorf("restore current executable: %w", rollbackErr))
		}
		return promotionErr
	}

	if err := os.Remove(oldPath); err != nil {
		_ = hideUpdateFile(oldPath)
	}
	return nil
}

// CleanupOldBinaries removes stale updater/uninstall leftovers from CJV_HOME/bin,
// restoring an orphaned .old backup if the managed executable is missing.
func CleanupOldBinaries() {
	dir, err := config.BinDir()
	if err != nil {
		return
	}

	base := sdktools.CjvBinaryName()
	stem := strings.TrimSuffix(base, filepath.Ext(base))
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}

	managedExe := filepath.Join(dir, base)
	managedExists := true
	if _, err := os.Stat(managedExe); err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			return
		}
		managedExists = false
	}

	var oldPaths []string
	for _, e := range entries {
		name := e.Name()
		if strings.HasPrefix(name, stem+"-gc-") && strings.HasSuffix(name, filepath.Ext(base)) {
			_ = os.Remove(filepath.Join(dir, name))
			continue
		}
		if name == "."+base+".new" {
			_ = os.Remove(filepath.Join(dir, name))
			continue
		}
		if name == "."+base+".old" || (strings.HasPrefix(name, base) && strings.HasSuffix(name, ".old")) {
			oldPaths = append(oldPaths, filepath.Join(dir, name))
		}
	}

	restored := ""
	if !managedExists {
		for _, oldPath := range oldPaths {
			if err := fsops.RenameRetry(oldPath, managedExe); err == nil {
				restored = oldPath
				managedExists = true
				break
			} else {
				slog.Warn("failed to restore old managed binary", "old", oldPath, "managed", managedExe, "error", err)
			}
		}
	}
	if !managedExists {
		return
	}

	for _, oldPath := range oldPaths {
		if oldPath != restored {
			_ = os.Remove(oldPath)
		}
	}
}

func isSameOrEqualPath(a, b string) bool {
	ca := filepath.Clean(a)
	cb := filepath.Clean(b)
	if runtime.GOOS == "windows" {
		if strings.EqualFold(ca, cb) {
			return true
		}
	} else if ca == cb {
		return true
	}
	if infoA, errA := os.Stat(ca); errA == nil {
		if infoB, errB := os.Stat(cb); errB == nil && os.SameFile(infoA, infoB) {
			return true
		}
	}
	ra, errA := filepath.EvalSymlinks(ca)
	rb, errB := filepath.EvalSymlinks(cb)
	if errA == nil && errB == nil {
		if runtime.GOOS == "windows" {
			return strings.EqualFold(filepath.Clean(ra), filepath.Clean(rb))
		}
		return filepath.Clean(ra) == filepath.Clean(rb)
	}
	return false
}

// UninstallHome removes the cjv home directory after verifying it is a valid,
// safe cjv home containing the managed binary. On Windows, when the currently
// running process is the managed executable, the directory is retired to a
// sibling temporary path and scheduled for deletion by a detached process after
// exit, returning deferred == true.
func UninstallHome(home string) (deferred bool, err error) {
	cleaned := filepath.Clean(home)
	if strings.TrimSpace(home) == "" || cleaned == "." || filepath.Dir(cleaned) == cleaned {
		return false, fmt.Errorf(i18n.T("SelfUnsafePath", nil), home)
	}
	if userHome, err := os.UserHomeDir(); err == nil && userHome != "" && isSameOrEqualPath(userHome, cleaned) {
		return false, fmt.Errorf(i18n.T("SelfUnsafePath", nil), home)
	}
	managedExe := filepath.Join(cleaned, "bin", sdktools.CjvBinaryName())
	if _, err := os.Stat(managedExe); err != nil {
		return false, fmt.Errorf(i18n.T("SelfNotHome", nil), home)
	}
	return uninstallHomeDir(cleaned, managedExe)
}
