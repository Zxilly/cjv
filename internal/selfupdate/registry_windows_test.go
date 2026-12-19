//go:build windows

package selfupdate

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Zxilly/cjv/internal/config"
	"github.com/Zxilly/cjv/internal/config/configtest"
	"github.com/Zxilly/cjv/internal/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/sys/windows/registry"
)

func TestFindPathValueNameAndSetPathValue(t *testing.T) {
	keyPath := fmt.Sprintf(`Software\cjv-test-shell-windows-%d`, os.Getpid())
	key, _, err := registry.CreateKey(registry.CURRENT_USER, keyPath, registry.ALL_ACCESS)
	require.NoError(t, err)
	t.Cleanup(func() {
		_ = registry.DeleteKey(registry.CURRENT_USER, keyPath)
	})
	defer key.Close() //nolint:errcheck

	assert.Equal(t, "Path", findPathValueName(key))
	require.NoError(t, setPathValue(key, "PATH", `%USERPROFILE%\bin`))
	assert.Equal(t, "PATH", findPathValueName(key))

	got, valueType, err := key.GetStringValue("PATH")
	require.NoError(t, err)
	assert.Equal(t, uint32(registry.EXPAND_SZ), valueType)
	assert.Equal(t, `%USERPROFILE%\bin`, got)
}

func TestBroadcastSettingChangeDoesNotPanic(t *testing.T) {
	assert.NotPanics(t, broadcastSettingChange)
}

func TestAddAndRemovePathUsingProvidedRegistryKey(t *testing.T) {
	keyPath := fmt.Sprintf(`Software\cjv-test-shell-windows-path-%d`, os.Getpid())
	key, _, err := registry.CreateKey(registry.CURRENT_USER, keyPath, registry.ALL_ACCESS)
	require.NoError(t, err)
	t.Cleanup(func() {
		_ = registry.DeleteKey(registry.CURRENT_USER, keyPath)
	})
	defer key.Close() //nolint:errcheck

	require.NoError(t, setPathValue(key, "Path", `%USERPROFILE%\bin`))
	binDir := `C:\cjv-test-bin`
	require.NoError(t, removePathFromRegistryKey(key, binDir))
	require.NoError(t, addPathToRegistryKey(key, binDir))
	require.NoError(t, addPathToRegistryKey(key, binDir))

	got, _, err := key.GetStringValue("Path")
	require.NoError(t, err)
	entries := strings.Split(got, string(os.PathListSeparator))
	var count int
	for _, entry := range entries {
		if strings.EqualFold(entry, binDir) {
			count++
		}
	}
	assert.Equal(t, 1, count)

	require.NoError(t, removePathFromRegistryKey(key, binDir))
	got, _, err = key.GetStringValue("Path")
	require.NoError(t, err)
	assert.NotContains(t, strings.ToLower(got), strings.ToLower(binDir))
	require.NoError(t, removePathFromRegistryKey(key, binDir))
}

func guardedRegistry(t *testing.T) (binDir string) {
	t.Helper()
	if os.Getenv("CI") != "true" {
		t.Skip("registry PATH writes run only on CI")
	}
	home := t.TempDir()
	configtest.Isolate(t, home)
	t.Setenv(config.EnvNoPathSetup, "")
	guard, err := testutil.SaveRegistryPath()
	require.NoError(t, err)
	t.Cleanup(guard.Restore)
	return filepath.Join(home, "bin")
}

func registryPathCount(t *testing.T, binDir string) int {
	t.Helper()
	value, err := testutil.ReadRegistryPath()
	require.NoError(t, err)
	count := 0
	for _, entry := range strings.Split(value, string(os.PathListSeparator)) {
		if strings.EqualFold(entry, binDir) {
			count++
		}
	}
	return count
}

func TestConfigurePathAddsBinDirToRegistryOnce(t *testing.T) {
	binDir := guardedRegistry(t)
	ConfigurePath()
	ConfigurePath()
	assert.Equal(t, 1, registryPathCount(t, binDir))
}

func TestConfigurePathSkipsWhenDisabledByEnv(t *testing.T) {
	binDir := guardedRegistry(t)
	t.Setenv(config.EnvNoPathSetup, "1")
	ConfigurePath()
	assert.Equal(t, 0, registryPathCount(t, binDir))
}

func TestRemovePathUndoesConfigurePath(t *testing.T) {
	binDir := guardedRegistry(t)
	ConfigurePath()
	RemovePath()
	assert.Equal(t, 0, registryPathCount(t, binDir))
}

func TestEnsureConfiguresPathOnlyWhenPolicyAsks(t *testing.T) {
	binDir := guardedRegistry(t)
	require.NoError(t, Ensure(t.Context(), Policy{}))
	assert.Equal(t, 0, registryPathCount(t, binDir))
	require.NoError(t, Ensure(t.Context(), Policy{ConfigurePath: true}))
	assert.Equal(t, 1, registryPathCount(t, binDir))
}
