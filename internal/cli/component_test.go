package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Zxilly/cjv/internal/component"
	"github.com/Zxilly/cjv/internal/config"
	"github.com/Zxilly/cjv/internal/config/configtest"
	"github.com/Zxilly/cjv/internal/i18n"
	"github.com/Zxilly/cjv/internal/lifecycle"
	"github.com/Zxilly/cjv/internal/progress"
	"github.com/Zxilly/cjv/internal/testutil"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newTestComponentCmd() *componentCmd {
	return newComponentCmd(newBaseApp("dev", ""))
}

func TestRunComponentRemoveBestEffort(t *testing.T) {
	c := newTestComponentCmd()
	tcName := "lts-1.0.5"
	tcDir := cliHome(t, tcName)
	roots, err := component.RootsFor(tcName)
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(filepath.Join(roots.StdxDir, "dynamic"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(roots.StdxDir, "dynamic", "libfoo.so"), []byte("x"), 0o644))
	require.NoError(t, component.WriteManifest(tcDir, component.Stdx, []string{"dynamic/libfoo.so"}))

	c.toolchain = tcName
	err = c.runRemove(&cobra.Command{}, []string{"bogus", "stdx", "docs"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "bogus")
	assert.Contains(t, err.Error(), "docs")
	assert.False(t, component.IsInstalled(tcDir, component.Stdx))
	assert.NoFileExists(t, filepath.Join(roots.StdxDir, "dynamic", "libfoo.so"))
}

func TestRunComponentListQuietAndNonQuiet(t *testing.T) {
	c := newTestComponentCmd()
	tcName := "lts-1.0.5"
	tcDir := cliHome(t, tcName)
	require.NoError(t, component.WriteManifest(tcDir, component.Docs, []string{"index.html"}))

	c.toolchain = tcName
	c.listQuiet = true
	c.listInstalledOnly = false
	stdout, err := commandOutput(t, func(cmd *cobra.Command) error {
		return c.runList(cmd, nil)
	})
	require.NoError(t, err)
	assert.Equal(t, []string{"docs", "stdx", "stdx-docs"}, strings.Fields(stdout))

	c.listInstalledOnly = true
	stdout, err = commandOutput(t, func(cmd *cobra.Command) error {
		return c.runList(cmd, nil)
	})
	require.NoError(t, err)
	assert.Equal(t, []string{"docs"}, strings.Fields(stdout))

	c.listQuiet = false
	c.listInstalledOnly = false
	stdout, err = commandOutput(t, func(cmd *cobra.Command) error {
		return c.runList(cmd, nil)
	})
	require.NoError(t, err)
	assert.Contains(t, stdout, "docs")
	assert.Contains(t, stdout, "stdx")
}

func TestRunComponentAddInstallsForResolvedToolchain(t *testing.T) {
	home, tcName := nightlyDistHome(t)
	require.NoError(t, lifecycle.Install(t.Context(), lifecycle.InstallRequest{Toolchain: "nightly"}, lifecycle.Options{}))
	tcDir := filepath.Join(home, "toolchains", tcName)
	require.NoError(t, component.WriteManifest(tcDir, component.Docs, nil))
	docsIndex := filepath.Join(home, "docs", tcName, "main", "index.html")

	_, err := executeCLI(t, "component", "add", "docs", "--toolchain", tcName)
	require.NoError(t, err)
	assert.NoFileExists(t, docsIndex)

	_, err = executeCLI(t, "component", "add", "docs", "--toolchain", tcName, "--reinstall")
	require.NoError(t, err)
	assert.FileExists(t, docsIndex)
	assert.True(t, component.IsInstalled(tcDir, component.Docs))
}

func TestComponentQuietHasSameMeaningBeforeAndAfterCommand(t *testing.T) {
	i18n.Init("en")
	t.Cleanup(func() { i18n.Init("en") })
	tcName := "lts-1.0.5"
	cliHome(t, tcName)
	var previous string
	for _, args := range [][]string{
		{"-q", "component", "list", "--toolchain", tcName},
		{"component", "list", "--toolchain", tcName, "-q"},
		{"component", "list", "--toolchain", tcName, "--quiet"},
	} {
		a := newApp("dev", "")
		out, err := executeWithOutput(t, a, args)
		require.NoError(t, err)
		assert.True(t, a.quiet)
		assert.Contains(t, out, "(")
		if previous != "" {
			assert.Equal(t, previous, out)
		}
		previous = out
	}
	out, err := executeCLI(t, "component", "list", "--toolchain", tcName, "--names-only")
	require.NoError(t, err)
	assert.Equal(t, []string{"docs", "stdx", "stdx-docs"}, strings.Fields(out))
}

func TestComponentReplacementFlagContractsAndValidations(t *testing.T) {
	cmd := newTestComponentCmd().command()
	add, _, err := cmd.Find([]string{"add"})
	require.NoError(t, err)
	assert.NotNil(t, add.Flags().Lookup("reinstall"))
	assert.True(t, add.Flags().Lookup("force").Hidden)
	link, _, err := cmd.Find([]string{"link"})
	require.NoError(t, err)
	assert.NotNil(t, link.Flags().Lookup("replace"))
	assert.True(t, link.Flags().Lookup("force").Hidden)
	_, err = executeCLI(t, "component", "add", "docs", "--force", "--reinstall")
	require.Error(t, err)

	c := newTestComponentCmd()
	cliHome(t, "local-sdk")
	c.toolchain = "local-sdk"
	err = c.runAdd(&cobra.Command{}, []string{"docs"})
	require.Error(t, err)

	err = newTestComponentCmd().runRemove(&cobra.Command{}, []string{"bogus", "unknown"})
	require.Error(t, err)

	for _, emptyToken := range []string{",", "", " , "} {
		raw, err := executeCLI(t, "--json", "component", "remove", emptyToken)
		require.Error(t, err)
		var envelope struct {
			Error struct {
				Code string `json:"code"`
			} `json:"error"`
		}
		require.NoError(t, json.Unmarshal([]byte(raw), &envelope))
		assert.Equal(t, "UNKNOWN_COMPONENT", envelope.Error.Code)
	}
}

func TestRunComponentLinkOperations(t *testing.T) {
	c := newTestComponentCmd()
	tcName := "lts-1.0.5"
	tcDir := cliHome(t, tcName)
	src := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(src, "dynamic"), 0o755))
	require.NoError(t, os.MkdirAll(filepath.Join(src, "static"), 0o755))

	c.toolchain = tcName
	c.linkForce = true
	previous := t.TempDir()
	for _, child := range []string{"dynamic", "static"} {
		require.NoError(t, os.MkdirAll(filepath.Join(previous, child), 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(src, child, "new"), []byte("new"), 0o644))
	}
	roots, err := component.RootsFor(tcName)
	require.NoError(t, err)
	_, err = component.Link(roots, component.Stdx, previous, false)
	require.NoError(t, err)
	require.NoError(t, c.runLink(&cobra.Command{}, []string{"stdx", src}))
	assert.True(t, component.IsInstalled(tcDir, component.Stdx))
	assert.FileExists(t, filepath.Join(roots.StdxDir, "dynamic", "new"))
	assert.DirExists(t, filepath.Join(previous, "dynamic"))

	require.Error(t, c.runLink(&cobra.Command{}, []string{"docs", t.TempDir()}))
	require.Error(t, c.runLink(&cobra.Command{}, []string{"bogus", t.TempDir()}))

	customCmd := newTestComponentCmd()
	customDir := cliHome(t, "local-sdk")
	customSrc := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(customSrc, "dynamic"), 0o755))
	require.NoError(t, os.MkdirAll(filepath.Join(customSrc, "static"), 0o755))
	customCmd.toolchain = "local-sdk"
	require.NoError(t, customCmd.runLink(&cobra.Command{}, []string{"stdx", customSrc}))
	assert.True(t, component.IsInstalled(customDir, component.Stdx))
}

func TestComponentAddJSONProgressAndExternalSafety(t *testing.T) {
	home, name := nightlyDistHome(t)
	require.NoError(t, lifecycle.Install(t.Context(), lifecycle.InstallRequest{Toolchain: "nightly"}, lifecycle.Options{}))
	for _, force := range []bool{false, false, true} {
		args := []string{"--json", "component", "add", "docs", "--toolchain", name}
		if force {
			args = append(args, "--force")
		}
		stdout, err := executeCLI(t, args...)
		require.NoError(t, err)
		var result componentAddResult
		require.NoError(t, json.Unmarshal([]byte(stdout), &result), stdout)
		require.Equal(t, name, result.Toolchain)
		require.Equal(t, force, result.Forced)
		require.Equal(t, []component.Name{component.Docs}, result.Components)
		require.FileExists(t, filepath.Join(home, "docs", name, "main", "index.html"))
	}

	_, name2 := nightlyDistHome(t)
	require.NoError(t, lifecycle.Install(t.Context(), lifecycle.InstallRequest{Toolchain: "nightly"}, lifecycle.Options{}))
	recorder := &testutil.ProgressRecorder{}
	stdout, err := captureStdout(t, func() error {
		return lifecycle.InstallComponentsForToolchain(t.Context(), name2, []string{"docs"}, lifecycle.Options{Progress: recorder})
	})
	require.NoError(t, err)
	require.Empty(t, stdout)
	require.Contains(t, recorder.Kinds, progress.ComponentInstalled)

	i18n.Init("en")
	t.Cleanup(func() { i18n.Init("en") })
	configtest.Isolate(t, t.TempDir())
	external := filepath.Join(t.TempDir(), "outside-sdk")
	require.NoError(t, os.MkdirAll(external, 0o755))
	roots, err := component.RootsFor("outside-sdk")
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(roots.TcDir, 0o755))
	require.NoError(t, os.MkdirAll(roots.DocsDir, 0o755))
	marker := filepath.Join(roots.DocsDir, "keep.html")
	require.NoError(t, os.WriteFile(marker, []byte("owned by another installation"), 0o644))
	require.NoError(t, component.WriteManifest(external, component.Docs, []string{"keep.html"}))
	t.Setenv(config.EnvToolchain, external)
	_, err = executeCLI(t, "component", "remove", "docs", "--json")
	require.ErrorContains(t, err, "external toolchain")
	require.FileExists(t, marker)
}
