//go:build windows

package selfupdate

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"

	"github.com/Zxilly/cjv/internal/i18n"
	"golang.org/x/sys/windows"
)

var currentExecutablePath = os.Executable

var startDetachedUninstallCleanup = func(retired string) error {
	cmd := uninstallCleanupCommand(retired, os.Getpid())
	if err := cmd.Start(); err != nil {
		return err
	}
	_ = cmd.Process.Release() //nolint:errcheck
	return nil
}

func replaceManagedExecutableFile(src, dst string) error {
	srcp, err := windows.UTF16PtrFromString(src)
	if err != nil {
		return err
	}
	dstp, err := windows.UTF16PtrFromString(dst)
	if err != nil {
		return err
	}
	return windows.MoveFileEx(srcp, dstp, windows.MOVEFILE_REPLACE_EXISTING|windows.MOVEFILE_WRITE_THROUGH)
}

func hideUpdateFile(path string) error {
	ptr, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	return windows.SetFileAttributes(ptr, windows.FILE_ATTRIBUTE_HIDDEN)
}

func uninstallCleanupCommand(retired string, parentPID int) *exec.Cmd {
	script := `Wait-Process -Id $env:CJV_UNINSTALL_PID -ErrorAction SilentlyContinue
Get-ChildItem -LiteralPath (Join-Path $env:CJV_UNINSTALL_DIR 'home\bin') -Force -ErrorAction SilentlyContinue | Where-Object { $_.LinkType -eq 'SymbolicLink' } | ForEach-Object { Remove-Item -LiteralPath $_.FullName -Force }
Remove-Item -LiteralPath $env:CJV_UNINSTALL_DIR -Recurse -Force`
	cmd := exec.Command("powershell.exe", "-NoProfile", "-NonInteractive", "-Command", script)
	cmd.Env = append(os.Environ(), "CJV_UNINSTALL_DIR="+retired, "CJV_UNINSTALL_PID="+strconv.Itoa(parentPID))
	cmd.SysProcAttr = &syscall.SysProcAttr{
		CreationFlags: windows.CREATE_NEW_PROCESS_GROUP,
		HideWindow:    true,
	}
	return cmd
}

func uninstallHomeDir(cleaned, managedExe string) (bool, error) {
	currentExe, err := currentExecutablePath()
	if err != nil {
		return false, err
	}
	if !isSameOrEqualPath(currentExe, managedExe) {
		if err := os.RemoveAll(cleaned); err != nil {
			return false, fmt.Errorf(i18n.T("SelfRemoveFailed", nil), cleaned, err)
		}
		return false, nil
	}

	// Retire this installation under a unique sibling before scheduling any
	// deletion so an immediate reinstallation at cleaned is never deleted.
	retired, err := os.MkdirTemp(filepath.Dir(cleaned), ".cjv-uninstall-*")
	if err != nil {
		return false, err
	}
	retiredHome := filepath.Join(retired, "home")
	if err := os.Rename(cleaned, retiredHome); err != nil {
		_ = os.Remove(retired) //nolint:errcheck
		return false, fmt.Errorf(i18n.T("SelfPrepareRemovalFailed", nil), err)
	}

	if err := startDetachedUninstallCleanup(retired); err != nil {
		if restoreErr := os.Rename(retiredHome, cleaned); restoreErr != nil {
			return false, fmt.Errorf(i18n.T("SelfCleanupRestoreFailed", nil), err, restoreErr)
		}
		_ = os.Remove(retired) //nolint:errcheck
		return false, fmt.Errorf(i18n.T("SelfCleanupFailed", nil), err)
	}

	return true, nil
}
