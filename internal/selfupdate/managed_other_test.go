//go:build !windows

package selfupdate

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Zxilly/cjv/internal/config"
	"github.com/Zxilly/cjv/internal/config/configtest"
	"github.com/Zxilly/cjv/internal/sdktools"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func fileIsHidden(t *testing.T, _ string) bool {
	t.Helper()
	return false
}

func TestUninstallHomeUnix(t *testing.T) {
	_, err := UninstallHome("/")
	require.Error(t, err)

	home := t.TempDir()
	_, err = UninstallHome(home)
	require.Error(t, err)

	managed := filepath.Join(home, "bin", sdktools.CjvBinaryName())
	require.NoError(t, os.MkdirAll(filepath.Dir(managed), 0o755))
	require.NoError(t, os.WriteFile(managed, []byte("exe"), 0o755))

	deferred, err := UninstallHome(home)
	require.NoError(t, err)
	assert.False(t, deferred)
	assert.NoDirExists(t, home)
}

var shellRCFiles = []string{".profile", ".bashrc", ".zshrc", ".zprofile", ".config/fish/config.fish"}

func fakeUserHome(t *testing.T) (userHome, binDir string) {
	t.Helper()
	cjvHome := t.TempDir()
	configtest.Isolate(t, cjvHome)
	userHome = t.TempDir()
	t.Setenv("HOME", userHome)
	t.Setenv(config.EnvNoPathSetup, "")
	for _, rc := range shellRCFiles {
		path := filepath.Join(userHome, rc)
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
		require.NoError(t, os.WriteFile(path, []byte("# existing\n"), 0o644))
	}
	return userHome, filepath.Join(cjvHome, "bin")
}

func readRC(t *testing.T, userHome, rc string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(userHome, rc))
	require.NoError(t, err)
	return string(data)
}

func TestConfigurePathWritesEveryShellConfigOnce(t *testing.T) {
	userHome, binDir := fakeUserHome(t)

	ConfigurePath()
	ConfigurePath()

	for _, rc := range shellRCFiles {
		content := readRC(t, userHome, rc)
		assert.Equal(t, 1, strings.Count(content, markerStart), rc)
		assert.Contains(t, content, binDir, rc)
		assert.Contains(t, content, "# existing", rc)
		if strings.HasSuffix(rc, "config.fish") {
			assert.Contains(t, content, "fish_add_path", rc)
		} else {
			assert.Contains(t, content, "export PATH=", rc)
		}
	}
}

func TestConfigurePathSkipsWhenDisabledByEnv(t *testing.T) {
	userHome, _ := fakeUserHome(t)
	t.Setenv(config.EnvNoPathSetup, "1")

	ConfigurePath()

	for _, rc := range shellRCFiles {
		assert.Equal(t, "# existing\n", readRC(t, userHome, rc), rc)
	}
}

func TestRemovePathUndoesConfigurePath(t *testing.T) {
	userHome, _ := fakeUserHome(t)

	ConfigurePath()
	RemovePath()

	for _, rc := range shellRCFiles {
		assert.Equal(t, "# existing\n", readRC(t, userHome, rc), rc)
	}
}

func TestEnsureConfiguresPathOnlyWhenPolicyAsks(t *testing.T) {
	userHome, binDir := fakeUserHome(t)

	require.NoError(t, Ensure(t.Context(), Policy{}))
	for _, rc := range shellRCFiles {
		assert.NotContains(t, readRC(t, userHome, rc), markerStart, rc)
	}

	require.NoError(t, Ensure(t.Context(), Policy{ConfigurePath: true}))
	for _, rc := range shellRCFiles {
		assert.Contains(t, readRC(t, userHome, rc), binDir, rc)
	}
}
