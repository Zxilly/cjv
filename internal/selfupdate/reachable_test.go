package selfupdate

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/Zxilly/cjv/internal/config"
	"github.com/Zxilly/cjv/internal/config/configtest"
	"github.com/Zxilly/cjv/internal/fsops"
	"github.com/Zxilly/cjv/internal/sdktools"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func envScriptNames() []string {
	if runtime.GOOS == "windows" {
		return []string{"env.ps1", "env.bat"}
	}
	return []string{"env"}
}

func TestEnsureWaitsBeforeCleaningAnActiveSelfUpdate(t *testing.T) {
	home := t.TempDir()
	configtest.Isolate(t, home)
	lock, err := LockManaged(t.Context())
	require.NoError(t, err)
	bin := filepath.Join(home, "bin")
	require.NoError(t, os.MkdirAll(bin, 0o755))
	staged := filepath.Join(bin, "."+sdktools.CjvBinaryName()+".new")
	require.NoError(t, os.WriteFile(staged, []byte("active replacement"), 0o755))
	var ensureErr error
	done := make(chan struct{})
	go func() {
		ensureErr = Ensure(t.Context(), Policy{})
		close(done)
	}()
	defer func() {
		_ = lock.Close()
		<-done
	}()
	select {
	case <-done:
		t.Error("managed setup must wait for the active self-update lock")
	case <-time.After(80 * time.Millisecond):
	}
	assert.FileExists(t, staged, "setup must not delete another updater's staged binary")
	require.NoError(t, lock.Close())
	<-done
	require.NoError(t, ensureErr)
	assert.NoFileExists(t, staged, "interrupted leftovers can be cleaned after owning the lock")
}

func TestEnsureEstablishesManagedBinaryProxyLinksAndOptionalEnvScripts(t *testing.T) {
	home := t.TempDir()
	configtest.Isolate(t, home)
	t.Setenv(config.EnvNoPathSetup, "1")

	require.NoError(t, Ensure(t.Context(), Policy{}))

	binDir := filepath.Join(home, "bin")
	assert.FileExists(t, filepath.Join(binDir, sdktools.CjvBinaryName()))
	for _, tool := range sdktools.AllProxyTools() {
		assert.FileExists(t, filepath.Join(binDir, sdktools.PlatformBinaryName(tool)), tool)
	}
	for _, name := range envScriptNames() {
		assert.NoFileExists(t, filepath.Join(home, name))
	}

	require.NoError(t, Ensure(t.Context(), Policy{EnvScripts: true}))
	for _, name := range envScriptNames() {
		assert.FileExists(t, filepath.Join(home, name))
	}
}

func TestEnsureKeepsOrReplacesManagedBinaryPerPolicy(t *testing.T) {
	home := t.TempDir()
	configtest.Isolate(t, home)
	t.Setenv(config.EnvNoPathSetup, "1")
	binDir := filepath.Join(home, "bin")
	require.NoError(t, os.MkdirAll(binDir, 0o755))
	managed := filepath.Join(binDir, sdktools.CjvBinaryName())
	require.NoError(t, os.WriteFile(managed, []byte("stale"), 0o755))

	require.NoError(t, Ensure(t.Context(), Policy{}))
	data, err := os.ReadFile(managed)
	require.NoError(t, err)
	assert.Equal(t, "stale", string(data))

	require.NoError(t, Ensure(t.Context(), Policy{ForceManagedBinary: true}))
	data, err = os.ReadFile(managed)
	require.NoError(t, err)
	assert.NotEqual(t, "stale", string(data))
	assert.FileExists(t, filepath.Join(binDir, sdktools.PlatformBinaryName("cjc")))
}

func TestWritePosixEnvScriptAndEscaping(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "env")
	binDir := "/home/testuser/.cjv/bin"

	require.NoError(t, writePosixEnvScript(path, binDir))
	content, err := os.ReadFile(path)
	require.NoError(t, err)
	s := string(content)
	assert.Contains(t, s, binDir)
	assert.Contains(t, s, "export PATH=")
	assert.Contains(t, s, `case ":${PATH}:"`)

	unsafeBin := `/tmp/cjv"; touch /tmp/pwn; echo "$HOME/bin`
	require.NoError(t, writePosixEnvScript(path, unsafeBin))
	content, err = os.ReadFile(path)
	require.NoError(t, err)
	s = string(content)
	assert.NotContains(t, s, `"/tmp/cjv"; touch /tmp/pwn`)
	assert.Contains(t, s, `\"; touch /tmp/pwn`)
	assert.Contains(t, s, `\$HOME`)
}

func TestWindowsEnvScriptsAreSelfLocatingASCII(t *testing.T) {
	dir := t.TempDir()

	ps1 := filepath.Join(dir, "env.ps1")
	require.NoError(t, writePowerShellEnvScript(ps1))
	bat := filepath.Join(dir, "env.bat")
	require.NoError(t, writeBatEnvScript(bat))

	for _, c := range []struct {
		path   string
		marker string
	}{
		{ps1, `Join-Path $PSScriptRoot 'bin'`},
		{bat, `set "cjvBin=%~dp0bin"`},
	} {
		content, err := os.ReadFile(c.path)
		require.NoError(t, err)
		assert.Contains(t, string(content), c.marker)
		for i, b := range content {
			if b > 0x7F {
				t.Fatalf("%s has non-ASCII byte at offset %d", filepath.Base(c.path), i)
			}
		}
	}

	batText, err := os.ReadFile(bat)
	require.NoError(t, err)
	assert.Contains(t, string(batText), `for %%P in ("%PATH:;=" "%") do (`)
	assert.Contains(t, string(batText), `if /I "%%~P"=="%cjvBin%"`)
}

func TestWriteEnvScriptsForCurrentOS(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, writeEnvScripts(dir, "/home/testuser/.cjv/bin"))

	var expected, unexpected []string
	if runtime.GOOS == "windows" {
		expected = []string{"env.ps1", "env.bat"}
		unexpected = []string{"env"}
	} else {
		expected = []string{"env"}
		unexpected = []string{"env.ps1", "env.bat"}
	}
	for _, name := range expected {
		assert.FileExists(t, filepath.Join(dir, name))
	}
	for _, name := range unexpected {
		assert.NoFileExists(t, filepath.Join(dir, name))
	}
}

func TestShellConfigBlockOperations(t *testing.T) {
	rcPath := filepath.Join(t.TempDir(), ".bashrc")
	existing := "# My custom config\nexport EDITOR=vim\n"
	require.NoError(t, fsops.WriteFileAtomic(rcPath, []byte(existing), 0o644))

	binDir := "/home/user/.cjv/bin"
	require.NoError(t, addPathToShellConfig(rcPath, binDir))
	firstContent, err := os.ReadFile(rcPath)
	require.NoError(t, err)
	assert.Contains(t, string(firstContent), "export EDITOR=vim")
	assert.Contains(t, string(firstContent), binDir)
	assert.Equal(t, 1, strings.Count(string(firstContent), markerStart))

	require.NoError(t, addPathToShellConfig(rcPath, binDir))
	secondContent, err := os.ReadFile(rcPath)
	require.NoError(t, err)
	assert.Equal(t, firstContent, secondContent)

	// Updating CJV_HOME replaces the existing marker block in-place while preserving surrounding content.
	newBinDir := "/custom/cjv/bin"
	require.NoError(t, fsops.WriteFileAtomic(rcPath, append(secondContent, []byte("# trailing user line\n")...), 0o644))
	require.NoError(t, addPathToShellConfig(rcPath, newBinDir))
	updatedContent, err := os.ReadFile(rcPath)
	require.NoError(t, err)
	assert.Equal(t, 1, strings.Count(string(updatedContent), markerStart))
	assert.Contains(t, string(updatedContent), newBinDir)
	assert.NotContains(t, string(updatedContent), binDir)
	assert.Contains(t, string(updatedContent), "# trailing user line\n")

	require.NoError(t, removePathFromShellConfig(rcPath))
	cleaned, err := os.ReadFile(rcPath)
	require.NoError(t, err)
	assert.Equal(t, existing+"# trailing user line\n", string(cleaned))

	brokenRC := filepath.Join(t.TempDir(), ".brokenrc")
	require.NoError(t, os.WriteFile(brokenRC, []byte(markerStart+"\nexport PATH=foo\n"), 0o644))
	require.Error(t, addPathToShellConfig(brokenRC, newBinDir))

	require.NoError(t, removePathFromShellConfig(rcPath))
	require.NoError(t, removePathFromShellConfig(filepath.Join(t.TempDir(), "nonexistent")))

	fishPath := filepath.Join(t.TempDir(), "config.fish")
	require.NoError(t, addPathToFishConfig(fishPath, binDir))
	fishContent, err := os.ReadFile(fishPath)
	require.NoError(t, err)
	assert.Contains(t, string(fishContent), "fish_add_path")
	assert.Contains(t, string(fishContent), binDir)

	posix, _ := ShellConfigPaths()
	assert.NotNil(t, posix)
	home, err := os.UserHomeDir()
	require.NoError(t, err)
	assert.Contains(t, posix, filepath.Join(home, ".mkshrc"))

	assert.Equal(t, os.FileMode(0o644), filePermOrDefault(filepath.Join(t.TempDir(), "no-file"), 0o644))
	assert.NotZero(t, filePermOrDefault(fishPath, 0o644))
}
