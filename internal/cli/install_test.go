package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/Zxilly/cjv/internal/config"
	"github.com/Zxilly/cjv/internal/config/configtest"
	"github.com/Zxilly/cjv/internal/lifecycle"
	"github.com/Zxilly/cjv/internal/target"
	"github.com/Zxilly/cjv/internal/testutil"
	"github.com/Zxilly/cjv/internal/toolchain"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRunInstallInstallsNamedToolchain(t *testing.T) {
	validManifestHome(t)
	require.NoError(t, newInstallCmd(newBaseApp("dev", "")).run(&cobra.Command{}, []string{"lts"}))
	installed, err := toolchain.ListInstalled()
	require.NoError(t, err)
	assert.Equal(t, []string{"lts"}, installed)
}

func TestInstallPreservesTrackingReleaseWithoutNetwork(t *testing.T) {
	home := validManifestHome(t)
	_, err := executeCLI(t, "install", "lts", "--json")
	require.NoError(t, err)
	sf, err := config.DefaultSettingsFile()
	require.NoError(t, err)
	unreachable := "https://example.invalid/newer-manifest.json"
	_, err = sf.Update(config.SettingsUpdate{ManifestURL: &unreachable})
	require.NoError(t, err)
	t.Setenv("CJV_OFFLINE", "1")
	out, err := executeCLI(t, "install", "lts", "--json")
	require.NoError(t, err, out)
	record, err := toolchain.ReadInstallation(filepath.Join(home, "toolchains", "lts"))
	require.NoError(t, err)
	require.Equal(t, "lts-1.0.5", record.Release)
}

func TestRunInstallRejectsEmptyName(t *testing.T) {
	configtest.Isolate(t, t.TempDir())
	err := newInstallCmd(newBaseApp("dev", "")).run(&cobra.Command{}, []string{""})
	assert.Error(t, err)
}

func TestInstallWithComponentsEmitsSingleJSON(t *testing.T) {
	home, name := nightlyDistHome(t)
	stdout, err := executeCLI(t, "--json", "install", "nightly", "--component", "docs")
	require.NoError(t, err)
	require.FileExists(t, filepath.Join(home, "docs", name, "main", "index.html"))
	var result installResult
	require.NoError(t, json.Unmarshal([]byte(stdout), &result), stdout)
	require.Equal(t, []string{"docs"}, result.Components)

	stdout, err = executeCLI(t, "--json", "install", "nightly")
	require.NoError(t, err)
	require.True(t, json.Valid([]byte(stdout)), stdout)
}

func confirmedUninstall(a *app) *uninstallCmd {
	u := newUninstallCmd(a)
	u.yes = true
	return u
}

func emptyToolchainHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	configtest.Isolate(t, home)
	require.NoError(t, toolchain.RecoverHome())
	require.NoError(t, config.EnsureDirs())
	return home
}

func TestRunUninstallRemovesOnlyNamedToolchain(t *testing.T) {
	home := validManifestHome(t)
	a := newBaseApp("dev", "")
	installToolchainForTest(t, a, "lts")
	require.NoError(t, os.MkdirAll(filepath.Join(home, "toolchains", "sts-2.0.0"), 0o755))

	require.NoError(t, confirmedUninstall(a).run(nil, []string{"sts-2.0.0"}))
	remaining, err := toolchain.ListInstalled()
	require.NoError(t, err)
	assert.Equal(t, []string{"lts"}, remaining)

	require.NoError(t, confirmedUninstall(a).run(nil, []string{"lts"}))
	remaining, err = toolchain.ListInstalled()
	require.NoError(t, err)
	assert.Empty(t, remaining)
}

func TestRunUninstallNotInstalled(t *testing.T) {
	emptyToolchainHome(t)
	err := newUninstallCmd(newBaseApp("dev", "")).run(nil, []string{"nonexistent-99.99"})
	assert.Error(t, err)
}

func TestUninstallJSONRequiresExplicitConfirmation(t *testing.T) {
	home := emptyToolchainHome(t)
	name := "lts-1.0.5"
	dir := filepath.Join(home, "toolchains", name)
	require.NoError(t, os.MkdirAll(dir, 0o755))
	out, err := executeCLI(t, "uninstall", name, "--json")
	require.Error(t, err)
	assert.Contains(t, out, "--yes")
	assert.DirExists(t, dir)
	_, err = executeCLI(t, "uninstall", name, "--json", "--yes")
	require.NoError(t, err)
	assert.NoDirExists(t, dir)
}

func TestUninstallNoninteractiveRequiresYes(t *testing.T) {
	if stdinIsTerminal() {
		t.Skip("test requires noninteractive input")
	}
	home := emptyToolchainHome(t)
	name := "lts-1.0.5"
	dir := filepath.Join(home, "toolchains", name)
	require.NoError(t, os.MkdirAll(dir, 0o755))
	_, err := executeCLI(t, "uninstall", name)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "--yes")
	assert.DirExists(t, dir)
}

func TestRunUninstallRecoversBeforeCheckingInstallation(t *testing.T) {
	home := emptyToolchainHome(t)
	name := "lts-1.0.5"
	dir := filepath.Join(home, "toolchains", name)
	require.NoError(t, os.MkdirAll(dir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "compiler"), []byte("old compiler"), 0o644))
	require.NoError(t, os.Rename(dir, config.BackupDir(dir)))
	assert.NoDirExists(t, dir)
	// PrepareToolchainRemoval recovers an orphaned .old backup before checking existence.
	require.NoError(t, confirmedUninstall(newBaseApp("dev", "")).run(nil, []string{name}))
	assert.NoDirExists(t, dir)
	entries, err := os.ReadDir(filepath.Dir(dir))
	require.NoError(t, err)
	assert.Empty(t, entries)
}

func TestRunUninstallPreservesSettingsWhenRemoveFails(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows keeps the process working directory locked")
	}
	home := emptyToolchainHome(t)

	name := "lts-1.0.5"
	toolchainDir := filepath.Join(home, "toolchains", name)
	require.NoError(t, os.MkdirAll(toolchainDir, 0o755))

	projectDir := filepath.Join(home, "project")
	settings := config.DefaultSettings()
	settings.DefaultToolchain = name
	settings.Overrides[projectDir] = name
	settingsPath := filepath.Join(home, ".cjv", "settings.toml")
	require.NoError(t, config.SaveSettings(&settings, settingsPath))

	wd, err := os.Getwd()
	require.NoError(t, err)
	require.NoError(t, os.Chdir(toolchainDir))
	t.Cleanup(func() {
		_ = os.Chdir(wd)
		_ = os.RemoveAll(filepath.Join(home, "toolchains"))
	})

	require.Error(t, confirmedUninstall(newBaseApp("dev", "")).run(nil, []string{name}))
	loaded, err := config.LoadSettings(settingsPath)
	require.NoError(t, err)
	assert.Equal(t, name, loaded.DefaultToolchain)
	assert.Equal(t, name, loaded.Overrides[projectDir])
}

func TestAllowMissingRejectsLegacyFlagConflictBeforeMutation(t *testing.T) {
	for _, operation := range []string{"install", "update"} {
		home := filepath.Join(t.TempDir(), "absent")
		configtest.Isolate(t, home)
		_, err := executeCLI(t, operation, "sts", "--allow-missing", "--force=false", "--json")
		require.Error(t, err)
		require.NoDirExists(t, home)
	}
}

func TestForceKeepsAlreadyInstalledSDKs(t *testing.T) {
	for _, operation := range []string{"install", "update"} {
		for _, identity := range []string{"sts", "sts-1.0.0"} {
			t.Run(operation+"/"+identity, func(t *testing.T) {
				home := t.TempDir()
				configtest.Isolate(t, home)
				server := testutil.MockServerWithTargetSDKs(t, toolchain.STS, "1.0.0", "ohos")
				sf, err := config.DefaultSettingsFile()
				require.NoError(t, err)
				url := server.URL + "/sdk-versions.json"
				_, err = sf.Update(config.SettingsUpdate{ManifestURL: &url})
				require.NoError(t, err)
				require.NoError(t, lifecycle.Install(t.Context(), lifecycle.InstallRequest{Toolchain: identity, Targets: []string{"ohos"}}, lifecycle.Options{}))
				tuple, err := target.CurrentTargetTuple("", "ohos")
				require.NoError(t, err)
				for _, name := range []string{identity, identity + "-" + tuple} {
					marker := filepath.Join(home, "toolchains", name, "keep.txt")
					require.NoError(t, os.WriteFile(marker, []byte("existing SDK content"), 0o644))
				}
				_, err = executeCLI(t, operation, identity, "--force", "--json")
				require.NoError(t, err)
				for _, name := range []string{identity, identity + "-" + tuple} {
					data, err := os.ReadFile(filepath.Join(home, "toolchains", name, "keep.txt"))
					require.NoError(t, err)
					require.Equal(t, "existing SDK content", string(data))
				}
			})
		}
	}
}

func TestForceAllowsMissingTargetsForInstallAndUpdate(t *testing.T) {
	for _, operation := range []string{"install", "update"} {
		t.Run(operation, func(t *testing.T) {
			home := t.TempDir()
			configtest.Isolate(t, home)
			old := testutil.MockServerWithTargetSDKs(t, toolchain.STS, "1.0.0", "ohos")
			latest := testutil.MockServerWithTargetSDKs(t, toolchain.STS, "2.0.0")
			sf, err := config.DefaultSettingsFile()
			require.NoError(t, err)
			url := old.URL + "/sdk-versions.json"
			_, err = sf.Update(config.SettingsUpdate{ManifestURL: &url})
			require.NoError(t, err)
			require.NoError(t, lifecycle.Install(t.Context(), lifecycle.InstallRequest{Toolchain: "sts", Targets: []string{"ohos"}}, lifecycle.Options{}))
			url = latest.URL + "/sdk-versions.json"
			_, err = sf.Update(config.SettingsUpdate{ManifestURL: &url})
			require.NoError(t, err)
			_, err = executeCLI(t, operation, "sts", "--force", "--json")
			require.NoError(t, err)
			record, err := toolchain.ReadInstallation(filepath.Join(home, "toolchains", "sts"))
			require.NoError(t, err)
			want := "sts-2.0.0"
			if operation == "install" {
				want = "sts-1.0.0"
			}
			require.Equal(t, want, record.Release)
			tuple, err := target.CurrentTargetTuple("", "ohos")
			require.NoError(t, err)
			if operation == "install" {
				require.DirExists(t, filepath.Join(home, "toolchains", "sts-"+tuple))
			} else {
				require.NoDirExists(t, filepath.Join(home, "toolchains", "sts-"+tuple))
			}
		})
	}
}

func TestForceAllowsMissingComponentsOnDirectTargets(t *testing.T) {
	for _, fixed := range []bool{false, true} {
		t.Run(map[bool]string{false: "tracking", true: "fixed"}[fixed], func(t *testing.T) {
			home := t.TempDir()
			configtest.Isolate(t, home)
			server := testutil.MockServerWithTargetSDKs(t, toolchain.STS, "1.0.0", "ohos")
			sf, err := config.DefaultSettingsFile()
			require.NoError(t, err)
			url := server.URL + "/sdk-versions.json"
			_, err = sf.Update(config.SettingsUpdate{ManifestURL: &url})
			require.NoError(t, err)
			host := "sts"
			if fixed {
				host = "sts-1.0.0"
			}
			require.NoError(t, lifecycle.Install(t.Context(), lifecycle.InstallRequest{Toolchain: host, Targets: []string{"ohos"}}, lifecycle.Options{}))
			tuple, err := target.CurrentTargetTuple("", "ohos")
			require.NoError(t, err)
			name := host + "-" + tuple
			marker := filepath.Join(home, "toolchains", name, "keep.txt")
			require.NoError(t, os.WriteFile(marker, []byte("existing target"), 0o644))
			before, err := os.Stat(marker)
			require.NoError(t, err)
			empty := ""
			_, err = sf.Update(config.SettingsUpdate{DefaultToolchain: &empty})
			require.NoError(t, err)
			_, err = executeCLI(t, "install", name, "--component", "docs", "--json")
			require.Error(t, err)
			_, err = executeCLI(t, "install", name, "--component", "docs", "--force", "--json")
			require.NoError(t, err)
			after, err := os.Stat(marker)
			require.NoError(t, err)
			require.True(t, os.SameFile(before, after))
			settings, err := sf.Load()
			require.NoError(t, err)
			require.Empty(t, settings.DefaultToolchain)
			server.Close()
			_, err = executeCLI(t, "install", name, "--no-update", "--json")
			require.NoError(t, err)
		})
	}
}
