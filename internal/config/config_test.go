package config

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMain(m *testing.M) {
	ResetDefaultSettingsFileCache()
	os.Exit(m.Run())
}

func isolateForTest(t *testing.T, tmpDir string) {
	t.Helper()
	t.Setenv(EnvHome, tmpDir)
	t.Setenv(EnvConfigFile, "")
	t.Setenv(EnvAutoInstall, "")
	SetUserHomeDirOverrideForTest(tmpDir)
	ResetDefaultSettingsFileCache()
	t.Cleanup(func() {
		SetUserHomeDirOverrideForTest("")
		ResetDefaultSettingsFileCache()
	})
}

func TestHomeResolution(t *testing.T) {
	t.Run("default user home", func(t *testing.T) {
		tmp := t.TempDir()
		isolateForTest(t, tmp)
		t.Setenv(EnvHome, "")
		got, src, err := ResolveHomeWithSource()
		require.NoError(t, err)
		assert.Equal(t, filepath.Join(tmp, ".cjv"), got)
		assert.Equal(t, HomeSourceDefault, src)
		assert.Equal(t, "default", src.String())
	})

	t.Run("persisted home wins over default", func(t *testing.T) {
		tmp := t.TempDir()
		isolateForTest(t, tmp)
		t.Setenv(EnvHome, "")
		persisted := filepath.Join(tmp, "persisted-home")
		s := DefaultSettings()
		s.Home = persisted
		require.NoError(t, SaveSettings(&s, filepath.Join(tmp, ".cjv", "settings.toml")))
		ResetDefaultSettingsFileCache()

		got, src, err := ResolveHomeWithSource()
		require.NoError(t, err)
		assert.Equal(t, filepath.Clean(persisted), got)
		assert.Equal(t, HomeSourcePersisted, src)
		assert.Equal(t, "persisted", src.String())
	})

	t.Run("env wins over persisted", func(t *testing.T) {
		tmp := t.TempDir()
		isolateForTest(t, tmp)
		persisted := filepath.Join(tmp, "persisted-home")
		s := DefaultSettings()
		s.Home = persisted
		require.NoError(t, SaveSettings(&s, filepath.Join(tmp, ".cjv", "settings.toml")))
		ResetDefaultSettingsFileCache()

		got, src, err := ResolveHomeWithSource()
		require.NoError(t, err)
		assert.Equal(t, filepath.Clean(tmp), got)
		assert.Equal(t, HomeSourceEnv, src)
		assert.Equal(t, "env", src.String())
	})

	t.Run("rejects relative CJV_HOME and ignores whitespace", func(t *testing.T) {
		t.Setenv(EnvHome, "relative/cjv")
		_, err := Home()
		require.Error(t, err)

		tmp := t.TempDir()
		isolateForTest(t, tmp)
		t.Setenv(EnvHome, "   ")
		home, err := Home()
		require.NoError(t, err)
		assert.Equal(t, filepath.Join(tmp, ".cjv"), home)
	})

	t.Run("SettingsPath ignores CJV_HOME and honors CJV_CONFIG_FILE", func(t *testing.T) {
		tmp := t.TempDir()
		isolateForTest(t, tmp)
		t.Setenv(EnvHome, t.TempDir())
		got, err := SettingsPath()
		require.NoError(t, err)
		assert.Equal(t, filepath.Join(tmp, ".cjv", "settings.toml"), got)

		explicit := filepath.Join(t.TempDir(), "ci", "settings.toml")
		t.Setenv(EnvConfigFile, explicit)
		got, err = SettingsPath()
		require.NoError(t, err)
		assert.Equal(t, explicit, got)
	})
}

func TestOpenHarmonyUserHomeValidation(t *testing.T) {
	for _, home := range []string{"", ".", "/", "relative"} {
		assert.Error(t, validateUserHome(home, "openharmony"), home)
	}
	require.NoError(t, validateUserHome(t.TempDir(), "openharmony"))
	for _, goos := range []string{"linux", "darwin", "windows"} {
		require.NoError(t, validateUserHome("/", goos))
	}
}

func TestLayoutPathsAndEnsureDirs(t *testing.T) {
	home := t.TempDir()
	t.Setenv(EnvHome, home)
	require.NoError(t, EnsureDirs())
	assert.DirExists(t, filepath.Join(home, "toolchains"))
	assert.DirExists(t, filepath.Join(home, "bin"))
	assert.DirExists(t, filepath.Join(home, "downloads"))

	tcDir, err := ToolchainDirFor("lts-1.0.5")
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(home, "toolchains", "lts-1.0.5"), tcDir)

	docsDir, err := DocsDirFor("lts-1.0.5")
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(home, "docs", "lts-1.0.5"), docsDir)

	stdxDir, err := StdxDirFor("lts-1.0.5")
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(home, "stdx", "lts-1.0.5"), stdxDir)

	binDir, err := BinDir()
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(home, "bin"), binDir)

	dlDir, err := DownloadsDir()
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(home, "downloads"), dlDir)

	assert.True(t, IsScratchName("lts.staging"))
	assert.True(t, IsScratchName("lts.old"))
	assert.True(t, IsScratchName("LTS.STAGING"))
	assert.True(t, IsScratchName("LTS.Old"))
	assert.False(t, IsScratchName("lts"))
	assert.True(t, IsHistoryID("20261026T000000.000000000Z-aabbccddeeff"))
	assert.False(t, IsHistoryID("../escape"))
}

func TestDefaultSettingsFileCacheAndHomeReset(t *testing.T) {
	home1 := t.TempDir()
	home2 := t.TempDir()

	isolateForTest(t, home1)
	sf1, err := DefaultSettingsFile()
	require.NoError(t, err)
	sf1Again, err := DefaultSettingsFile()
	require.NoError(t, err)
	assert.Same(t, sf1, sf1Again)

	isolateForTest(t, home2)
	sf2, err := DefaultSettingsFile()
	require.NoError(t, err)
	assert.NotSame(t, sf1, sf2)
	assert.Equal(t, filepath.Join(home2, ".cjv", "settings.toml"), sf2.Path())

	ResetCachedUserHomeDir()
	h, err := cachedUserHomeDir()
	require.NoError(t, err)
	assert.NotEmpty(t, h)
}
