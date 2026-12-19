//go:build !windows

package fsops

import (
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

// SymlinkOrJunction creates a directory symlink on non-Windows platforms.
func SymlinkOrJunction(target, link string) error {
	return os.Symlink(target, link)
}

// IsLinkMode reports whether mode describes a symbolic link.
func IsLinkMode(mode os.FileMode) bool {
	return mode&os.ModeSymlink != 0
}

// IsLink reports whether info (from os.Lstat) is a symbolic link.
func IsLink(info os.FileInfo) bool {
	return info != nil && info.Mode()&os.ModeSymlink != 0
}

func isSymlinkDir(_ os.FileInfo) bool { return false }

func tryLockFile(file *os.File) (bool, error) {
	for {
		err := unix.Flock(int(file.Fd()), unix.LOCK_EX|unix.LOCK_NB)
		if errors.Is(err, unix.EINTR) {
			continue
		}
		if errors.Is(err, unix.EWOULDBLOCK) {
			return false, nil
		}
		return err == nil, err
	}
}

func isWindowsSharingViolation(_ error) bool { return false }
func isWindowsDirNotEmpty(_ error) bool      { return false }
