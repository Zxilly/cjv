//go:build windows

package selfupdate

import (
	"errors"
	"os"
	"slices"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows/registry"
)

var (
	user32                  = syscall.NewLazyDLL("user32.dll")
	procSendMessageTimeoutW = user32.NewProc("SendMessageTimeoutW")
)

const (
	hwndBroadcast   = 0xFFFF
	wmSettingChange = 0x001A
	smtoAbortIfHung = 0x0002
)

func broadcastSettingChange() {
	env, _ := syscall.UTF16PtrFromString("Environment")
	_, _, _ = procSendMessageTimeoutW.Call(
		hwndBroadcast,
		wmSettingChange,
		0,
		uintptr(unsafe.Pointer(env)),
		smtoAbortIfHung,
		5000,
		0,
	)
}

func findPathValueName(key registry.Key) string {
	names, err := key.ReadValueNames(-1)
	if err != nil {
		return "Path"
	}
	for _, name := range names {
		if strings.EqualFold(name, "Path") {
			return name
		}
	}
	return "Path"
}

func addPathToWindowsRegistry(binDir string) error {
	key, _, err := registry.CreateKey(registry.CURRENT_USER, `Environment`, registry.SET_VALUE|registry.QUERY_VALUE)
	if err != nil {
		return err
	}
	defer key.Close() //nolint:errcheck

	return addPathToRegistryKey(key, binDir)
}

func addPathToRegistryKey(key registry.Key, binDir string) error {
	pathName := findPathValueName(key)

	existing, _, err := key.GetStringValue(pathName)
	if err != nil && !errors.Is(err, registry.ErrNotExist) {
		return err
	}

	entries := strings.Split(existing, string(os.PathListSeparator))
	if slices.ContainsFunc(entries, func(e string) bool {
		return strings.EqualFold(e, binDir)
	}) {
		return nil
	}

	newPath := binDir
	if existing != "" {
		newPath = binDir + string(os.PathListSeparator) + existing
	}

	if err := setPathValue(key, pathName, newPath); err != nil {
		return err
	}

	broadcastSettingChange()
	return nil
}

func removePathFromWindowsRegistry(binDir string) error {
	key, err := registry.OpenKey(registry.CURRENT_USER, `Environment`, registry.SET_VALUE|registry.QUERY_VALUE)
	if err != nil {
		if errors.Is(err, registry.ErrNotExist) {
			return nil
		}
		return err
	}
	defer key.Close() //nolint:errcheck

	return removePathFromRegistryKey(key, binDir)
}

func removePathFromRegistryKey(key registry.Key, binDir string) error {
	pathName := findPathValueName(key)

	existing, _, err := key.GetStringValue(pathName)
	if err != nil {
		if errors.Is(err, registry.ErrNotExist) {
			return nil
		}
		return err
	}

	entries := strings.Split(existing, string(os.PathListSeparator))
	original := len(entries)
	entries = slices.DeleteFunc(entries, func(e string) bool {
		return strings.EqualFold(e, binDir)
	})
	if len(entries) == original {
		return nil
	}

	if err := setPathValue(key, pathName, strings.Join(entries, string(os.PathListSeparator))); err != nil {
		return err
	}

	broadcastSettingChange()
	return nil
}

func setPathValue(key registry.Key, name, value string) error {
	return key.SetExpandStringValue(name, value)
}
