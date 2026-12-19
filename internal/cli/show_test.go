package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"testing"

	"github.com/Zxilly/cjv/internal/cjverr"
	"github.com/Zxilly/cjv/internal/component"
	"github.com/Zxilly/cjv/internal/config"
	"github.com/Zxilly/cjv/internal/config/configtest"
	"github.com/Zxilly/cjv/internal/i18n"
	"github.com/Zxilly/cjv/internal/testutil"
	"github.com/Zxilly/cjv/internal/toolchain"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newTestShowCmd() *showCmd {
	return newShowCmd(newBaseApp("dev", ""))
}

func TestInstalledListDistinguishesIdentityAndRelease(t *testing.T) {
	i18n.Init("en")
	t.Cleanup(func() { i18n.Init("en") })
	home := t.TempDir()
	configtest.Isolate(t, home)
	for _, name := range []string{"lts", "lts-1.0.5"} {
		require.NoError(t, toolchain.WriteInstallation(filepath.Join(home, "toolchains", name), toolchain.Installation{Release: "lts-1.0.5"}))
	}
	text, err := executeCLI(t, "show", "installed")
	require.NoError(t, err)
	assert.Contains(t, text, "lts → lts-1.0.5 (tracking)")
	assert.Contains(t, text, "lts-1.0.5 (pinned)")
	text, err = executeCLI(t, "show", "installed", "--json")
	require.NoError(t, err)
	var result installedResult
	require.NoError(t, json.Unmarshal([]byte(text), &result))
	require.Len(t, result.Toolchains, 2)
	assert.Equal(t, "lts", result.Toolchains[0].Name)
	assert.Equal(t, "lts-1.0.5", result.Toolchains[0].Release)
	assert.Equal(t, "tracking", result.Toolchains[0].Kind)
	assert.Equal(t, "pinned", result.Toolchains[1].Kind)
}

func setShowDefault(t *testing.T, name string, installed bool) {
	t.Helper()
	home := t.TempDir()
	configtest.Isolate(t, home)
	t.Chdir(t.TempDir())
	if installed {
		require.NoError(t, os.MkdirAll(filepath.Join(home, "toolchains", name), 0o755))
	}
	settings := config.DefaultSettings()
	settings.DefaultToolchain = name
	require.NoError(t, config.SaveSettings(&settings, filepath.Join(home, ".cjv", "settings.toml")))
}

func TestShowCommandsAndLocalization(t *testing.T) {
	i18n.Init("en")
	t.Cleanup(func() { i18n.Init("en") })

	setShowDefault(t, "lts-1.0.5", true)
	out, err := commandOutput(t, func(cmd *cobra.Command) error {
		return newTestShowCmd().runShowActive(cmd, nil)
	})
	require.NoError(t, err)
	assert.Contains(t, out, "lts-1.0.5")
	assert.NotContains(t, out, "not installed")

	setShowDefault(t, "lts-1.0.5", false)
	out, err = commandOutput(t, func(cmd *cobra.Command) error {
		return newTestShowCmd().runShowActive(cmd, nil)
	})
	require.NoError(t, err)
	assert.Contains(t, out, "lts-1.0.5 (not installed)")

	setShowDefault(t, "", false)
	t.Setenv("CJV_TOOLCHAIN", "")
	_, err = commandOutput(t, func(cmd *cobra.Command) error {
		return newTestShowCmd().runShowActive(cmd, nil)
	})
	assert.Error(t, err)

	for _, lang := range []string{"zh-CN", "en"} {
		t.Run(lang, func(t *testing.T) {
			i18n.Init(lang)
			setShowDefault(t, "lts-1.0.5", false)
			out, err := executeCLI(t, "show", "active")
			require.NoError(t, err)
			label, source := "not installed", "source:"
			if lang == "zh-CN" {
				label, source = "未安装", "来源:"
				assert.Contains(t, out, "默认工具链")
			}
			assert.Contains(t, out, label)
			out, err = executeCLI(t, "show", "home")
			require.NoError(t, err)
			assert.Contains(t, out, source)
			out, err = executeCLI(t, "show", "active", "--json")
			require.NoError(t, err)
			var result activeResult
			require.NoError(t, json.Unmarshal([]byte(out), &result))
			assert.Equal(t, "default toolchain", result.Source)
			assert.False(t, result.Installed)
		})
	}

	c := newTestShowCmd()
	configtest.Isolate(t, t.TempDir())
	var stdout, stderr bytes.Buffer
	cmd := &cobra.Command{}
	cmd.SetOut(&stdout)
	cmd.SetErr(&stderr)
	require.NoError(t, c.runShowDefault(cmd, nil))
	assert.Contains(t, stderr.String(), (&cjverr.NoToolchainConfiguredError{}).Error())
	assert.Contains(t, stdout.String(), i18n.T("NoToolchainsInstalled", nil))

	stdout.Reset()
	stderr.Reset()
	c.app.output.setJSONMode(true)
	require.NoError(t, c.runShowDefault(cmd, nil))
	assert.Empty(t, stderr.String())
}

func checkHome(t *testing.T, settings config.Settings, dirs ...string) string {
	t.Helper()
	home := t.TempDir()
	configtest.Isolate(t, home)
	require.NoError(t, config.EnsureDirs())
	require.NoError(t, config.SaveSettings(&settings, filepath.Join(home, ".cjv", "settings.toml")))
	for _, dir := range dirs {
		require.NoError(t, os.MkdirAll(filepath.Join(home, "toolchains", dir), 0o755))
	}
	return home
}

func manifestSettings(serverURL string) config.Settings {
	settings := config.DefaultSettings()
	settings.ManifestURL = serverURL + "/sdk-versions.json"
	return settings
}

func runCheckJSON(t *testing.T, c *showCmd) checkResult {
	t.Helper()
	c.app.output.setJSONMode(true)
	var buf bytes.Buffer
	cmd := &cobra.Command{}
	cmd.SetContext(context.Background())
	cmd.SetOut(&buf)
	require.NoError(t, c.runCheck(cmd, nil))
	var got checkResult
	require.NoError(t, json.Unmarshal(buf.Bytes(), &got), buf.String())
	return got
}

func checkEntryNames(entries []checkEntry) []string {
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name)
	}
	return names
}

func TestRunCheckBehaviors(t *testing.T) {
	configtest.Isolate(t, t.TempDir())
	got := runCheckJSON(t, newTestShowCmd())
	assert.True(t, got.NoneInstalled)
	assert.Empty(t, got.Toolchains)

	c := newTestShowCmd()
	checkHome(t, manifestSettings(testutil.ValidMockServer(t).URL))
	installToolchainForTest(t, c.app, "lts")
	installToolchainForTest(t, c.app, "sts")
	got = runCheckJSON(t, c)
	require.ElementsMatch(t, []string{"lts", "sts"}, checkEntryNames(got.Toolchains))

	c.app.output.setJSONMode(false)
	out, err := commandOutput(t, func(cmd *cobra.Command) error {
		cmd.SetContext(context.Background())
		return c.runCheck(cmd, nil)
	})
	require.NoError(t, err)
	assert.Contains(t, out, "lts ✓")
	assert.Contains(t, out, "sts ✓")

	c.app.selector = "lts"
	got = runCheckJSON(t, c)
	require.Equal(t, []string{"lts"}, checkEntryNames(got.Toolchains))

	home := checkHome(t, manifestSettings(testutil.ValidMockServer(t).URL), "lts-1.0.0", "sts-1.0.0", "my-custom-sdk")
	got = runCheckJSON(t, newTestShowCmd())
	assert.False(t, got.HasUpdates)
	require.ElementsMatch(t, []string{"lts-1.0.0", "sts-1.0.0"}, checkEntryNames(got.Toolchains))
	assert.NoDirExists(t, filepath.Join(home, "toolchains", "lts"))

	cNightly := newTestShowCmd()
	settings := config.DefaultSettings()
	settings.DistServer = testutil.SplitNightlyMockServer(t).URL + "/corp/cjv"
	checkHome(t, settings)
	installToolchainForTest(t, cNightly.app, "nightly")
	got = runCheckJSON(t, cNightly)
	require.Len(t, got.Toolchains, 1)
	assert.Equal(t, "nightly-1.2.0-alpha.20260822010101", got.Toolchains[0].Latest)
}

func TestDocCommandAndFileURL(t *testing.T) {
	docPath := filepath.Join(t.TempDir(), "docs #1", "index?x%.html")
	gotURL := fileURL(docPath)
	parsed, err := url.Parse(gotURL)
	require.NoError(t, err)
	assert.Equal(t, "file", parsed.Scheme)
	assert.Contains(t, gotURL, "%23")
	assert.Contains(t, gotURL, "%3F")
	assert.Contains(t, gotURL, "%25")

	for _, selection := range []string{"flag", "selector", "active"} {
		t.Run(selection, func(t *testing.T) {
			tcDir := cliHome(t, "lts")
			require.NoError(t, toolchain.WriteInstallation(tcDir, toolchain.Installation{Release: "lts-1.0.5"}))
			roots, err := component.RootsFor("lts")
			require.NoError(t, err)
			docFile := filepath.Join(roots.DocsDir, "main", "index.html")
			require.NoError(t, os.MkdirAll(filepath.Dir(docFile), 0o755))
			require.NoError(t, os.WriteFile(docFile, []byte("docs"), 0o644))
			require.NoError(t, component.WriteManifest(tcDir, component.Docs, []string{"index.html"}))

			args := []string{"--json", "doc"}
			switch selection {
			case "flag":
				args = append(args, "--toolchain", "lts")
			case "selector":
				args = append([]string{"+lts"}, args...)
			case "active":
				t.Setenv(config.EnvToolchain, "lts")
			}
			stdout, err := executeCLI(t, args...)
			require.NoError(t, err)
			var result docResult
			require.NoError(t, json.Unmarshal([]byte(stdout), &result))
			assert.Equal(t, "lts", result.Toolchain)
			assert.Equal(t, docFile, result.Path)
			assert.False(t, result.Opened)
		})
	}

	c := newTestShowCmd()
	tcName := "lts-1.0.5"
	tcDir := cliHome(t, tcName)
	roots, err := component.RootsFor(tcName)
	require.NoError(t, err)
	docFile := filepath.Join(roots.DocsDir, "main", "docs #1", "index%.html")
	require.NoError(t, os.MkdirAll(filepath.Dir(docFile), 0o755))
	require.NoError(t, os.WriteFile(docFile, []byte("docs"), 0o644))
	require.NoError(t, component.WriteManifest(tcDir, component.Docs, []string{"docs #1/index%.html"}))

	var opened string
	c.docToolchain = tcName
	c.openURL = func(u string) error {
		opened = u
		return nil
	}
	require.NoError(t, c.runDoc(&cobra.Command{}, []string{"docs #1/index%"}))
	assert.Contains(t, opened, "%23")
	assert.Contains(t, opened, "%25")
}
