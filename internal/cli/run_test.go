package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Zxilly/cjv/internal/cjverr"
	"github.com/Zxilly/cjv/internal/config"
	"github.com/Zxilly/cjv/internal/config/configtest"
	"github.com/Zxilly/cjv/internal/i18n"
	"github.com/Zxilly/cjv/internal/resolve"
	"github.com/Zxilly/cjv/internal/sdktools"
	sdktarget "github.com/Zxilly/cjv/internal/target"
	"github.com/Zxilly/cjv/internal/testutil"
	"github.com/Zxilly/cjv/internal/toolchain"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newTestRunCmd() *runCmd {
	return newRunCmd(newBaseApp("dev", ""))
}

type forwardedInvocation struct {
	Args        []string `json:"args"`
	Config      string   `json:"config"`
	Offline     string   `json:"offline"`
	AutoInstall string   `json:"auto_install"`
}

func TestForwardedInvocationHelper(t *testing.T) {
	if readyPath := os.Getenv("CJV_TEST_WAIT_READY"); readyPath != "" {
		require.NoError(t, os.WriteFile(readyPath, []byte("ready"), 0o600))
		time.Sleep(30 * time.Second)
		return
	}
	path := os.Getenv("CJV_TEST_INVOCATION_REPORT")
	if path == "" {
		return
	}
	var args []string
	for i, arg := range os.Args {
		if arg == "--" {
			args = os.Args[i+1:]
			break
		}
	}
	data, err := json.Marshal(forwardedInvocation{Args: args, Config: os.Getenv(config.EnvConfigFile), Offline: os.Getenv("CJV_OFFLINE"), AutoInstall: os.Getenv(config.EnvAutoInstall)})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(path, data, 0o600))
}

func TestRunRuntimeCommandHonorsContextCancellation(t *testing.T) {
	home := t.TempDir()
	configtest.Isolate(t, home)
	setupFakeToolchainForCLI(t, home, "lts-1.0.5")

	readyFile := filepath.Join(t.TempDir(), "ready.txt")
	t.Setenv("CJV_TEST_WAIT_READY", readyFile)

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	done := make(chan error, 1)
	go func() {
		done <- runRuntimeCommand(ctx, "lts-1.0.5", os.Args[0], []string{"-test.run=^TestForwardedInvocationHelper$"})
	}()

	require.Eventually(t, func() bool {
		_, err := os.Stat(readyFile)
		return err == nil
	}, 10*time.Second, 20*time.Millisecond)

	cancel()

	select {
	case err := <-done:
		require.Error(t, err)
	case <-time.After(10 * time.Second):
		t.Fatal("runRuntimeCommand did not terminate child on context cancellation")
	}
}

func TestRunExecGlobalFlagsAndChildArguments(t *testing.T) {
	for _, command := range []string{"run", "exec"} {
		for _, before := range []bool{false, true} {
			t.Run(command+map[bool]string{false: "/local-prefix", true: "/root-prefix"}[before], func(t *testing.T) {
				home := t.TempDir()
				configtest.Isolate(t, home)
				t.Setenv(config.EnvAutoInstall, "1")
				t.Setenv("CJV_OFFLINE", "0")
				t.Setenv(config.EnvLog, "")
				a := newApp("dev", "")
				var stderr bytes.Buffer
				a.root.SetErr(&stderr)
				configPath := filepath.Join(t.TempDir(), "selected.toml")
				require.NoError(t, os.WriteFile(configPath, []byte("default_toolchain = 'test-sdk'\nauto_install = true\n"), 0o600))
				require.NoError(t, os.MkdirAll(filepath.Join(home, "toolchains", "test-sdk"), 0o755))
				report := filepath.Join(t.TempDir(), "child.json")
				t.Setenv("CJV_TEST_INVOCATION_REPORT", report)
				flags := []string{"--quiet", "--offline", "--no-auto-install", "--config", configPath}
				args := []string{command}
				if before {
					args = append(append([]string{}, flags...), args...)
				} else {
					args = append(args, flags...)
				}
				if command == "run" {
					args = append(args, "test-sdk")
				}
				childArgs := []string{"--quiet", "--verbose", "--json", "--config=child.toml", "--offline=false", "--no-auto-install=false", "+child-selector"}
				args = append(args, os.Args[0], "-test.run=^TestForwardedInvocationHelper$", "--")
				args = append(args, childArgs...)
				_, err := executeWithOutput(t, a, args)
				require.NoError(t, err)
				require.True(t, a.output.quiet)
				require.Empty(t, stderr.String())
				var got forwardedInvocation
				data, err := os.ReadFile(report)
				require.NoError(t, err)
				require.NoError(t, json.Unmarshal(data, &got))
				assert.Equal(t, childArgs, got.Args)
				assert.Equal(t, configPath, got.Config)
				assert.Equal(t, "1", got.Offline)
				assert.Equal(t, "0", got.AutoInstall)
				assert.Empty(t, os.Getenv(config.EnvConfigFile))
				assert.Equal(t, "0", os.Getenv("CJV_OFFLINE"))
				assert.Equal(t, "1", os.Getenv(config.EnvAutoInstall))
				stored, err := config.LoadSettings(configPath)
				require.NoError(t, err)
				assert.True(t, stored.AutoInstall)
			})
		}
	}
}

func TestExecQuietSuppressesAutomaticInstallationProgress(t *testing.T) {
	home := t.TempDir()
	configtest.Isolate(t, home)
	server := testutil.ValidMockServer(t)
	sf, err := config.DefaultSettingsFile()
	require.NoError(t, err)
	url := server.URL + "/sdk-versions.json"
	name := "lts"
	_, err = sf.Update(config.SettingsUpdate{ManifestURL: &url, DefaultToolchain: &name})
	require.NoError(t, err)
	a := newApp("dev", "")
	var stderr bytes.Buffer
	a.root.SetErr(&stderr)
	_, err = executeWithOutput(t, a, []string{"exec", "--quiet", "go", "version"})
	require.NoError(t, err)
	assert.Empty(t, stderr.String())
	require.DirExists(t, filepath.Join(home, "toolchains", "lts"))
}

func TestWhichAndEnvsetupQuietStillReportMissingSDK(t *testing.T) {
	for _, command := range []string{"which", "envsetup"} {
		t.Run(command, func(t *testing.T) {
			home := t.TempDir()
			configtest.Isolate(t, home)
			server := testutil.ValidMockServer(t)
			sf, err := config.DefaultSettingsFile()
			require.NoError(t, err)
			url, name := server.URL+"/sdk-versions.json", "lts"
			_, err = sf.Update(config.SettingsUpdate{ManifestURL: &url, DefaultToolchain: &name})
			require.NoError(t, err)
			a := newApp("dev", "")
			var stderr bytes.Buffer
			a.root.SetErr(&stderr)
			args := []string{command, "--quiet"}
			if command == "envsetup" {
				args = append(args, "--shell=bash")
			}
			output, err := executeWithOutput(t, a, args)
			require.Error(t, err)
			assert.Empty(t, output)
			assert.Contains(t, stderr.String(), "cjv install lts")
			require.NoDirExists(t, filepath.Join(home, "toolchains", "lts"))
		})
	}
}

func TestRunExecVerboseConflictAndFlagErrors(t *testing.T) {
	i18n.Init("en")
	t.Cleanup(func() { i18n.Init("en") })
	for _, command := range []string{"run", "exec"} {
		t.Run(command, func(t *testing.T) {
			t.Setenv(config.EnvLog, "")
			logger := slog.Default()
			_, err := executeCLI(t, command, "--quiet", "--verbose")
			require.ErrorContains(t, err, "--quiet and --verbose")
			assert.Same(t, logger, slog.Default())
			_, err = executeCLI(t, command, "--config")
			require.ErrorContains(t, err, "--config")
			_, err = executeCLI(t, command, "--quiet=invalid")
			require.ErrorContains(t, err, "invalid --quiet")
		})
	}
}

func TestExecNoAutoInstallRejectsMissingWithoutCallingInstaller(t *testing.T) {
	home := t.TempDir()
	configtest.Isolate(t, home)
	t.Setenv(config.EnvToolchain, "lts-1.0.5")
	previous := resolve.AutoInstallFunc
	t.Cleanup(func() { resolve.AutoInstallFunc = previous })
	resolve.AutoInstallFunc = func(_ context.Context, _ string, _ []string) error {
		t.Fatal("automatic installation must be disabled")
		return nil
	}
	_, err := executeCLI(t, "exec", "--no-auto-install", "go", "version")
	require.Error(t, err)
	assert.NoDirExists(t, filepath.Join(home, "toolchains", "lts-1.0.5"))
}

func TestInspectionAndQueryPoliciesNeverInstallMissingSDKs(t *testing.T) {
	for _, args := range [][]string{{"which", "cjc"}, {"envsetup"}} {
		t.Run("offline/"+args[0], func(t *testing.T) {
			home := t.TempDir()
			configtest.Isolate(t, home)
			t.Chdir(home)
			t.Setenv(config.EnvToolchain, "lts")
			t.Setenv(config.EnvAutoInstall, "1")
			t.Setenv("CJV_OFFLINE", "1")
			sf, err := config.DefaultSettingsFile()
			require.NoError(t, err)
			manifest := "https://example.invalid/versions.json"
			_, err = sf.Update(config.SettingsUpdate{ManifestURL: &manifest})
			require.NoError(t, err)

			out, err := executeCLI(t, append([]string{"--json"}, args...)...)
			var missing *cjverr.ToolchainNotInstalledError
			require.ErrorAs(t, err, &missing)
			var result struct {
				Error struct {
					Code    cjverr.ErrorCode `json:"code"`
					Details struct {
						Name  string           `json:"name"`
						Cause cjverr.ErrorInfo `json:"cause"`
					} `json:"details"`
				} `json:"error"`
			}
			decoder := json.NewDecoder(strings.NewReader(out))
			require.NoError(t, decoder.Decode(&result))
			require.True(t, errors.Is(decoder.Decode(new(any)), io.EOF))
			assert.Equal(t, cjverr.ErrorCodeToolchainNotInstalled, result.Error.Code)
			assert.Empty(t, result.Error.Details.Cause.Code)
			assert.Contains(t, err.Error(), "cjv install lts")
		})
	}

	home := t.TempDir()
	configtest.Isolate(t, home)
	t.Setenv(config.EnvAutoInstall, "1")
	t.Chdir(t.TempDir())
	setupFakeToolchainForCLI(t, home, "lts-1.0.5")
	require.NoError(t, os.WriteFile(config.ToolchainFileName, []byte("[toolchain]\nchannel = 'lts-1.0.5'\ncomponents = ['stdx']\n"), 0o644))
	previous := resolve.AutoInstallComponentsFunc
	t.Cleanup(func() { resolve.AutoInstallComponentsFunc = previous })
	resolve.AutoInstallComponentsFunc = func(context.Context, string, []string) error {
		t.Fatal("envsetup must not install a missing project component")
		return nil
	}
	_, err := executeCLI(t, "envsetup", "--shell=bash")
	var missingComp *cjverr.ComponentNotInstalledError
	require.ErrorAs(t, err, &missingComp)
	_, err = executeCLI(t, "which", "cjc")
	require.NoError(t, err)

	configtest.Isolate(t, t.TempDir())
	for _, args := range [][]string{{"typo"}, {"+"}, {"+lts", "+sts"}, {"+bad/name"}, {"+lts", "typo"}} {
		_, err := executeCLI(t, append([]string{"envsetup"}, args...)...)
		require.Error(t, err)
	}

	configtest.Isolate(t, t.TempDir())
	t.Setenv(config.EnvToolchain, "my-sdk")
	_, err = executeCLI(t, "which", "cjc")
	assert.Contains(t, err.Error(), "cjv toolchain link my-sdk <path>")
}

func TestResolveRunCommandAndRunPolicies(t *testing.T) {
	tcDir := t.TempDir()
	binDir := filepath.Join(tcDir, "bin")
	require.NoError(t, os.MkdirAll(binDir, 0o755))
	toolPath := filepath.Join(binDir, "cjc")
	if runtime.GOOS == "windows" {
		toolPath += ".exe"
	}
	require.NoError(t, os.WriteFile(toolPath, []byte("stub"), 0o755))
	got, found := resolveToolchainToolPath(tcDir, "cjc")
	assert.True(t, found)
	assert.Equal(t, toolPath, got)

	got, found = resolveToolchainToolPath(t.TempDir(), "powershell")
	assert.False(t, found)
	assert.Equal(t, "powershell", got)

	for _, install := range []bool{false, true} {
		for _, selection := range []struct {
			name    string
			missing bool
		}{
			{name: "bad/name"},
			{name: "sts-2.0.0-win32-x64-ohos"},
			{name: "missing-custom-sdk", missing: true},
		} {
			t.Run(fmt.Sprintf("%s/install=%t", selection.name, install), func(t *testing.T) {
				home := t.TempDir()
				configtest.Isolate(t, home)
				var requests atomic.Int32
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					requests.Add(1)
					http.NotFound(w, r)
				}))
				t.Cleanup(server.Close)
				sf, err := config.DefaultSettingsFile()
				require.NoError(t, err)
				url := server.URL + "/sdk-versions.json"
				_, err = sf.Update(config.SettingsUpdate{ManifestURL: &url})
				require.NoError(t, err)
				args := []string{"run"}
				if install {
					args = append(args, "--install")
				}
				args = append(args, selection.name, "go", "version")
				_, err = executeCLI(t, args...)
				require.Error(t, err)
				var missing *cjverr.ToolchainNotInstalledError
				assert.Equal(t, selection.missing, errors.As(err, &missing))
				assert.Zero(t, requests.Load())
			})
		}
	}

	home := t.TempDir()
	configtest.Isolate(t, home)
	upstream := testutil.ValidMockServer(t)
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		upstream.Config.Handler.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	sf, err := config.DefaultSettingsFile()
	require.NoError(t, err)
	url := server.URL + "/sdk-versions.json"
	autoInstall := false
	_, err = sf.Update(config.SettingsUpdate{ManifestURL: &url, AutoInstall: &autoInstall})
	require.NoError(t, err)

	_, err = executeCLI(t, "run", "lts", "go", "version")
	require.Error(t, err)
	assert.Zero(t, requests.Load())

	_, err = executeCLI(t, "run", "--install", "lts", "go", "version")
	require.NoError(t, err)
	require.DirExists(t, filepath.Join(home, "toolchains", "lts"))

	_, err = executeCLI(t, "run", "--install", "--no-auto-install", "lts", "go", "version")
	require.Error(t, err)

	c := newTestRunCmd()
	cmd := &cobra.Command{Use: "run"}
	require.NoError(t, c.runRun(cmd, []string{"--help"}))
	require.Error(t, c.runRun(cmd, []string{"lts"}))
	require.Error(t, c.execRun(&cobra.Command{}, nil))
}

func TestRunWhichBehavior(t *testing.T) {
	c := newTestRunCmd()
	home := t.TempDir()
	cwd := t.TempDir()
	configtest.Isolate(t, home)
	require.NoError(t, config.EnsureDirs())
	t.Chdir(cwd)

	server := testutil.ValidMockServer(t)
	settings := config.DefaultSettings()
	settings.ManifestURL = server.URL + "/sdk-versions.json"
	require.NoError(t, config.SaveSettings(&settings, filepath.Join(home, ".cjv", "settings.toml")))
	installToolchainForTest(t, c.app, "lts")

	out, err := commandOutput(t, func(cmd *cobra.Command) error {
		return c.runWhich(cmd, []string{"cjc"})
	})
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(home, "toolchains", "lts", "bin", sdktools.PlatformBinaryName("cjc")), strings.TrimSpace(out))

	home2 := t.TempDir()
	cwd2 := t.TempDir()
	configtest.Isolate(t, home2)
	t.Setenv("CJV_TOOLCHAIN", "")
	require.NoError(t, config.EnsureDirs())
	t.Chdir(cwd2)

	hostDir := filepath.Join(home2, "toolchains", "sts-2.0.0")
	cjcPath := filepath.Join(hostDir, "bin", sdktools.PlatformBinaryName("cjc"))
	require.NoError(t, os.MkdirAll(filepath.Dir(cjcPath), 0o755))
	require.NoError(t, os.WriteFile(cjcPath, []byte("stub"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(cwd2, config.ToolchainFileName), []byte("[toolchain]\nchannel = \"sts\"\ntargets = [\"ohos\"]\n"), 0o644))

	settings2 := config.DefaultSettings()
	settings2.AutoInstall = true
	require.NoError(t, config.SaveSettings(&settings2, filepath.Join(home2, ".cjv", "settings.toml")))

	oldAutoInstall := resolve.AutoInstallFunc
	called := false
	resolve.AutoInstallFunc = func(_ context.Context, _ string, _ []string) error {
		called = true
		key, err := sdktarget.CurrentTargetTuple(settings2.DefaultHost, "ohos")
		require.NoError(t, err)
		name := toolchain.ToolchainName{Channel: toolchain.STS, Target: key}.String()
		require.NoError(t, os.MkdirAll(filepath.Join(home2, "toolchains", name), 0o755))
		return nil
	}
	t.Cleanup(func() { resolve.AutoInstallFunc = oldAutoInstall })

	require.NoError(t, newTestRunCmd().runWhich(&cobra.Command{}, []string{"cjc"}))
	assert.False(t, called)
}
