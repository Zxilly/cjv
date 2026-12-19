package sdktools

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/Zxilly/cjv/internal/cjverr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestToolPath(t *testing.T) {
	assert.Equal(t, filepath.FromSlash("bin/cjc"), ToolRelativePath("cjc"))
	assert.Equal(t, filepath.FromSlash("bin/cjc-frontend"), ToolRelativePath("cjc-frontend"))
	assert.Equal(t, filepath.FromSlash("tools/bin/cjpm"), ToolRelativePath("cjpm"))
	assert.Equal(t, filepath.FromSlash("tools/bin/cjfmt"), ToolRelativePath("cjfmt"))
	assert.Equal(t, filepath.FromSlash("tools/bin/cjprof"), ToolRelativePath("cjprof"))
	assert.Equal(t, filepath.FromSlash("tools/bin/cjcompat"), ToolRelativePath("cjcompat"))
	assert.Equal(t, filepath.FromSlash("tools/bin/cjhead"), ToolRelativePath("cjhead"))
	assert.Equal(t, filepath.FromSlash("tools/bin/LSPServer"), ToolRelativePath("LSPServer"))
	if runtime.GOOS == "windows" {
		assert.Equal(t, filepath.FromSlash("bin/cjc"), ToolRelativePath("CJC"))
		assert.Equal(t, filepath.FromSlash("tools/bin/cjcompat"), ToolRelativePath("CJCOMPAT"))
		assert.Equal(t, filepath.FromSlash("tools/bin/cjhead"), ToolRelativePath("CJHEAD"))
		assert.Equal(t, filepath.FromSlash("tools/bin/LSPServer"), ToolRelativePath("lspserver"))
	}
}

func TestIsProxyTool(t *testing.T) {
	assert.True(t, IsProxyTool("cjc"))
	assert.True(t, IsProxyTool("cjpm"))
	assert.True(t, IsProxyTool("cjcompat"))
	assert.True(t, IsProxyTool("cjhead"))
	assert.True(t, IsProxyTool("LSPMacroServer"))
	if runtime.GOOS == "windows" {
		assert.True(t, IsProxyTool("CJC"))
		assert.True(t, IsProxyTool("CJCOMPAT"))
		assert.True(t, IsProxyTool("lspserver"))
		assert.True(t, IsProxyTool("LSPMACROSERVER"))
	}
	assert.False(t, IsProxyTool("cjv"))
	assert.False(t, IsProxyTool("unknown"))
}

func TestAllProxyTools(t *testing.T) {
	tools := AllProxyTools()
	assert.Contains(t, tools, "cjc")
	assert.Contains(t, tools, "cjpm")
	assert.Contains(t, tools, "cjcompat")
	assert.Contains(t, tools, "cjhead")
	assert.Len(t, tools, 15) // 2 bin + 13 tools/bin
}

func TestCreateAllProxyLinks_CreatesAllTools(t *testing.T) {
	home := t.TempDir()
	t.Setenv("CJV_HOME", home)

	binDir := filepath.Join(home, "bin")
	require.NoError(t, os.MkdirAll(binDir, 0o755))

	cjvPath := filepath.Join(binDir, CjvBinaryName())
	require.NoError(t, os.WriteFile(cjvPath, []byte("cjv-binary"), 0o755))

	require.NoError(t, CreateAllProxyLinks())

	for _, tool := range AllProxyTools() {
		toolPath := filepath.Join(binDir, PlatformBinaryName(tool))
		assert.FileExists(t, toolPath, "proxy link for %q should exist", tool)
	}
}

func TestCjvBinaryName_HasCorrectExtension(t *testing.T) {
	assert.Equal(t, PlatformBinaryName("cjv"), CjvBinaryName())
	if runtime.GOOS == "windows" {
		assert.Equal(t, "cjc.exe", PlatformBinaryName("cjc.exe"))
		assert.Equal(t, "cjc.EXE", PlatformBinaryName("cjc.EXE"))
	}
	winName, err := PlatformBinaryNameForTuple("cjc.exe", "win32-x64")
	require.NoError(t, err)
	assert.Equal(t, "cjc.exe", winName)
	winUpper, err := PlatformBinaryNameForTuple("cjc.EXE", "win32-x64")
	require.NoError(t, err)
	assert.Equal(t, "cjc.EXE", winUpper)
}

func TestResolveInstalledToolBinaryRejectsDirectory(t *testing.T) {
	tcDir := t.TempDir()
	dirAtTool := PlatformBinaryName(filepath.Join(tcDir, "bin", "cjc"))
	require.NoError(t, os.MkdirAll(dirAtTool, 0o755))

	_, err := ResolveInstalledToolBinary(tcDir, "cjc")
	var missing *cjverr.ToolNotInToolchainError
	require.ErrorAs(t, err, &missing)
}

func TestResolveInstalledToolBinaryRequiresExistingBinary(t *testing.T) {
	tcDir := t.TempDir()

	_, err := ResolveInstalledToolBinary(tcDir, "cjc")
	var missing *cjverr.ToolNotInToolchainError
	require.ErrorAs(t, err, &missing)

	expectedPath := filepath.Join(tcDir, "bin", "cjc")
	if runtime.GOOS == "windows" {
		expectedPath += ".exe"
	}
	assert.Equal(t, "cjc", missing.Tool)
	assert.Equal(t, expectedPath, missing.Path)
}

func TestResolveInstalledToolBinaryReturnsPathWhenPresent(t *testing.T) {
	tcDir := t.TempDir()
	binDir := filepath.Join(tcDir, "tools", "bin")
	require.NoError(t, os.MkdirAll(binDir, 0o755))

	for _, name := range []string{"cjpm", "cjcompat", "cjhead"} {
		toolPath := PlatformBinaryName(filepath.Join(binDir, name))
		require.NoError(t, os.WriteFile(toolPath, []byte("stub"), 0o755))

		resolved, err := ResolveInstalledToolBinary(tcDir, name)
		require.NoError(t, err)
		assert.Equal(t, toolPath, resolved)
	}
}

func TestResolveInstalledToolBinaryPreservesUnknownToolError(t *testing.T) {
	_, err := ResolveInstalledToolBinary(t.TempDir(), "not-a-proxy")
	var unknown *cjverr.UnknownToolError
	require.True(t, errors.As(err, &unknown))
}

func TestResolveInstalledToolBinaryForTupleUsesTupleHostSuffix(t *testing.T) {
	tcDir := t.TempDir()
	winCJC := filepath.Join(tcDir, "bin", "cjc.exe")
	require.NoError(t, os.MkdirAll(filepath.Dir(winCJC), 0o755))
	require.NoError(t, os.WriteFile(winCJC, []byte("stub"), 0o755))

	resolved, err := ResolveInstalledToolBinaryForTuple(tcDir, "cjc", "win32-x64")
	require.NoError(t, err)
	assert.Equal(t, winCJC, resolved)

	_, err = ResolveInstalledToolBinaryForTuple(tcDir, "cjc", "linux-x64")
	var missing *cjverr.ToolNotInToolchainError
	require.ErrorAs(t, err, &missing)
	assert.Equal(t, filepath.Join(tcDir, "bin", "cjc"), missing.Path)
}
