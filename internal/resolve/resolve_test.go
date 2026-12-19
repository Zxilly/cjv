package resolve

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/Zxilly/cjv/internal/cjverr"
	"github.com/Zxilly/cjv/internal/component"
	"github.com/Zxilly/cjv/internal/config"
	"github.com/Zxilly/cjv/internal/config/configtest"
	"github.com/Zxilly/cjv/internal/env"
	"github.com/Zxilly/cjv/internal/progress"
	"github.com/Zxilly/cjv/internal/sdktools"
	sdktarget "github.com/Zxilly/cjv/internal/target"
	"github.com/Zxilly/cjv/internal/testutil"
	"github.com/Zxilly/cjv/internal/toolchain"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func setupFakeToolchain(t *testing.T, home, name string) string {
	t.Helper()
	tcDir := filepath.Join(home, "toolchains", name)
	binDir := filepath.Join(tcDir, "bin")
	require.NoError(t, os.MkdirAll(binDir, 0o755))

	cjcName := "cjc"
	if runtime.GOOS == "windows" {
		cjcName = "cjc.exe"
	}
	require.NoError(t, os.WriteFile(filepath.Join(binDir, cjcName), []byte("stub"), 0o755))
	return tcDir
}

func TestShouldAutoInstall_RespectsExplicitSetting(t *testing.T) {
	s := config.DefaultSettings()

	s.AutoInstall = true
	enabled, err := shouldAutoInstall(t.Context(), &s)
	require.NoError(t, err)
	assert.True(t, enabled, "should auto-install when explicitly enabled")

	s.AutoInstall = false
	enabled, err = shouldAutoInstall(t.Context(), &s)
	require.NoError(t, err)
	assert.False(t, enabled, "should not auto-install when explicitly disabled")
}

func TestActivePreparesHostThroughProductionInstaller(t *testing.T) {
	home := t.TempDir()
	configtest.Isolate(t, home)
	t.Setenv(config.EnvNoPathSetup, "1")
	server := testutil.ValidMockServer(t)
	sf, err := config.DefaultSettingsFile()
	require.NoError(t, err)
	url := server.URL + "/sdk-versions.json"
	autoInstall := true
	_, err = sf.Update(config.SettingsUpdate{ManifestURL: &url, AutoInstall: &autoInstall})
	require.NoError(t, err)
	require.Nil(t, AutoInstallFunc, "exercise the production lifecycle adapter")

	active, err := Active(t.Context(), "lts")
	require.NoError(t, err)
	assert.Equal(t, "lts", active.Name)
	assert.Equal(t, filepath.Join(home, "toolchains", "lts"), active.Dir)
	installed, err := toolchain.InstalledRelease(active.Dir)
	require.NoError(t, err)
	assert.Equal(t, "lts-1.0.5", installed.String())
}

func TestLegacyMigrationKeepsTargetsAlignedWithSelectedHost(t *testing.T) {
	for _, matching := range []bool{false, true} {
		t.Run(map[bool]string{false: "missing", true: "installed"}[matching], func(t *testing.T) {
			home := t.TempDir()
			configtest.Isolate(t, home)
			require.NoError(t, config.EnsureDirs())
			tuple, err := sdktarget.CurrentTargetTuple("", "ohos")
			require.NoError(t, err)
			names := []string{"sts-2.0.0", "sts-3.0.0-" + tuple}
			if matching {
				names = append(names, "sts-2.0.0-"+tuple)
			}
			for _, name := range names {
				require.NoError(t, os.MkdirAll(filepath.Join(home, "toolchains", name), 0o755))
			}
			active, err := ActiveTarget(t.Context(), "sts", "ohos")
			if matching {
				require.NoError(t, err)
				record, err := toolchain.ReadInstallation(active.Dir)
				require.NoError(t, err)
				assert.Equal(t, "sts-2.0.0-"+tuple, record.Release)
			} else {
				require.Error(t, err)
				assert.NoDirExists(t, filepath.Join(home, "toolchains", "sts-"+tuple))
			}
			for _, name := range names {
				assert.DirExists(t, filepath.Join(home, "toolchains", name), "all fixed versions must remain intact")
			}
		})
	}
}

func TestShouldAutoInstall_NilSettingsReturnsFalse(t *testing.T) {
	enabled, err := shouldAutoInstall(t.Context(), nil)
	require.NoError(t, err)
	assert.False(t, enabled, "should return false when settings is nil")
}

func TestOperationAutoInstallPolicyOverridesEnvironmentWithoutChangingIt(t *testing.T) {
	configtest.Isolate(t, t.TempDir())
	for _, value := range []string{"0", "1"} {
		t.Setenv(config.EnvAutoInstall, value)
		for _, enabled := range []bool{false, true} {
			got, err := shouldAutoInstall(WithAutoInstall(t.Context(), enabled), nil)
			require.NoError(t, err)
			assert.Equal(t, enabled, got)
			assert.Equal(t, value, os.Getenv(config.EnvAutoInstall))
		}
	}
}

func TestActiveRejectsTargetVariantAsActiveToolchain(t *testing.T) {
	home := t.TempDir()
	t.Setenv("CJV_HOME", home)
	t.Setenv("CJV_TOOLCHAIN", "")
	require.NoError(t, config.EnsureDirs())

	key, err := sdktarget.CurrentTargetTuple("", "ohos")
	require.NoError(t, err)
	name := toolchain.ToolchainName{
		Channel: toolchain.STS,
		Version: "2.0.0",
		Target:  key,
	}.String()
	require.NoError(t, os.MkdirAll(filepath.Join(home, "toolchains", name), 0o755))
	parsedName, err := toolchain.ParseToolchainName(name)
	require.NoError(t, err)
	if parsedName.Version == "" && parsedName.Target != "" {
		parsedName.Version = "2.0.0"
		require.NoError(t, toolchain.WriteInstallation(filepath.Join(home, "toolchains", name), toolchain.Installation{Release: parsedName.String(), Tuple: parsedName.Target}))
	}
	require.NoError(t, config.SaveSettings(&config.Settings{
		Version:          1,
		DefaultToolchain: name,
		AutoInstall:      true,
		Overrides:        map[string]string{},
	}, home+"/settings.toml"))
	t.Setenv("CJV_TOOLCHAIN", name)

	_, err = Active(t.Context(), "")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "target variant")
}

func TestActiveTargetResolvesInstalledTargetSDK(t *testing.T) {
	home := t.TempDir()
	t.Setenv("CJV_HOME", home)
	t.Setenv("CJV_TOOLCHAIN", "")
	require.NoError(t, config.EnsureDirs())

	hostName := "sts-2.0.0"
	require.NoError(t, os.MkdirAll(filepath.Join(home, "toolchains", hostName), 0o755))

	tuple, err := sdktarget.CurrentTargetTuple("", "ohos")
	require.NoError(t, err)
	targetName := toolchain.ToolchainName{Channel: toolchain.STS, Version: "2.0.0", Target: tuple}.String()
	targetDir := filepath.Join(home, "toolchains", targetName)
	require.NoError(t, os.MkdirAll(targetDir, 0o755))

	active, err := ActiveTarget(t.Context(), hostName, "ohos")
	require.NoError(t, err)
	assert.Equal(t, hostName, active.Name)
	assert.Equal(t, targetDir, active.Dir)
	assert.Equal(t, []string{"ohos"}, active.Targets)
	assert.Nil(t, active.Components)
}

func TestActiveTargetErrorsWhenTargetSDKMissing(t *testing.T) {
	home := t.TempDir()
	t.Setenv("CJV_HOME", home)
	t.Setenv("CJV_TOOLCHAIN", "")
	require.NoError(t, config.EnsureDirs())

	hostName := "sts-2.0.0"
	require.NoError(t, os.MkdirAll(filepath.Join(home, "toolchains", hostName), 0o755))

	_, err := ActiveTarget(t.Context(), hostName, "ohos")
	require.Error(t, err)
	var notInstalled *cjverr.ToolchainNotInstalledError
	assert.True(t, errors.As(err, &notInstalled))
}

func TestActiveDoesNotAutoInstallOverBrokenTargetRecord(t *testing.T) {
	home := t.TempDir()
	configtest.Isolate(t, home)
	t.Setenv(config.EnvToolchain, "")
	t.Chdir(home)
	require.NoError(t, toolchain.RecoverHome())
	hostTuple, err := sdktarget.CurrentHostTuple("")
	require.NoError(t, err)
	hostDir := filepath.Join(home, "toolchains", "sts")
	require.NoError(t, toolchain.WriteInstallation(hostDir, toolchain.Installation{Release: "sts-2.0.0", Tuple: hostTuple}))
	targetDir := filepath.Join(home, "toolchains", "sts-"+hostTuple+"-ohos")
	require.NoError(t, os.MkdirAll(targetDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(home, config.ToolchainFileName), []byte("[toolchain]\nchannel = 'sts'\ntargets = ['ohos']\n"), 0o644))
	sf, err := config.DefaultSettingsFile()
	require.NoError(t, err)
	autoInstall := true
	_, err = sf.Update(config.SettingsUpdate{AutoInstall: &autoInstall})
	require.NoError(t, err)
	previous := AutoInstallFunc
	called := false
	AutoInstallFunc = func(context.Context, string, []string) error {
		called = true
		return os.ErrPermission
	}
	t.Cleanup(func() { AutoInstallFunc = previous })
	_, err = Active(t.Context(), "")
	require.ErrorIs(t, err, os.ErrNotExist)
	require.False(t, called)
	var missing *cjverr.ToolchainNotInstalledError
	require.False(t, errors.As(err, &missing))
}

func TestActiveAutoInstallsMissingTargetsAndComponents(t *testing.T) {
	home := t.TempDir()
	cwd := t.TempDir()
	configtest.Isolate(t, home)
	t.Setenv(config.EnvToolchain, "")
	require.NoError(t, config.EnsureDirs())
	t.Chdir(cwd)

	hostName := "sts-2.0.0"
	hostDir := filepath.Join(home, "toolchains", hostName)
	require.NoError(t, os.MkdirAll(hostDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(cwd, config.ToolchainFileName), []byte(`[toolchain]
channel = "sts"
targets = ["ohos"]
components = ["docs"]
`), 0o644))

	settings := config.DefaultSettings()
	settings.AutoInstall = true
	require.NoError(t, config.SaveSettings(&settings, filepath.Join(home, ".cjv", "settings.toml")))

	oldInstall := AutoInstallFunc
	oldComponents := AutoInstallComponentsFunc
	var gotInput string
	var gotTargets []string
	var gotComponentInput string
	var gotComponents []string
	AutoInstallFunc = func(ctx context.Context, input string, targets []string) error {
		gotInput = input
		gotTargets = append([]string(nil), targets...)
		key, err := sdktarget.CurrentTargetTuple(settings.DefaultHost, "ohos")
		require.NoError(t, err)
		targetName := toolchain.ToolchainName{Channel: toolchain.STS, Target: key}.String()
		dir := filepath.Join(home, "toolchains", targetName)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
		return toolchain.WriteInstallation(dir, toolchain.Installation{Release: "sts-2.0.0-" + key, Tuple: key})
	}
	AutoInstallComponentsFunc = func(ctx context.Context, input string, components []string) error {
		gotComponentInput = input
		gotComponents = append([]string(nil), components...)
		return component.WriteManifest(filepath.Join(home, "toolchains", "sts"), component.Docs, []string{"index.html"})
	}
	t.Cleanup(func() {
		AutoInstallFunc = oldInstall
		AutoInstallComponentsFunc = oldComponents
	})

	active, err := Active(context.Background(), "")

	require.NoError(t, err)
	assert.Equal(t, "sts", active.Name)
	assert.Equal(t, config.SourceToolchainFile, active.Source)
	assert.Equal(t, []string{"ohos"}, active.Targets)
	assert.Equal(t, []string{"docs"}, active.Components)
	assert.Equal(t, "sts", gotInput)
	assert.Equal(t, []string{"ohos"}, gotTargets)
	assert.Equal(t, "sts", gotComponentInput)
	assert.Equal(t, []string{"docs"}, gotComponents)
}

func TestActiveReportsMissingComponentWhenAutoInstallDisabled(t *testing.T) {
	home := t.TempDir()
	configtest.Isolate(t, home)
	t.Setenv(config.EnvToolchain, "")
	require.NoError(t, config.EnsureDirs())

	tcName := "lts-1.0.5"
	require.NoError(t, os.MkdirAll(filepath.Join(home, "toolchains", tcName), 0o755))
	settings := config.DefaultSettings()
	settings.DefaultToolchain = tcName
	settings.AutoInstall = false
	require.NoError(t, config.SaveSettings(&settings, filepath.Join(home, ".cjv", "settings.toml")))

	err := ensureComponents(context.Background(), tcName, filepath.Join(home, "toolchains", tcName), &settings, []string{"docs"}, progress.Discard)

	require.Error(t, err)
	assert.Contains(t, err.Error(), "docs")
}

func TestActiveAutoInstallsMissingHostToolchain(t *testing.T) {
	home := t.TempDir()
	configtest.Isolate(t, home)
	t.Setenv(config.EnvToolchain, "")
	require.NoError(t, config.EnsureDirs())

	settings := config.DefaultSettings()
	settings.DefaultToolchain = "lts-1.0.5"
	settings.AutoInstall = true
	require.NoError(t, config.SaveSettings(&settings, filepath.Join(home, ".cjv", "settings.toml")))

	oldInstall := AutoInstallFunc
	var gotInput string
	AutoInstallFunc = func(ctx context.Context, input string, targets []string) error {
		gotInput = input
		return os.MkdirAll(filepath.Join(home, "toolchains", input), 0o755)
	}
	t.Cleanup(func() { AutoInstallFunc = oldInstall })

	active, err := Active(context.Background(), "")

	require.NoError(t, err)
	assert.Equal(t, "lts-1.0.5", active.Name)
	assert.Equal(t, "lts-1.0.5", gotInput)
}

func TestActiveAutoInstallCreatesManagedBinaryAndProxyLinks(t *testing.T) {
	home := t.TempDir()
	configtest.Isolate(t, home)
	t.Setenv(config.EnvToolchain, "")
	t.Setenv(config.EnvDistServer, "")
	require.NoError(t, config.EnsureDirs())
	server := testutil.MockDistServer(t)

	settings := config.DefaultSettings()
	settings.DefaultToolchain = "lts"
	settings.AutoInstall = true
	settings.ManifestURL = server.URL + "/sdk-versions.json"
	require.NoError(t, config.SaveSettings(&settings, filepath.Join(home, ".cjv", "settings.toml")))

	active, err := Active(context.Background(), "")

	require.NoError(t, err)
	assert.Equal(t, "lts", active.Name)
	assert.FileExists(t, filepath.Join(home, "bin", sdktools.CjvBinaryName()))
	for _, tool := range sdktools.AllProxyTools() {
		assert.FileExists(t, filepath.Join(home, "bin", sdktools.PlatformBinaryName(tool)),
			"proxy link for %q should exist after auto-install", tool)
	}
}

func TestActiveAutoInstallFailureReportsToolchainMissing(t *testing.T) {
	home := t.TempDir()
	configtest.Isolate(t, home)
	t.Setenv(config.EnvToolchain, "")
	require.NoError(t, config.EnsureDirs())

	settings := config.DefaultSettings()
	settings.DefaultToolchain = "lts-1.0.5"
	settings.AutoInstall = true
	require.NoError(t, config.SaveSettings(&settings, filepath.Join(home, ".cjv", "settings.toml")))

	oldInstall := AutoInstallFunc
	AutoInstallFunc = func(ctx context.Context, input string, targets []string) error {
		return os.ErrPermission
	}
	t.Cleanup(func() { AutoInstallFunc = oldInstall })

	_, err := Active(context.Background(), "")

	require.ErrorIs(t, err, os.ErrPermission)
	assert.Contains(t, err.Error(), "lts-1.0.5")
}

func TestEnsureTargetsReportsMissingWhenAutoInstallDisabled(t *testing.T) {
	home := t.TempDir()
	t.Setenv(config.EnvHome, home)
	require.NoError(t, config.EnsureDirs())

	tcName := "sts-2.0.0"
	tcDir := filepath.Join(home, "toolchains", tcName)
	require.NoError(t, os.MkdirAll(tcDir, 0o755))
	settings := config.DefaultSettings()
	settings.AutoInstall = false

	err := ensureTargets(context.Background(), tcName, tcDir, &settings, []string{"ohos"}, progress.Discard)

	require.Error(t, err)
	assert.Contains(t, err.Error(), "ohos")
}

func TestEnsureTargetsAutoInstallFailureAndMissingResult(t *testing.T) {
	home := t.TempDir()
	t.Setenv(config.EnvHome, home)
	require.NoError(t, config.EnsureDirs())

	tcName := "sts-2.0.0"
	tcDir := filepath.Join(home, "toolchains", tcName)
	require.NoError(t, os.MkdirAll(tcDir, 0o755))
	settings := config.DefaultSettings()
	settings.AutoInstall = true

	oldInstall := AutoInstallFunc
	t.Cleanup(func() { AutoInstallFunc = oldInstall })
	AutoInstallFunc = func(ctx context.Context, input string, targets []string) error {
		return os.ErrPermission
	}

	err := ensureTargets(context.Background(), tcName, tcDir, &settings, []string{"ohos"}, progress.Discard)
	require.ErrorIs(t, err, os.ErrPermission)

	AutoInstallFunc = func(ctx context.Context, input string, targets []string) error {
		return nil
	}
	err = ensureTargets(context.Background(), tcName, tcDir, &settings, []string{"ohos"}, progress.Discard)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "ohos")
}

func TestEnsureComponentsInvalidAndAutoInstallFailures(t *testing.T) {
	tcDir := t.TempDir()
	settings := config.DefaultSettings()

	require.Error(t, ensureComponents(context.Background(), "lts-1.0.5", tcDir, &settings, []string{"unknown"}, progress.Discard))

	settings.AutoInstall = true
	oldComponents := AutoInstallComponentsFunc
	t.Cleanup(func() { AutoInstallComponentsFunc = oldComponents })
	AutoInstallComponentsFunc = func(ctx context.Context, input string, components []string) error {
		return os.ErrPermission
	}

	err := ensureComponents(context.Background(), "lts-1.0.5", tcDir, &settings, []string{"docs"}, progress.Discard)
	require.ErrorIs(t, err, os.ErrPermission)
	assert.Contains(t, err.Error(), "docs")

	AutoInstallComponentsFunc = func(ctx context.Context, input string, components []string) error {
		return nil
	}
	err = ensureComponents(context.Background(), "lts-1.0.5", tcDir, &settings, []string{"docs"}, progress.Discard)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "docs")
}

func TestActiveRuntimeEnv_DefaultToolchain(t *testing.T) {
	home := t.TempDir()
	configtest.Isolate(t, home)
	t.Setenv("CJV_TOOLCHAIN", "")

	setupFakeToolchain(t, home, "lts-1.0.5")

	settings := config.DefaultSettings()
	settings.DefaultToolchain = "lts-1.0.5"
	require.NoError(t, config.SaveSettings(&settings, filepath.Join(home, ".cjv", "settings.toml")))

	result, err := ActiveRuntimeEnv(context.Background(), "")
	require.NoError(t, err)
	assert.NotEmpty(t, result)

	val, ok := env.LookupValue(result, "CJV_TOOLCHAIN")
	assert.True(t, ok, "CJV_TOOLCHAIN should be set")
	assert.Contains(t, val, "lts-1.0.5")
}

func TestActiveRuntimeEnv_WithOverride(t *testing.T) {
	home := t.TempDir()
	configtest.Isolate(t, home)
	t.Setenv("CJV_TOOLCHAIN", "")

	setupFakeToolchain(t, home, "sts-1.0.3")

	settings := config.DefaultSettings()
	settings.DefaultToolchain = "lts-1.0.5"
	require.NoError(t, config.SaveSettings(&settings, filepath.Join(home, ".cjv", "settings.toml")))

	result, err := ActiveRuntimeEnv(context.Background(), "sts-1.0.3")
	require.NoError(t, err)

	val, ok := env.LookupValue(result, "CJV_TOOLCHAIN")
	assert.True(t, ok, "CJV_TOOLCHAIN should be set")
	assert.Contains(t, val, "sts-1.0.3")
}

func TestActiveRuntimeEnv_NoToolchain(t *testing.T) {
	home := t.TempDir()
	configtest.Isolate(t, home)
	t.Setenv("CJV_TOOLCHAIN", "")

	settings := config.DefaultSettings()
	require.NoError(t, config.SaveSettings(&settings, filepath.Join(home, ".cjv", "settings.toml")))

	_, err := ActiveRuntimeEnv(context.Background(), "")
	assert.Error(t, err)
}

func TestActiveRuntimeEnv_ToolchainFileTargetsTriggerAutoInstall(t *testing.T) {
	home := t.TempDir()
	cwd := t.TempDir()
	configtest.Isolate(t, home)
	t.Setenv("CJV_TOOLCHAIN", "")
	t.Chdir(cwd)

	setupFakeToolchain(t, home, "sts-2.0.0")
	require.NoError(t, os.WriteFile(filepath.Join(cwd, config.ToolchainFileName), []byte(`[toolchain]
channel = "sts"
targets = ["ohos"]
`), 0o644))

	settings := config.DefaultSettings()
	settings.AutoInstall = true
	require.NoError(t, config.SaveSettings(&settings, filepath.Join(home, ".cjv", "settings.toml")))

	oldAutoInstall := AutoInstallFunc
	var gotInput string
	var gotTargets []string
	AutoInstallFunc = func(ctx context.Context, input string, targets []string) error {
		gotInput = input
		gotTargets = append([]string(nil), targets...)
		key, err := sdktarget.CurrentTargetTuple(settings.DefaultHost, "ohos")
		require.NoError(t, err)
		name := toolchain.ToolchainName{Channel: toolchain.STS, Target: key}.String()
		require.NoError(t, os.MkdirAll(filepath.Join(home, "toolchains", name), 0o755))
		parsedName, err := toolchain.ParseToolchainName(name)
		require.NoError(t, err)
		if parsedName.Version == "" && parsedName.Target != "" {
			parsedName.Version = "2.0.0"
			require.NoError(t, toolchain.WriteInstallation(filepath.Join(home, "toolchains", name), toolchain.Installation{Release: parsedName.String(), Tuple: parsedName.Target}))
		}
		return nil
	}
	t.Cleanup(func() { AutoInstallFunc = oldAutoInstall })

	_, err := ActiveRuntimeEnv(context.Background(), "")
	require.NoError(t, err)
	assert.Equal(t, "sts", gotInput)
	assert.Equal(t, []string{"ohos"}, gotTargets)
}
