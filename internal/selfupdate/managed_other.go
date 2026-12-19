//go:build !windows

package selfupdate

import (
	"fmt"
	"os"

	"github.com/Zxilly/cjv/internal/fsops"
	"github.com/Zxilly/cjv/internal/i18n"
)

func replaceManagedExecutableFile(src, dst string) error {
	return fsops.RenameRetry(src, dst)
}

func hideUpdateFile(string) error {
	return nil
}

func uninstallHomeDir(cleaned, _ string) (bool, error) {
	if err := os.RemoveAll(cleaned); err != nil {
		return false, fmt.Errorf(i18n.T("SelfRemoveFailed", nil), cleaned, err)
	}
	return false, nil
}

func addPathToWindowsRegistry(string) error {
	return nil
}

func removePathFromWindowsRegistry(string) error {
	return nil
}
