package proxy

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/Zxilly/cjv/internal/cjverr"
	"github.com/Zxilly/cjv/internal/config"
	"github.com/Zxilly/cjv/internal/config/configtest"
	"github.com/Zxilly/cjv/internal/resolve"
	"github.com/Zxilly/cjv/internal/sdktools"
	sdktarget "github.com/Zxilly/cjv/internal/target"
	"github.com/Zxilly/cjv/internal/testutil"
	"github.com/Zxilly/cjv/internal/toolchain"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestExtractToolName(t *testing.T) {
	assert.Equal(t, "cjc", ExtractToolName("/home/user/.cjv/bin/cjc"))
	assert.Equal(t, "cjpm", ExtractToolName("/usr/local/bin/cjpm"))
	if runtime.GOOS == "windows" {
		assert.Equal(t, "cjc", ExtractToolName("C:\\Users\\user\\.cjv\\bin\\cjc.exe"))
		assert.Equal(t, "CJC", ExtractToolName("C:\\Users\\user\\.cjv\\bin\\CJC.EXE"))
	}
}

func TestExtractPlusToolchain(t *testing.T) {
	args := []string{"+nightly", "main.cj"}
	tc, remaining, err := extractPlusToolchain(args)
	require.NoError(t, err)
	assert.Equal(t, "nightly", tc)
	assert.Equal(t, []string{"main.cj"}, remaining)
}

func TestExtractPlusToolchainNone(t *testing.T) {
	args := []string{"main.cj", "-o", "out"}
	tc, remaining, err := extractPlusToolchain(args)
	require.NoError(t, err)
	assert.Equal(t, "", tc)
	assert.Equal(t, args, remaining)
}

func TestExtractPlusToolchainBare(t *testing.T) {
	args := []string{"+", "main.cj"}
	_, _, err := extractPlusToolchain(args)
	assert.Error(t, err, "bare '+' should be rejected")
}

func TestCheckRecursion(t *testing.T) {
	require.NoError(t, checkRecursion(0))
	require.NoError(t, checkRecursion(19))
	assert.Error(t, checkRecursion(20))
}

func TestGetRecursionCount_ValidInteger(t *testing.T) {
	t.Setenv("CJV_RECURSION_COUNT", "5")
	assert.Equal(t, 5, GetRecursionCount())
}

func TestGetRecursionCount_UnsetDefaultsToZero(t *testing.T) {
	t.Setenv("CJV_RECURSION_COUNT", "")
	assert.Equal(t, 0, GetRecursionCount())
}

func TestGetRecursionCount_InvalidStringFailsSafe(t *testing.T) {
	t.Setenv("CJV_RECURSION_COUNT", "not-a-number")
	assert.Equal(t, maxRecursion, GetRecursionCount())
}

func TestGetRecursionCount_NegativeClampedToZero(t *testing.T) {
	t.Setenv("CJV_RECURSION_COUNT", "-3")
	assert.Equal(t, 0, GetRecursionCount())
}

func TestRun_RecursionLimitExceeded(t *testing.T) {
	t.Setenv("CJV_RECURSION_COUNT", "21")

	err := Run(context.Background(), "cjc", nil)
	assert.Error(t, err, "should error when recursion limit is exceeded")
}

func TestRun_NoToolchainConfigured(t *testing.T) {
	home := t.TempDir()
	cwd := t.TempDir()
	configtest.Isolate(t, home)

	t.Setenv("CJV_TOOLCHAIN", "")
	t.Setenv("CJV_RECURSION_COUNT", "")
	t.Chdir(cwd)

	settings := config.DefaultSettings()
	settings.AutoInstall = false
	require.NoError(t, config.SaveSettings(&settings, filepath.Join(home, ".cjv", "settings.toml")))

	err := Run(context.Background(), "cjc", nil)
	assert.Error(t, err, "should error when no toolchain is configured")
}

func TestRun_ToolchainNotInstalledNoAutoInstall(t *testing.T) {
	home := t.TempDir()
	cwd := t.TempDir()
	configtest.Isolate(t, home)

	t.Setenv("CJV_TOOLCHAIN", "")
	t.Setenv("CJV_RECURSION_COUNT", "")
	t.Chdir(cwd)

	require.NoError(t, os.MkdirAll(filepath.Join(home, "toolchains"), 0o755))
	settings := config.DefaultSettings()
	settings.DefaultToolchain = "lts-99.99.99"
	settings.AutoInstall = false
	require.NoError(t, config.SaveSettings(&settings, filepath.Join(home, ".cjv", "settings.toml")))

	err := Run(context.Background(), "cjc", nil)
	assert.Error(t, err, "should error when toolchain is not installed and auto-install is off")
}

func TestRun_ToolNotFoundInToolchain(t *testing.T) {
	home := t.TempDir()
	cwd := t.TempDir()
	configtest.Isolate(t, home)

	t.Setenv("CJV_TOOLCHAIN", "")
	t.Setenv("CJV_RECURSION_COUNT", "")
	t.Chdir(cwd)

	require.NoError(t, os.MkdirAll(filepath.Join(home, "toolchains", "lts-1.0.5"), 0o755))
	settings := config.DefaultSettings()
	settings.DefaultToolchain = "lts-1.0.5"
	require.NoError(t, config.SaveSettings(&settings, filepath.Join(home, ".cjv", "settings.toml")))

	err := Run(context.Background(), "cjc", nil)
	assert.Error(t, err, "should error when tool binary not found in toolchain")
}

func TestRun_PlusToolchainOverride(t *testing.T) {
	home := t.TempDir()
	cwd := t.TempDir()
	configtest.Isolate(t, home)

	t.Setenv("CJV_RECURSION_COUNT", "")
	t.Chdir(cwd)

	require.NoError(t, os.MkdirAll(filepath.Join(home, "toolchains", "sts-2.0.0"), 0o755))
	settings := config.DefaultSettings()
	settings.AutoInstall = false
	require.NoError(t, config.SaveSettings(&settings, filepath.Join(home, ".cjv", "settings.toml")))

	err := Run(context.Background(), "cjc", []string{"+sts-2.0.0"})
	assert.Error(t, err)
}

func TestRun_ReachesBinaryExecution(t *testing.T) {
	home := t.TempDir()
	cwd := t.TempDir()
	configtest.Isolate(t, home)

	t.Setenv("CJV_TOOLCHAIN", "")
	t.Setenv("CJV_RECURSION_COUNT", "")
	t.Chdir(cwd)

	tcDir := filepath.Join(home, "toolchains", "lts-1.0.5")
	for _, tool := range sdktools.AllProxyTools() {
		relPath := sdktools.ToolRelativePath(tool)
		binPath := sdktools.PlatformBinaryName(filepath.Join(tcDir, relPath))
		require.NoError(t, os.MkdirAll(filepath.Dir(binPath), 0o755))
		require.NoError(t, os.WriteFile(binPath, []byte("stub"), 0o755))
	}

	settings := config.DefaultSettings()
	settings.DefaultToolchain = "lts-1.0.5"
	settings.AutoInstall = false
	require.NoError(t, config.SaveSettings(&settings, filepath.Join(home, ".cjv", "settings.toml")))

	_ = Run(context.Background(), "cjc", nil)
}

func TestRun_AutoInstallPath(t *testing.T) {
	home := t.TempDir()
	cwd := t.TempDir()
	configtest.Isolate(t, home)

	t.Setenv("CJV_TOOLCHAIN", "")
	t.Setenv("CJV_RECURSION_COUNT", "")
	t.Chdir(cwd)

	require.NoError(t, config.EnsureDirs())

	server := testutil.ValidMockServer(t)

	settings := config.DefaultSettings()
	settings.DefaultToolchain = "lts"
	settings.AutoInstall = true
	settings.ManifestURL = server.URL + "/sdk-versions.json"
	require.NoError(t, config.SaveSettings(&settings, filepath.Join(home, ".cjv", "settings.toml")))

	_ = Run(context.Background(), "cjc", nil)
}

func TestRun_ToolchainFileTargetsTriggerAutoInstall(t *testing.T) {
	home := t.TempDir()
	cwd := t.TempDir()
	configtest.Isolate(t, home)
	t.Setenv("CJV_TOOLCHAIN", "")
	t.Setenv("CJV_RECURSION_COUNT", "")
	t.Chdir(cwd)

	hostDir := filepath.Join(home, "toolchains", "sts-2.0.0")
	cjcPath := sdktools.PlatformBinaryName(filepath.Join(hostDir, sdktools.ToolRelativePath("cjc")))
	require.NoError(t, os.MkdirAll(filepath.Dir(cjcPath), 0o755))
	require.NoError(t, os.WriteFile(cjcPath, []byte("stub"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(cwd, config.ToolchainFileName), []byte(`[toolchain]
channel = "sts"
targets = ["ohos", "android"]
`), 0o644))

	settings := config.DefaultSettings()
	settings.AutoInstall = true
	require.NoError(t, config.SaveSettings(&settings, filepath.Join(home, ".cjv", "settings.toml")))

	var gotInput string
	var gotTargets []string
	oldAutoInstall := resolve.AutoInstallFunc
	resolve.AutoInstallFunc = func(ctx context.Context, input string, targets []string) error {
		gotInput = input
		gotTargets = append([]string(nil), targets...)
		for _, target := range targets {
			key, err := sdktarget.CurrentTargetTuple(settings.DefaultHost, target)
			require.NoError(t, err)
			name := toolchain.ToolchainName{Channel: toolchain.STS, Target: key}.String()
			require.NoError(t, os.MkdirAll(filepath.Join(home, "toolchains", name), 0o755))
			parsedName, err := toolchain.ParseToolchainName(name)
			require.NoError(t, err)
			if parsedName.Version == "" && parsedName.Target != "" {
				parsedName.Version = "2.0.0"
				require.NoError(t, toolchain.WriteInstallation(filepath.Join(home, "toolchains", name), toolchain.Installation{Release: parsedName.String(), Tuple: parsedName.Target}))
			}
		}
		return nil
	}
	t.Cleanup(func() { resolve.AutoInstallFunc = oldAutoInstall })

	_ = Run(context.Background(), "cjc", nil)

	assert.Equal(t, "sts", gotInput)
	assert.Equal(t, []string{"ohos", "android"}, gotTargets)
}

func TestRun_ToolchainFileTargetsMissingWithoutAutoInstallErrors(t *testing.T) {
	home := t.TempDir()
	cwd := t.TempDir()
	configtest.Isolate(t, home)
	t.Setenv("CJV_TOOLCHAIN", "")
	t.Setenv("CJV_RECURSION_COUNT", "")
	t.Chdir(cwd)

	hostDir := filepath.Join(home, "toolchains", "sts-2.0.0")
	cjcPath := sdktools.PlatformBinaryName(filepath.Join(hostDir, sdktools.ToolRelativePath("cjc")))
	require.NoError(t, os.MkdirAll(filepath.Dir(cjcPath), 0o755))
	require.NoError(t, os.WriteFile(cjcPath, []byte("stub"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(cwd, config.ToolchainFileName), []byte(`[toolchain]
channel = "sts"
targets = ["ohos"]
`), 0o644))

	settings := config.DefaultSettings()
	settings.AutoInstall = false
	require.NoError(t, config.SaveSettings(&settings, filepath.Join(home, ".cjv", "settings.toml")))

	err := Run(context.Background(), "cjc", nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "sts-")
}

func helperCommand(t *testing.T, ctx context.Context, mode string) *exec.Cmd {
	t.Helper()
	executable, err := os.Executable()
	require.NoError(t, err)
	cmd := exec.CommandContext(ctx, executable, "-test.run=^TestProcessHelper$")
	cmd.Env = append(os.Environ(), "CJV_TEST_PROCESS_HELPER="+mode)
	return cmd
}

func TestRunCmdPreservesCommandConfiguration(t *testing.T) {
	cmd := helperCommand(t, t.Context(), "streams")
	cmd.Env = append(cmd.Env, "CJV_TEST_PROCESS_VALUE=child environment")
	cmd.Stdin = strings.NewReader("child input")
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	require.NoError(t, RunCmd(t.Context(), cmd))
	assert.Equal(t, "child input", stdout.String())
	assert.Equal(t, "child environment", stderr.String())
}

func TestRunCmdPreservesStartError(t *testing.T) {
	cmd := exec.CommandContext(t.Context(), filepath.Join(t.TempDir(), "missing"))
	err := RunCmd(t.Context(), cmd)
	require.Error(t, err)
	assert.True(t, errors.Is(err, os.ErrNotExist) || errors.Is(err, exec.ErrNotFound),
		"expected the operating system's missing executable error, got %v", err)
	var exitErr *cjverr.ExitCodeError
	assert.False(t, errors.As(err, &exitErr))
}

func TestRunCmdPreservesExitCode(t *testing.T) {
	err := RunCmd(t.Context(), helperCommand(t, t.Context(), "exit"))
	var exitErr *ExitCodeError
	require.ErrorAs(t, err, &exitErr)
	assert.Equal(t, 37, exitErr.Code)
}

func TestRunCmdCancelsStartedChild(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	cmd := helperCommand(t, ctx, "wait")
	stdout, err := cmd.StdoutPipe()
	require.NoError(t, err)
	finished := make(chan error, 1)
	go func() { finished <- RunCmd(ctx, cmd) }()

	line, err := bufio.NewReader(stdout).ReadString('\n')
	require.NoError(t, err)
	require.Equal(t, "ready\n", line)
	cancel()

	select {
	case err := <-finished:
		var exitErr *cjverr.ExitCodeError
		require.ErrorAs(t, err, &exitErr)
		assert.NotZero(t, exitErr.Code)
	case <-time.After(10 * time.Second):
		t.Fatal("canceled child did not exit")
	}
}

func TestProcessHelper(t *testing.T) {
	switch os.Getenv("CJV_TEST_PROCESS_HELPER") {
	case "":
		return
	case "streams":
		_, _ = io.Copy(os.Stdout, os.Stdin)
		fmt.Fprint(os.Stderr, os.Getenv("CJV_TEST_PROCESS_VALUE"))
	case "exit":
		os.Exit(37)
	case "wait":
		fmt.Fprintln(os.Stdout, "ready")
		for {
			time.Sleep(time.Hour)
		}
	case "brief-sleep":
		time.Sleep(150 * time.Millisecond)
	default:
		t.Fatal("unknown helper mode")
	}
	os.Exit(0)
}

func TestExecToolHonorsPreCanceledContextAndDoesNotHardKillStartedChild(t *testing.T) {
	executable, err := os.Executable()
	require.NoError(t, err)

	preCanceled, preCancel := context.WithCancel(t.Context())
	preCancel()
	err = execTool(preCanceled, executable, []string{"-test.run=^TestProcessHelper$"}, os.Environ())
	require.ErrorIs(t, err, context.Canceled)

	if runtime.GOOS != "windows" {
		return
	}
	ctx, cancel := context.WithCancel(t.Context())
	go func() {
		time.Sleep(40 * time.Millisecond)
		cancel()
	}()
	env := append(os.Environ(), "CJV_TEST_PROCESS_HELPER=brief-sleep")
	require.NoError(t, execTool(ctx, executable, []string{"-test.run=^TestProcessHelper$"}, env))
}
