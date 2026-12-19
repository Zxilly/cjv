package cli

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/Zxilly/cjv/internal/config"
	"github.com/Zxilly/cjv/internal/config/configtest"
	"github.com/Zxilly/cjv/internal/lifecycle"
	"github.com/Zxilly/cjv/internal/testutil"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/require"
)

func TestMain(m *testing.M) {
	os.Exit(runTestMain(m))
}

func isTestHelperSubprocess() bool {
	return os.Getenv("CJV_TEST_INVOCATION_REPORT") != "" || os.Getenv("CJV_TEST_WAIT_READY") != ""
}

func runTestMain(m *testing.M) int {
	if isTestHelperSubprocess() {
		return m.Run()
	}
	if os.Getenv("CI") == "true" {
		return runWithPathGuard(m)
	}
	if err := os.Setenv(config.EnvNoPathSetup, "1"); err != nil {
		panic(err)
	}
	config.ResetDefaultSettingsFileCache()
	return m.Run()
}

func executeCLI(t *testing.T, args ...string) (string, error) {
	t.Helper()
	return executeWithOutput(t, newApp("dev", ""), args)
}

func executeWithOutput(t *testing.T, a *app, args []string) (string, error) {
	t.Helper()
	var out bytes.Buffer
	a.root.SetOut(&out)
	err := a.execute(args)
	return out.String(), err
}

func runWithRootOutput(t *testing.T, a *app) (string, error) {
	t.Helper()
	var out bytes.Buffer
	a.root.SetOut(&out)
	err := a.root.RunE(a.root, nil)
	return out.String(), err
}

func commandOutput(t *testing.T, fn func(cmd *cobra.Command) error) (string, error) {
	t.Helper()
	var out bytes.Buffer
	cmd := &cobra.Command{}
	cmd.SetOut(&out)
	err := fn(cmd)
	return out.String(), err
}

func captureStdout(t *testing.T, fn func() error) (string, error) {
	t.Helper()
	oldStdout := os.Stdout
	r, w, err := os.Pipe()
	require.NoError(t, err)
	os.Stdout = w
	defer func() {
		os.Stdout = oldStdout
	}()

	runErr := fn()

	os.Stdout = oldStdout
	require.NoError(t, w.Close())
	data, readErr := io.ReadAll(r)
	require.NoError(t, readErr)
	require.NoError(t, r.Close())
	return string(data), runErr
}

func cliHome(t *testing.T, tcName string) string {
	t.Helper()
	home := t.TempDir()
	configtest.Isolate(t, home)
	tcDir := filepath.Join(home, "toolchains", tcName)
	require.NoError(t, os.MkdirAll(tcDir, 0o755))
	return tcDir
}

func nightlyDistHome(t *testing.T) (string, string) {
	t.Helper()
	home := t.TempDir()
	configtest.Isolate(t, home)
	t.Setenv(config.EnvNoPathSetup, "1")
	t.Setenv(config.EnvDistServer, "")
	t.Setenv(config.EnvFallbackSettings, filepath.Join(home, "missing-fallback.toml"))
	server := testutil.SplitNightlyMockServer(t)
	settings := config.DefaultSettings()
	settings.DistServer = server.URL + "/corp/cjv"
	require.NoError(t, config.SaveSettings(&settings, filepath.Join(home, ".cjv", "settings.toml")))
	return home, "nightly"
}

func useManifest(t *testing.T, serverURL string) string {
	t.Helper()
	home := t.TempDir()
	configtest.Isolate(t, home)
	sf, err := config.DefaultSettingsFile()
	require.NoError(t, err)
	url := serverURL + "/sdk-versions.json"
	_, err = sf.Update(config.SettingsUpdate{ManifestURL: &url})
	require.NoError(t, err)
	return home
}

func validManifestHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	configtest.Isolate(t, home)
	require.NoError(t, config.EnsureDirs())
	settings := config.DefaultSettings()
	settings.ManifestURL = testutil.ValidMockServer(t).URL + "/sdk-versions.json"
	require.NoError(t, config.SaveSettings(&settings, filepath.Join(home, ".cjv", "settings.toml")))
	return home
}

func installToolchainForTest(t *testing.T, a *app, name string) {
	t.Helper()
	require.NoError(t, lifecycle.Install(context.Background(), lifecycle.InstallRequest{Toolchain: name}, a.lifecycleOptions()))
}
