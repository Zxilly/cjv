package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/huh/v2"
	"github.com/Zxilly/cjv/internal/cjverr"
	"github.com/Zxilly/cjv/internal/config"
	"github.com/Zxilly/cjv/internal/config/configtest"
	"github.com/Zxilly/cjv/internal/dist"
	"github.com/Zxilly/cjv/internal/i18n"
	"github.com/Zxilly/cjv/internal/sdktools"
	"github.com/Zxilly/cjv/internal/selfupdate"
	"github.com/Zxilly/cjv/internal/testutil"
	"github.com/charmbracelet/x/ansi"
	"github.com/charmbracelet/x/exp/teatest/v2"
	"github.com/fatih/color"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newTestInitCommands() *initCmd {
	c := newInitCmd(newBaseApp("dev", ""))
	c.command()
	return c
}

type formTestModel struct {
	huh.Model
	view atomic.Value
}

func (m *formTestModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	next, cmd := m.Model.Update(msg)
	m.Model = next
	return m, cmd
}

func (m *formTestModel) View() tea.View {
	content := m.Model.View()
	m.view.Store(ansi.Strip(content))
	view := tea.NewView(content)
	view.ReportFocus = true
	return view
}

func (m *formTestModel) waitForText(t *testing.T, text string) {
	t.Helper()
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		view, _ := m.view.Load().(string)
		assert.Contains(c, view, text)
	}, 2*time.Second, 10*time.Millisecond)
}

func initChannelServer(t *testing.T, failStable bool, withCJCJ bool) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	archive, hash := testutil.MockTarGz(t, map[string]string{"cangjie/bin/cjc": "stub", "cangjie/tools/bin/cjpm": "stub"})
	info := dist.DownloadInfo{Name: "sdk.tar.gz", URL: "sdk.tar.gz", SHA256: hash}
	channel := func(version string, tuples ...string) dist.ChannelInfo {
		platforms := map[string]dist.DownloadInfo{}
		for _, tuple := range tuples {
			platforms[tuple] = info
		}
		return dist.ChannelInfo{Latest: version, Versions: map[string]map[string]dist.DownloadInfo{version: platforms}}
	}
	var manifest dist.Manifest
	manifest.Channels.LTS = channel("1.0.5", "linux-x64", "linux-x64-ohos")
	manifest.Channels.LTS.Versions["1.0.4"] = map[string]dist.DownloadInfo{"darwin-x64": info}
	manifest.Channels.STS = channel("1.2.0", "linux-x64", "darwin-arm64")
	nightly := channel("1.3.0-alpha.20261010001050", "linux-x64", "ohos-arm64")
	cjcj := channel("0.0.2", "linux-x64", "win32-x64")
	downloads := new(atomic.Int32)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/versions.json":
			if failStable {
				http.Error(w, "unavailable", http.StatusForbidden)
				return
			}
			_ = json.NewEncoder(w).Encode(manifest)
		case "/nightly.json":
			_ = json.NewEncoder(w).Encode(nightly)
		case "/cjcj.json":
			if !withCJCJ {
				http.NotFound(w, r)
				return
			}
			_ = json.NewEncoder(w).Encode(cjcj)
		case "/sdk.tar.gz":
			downloads.Add(1)
			_, _ = w.Write(archive)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	return server, downloads
}

func TestInitChannelsUseNativeHostManifestAvailability(t *testing.T) {
	configtest.Isolate(t, t.TempDir())
	server, downloads := initChannelServer(t, false, true)
	settings := config.DefaultSettings()
	t.Setenv(config.EnvDistServer, "")
	settings.DistServer = server.URL
	for _, test := range []struct {
		tuple     string
		want      []string
		preferred string
	}{
		{"linux-x64", []string{"lts", "sts", "nightly", "cjcj"}, "lts"},
		{"win32-x64", []string{"cjcj"}, "cjcj"},
		{"ohos-arm64", []string{"nightly"}, "nightly"},
		{"darwin-arm64", []string{"sts"}, "sts"},
		{"darwin-x64", []string{"lts"}, "lts"},
		{"ohos-x64", nil, "none"},
	} {
		t.Run(test.tuple, func(t *testing.T) {
			source, err := dist.NewSource(&settings)
			require.NoError(t, err)
			channels, err := initAvailableChannels(t.Context(), source, test.tuple, false)
			require.NoError(t, err)
			assert.Equal(t, test.want, channels)
			assert.Equal(t, test.preferred, initPreferredToolchain(channels))
			opts := initCustomizeOptions{toolchain: "auto", channels: channels}
			options := initToolchainOptions(&opts)
			values := make([]string, 0, len(options))
			for _, option := range options {
				values = append(values, option.Value)
			}
			assert.Equal(t, append(append([]string{}, test.want...), "none"), values)
			assert.Equal(t, test.preferred, opts.toolchain)
		})
	}
	assert.Zero(t, downloads.Load(), "discovery only reads metadata")

	// Non-interactive auto mode stops at first compatible channel without probing split manifests.
	var splitProbes atomic.Int32
	fastServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/versions.json" {
			var m dist.Manifest
			dl := map[string]dist.DownloadInfo{"linux-x64": {Name: "lts.tar.gz", URL: "lts.tar.gz", SHA256: strings.Repeat("a", 64)}}
			m.Channels.LTS = dist.ChannelInfo{Latest: "1.0.5", Versions: map[string]map[string]dist.DownloadInfo{"1.0.5": dl}}
			m.Channels.STS = dist.ChannelInfo{Latest: "1.2.0", Versions: map[string]map[string]dist.DownloadInfo{"1.2.0": dl}}
			_ = json.NewEncoder(w).Encode(m)
			return
		}
		splitProbes.Add(1)
		http.Error(w, "split endpoint should not be probed", http.StatusInternalServerError)
	}))
	t.Cleanup(fastServer.Close)
	fastSettings := config.DefaultSettings()
	fastSettings.DistServer = fastServer.URL
	fastSource, err := dist.NewSource(&fastSettings)
	require.NoError(t, err)
	fastChannels, err := initAvailableChannels(t.Context(), fastSource, "linux-x64", true)
	require.NoError(t, err)
	assert.Equal(t, []string{"lts"}, fastChannels)
	assert.Zero(t, splitProbes.Load())
}

func TestInitPreValidatesChannelComponentsBeforeBinarySetup(t *testing.T) {
	home := t.TempDir()
	configtest.Isolate(t, home)
	t.Setenv(config.EnvNoPathSetup, "1")
	config.ResetDefaultSettingsFileCache()
	t.Cleanup(config.ResetDefaultSettingsFileCache)

	c := newTestInitCommands()
	c.yes = true
	c.defaultToolchain = "cjcj"
	c.components = []string{"docs"}
	c.noModifyPath = true

	var out bytes.Buffer
	cmd := &cobra.Command{}
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	err := c.run(cmd, nil)
	var notAvail *cjverr.ComponentNotAvailableForChannelError
	require.ErrorAs(t, err, &notAvail)
	assert.Equal(t, "docs", notAvail.Component)
	assert.Equal(t, "cjcj", notAvail.Channel)
	assert.NoFileExists(t, filepath.Join(home, "bin", sdktools.CjvBinaryName()))

	cjcjOpts := initComponentOptionsForToolchain("cjcj")
	require.Len(t, cjcjOpts, 1)
	assert.Equal(t, "stdx", cjcjOpts[0].Value)
	assert.Equal(t, []string{"stdx"}, filterInitComponentsForToolchain("cjcj", []string{"stdx", "docs", "stdx-docs"}))
}

func TestRunInitAutoWithoutAvailableChannel(t *testing.T) {
	for _, canceled := range []bool{false, true} {
		t.Run(map[bool]string{false: "no-compatible-build", true: "canceled"}[canceled], func(t *testing.T) {
			home := t.TempDir()
			configtest.Isolate(t, home)
			t.Setenv(config.EnvDistServer, "")
			t.Setenv(config.EnvNoPathSetup, "1")
			server, downloads := initChannelServer(t, false, false)
			settings := config.DefaultSettings()
			settings.DistServer = server.URL
			settings.DefaultHost = "openharmony-amd64"
			path, err := config.SettingsPath()
			require.NoError(t, err)
			require.NoError(t, config.SaveSettings(&settings, path))
			config.ResetDefaultSettingsFileCache()
			t.Cleanup(config.ResetDefaultSettingsFileCache)
			c := newTestInitCommands()
			c.yes = true
			c.noModifyPath = true
			var out, warnings bytes.Buffer
			cmd := &cobra.Command{}
			cmd.SetOut(&out)
			cmd.SetErr(&warnings)
			if canceled {
				ctx, cancel := context.WithCancel(t.Context())
				cancel()
				cmd.SetContext(ctx)
			}
			err = c.run(cmd, nil)
			managed := filepath.Join(home, "bin", sdktools.CjvBinaryName())
			if canceled {
				require.ErrorIs(t, err, context.Canceled)
				assert.NoFileExists(t, managed)
			} else {
				require.Error(t, err)
				assert.NoFileExists(t, managed)
				assert.Contains(t, err.Error(), "ohos-x64")
				assert.Contains(t, err.Error(), "--default-toolchain none")
			}
			assert.Zero(t, downloads.Load())
		})
	}
}

func TestRunInitAutoInstallsNightlyForHarmonyHost(t *testing.T) {
	for _, failStable := range []bool{false, true} {
		t.Run(map[bool]string{false: "nightly-only-host", true: "stable-manifest-failed"}[failStable], func(t *testing.T) {
			home := t.TempDir()
			configtest.Isolate(t, home)
			t.Setenv(config.EnvDistServer, "")
			t.Setenv(config.EnvNoPathSetup, "1")
			server, downloads := initChannelServer(t, failStable, false)
			settings := config.DefaultSettings()
			settings.DistServer = server.URL
			settings.DefaultHost = "openharmony-arm64"
			path, err := config.SettingsPath()
			require.NoError(t, err)
			require.NoError(t, config.SaveSettings(&settings, path))
			config.ResetDefaultSettingsFileCache()
			t.Cleanup(config.ResetDefaultSettingsFileCache)
			c := newTestInitCommands()
			c.yes = true
			c.noModifyPath = true
			var out, warnings bytes.Buffer
			cmd := &cobra.Command{}
			cmd.SetContext(t.Context())
			cmd.SetOut(&out)
			cmd.SetErr(&warnings)
			require.NoError(t, c.run(cmd, nil))
			assert.Equal(t, int32(1), downloads.Load())
			assert.DirExists(t, filepath.Join(home, "toolchains", "nightly"))
			assert.FileExists(t, filepath.Join(home, "bin", sdktools.CjvBinaryName()))
			if failStable {
				assert.Contains(t, warnings.String(), "HTTP 403")
			} else {
				assert.Empty(t, warnings.String())
			}
		})
	}
}

func TestCanceledInitDoesNotWaitForSelfUpdateOrPublishBinary(t *testing.T) {
	home := t.TempDir()
	configtest.Isolate(t, home)
	t.Setenv(config.EnvNoPathSetup, "1")
	lock, err := selfupdate.LockManaged(t.Context())
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	c := newTestInitCommands()
	var output bytes.Buffer
	done := make(chan error, 1)
	finished := false
	defer func() {
		_ = lock.Close()
		if !finished {
			<-done
		}
	}()
	go func() {
		done <- c.install(ctx, initConsole{out: &output, err: &output}, home, initCustomizeOptions{home: home, toolchain: "none"})
	}()
	select {
	case err := <-done:
		finished = true
		require.ErrorIs(t, err, context.Canceled)
	case <-time.After(time.Second):
		t.Fatal("canceled init waited for the active self-update")
	}
	require.NoFileExists(t, filepath.Join(home, "bin", sdktools.CjvBinaryName()))
	require.Empty(t, output.String())
}

func TestRunInitNonInteractiveNoToolchainWritesManagedFiles(t *testing.T) {
	c := newTestInitCommands()
	home := t.TempDir()
	configtest.Isolate(t, home)
	config.ResetDefaultSettingsFileCache()

	c.yes = true
	c.defaultToolchain = "none"
	c.noModifyPath = true
	t.Cleanup(config.ResetDefaultSettingsFileCache)

	var stdout, stderr bytes.Buffer
	cmd := &cobra.Command{}
	cmd.SetOut(&stdout)
	cmd.SetErr(&stderr)
	err := c.run(cmd, nil)

	require.NoError(t, err)
	assert.Contains(t, stdout.String(), i18n.T("InitWelcome", nil))
	assert.Contains(t, stdout.String(), i18n.T("InitComplete", nil))
	assert.Contains(t, stdout.String(), "cjv install <toolchain>")
	assert.Empty(t, stderr.String())
	assert.FileExists(t, filepath.Join(home, "bin", sdktools.CjvBinaryName()))
	if runtime.GOOS == "windows" {
		assert.FileExists(t, filepath.Join(home, "env.ps1"))
		assert.FileExists(t, filepath.Join(home, "env.bat"))
	} else {
		assert.FileExists(t, filepath.Join(home, "env"))
	}
	for _, tool := range sdktools.AllProxyTools() {
		assert.FileExists(t, filepath.Join(home, "bin", sdktools.PlatformBinaryName(tool)))
	}

	settings, err := config.LoadSettings(filepath.Join(home, ".cjv", "settings.toml"))
	require.NoError(t, err)
	assert.Equal(t, config.DefaultManifestURL, settings.ManifestURL)
	assert.NoDirExists(t, filepath.Join(home, "toolchains", "lts-1.0.5"))
}

func TestInstallInitRestoresHomeEnvironment(t *testing.T) {
	for _, state := range []string{"unset", "empty", "custom"} {
		for _, fail := range []bool{false, true} {
			name := state + "/success"
			if fail {
				name = state + "/bin-file-failure"
			}
			t.Run(name, func(t *testing.T) {
				userHome := t.TempDir()
				configtest.Isolate(t, userHome)
				t.Setenv(config.EnvNoPathSetup, "1")
				t.Setenv(config.EnvHome, "")
				switch state {
				case "unset":
					require.NoError(t, os.Unsetenv(config.EnvHome))
				case "custom":
					t.Setenv(config.EnvHome, filepath.Join(userHome, "original"))
				}
				before, wasPresent := os.LookupEnv(config.EnvHome)
				initialHome, err := config.Home()
				require.NoError(t, err)
				selectedHome := filepath.Join(userHome, "selected")
				if fail {
					require.NoError(t, os.MkdirAll(selectedHome, 0o755))
					require.NoError(t, os.WriteFile(filepath.Join(selectedHome, "bin"), []byte("keep this file"), 0o644))
				}

				c := newTestInitCommands()
				var out bytes.Buffer
				err = c.install(t.Context(), initConsole{out: &out, err: &out}, initialHome, initCustomizeOptions{
					home:      selectedHome,
					toolchain: "none",
				})
				if fail {
					require.Error(t, err)
					contents, readErr := os.ReadFile(filepath.Join(selectedHome, "bin"))
					require.NoError(t, readErr)
					assert.Equal(t, "keep this file", string(contents))
				} else {
					require.NoError(t, err)
					assert.FileExists(t, filepath.Join(selectedHome, "bin", sdktools.CjvBinaryName()))
					assert.FileExists(t, filepath.Join(selectedHome, "bin", sdktools.PlatformBinaryName("cjc")))
				}
				after, isPresent := os.LookupEnv(config.EnvHome)
				assert.Equal(t, wasPresent, isPresent)
				assert.Equal(t, before, after)
				path, err := config.SettingsPath()
				require.NoError(t, err)
				settings, err := config.LoadSettings(path)
				require.NoError(t, err)
				assert.Equal(t, selectedHome, settings.Home)

				if state != "custom" {
					nextHome := filepath.Join(userHome, "next")
					next := newApp("dev", "")
					next.root.SetOut(io.Discard)
					require.NoError(t, next.execute([]string{"set", "home", nextHome}))
					resolved, source, resolveErr := config.ResolveHomeWithSource()
					require.NoError(t, resolveErr)
					assert.Equal(t, nextHome, resolved)
					assert.Equal(t, config.HomeSourcePersisted, source)
				}
			})
		}
	}
}

func TestRunInitReturnsErrorWhenDefaultToolchainInstallFails(t *testing.T) {
	c := newTestInitCommands()
	home := t.TempDir()
	configtest.Isolate(t, home)
	config.ResetDefaultSettingsFileCache()

	c.yes = true
	c.defaultToolchain = "local-sdk"
	c.noModifyPath = true
	originalNoPathSetup := os.Getenv(config.EnvNoPathSetup)
	t.Cleanup(config.ResetDefaultSettingsFileCache)

	var stdout, stderr bytes.Buffer
	cmd := &cobra.Command{}
	cmd.SetOut(&stdout)
	cmd.SetErr(&stderr)
	err := c.run(cmd, nil)

	require.Error(t, err)
	assert.Contains(t, err.Error(), "local-sdk")
	assert.Contains(t, err.Error(), " install 'local-sdk'")
	assert.Contains(t, err.Error(), " toolchain list-remote")
	assert.NotContains(t, stdout.String(), i18n.T("InitComplete", nil))
	assert.Empty(t, stderr.String())
	assert.FileExists(t, filepath.Join(home, "bin", sdktools.CjvBinaryName()))
	assert.Equal(t, originalNoPathSetup, os.Getenv(config.EnvNoPathSetup))
}

func TestInitRecoveryHintPreservesComponentsAndQuotesPaths(t *testing.T) {
	hint := initRecoveryHint(initCustomizeOptions{
		home:       filepath.Join(t.TempDir(), "cjv's home"),
		toolchain:  "nightly",
		components: []string{"stdx", "docs"},
	})
	assert.Contains(t, hint, "install 'nightly' --component 'stdx' --component 'docs'")
	assert.Contains(t, hint, "list-remote")
	if runtime.GOOS == "windows" {
		assert.Contains(t, hint, "& '")
		assert.Contains(t, hint, "cjv''s home")
	} else {
		assert.Contains(t, hint, "cjv'\"'\"'s home")
	}
}

func observeInitPathSetup(t *testing.T, cjvHome string) func() {
	t.Helper()
	if runtime.GOOS == "windows" {
		return func() {}
	}
	userHome := t.TempDir()
	rc := filepath.Join(userHome, ".bashrc")
	require.NoError(t, os.WriteFile(rc, []byte("# existing\n"), 0o644))
	t.Setenv("HOME", userHome)
	t.Setenv(config.EnvNoPathSetup, "")
	return func() {
		t.Helper()
		data, err := os.ReadFile(rc)
		require.NoError(t, err)
		assert.Equal(t, 1, strings.Count(string(data), "# cjv (managed by cjv, do not edit)"))
		assert.Contains(t, string(data), filepath.Join(cjvHome, "bin"))
	}
}

func TestRunInitCoversAlreadyInstalledAndModifyPathBranches(t *testing.T) {
	c := newTestInitCommands()
	home := t.TempDir()
	configtest.Isolate(t, home)
	config.ResetDefaultSettingsFileCache()

	c.yes = true
	c.defaultToolchain = "none"
	c.noModifyPath = false
	assertPathConfigured := observeInitPathSetup(t, home)
	t.Cleanup(config.ResetDefaultSettingsFileCache)

	require.NoError(t, c.run(&cobra.Command{}, nil))
	assertPathConfigured()
	require.NoError(t, c.run(&cobra.Command{}, nil))
	assertPathConfigured()

	assert.NotEmpty(t, yesNoStr(true))
	assert.NotEmpty(t, yesNoStr(false))
}

func TestRunInitPassesConfiguredComponentsToDefaultToolchainInstall(t *testing.T) {
	c := newTestInitCommands()
	home := t.TempDir()
	configtest.Isolate(t, home)
	t.Setenv(config.EnvDistServer, "")
	t.Setenv(config.EnvNoPathSetup, "1")
	server := testutil.SplitNightlyMockServer(t)
	settings := config.DefaultSettings()
	settings.DistServer = server.URL + "/corp/cjv"
	settingsPath, err := config.SettingsPath()
	require.NoError(t, err)
	require.NoError(t, config.SaveSettings(&settings, settingsPath))
	config.ResetDefaultSettingsFileCache()

	c.yes = true
	c.defaultToolchain = "nightly"
	c.noModifyPath = true
	c.components = []string{"docs"}
	t.Cleanup(config.ResetDefaultSettingsFileCache)

	require.NoError(t, c.run(&cobra.Command{}, nil))

	assert.DirExists(t, filepath.Join(home, "toolchains", "nightly"))
	assert.FileExists(t, filepath.Join(home, "docs", "nightly", "main", "index.html"))
}

func TestInitCustomizeFormEndToEnd(t *testing.T) {
	userHome := t.TempDir()
	target := filepath.Join(userHome, "custom", "cjv")
	opts := initCustomizeOptions{
		toolchain:  "lts",
		channels:   []string{"lts", "sts", "nightly", "cjcj"},
		components: []string{"stdx"},
		modifyPath: true,
	}

	form := newInitCustomizeForm(&opts)
	form.SubmitCmd = tea.Quit
	model := &formTestModel{Model: form}
	tm := teatest.NewTestModel(t, model, teatest.WithInitialTermSize(100, 40))
	t.Cleanup(func() {
		_ = tm.Quit()
	})

	model.waitForText(t, i18n.T("InitInstallPathQuestion", nil))
	tm.Type(target)
	tm.Send(tea.KeyPressMsg{Code: tea.KeyEnter})

	model.waitForText(t, i18n.T("InitToolchainQuestion", nil))
	model.waitForText(t, "cjcj")
	for range 4 {
		tm.Send(tea.KeyPressMsg{Code: tea.KeyDown})
	}
	tm.Send(tea.KeyPressMsg{Code: tea.KeyEnter})

	model.waitForText(t, i18n.T("InitModifyPathQuestion", nil))
	tm.Type("n")
	tm.FinalModel(t, teatest.WithFinalTimeout(2*time.Second))

	expectedAbs, err := filepath.Abs(target)
	require.NoError(t, err)
	assert.Equal(t, expectedAbs, opts.home)
	assert.Equal(t, "none", opts.toolchain)
	assert.Empty(t, opts.components)
	assert.False(t, opts.modifyPath)
	assert.NoDirExists(t, target)
}

func TestInitHomePathValidationAndTextWrapping(t *testing.T) {
	userHome := t.TempDir()
	configtest.Isolate(t, userHome)
	config.ResetDefaultSettingsFileCache()
	t.Cleanup(config.ResetDefaultSettingsFileCache)

	filePath := filepath.Join(userHome, "not-a-dir")
	require.NoError(t, os.WriteFile(filePath, []byte("x"), 0o644))
	_, err := normalizeInitHomePath(filePath)
	require.Error(t, err)

	target := filepath.Join(userHome, "custom", "cjv")
	normalized, err := normalizeInitHomePath("  " + target + "  ")
	require.NoError(t, err)
	expectedAbs, err := filepath.Abs(target)
	require.NoError(t, err)
	assert.Equal(t, expectedAbs, normalized)
	assert.NoDirExists(t, target)

	require.NoError(t, activateInitHomePath(normalized))
	assert.DirExists(t, target)
	assert.Equal(t, normalized, os.Getenv(config.EnvHome))

	text := "Use `cjv install lts` to install a toolchain.\n运行 `cjv self uninstall` 卸载。"
	rendered := renderInitText(text, false)
	assert.Equal(t, "\n  Use cjv install lts to install a toolchain.\n  运行 cjv self uninstall 卸载。\n\n", rendered)
	assert.NotContains(t, rendered, "\x1b")

	t.Setenv("NO_COLOR", "")
	previous := color.NoColor
	color.NoColor = false
	t.Cleanup(func() { color.NoColor = previous })
	for _, sample := range []string{
		strings.Repeat("安装仓颉工具链", 25),
		strings.Repeat("Use `cjv install lts` to install a toolchain. ", 8),
	} {
		out := renderInitText(sample, true)
		for line := range strings.SplitSeq(out, "\n") {
			assert.LessOrEqual(t, ansi.StringWidth(line), 100)
		}
	}
}
