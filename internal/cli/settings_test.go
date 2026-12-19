package cli

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BurntSushi/toml"
	"github.com/Zxilly/cjv/internal/cjverr"
	"github.com/Zxilly/cjv/internal/config"
	"github.com/Zxilly/cjv/internal/config/configtest"
	"github.com/Zxilly/cjv/internal/i18n"
	"github.com/Zxilly/cjv/internal/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func executeSettings(t *testing.T, args ...string) error {
	t.Helper()
	_, err := executeSettingsOutput(t, args...)
	return err
}

func executeSettingsOutput(t *testing.T, args ...string) (string, error) {
	t.Helper()
	a := newApp("dev", "")
	a.root.SetErr(io.Discard)
	return executeWithOutput(t, a, args)
}

func decodeSettingsJSON(t *testing.T, args ...string) map[string]any {
	t.Helper()
	out, err := executeSettingsOutput(t, append(args, "--json")...)
	require.NoError(t, err)
	decoder := json.NewDecoder(strings.NewReader(out))
	var result map[string]any
	require.NoError(t, decoder.Decode(&result), out)
	require.ErrorIs(t, decoder.Decode(new(any)), io.EOF)
	return result
}

func TestSettingAndOverrideJSONContracts(t *testing.T) {
	configtest.Isolate(t, t.TempDir())
	for _, changed := range []bool{true, false} {
		result := decodeSettingsJSON(t, "set", "auto-install", "false")
		assert.Equal(t, "auto-install", result["key"])
		assert.Equal(t, false, result["value"])
		assert.Equal(t, changed, result["changed"])
	}
	result := decodeSettingsJSON(t, "set", "auto-self-update", "disable")
	assert.Equal(t, "disable", result["value"])
	result = decodeSettingsJSON(t, "set", "home", "")
	assert.Equal(t, "", result["value"])

	home, project := t.TempDir(), t.TempDir()
	configtest.Isolate(t, home)
	t.Chdir(project)
	result = decodeSettingsJSON(t, "override", "list")
	assert.Equal(t, []any{}, result["overrides"])
	result = decodeSettingsJSON(t, "override", "set", "lts-1.0.5")
	assert.Equal(t, config.NormalizePath(project), result["directory"])
	assert.Equal(t, "lts-1.0.5", result["toolchain"])
	result = decodeSettingsJSON(t, "override", "list")
	assert.Equal(t, []any{map[string]any{"directory": config.NormalizePath(project), "toolchain": "lts-1.0.5"}}, result["overrides"])
	_, err := executeSettingsOutput(t, "override", "unset", "typo")
	require.Error(t, err)
	result = decodeSettingsJSON(t, "override", "unset")
	assert.Equal(t, []any{config.NormalizePath(project)}, result["removed"])
	missing := config.NormalizePath(filepath.Join(home, "missing-project"))
	decodeSettingsJSON(t, "override", "set", "nightly", "--path", missing)
	result = decodeSettingsJSON(t, "override", "unset", "--nonexistent")
	assert.Equal(t, []any{missing}, result["removed"])
}

func TestDefaultCommandBehaviors(t *testing.T) {
	tmp := t.TempDir()
	configtest.Isolate(t, tmp)
	require.NoError(t, os.MkdirAll(filepath.Join(tmp, "toolchains", "lts-1.0.5"), 0o755))
	settings := config.DefaultSettings()
	settingsPath, err := config.SettingsPath()
	require.NoError(t, err)
	require.NoError(t, config.SaveSettings(&settings, settingsPath))

	require.NoError(t, executeSettings(t, "default", "lts-1.0.5"))
	reloaded, _ := config.LoadSettings(settingsPath)
	assert.Equal(t, "lts-1.0.5", reloaded.DefaultToolchain)

	require.NoError(t, executeSettings(t, "default", "none"))
	reloaded, _ = config.LoadSettings(settingsPath)
	assert.Empty(t, reloaded.DefaultToolchain)

	require.Error(t, executeSettings(t, "default", "sts-2.0.0-win32-x64-ohos"))

	home := t.TempDir()
	configtest.Isolate(t, home)
	t.Chdir(t.TempDir())
	t.Setenv("CJV_OFFLINE", "1")
	_, err = executeSettingsOutput(t, "--no-auto-install", "default", "lts-1.0.5")
	var missing *cjverr.ToolchainNotInstalledError
	require.ErrorAs(t, err, &missing)
	require.NoError(t, os.MkdirAll(filepath.Join(home, "toolchains", "lts-1.0.5"), 0o755))
	_, err = executeSettingsOutput(t, "--no-auto-install", "default", "lts-1.0.5")
	require.NoError(t, err)

	for _, tc := range []struct {
		name         string
		settings     bool
		defaultName  string
		wantText     string
		wantJSONName string
	}{
		{name: "set", settings: true, defaultName: "lts-1.0.5", wantText: "lts-1.0.5", wantJSONName: "lts-1.0.5"},
		{name: "unset", settings: true, wantText: i18n.T("NoDefaultToolchain", nil)},
		{name: "no settings file", wantText: i18n.T("NoDefaultToolchain", nil)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			configtest.Isolate(t, t.TempDir())
			if tc.settings {
				stg := config.DefaultSettings()
				stg.DefaultToolchain = tc.defaultName
				path, err := config.SettingsPath()
				require.NoError(t, err)
				require.NoError(t, config.SaveSettings(&stg, path))
			}
			out, err := executeSettingsOutput(t, "default")
			require.NoError(t, err)
			assert.Contains(t, out, tc.wantText)
			out, err = executeSettingsOutput(t, "default", "--json")
			require.NoError(t, err)
			var result struct {
				Toolchain string `json:"default_toolchain"`
			}
			require.NoError(t, json.Unmarshal([]byte(out), &result), out)
			assert.Equal(t, tc.wantJSONName, result.Toolchain)
		})
	}

	t.Setenv("CJV_OFFLINE", "")
	server := testutil.ValidMockServer(t)
	home2 := useManifest(t, server.URL)
	text, err := executeSettingsOutput(t, "default", "lts", "--json", "--quiet")
	require.NoError(t, err)
	require.True(t, json.Valid([]byte(text)))
	require.DirExists(t, filepath.Join(home2, "toolchains", "lts"))
	server.Close()
	require.NoError(t, os.MkdirAll(filepath.Join(home2, "toolchains", "sts-1.0.0"), 0o755))
	require.NoError(t, os.Remove(filepath.Join(home2, ".cjv", "layout-v2")))
	text, err = executeSettingsOutput(t, "default", "sts", "--json")
	require.NoError(t, err)
	require.True(t, json.Valid([]byte(text)))
}

func TestFallbackSettingsPreservation(t *testing.T) {
	dir := t.TempDir()
	configtest.Isolate(t, dir)
	fallback := filepath.Join(dir, "fallback.toml")
	t.Setenv(config.EnvFallbackSettings, fallback)
	require.NoError(t, os.WriteFile(fallback, []byte(`dist_server = "https://old.example/cjv"
default_toolchain = "lts-1.0.5"
auto_self_update = "disable"
auto_install = false
`), 0o600))

	require.NoError(t, executeSettings(t, "set", "auto-install", "true"))
	path, err := config.SettingsPath()
	require.NoError(t, err)
	var stored map[string]any
	_, err = toml.DecodeFile(path, &stored)
	require.NoError(t, err)
	assert.Equal(t, true, stored["auto_install"])
	for _, key := range []string{"dist_server", "default_toolchain", "auto_self_update", "manifest_url"} {
		assert.NotContains(t, stored, key)
	}

	require.NoError(t, os.WriteFile(fallback, []byte(`dist_server = "https://new.example/cjv"
default_toolchain = "lts-1.0.6"
auto_self_update = "check"
auto_install = false
`), 0o600))
	config.ResetDefaultSettingsFileCache()
	_, loaded, err := config.LoadDefaultSettings()
	require.NoError(t, err)
	assert.Equal(t, "https://new.example/cjv", loaded.DistServer)
	assert.Equal(t, "lts-1.0.6", loaded.DefaultToolchain)
	assert.Equal(t, "check", loaded.AutoSelfUpdate)
	assert.True(t, loaded.AutoInstall)

	dir2 := t.TempDir()
	configtest.Isolate(t, dir2)
	t.Setenv(config.EnvHome, "")
	fallback2 := filepath.Join(dir2, "fallback.toml")
	t.Setenv(config.EnvFallbackSettings, fallback2)
	require.NoError(t, os.WriteFile(fallback2, []byte("home = '"+filepath.Join(dir2, "managed")+"'\n"), 0o600))
	require.NoError(t, executeSettings(t, "set", "home", ""))
	config.ResetDefaultSettingsFileCache()
	resolvedHome, err := config.Home()
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(dir2, ".cjv"), resolvedHome)
}

func TestOverrideSetAndHomeSettings(t *testing.T) {
	tmp := t.TempDir()
	dir := t.TempDir()
	configtest.Isolate(t, tmp)

	require.NoError(t, executeSettings(t, "override", "set", "1.0.5", "--path", dir))
	settingsPath, err := config.SettingsPath()
	require.NoError(t, err)
	settings, err := config.LoadSettings(settingsPath)
	require.NoError(t, err)
	assert.Equal(t, "1.0.5", settings.Overrides[config.NormalizePath(dir)])

	require.Error(t, executeSettings(t, "override", "set", "sts-2.0.0-win32-x64-ohos", "--path", dir))
	require.NoError(t, executeSettings(t, "override", "unset", "--path", dir))
	require.Error(t, executeSettings(t, "override", "unset", "--path", dir))

	require.NoError(t, executeSettings(t, "set", "auto-self-update", config.AutoSelfUpdateDisable))
	require.NoError(t, executeSettings(t, "set", "auto-install", "false"))
	require.NoError(t, executeSettings(t, "set", "default-host", "linux-amd64"))
	require.Error(t, executeSettings(t, "set", "auto-self-update", "sometimes"))
	require.Error(t, executeSettings(t, "set", "auto-install", "maybe"))
	require.Error(t, executeSettings(t, "set", "default-host", "plan9-amd64"))

	tmp2 := t.TempDir()
	configtest.Isolate(t, tmp2)
	t.Setenv(config.EnvHome, "")
	target := filepath.Join(tmp2, "data")
	require.NoError(t, executeSettings(t, "set", "home", target))
	config.ResetDefaultSettingsFileCache()
	got, src, err := config.ResolveHomeWithSource()
	require.NoError(t, err)
	expectedAbs, _ := filepath.Abs(target)
	assert.Equal(t, expectedAbs, got)
	assert.Equal(t, config.HomeSourcePersisted, src)

	envHome := filepath.Join(tmp2, "env-home")
	t.Setenv(config.EnvHome, envHome)
	got, src, err = config.ResolveHomeWithSource()
	require.NoError(t, err)
	assert.Equal(t, envHome, got)
	assert.Equal(t, config.HomeSourceEnv, src)

	t.Setenv(config.EnvHome, "")
	require.NoError(t, executeSettings(t, "set", "home", ""))
	config.ResetDefaultSettingsFileCache()
	got, src, err = config.ResolveHomeWithSource()
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(tmp2, ".cjv"), got)
	assert.Equal(t, config.HomeSourceDefault, src)
}
