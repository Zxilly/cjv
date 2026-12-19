package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/Zxilly/cjv/internal/cjverr"
	"github.com/Zxilly/cjv/internal/component"
	"github.com/Zxilly/cjv/internal/config"
	"github.com/Zxilly/cjv/internal/config/configtest"
	sdktarget "github.com/Zxilly/cjv/internal/target"
	"github.com/Zxilly/cjv/internal/toolchain"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func setupFakeToolchainForCLI(t *testing.T, home, name string) string {
	t.Helper()
	tcDir := filepath.Join(home, "toolchains", name)
	binDir := filepath.Join(tcDir, "bin")
	require.NoError(t, os.MkdirAll(binDir, 0o755))
	require.NoError(t, os.MkdirAll(filepath.Join(tcDir, "tools", "bin"), 0o755))
	require.NoError(t, os.MkdirAll(filepath.Join(tcDir, "tools", "lib"), 0o755))
	require.NoError(t, os.MkdirAll(filepath.Join(tcDir, "runtime", "lib", hostBackendFixture()), 0o755))
	cjcName := "cjc"
	if runtime.GOOS == "windows" {
		cjcName = "cjc.exe"
	}
	require.NoError(t, os.WriteFile(filepath.Join(binDir, cjcName), []byte("stub"), 0o755))
	return tcDir
}

func hostBackendFixture() string {
	osName := runtime.GOOS
	switch osName {
	case "darwin":
		osName = "mac"
	case "openharmony":
		osName = "linux_ohos"
	}
	arch := runtime.GOARCH
	switch arch {
	case "amd64":
		arch = "x86_64"
	case "arm64":
		arch = "aarch64"
	}
	return osName + "_" + arch + "_cjnative"
}

func executeEnvsetup(t *testing.T, args ...string) (string, error) {
	t.Helper()
	a := newApp("dev", "")
	var buf bytes.Buffer
	a.root.SetOut(&buf)
	a.root.SetErr(&buf)
	err := a.execute(append([]string{"envsetup"}, args...))
	return buf.String(), err
}

func TestEnvsetupRun_NoToolchain(t *testing.T) {
	home := t.TempDir()
	configtest.Isolate(t, home)
	t.Setenv("CJV_TOOLCHAIN", "")
	config.ResetDefaultSettingsFileCache()
	config.ResetCachedUserHomeDir()

	settings := config.DefaultSettings()
	require.NoError(t, config.SaveSettings(&settings, filepath.Join(home, ".cjv", "settings.toml")))
	t.Chdir(t.TempDir())

	_, err := executeEnvsetup(t)
	var noTC *cjverr.NoToolchainConfiguredError
	assert.ErrorAs(t, err, &noTC)
}

func TestEnvsetupRun_OutputContainsExport(t *testing.T) {
	home := t.TempDir()
	configtest.Isolate(t, home)
	t.Setenv("CJV_TOOLCHAIN", "")
	config.ResetDefaultSettingsFileCache()
	config.ResetCachedUserHomeDir()

	setupFakeToolchainForCLI(t, home, "lts-1.0.5")
	require.NoError(t, os.MkdirAll(filepath.Join(home, "bin"), 0o755))

	settings := config.DefaultSettings()
	settings.DefaultToolchain = "lts-1.0.5"
	require.NoError(t, config.SaveSettings(&settings, filepath.Join(home, ".cjv", "settings.toml")))
	t.Chdir(t.TempDir())

	out, err := executeEnvsetup(t, "--shell=bash")
	require.NoError(t, err)
	assert.Contains(t, out, "export ")
	assert.Contains(t, out, "lts-1.0.5")
	assert.NotContains(t, out, "CJV_TOOLCHAIN")
	assert.NotContains(t, out, "CJV_RECURSION_COUNT")
}

func TestEnvsetupRunJSONOutputsIngredients(t *testing.T) {
	home := t.TempDir()
	configtest.Isolate(t, home)
	t.Setenv("CJV_TOOLCHAIN", "")
	t.Setenv("LD_LIBRARY_PATH", "/inherited-library")
	t.Setenv("DYLD_LIBRARY_PATH", "/inherited-library")
	config.ResetDefaultSettingsFileCache()
	config.ResetCachedUserHomeDir()

	tcDir := setupFakeToolchainForCLI(t, home, "lts-1.0.5")
	require.NoError(t, os.MkdirAll(filepath.Join(home, "bin"), 0o755))
	require.NoError(t, component.WriteManifest(tcDir, component.Stdx, []string{"dynamic/libfoo"}))

	settings := config.DefaultSettings()
	require.NoError(t, config.SaveSettings(&settings, filepath.Join(home, ".cjv", "settings.toml")))
	t.Chdir(t.TempDir())

	raw, err := executeEnvsetup(t, "--json", "+lts-1.0.5")
	require.NoError(t, err)
	assert.Contains(t, raw, `"targets":[]`)
	assert.Contains(t, raw, `"components":[]`)

	var got envsetupJSONResult
	require.NoError(t, json.Unmarshal([]byte(raw), &got))
	assert.Equal(t, 1, got.SchemaVersion)
	assert.Equal(t, "lts-1.0.5", got.Toolchain.Name)
	assert.Equal(t, tcDir, got.Toolchain.Root)
	assert.Equal(t, "argument", got.Toolchain.Source)
	assert.Equal(t, home, got.CJV.Home)
	assert.Equal(t, filepath.Join(home, "bin"), got.CJV.Bin)
	assert.Equal(t, tcDir, got.Env.Vars["CANGJIE_HOME"])
	assert.NotContains(t, got.Env.Vars, "CJV_TOOLCHAIN")
	assert.NotContains(t, got.Env.Vars, "CJV_RECURSION_COUNT")
	assert.NotContains(t, raw, "/inherited-library")
	assert.Contains(t, got.Env.Vars, component.EnvStdxDynamic)
	assert.Contains(t, got.Env.Path.Prepend, filepath.Join(tcDir, "bin"))

	if runtime.GOOS == "windows" {
		assert.Nil(t, got.Env.LibraryPath.Key)
		assert.Empty(t, got.Env.LibraryPath.Prepend)
	} else {
		require.NotNil(t, got.Env.LibraryPath.Key)
		assert.NotEmpty(t, got.Env.LibraryPath.Prepend)
	}
}

func TestEnvsetupRunJSONTargetDefaultAndErrorEnvelope(t *testing.T) {
	home := t.TempDir()
	configtest.Isolate(t, home)
	t.Setenv("CJV_TOOLCHAIN", "")
	config.ResetDefaultSettingsFileCache()
	config.ResetCachedUserHomeDir()

	setupFakeToolchainForCLI(t, home, "lts-1.0.5")
	require.NoError(t, os.MkdirAll(filepath.Join(home, "bin"), 0o755))

	tuple, err := sdktarget.CurrentTargetTuple("", "ohos")
	require.NoError(t, err)
	targetName := toolchain.ToolchainName{Channel: toolchain.LTS, Version: "1.0.5", Target: tuple}.String()
	targetDir := setupFakeToolchainForCLI(t, home, targetName)

	settings := config.DefaultSettings()
	settings.DefaultToolchain = "lts-1.0.5"
	require.NoError(t, config.SaveSettings(&settings, filepath.Join(home, ".cjv", "settings.toml")))
	t.Chdir(t.TempDir())

	raw, err := executeEnvsetup(t, "--json", "+lts-1.0.5", "--target", "ohos")
	require.NoError(t, err)
	var got envsetupJSONResult
	require.NoError(t, json.Unmarshal([]byte(raw), &got))
	assert.Equal(t, "lts-1.0.5", got.Toolchain.Name)
	assert.Equal(t, targetDir, got.Toolchain.Root)
	assert.Equal(t, []string{"ohos"}, got.Toolchain.Targets)

	raw, err = executeEnvsetup(t, "--json")
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal([]byte(raw), &got))
	assert.Equal(t, "default", got.Toolchain.Source)
	assert.False(t, strings.Contains(raw, "CJV_RECURSION_COUNT"))

	home2 := t.TempDir()
	configtest.Isolate(t, home2)
	t.Setenv("CJV_TOOLCHAIN", "")
	config.ResetDefaultSettingsFileCache()
	emptySettings := config.DefaultSettings()
	require.NoError(t, config.SaveSettings(&emptySettings, filepath.Join(home2, ".cjv", "settings.toml")))
	t.Chdir(t.TempDir())

	raw, err = executeEnvsetup(t, "--json")
	require.Error(t, err)
	var envelope struct {
		Error struct {
			Code    string         `json:"code"`
			Message string         `json:"message"`
			Details map[string]any `json:"details"`
		} `json:"error"`
	}
	require.NoError(t, json.Unmarshal([]byte(raw), &envelope))
	assert.Equal(t, "NO_TOOLCHAIN_CONFIGURED", envelope.Error.Code)

	// Dual +selector across root and envsetup must fail with RootMultipleSelectors.
	a := newApp("dev", "")
	var buf bytes.Buffer
	a.root.SetOut(&buf)
	a.root.SetErr(&buf)
	require.Error(t, a.execute([]string{"+lts", "envsetup", "+sts"}))

	aExec := newApp("dev", "")
	aExec.root.SetOut(&buf)
	aExec.root.SetErr(&buf)
	require.Error(t, aExec.execute([]string{"+lts", "exec", "+sts", "cjc"}))
}
