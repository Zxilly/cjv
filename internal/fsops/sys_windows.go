//go:build windows

package fsops

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	errSharingViolation syscall.Errno = 32
	errDirNotEmpty      syscall.Errno = 145
)

func isWindowsErrno(err error, code syscall.Errno) bool {
	var errno syscall.Errno
	return errors.As(err, &errno) && errno == code
}

func isWindowsSharingViolation(err error) bool {
	return isWindowsErrno(err, errSharingViolation)
}

func isWindowsDirNotEmpty(err error) bool {
	return isWindowsErrno(err, errDirNotEmpty)
}

func tryLockFile(file *os.File) (bool, error) {
	var overlapped windows.Overlapped
	err := windows.LockFileEx(windows.Handle(file.Fd()), windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, &overlapped)
	if errors.Is(err, windows.ERROR_LOCK_VIOLATION) {
		return false, nil
	}
	return err == nil, err
}

// SymlinkOrJunction creates a directory symlink, falling back to a
// directory junction if symlinks require elevated privileges or the target is
// currently absent (where Windows os.Symlink would omit the directory flag).
func SymlinkOrJunction(target, link string) error {
	resolved := target
	if !filepath.IsAbs(resolved) {
		resolved = filepath.Join(filepath.Dir(link), resolved)
	}
	if info, err := os.Stat(resolved); err == nil && info.IsDir() {
		if err := os.Symlink(target, link); err == nil {
			return nil
		}
	}
	return createJunction(target, link)
}

// IsLinkMode reports whether mode describes a symlink or a Windows reparse
// point such as an NTFS directory junction (reported as os.ModeIrregular in Go 1.23+).
func IsLinkMode(mode os.FileMode) bool {
	return mode&(os.ModeSymlink|os.ModeIrregular) != 0
}

// IsLink reports whether info (from os.Lstat) is a symlink or directory junction.
func IsLink(info os.FileInfo) bool {
	if info == nil {
		return false
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return true
	}
	if data, ok := info.Sys().(*syscall.Win32FileAttributeData); ok {
		return data.FileAttributes&syscall.FILE_ATTRIBUTE_REPARSE_POINT != 0
	}
	return info.Mode()&os.ModeIrregular != 0
}

func isSymlinkDir(info os.FileInfo) bool {
	if data, ok := info.Sys().(*syscall.Win32FileAttributeData); ok {
		return data.FileAttributes&syscall.FILE_ATTRIBUTE_DIRECTORY != 0
	}
	return false
}

func createJunction(target, link string) error {
	if !filepath.IsAbs(target) {
		target = filepath.Join(filepath.Dir(link), target)
	}
	absTarget, err := filepath.Abs(target)
	if err != nil {
		return err
	}
	target = filepath.Clean(absTarget)

	if err := os.MkdirAll(link, 0o755); err != nil {
		return err
	}

	linkW, err := windows.UTF16PtrFromString(link)
	if err != nil {
		return errors.Join(err, os.RemoveAll(link))
	}

	handle, err := windows.CreateFile(
		linkW,
		windows.GENERIC_WRITE,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil,
		windows.OPEN_EXISTING,
		windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT,
		0,
	)
	if err != nil {
		return errors.Join(err, os.RemoveAll(link))
	}
	defer windows.CloseHandle(handle) //nolint:errcheck // best-effort cleanup

	ntTarget := `\??\` + target
	targetW, err := windows.UTF16FromString(ntTarget)
	if err != nil {
		return errors.Join(err, os.RemoveAll(link))
	}

	targetByteLen := len(targetW) * 2
	if targetByteLen > 65535 {
		return errors.Join(fmt.Errorf("junction target path too long (%d bytes)", targetByteLen), os.RemoveAll(link))
	}
	targetBytes := unsafe.Slice((*byte)(unsafe.Pointer(&targetW[0])), targetByteLen)

	const headerSize = 16
	bufSize := headerSize + len(targetBytes) + 2
	buf := make([]byte, bufSize)

	// ReparseTag = IO_REPARSE_TAG_MOUNT_POINT (0xA0000003)
	buf[0] = 0x03
	buf[1] = 0x00
	buf[2] = 0x00
	buf[3] = 0xA0

	dataLen := uint16(bufSize - 8)
	buf[4] = byte(dataLen)
	buf[5] = byte(dataLen >> 8)

	substLen := uint16(len(targetBytes) - 2)
	buf[10] = byte(substLen)
	buf[11] = byte(substLen >> 8)

	printOff := substLen + 2
	buf[12] = byte(printOff)
	buf[13] = byte(printOff >> 8)

	copy(buf[headerSize:], targetBytes)

	var bytesReturned uint32
	err = windows.DeviceIoControl(
		handle,
		windows.FSCTL_SET_REPARSE_POINT,
		&buf[0],
		uint32(bufSize),
		nil,
		0,
		&bytesReturned,
		nil,
	)
	if err != nil {
		return errors.Join(err, os.RemoveAll(link))
	}

	return nil
}
