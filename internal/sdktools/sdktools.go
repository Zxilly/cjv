// Package sdktools describes the SDK tool layout: which tools a toolchain
// ships and where each one lives inside the toolchain directory, how the cjv
// binary and the tools are named per platform, how the proxy links under
// CJV_HOME/bin are created, and how an installed tool binary is located for a
// toolchain directory and target tuple.
package sdktools

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/Zxilly/cjv/internal/cjverr"
	"github.com/Zxilly/cjv/internal/config"
	"github.com/Zxilly/cjv/internal/fsops"
	sdktarget "github.com/Zxilly/cjv/internal/target"
)

var toolPathMap = map[string]string{
	"cjc":             "bin/cjc",
	"cjc-frontend":    "bin/cjc-frontend",
	"cjpm":            "tools/bin/cjpm",
	"cjfmt":           "tools/bin/cjfmt",
	"cjlint":          "tools/bin/cjlint",
	"cjdb":            "tools/bin/cjdb",
	"cjcov":           "tools/bin/cjcov",
	"cjprof":          "tools/bin/cjprof",
	"cjtrace-recover": "tools/bin/cjtrace-recover",
	"chir-dis":        "tools/bin/chir-dis",
	"hle":             "tools/bin/hle",
	"cjcompat":        "tools/bin/cjcompat",
	"cjhead":          "tools/bin/cjhead",
	"LSPServer":       "tools/bin/LSPServer",
	"LSPMacroServer":  "tools/bin/LSPMacroServer",
}

var allTools = func() []string {
	tools := make([]string, 0, len(toolPathMap))
	for name := range toolPathMap {
		tools = append(tools, name)
	}
	slices.Sort(tools)
	return tools
}()

var toolPathLookup = func() map[string]string {
	lookup := make(map[string]string, len(toolPathMap))
	for name, relPath := range toolPathMap {
		lookup[canonicalToolName(name)] = relPath
	}
	return lookup
}()

func canonicalToolName(name string) string {
	if runtime.GOOS == "windows" {
		return strings.ToLower(name)
	}
	return name
}

func ToolRelativePath(name string) string {
	return filepath.FromSlash(toolPathLookup[canonicalToolName(name)])
}

func IsProxyTool(name string) bool {
	_, ok := toolPathLookup[canonicalToolName(name)]
	return ok
}

func AllProxyTools() []string {
	return allTools
}

func CreateAllProxyLinks() error {
	binDir, err := config.BinDir()
	if err != nil {
		return err
	}
	cjvBinary := filepath.Join(binDir, CjvBinaryName())
	for _, tool := range AllProxyTools() {
		dst := filepath.Join(binDir, PlatformBinaryName(tool))
		if err := fsops.CreateLink(cjvBinary, dst); err != nil {
			return err
		}
	}
	return nil
}

// CjvBinaryName returns the platform-appropriate cjv binary name.
func CjvBinaryName() string {
	return PlatformBinaryName("cjv")
}

func hasWindowsExeSuffix(name string) bool {
	return len(name) >= 4 && strings.EqualFold(name[len(name)-4:], ".exe")
}

// PlatformBinaryName returns the platform-appropriate binary name
// (appends .exe on Windows unless already present).
func PlatformBinaryName(name string) string {
	if runtime.GOOS == "windows" && name != "" && !hasWindowsExeSuffix(name) {
		return name + ".exe"
	}
	return name
}

func PlatformBinaryNameForTuple(name, tuple string) (string, error) {
	parts, err := sdktarget.ParseTuple(tuple)
	if err != nil {
		return "", err
	}
	if strings.HasPrefix(parts.Host, "win32-") && name != "" && !hasWindowsExeSuffix(name) {
		return name + ".exe", nil
	}
	return name, nil
}

// ResolveToolBinary returns the full path to a tool binary within a toolchain directory.
func ResolveToolBinary(toolchainDir, toolName string) (string, error) {
	relPath := ToolRelativePath(toolName)
	if relPath == "" {
		return "", &cjverr.UnknownToolError{Name: toolName}
	}
	return PlatformBinaryName(filepath.Join(toolchainDir, relPath)), nil
}

// ResolveToolBinaryForTuple is ResolveToolBinary for a toolchain built for
// tuple, whose host OS decides the executable suffix instead of the running OS.
func ResolveToolBinaryForTuple(toolchainDir, toolName, tuple string) (string, error) {
	relPath := ToolRelativePath(toolName)
	if relPath == "" {
		return "", &cjverr.UnknownToolError{Name: toolName}
	}
	return PlatformBinaryNameForTuple(filepath.Join(toolchainDir, relPath), tuple)
}

// ResolveInstalledToolBinary returns the full path to a proxy tool and verifies
// that the binary exists in the resolved toolchain.
func ResolveInstalledToolBinary(toolchainDir, toolName string) (string, error) {
	binary, err := ResolveToolBinary(toolchainDir, toolName)
	if err != nil {
		return "", err
	}
	return statInstalledBinary(toolName, binary)
}

// ResolveInstalledToolBinaryForTuple is ResolveInstalledToolBinary for a
// toolchain built for tuple.
func ResolveInstalledToolBinaryForTuple(toolchainDir, toolName, tuple string) (string, error) {
	binary, err := ResolveToolBinaryForTuple(toolchainDir, toolName, tuple)
	if err != nil {
		return "", err
	}
	return statInstalledBinary(toolName, binary)
}

func statInstalledBinary(toolName, binary string) (string, error) {
	info, err := os.Stat(binary)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", &cjverr.ToolNotInToolchainError{Tool: toolName, Path: binary}
		}
		return "", err
	}
	if info.IsDir() {
		return "", &cjverr.ToolNotInToolchainError{Tool: toolName, Path: binary}
	}
	return binary, nil
}
