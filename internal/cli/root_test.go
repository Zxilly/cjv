package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode"

	"github.com/Zxilly/cjv/internal/cjverr"
	"github.com/Zxilly/cjv/internal/config"
	"github.com/Zxilly/cjv/internal/config/configtest"
	"github.com/Zxilly/cjv/internal/i18n"
	"github.com/Zxilly/cjv/internal/progress"
	"github.com/Zxilly/cjv/internal/toolchain"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRootAndShowShareStatus(t *testing.T) {
	home := t.TempDir()
	configtest.Isolate(t, home)
	t.Chdir(t.TempDir())
	settings := config.DefaultSettings()
	settings.DefaultToolchain = "lts"
	require.NoError(t, config.SaveSettings(&settings, filepath.Join(home, ".cjv", "settings.toml")))
	require.NoError(t, toolchain.WriteInstallation(filepath.Join(home, "toolchains", "lts"), toolchain.Installation{Release: "lts-1.0.5"}))
	for _, format := range [][]string{nil, {"--json"}} {
		bare, err := executeWithOutput(t, newApp("dev", ""), format)
		require.NoError(t, err)
		show, err := executeWithOutput(t, newApp("dev", ""), append([]string{"show"}, format...))
		require.NoError(t, err)
		assert.Equal(t, show, bare)
		assert.Contains(t, bare, "lts-1.0.5")
	}
}

func TestCommandsRejectUnexpectedArguments(t *testing.T) {
	configtest.Isolate(t, t.TempDir())
	t.Chdir(t.TempDir())
	for _, args := range [][]string{
		{"show", "active", "typo"}, {"show", "installed", "typo"}, {"show", "home", "typo"},
		{"toolchain", "list", "nightly"}, {"override", "unset", "typo"}, {"override", "list", "typo"},
		{"check", "typo"}, {"self", "update", "typo"}, {"self", "uninstall", "typo"}, {"init", "typo"},
	} {
		t.Run(strings.Join(args, "/"), func(t *testing.T) {
			_, err := executeCLI(t, args...)
			require.Error(t, err)
			assert.Contains(t, err.Error(), args[len(args)-1])
		})
	}
}

func TestCanonicalHelpKeepsCompatibilityEntrypoints(t *testing.T) {
	configtest.Isolate(t, t.TempDir())
	a := newApp("dev", "")
	for _, path := range [][]string{{"show", "installed"}, {"toolchain", "uninstall"}} {
		cmd, rest, err := a.root.Find(path)
		require.NoError(t, err)
		require.Empty(t, rest)
		assert.True(t, cmd.Hidden)
	}
	assert.Len(t, a.root.Groups(), 5)
}

func TestExecute_Help(t *testing.T) {
	oldArgs := os.Args
	os.Args = []string{"cjv", "--help"}
	defer func() { os.Args = oldArgs }()

	assert.NoError(t, Execute("dev", "dev"))
}

func TestExecuteRepeatedInvocations(t *testing.T) {
	oldArgs := os.Args
	t.Cleanup(func() { os.Args = oldArgs })
	for range 2 {
		os.Args = []string{"cjv", "--help"}
		require.NotPanics(t, func() {
			require.NoError(t, Execute("dev", ""))
		})
	}
}

func TestExecuteInvocationsDoNotShareJSONMode(t *testing.T) {
	configtest.Isolate(t, t.TempDir())
	for _, args := range [][]string{{"--json"}, {}} {
		a := newApp("dev", "")
		var stdout, stderr bytes.Buffer
		a.root.SetOut(&stdout)
		a.root.SetErr(&stderr)
		require.NoError(t, a.execute(args))
		if len(args) > 0 {
			assert.Empty(t, stderr.String())
			assert.True(t, json.Valid(stdout.Bytes()), stdout.String())
		} else {
			assert.False(t, json.Valid(stdout.Bytes()), stdout.String())
			assert.Contains(t, stdout.String(), "cjv install lts")
		}
	}
}

func TestExecuteArgumentFailureDoesNotAffectNextInvocation(t *testing.T) {
	configtest.Isolate(t, t.TempDir())
	failed := newApp("dev", "")
	var failureOutput, failureErrors bytes.Buffer
	failed.root.SetOut(&failureOutput)
	failed.root.SetErr(&failureErrors)
	require.Error(t, failed.execute([]string{"--json", "install", "+invalid"}))
	assert.True(t, json.Valid(failureOutput.Bytes()), failureOutput.String())
	assert.Empty(t, failureErrors.String())

	next := newApp("test-version", "")
	var stdout, stderr bytes.Buffer
	next.root.SetOut(&stdout)
	next.root.SetErr(&stderr)
	require.NoError(t, next.execute([]string{"--version"}))
	assert.Contains(t, stdout.String(), "cjv test-version")
	assert.False(t, json.Valid(stdout.Bytes()))
	assert.Empty(t, stderr.String())
}

func TestExecuteUnknownCommandJSONDoesNotAffectNextHelp(t *testing.T) {
	failed := newApp("dev", "")
	var failureOutput, failureErrors bytes.Buffer
	failed.root.SetOut(&failureOutput)
	failed.root.SetErr(&failureErrors)
	require.Error(t, failed.execute([]string{"--json", "nonexistent"}))
	var envelope struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	require.NoError(t, json.Unmarshal(failureOutput.Bytes(), &envelope))
	assert.Contains(t, envelope.Error.Message, "nonexistent")
	assert.Empty(t, failureErrors.String())

	next := newApp("dev", "")
	var stdout, stderr bytes.Buffer
	next.root.SetOut(&stdout)
	next.root.SetErr(&stderr)
	require.NoError(t, next.execute([]string{"--help"}))
	assert.Contains(t, stdout.String(), "cjv")
	assert.False(t, json.Valid(stdout.Bytes()))
	assert.Empty(t, stderr.String())
}

func TestRootCommandRunListsInstalledAndActive(t *testing.T) {
	a := newApp("dev", "")
	home := t.TempDir()
	configtest.Isolate(t, home)
	require.NoError(t, os.MkdirAll(filepath.Join(home, "toolchains", "lts-1.0.5"), 0o755))
	require.NoError(t, os.MkdirAll(filepath.Join(home, "toolchains", "sts-2.0.0"), 0o755))
	settings := config.DefaultSettings()
	settings.DefaultToolchain = "lts-1.0.5"
	require.NoError(t, config.SaveSettings(&settings, filepath.Join(home, ".cjv", "settings.toml")))

	stdout, err := runWithRootOutput(t, a)
	require.NoError(t, err)
	assert.Contains(t, stdout, "lts-1.0.5")
	assert.Contains(t, stdout, "sts-2.0.0")
}

func TestRootCommandRunWithNoToolchains(t *testing.T) {
	a := newApp("dev", "")
	home := t.TempDir()
	configtest.Isolate(t, home)

	stdout, err := runWithRootOutput(t, a)
	require.NoError(t, err)
	assert.Contains(t, stdout, "cjv install lts")
}

func TestGlobalSelectorAndBatchJSON(t *testing.T) {
	home := t.TempDir()
	configtest.Isolate(t, home)
	for _, name := range []string{"sts-1.0.0", "lts-1.0.5"} {
		require.NoError(t, os.MkdirAll(filepath.Join(home, "toolchains", name), 0o755))
	}
	sf, err := config.DefaultSettingsFile()
	require.NoError(t, err)
	name := "lts-1.0.5"
	_, err = sf.Update(config.SettingsUpdate{DefaultToolchain: &name})
	require.NoError(t, err)
	text, err := executeCLI(t, "+sts-1.0.0", "--json")
	require.NoError(t, err)
	var status struct {
		Active struct {
			Name string `json:"name"`
		} `json:"active"`
	}
	require.NoError(t, json.Unmarshal([]byte(text), &status))
	require.Equal(t, "sts-1.0.0", status.Active.Name)
	text, err = executeCLI(t, "uninstall", "sts-1.0", "lts-1.0.5", "--yes", "--json")
	require.NoError(t, err)
	var removed struct {
		Removed []struct{ Name string } `json:"removed"`
	}
	require.NoError(t, json.Unmarshal([]byte(text), &removed))
	require.Len(t, removed.Removed, 2)
}

func TestConfigureCobraHelpLocalizesInstallHelp(t *testing.T) {
	i18n.Init("zh-CN")
	t.Cleanup(func() { i18n.Init("en") })

	root := &cobra.Command{
		Use:   "cjv",
		Short: i18n.T("RootCmdShort", nil),
		Long:  i18n.T("RootCmdLong", nil),
	}
	root.PersistentFlags().Bool("json", false, i18n.T("RootFlagJSON", nil))

	install := &cobra.Command{
		Use:   "install <toolchain>",
		Short: i18n.T("InstallCmdShort", nil),
		Run:   func(cmd *cobra.Command, args []string) {},
	}
	install.Flags().StringSliceP("target", "t", nil, i18n.T("InstallFlagTarget", nil))
	root.AddCommand(install)

	configureCobraHelp(root)

	var stdout bytes.Buffer
	install.SetOut(&stdout)
	require.NoError(t, install.Help())
	help := stdout.String()

	assert.Contains(t, help, "安装仓颉 SDK 工具链")
	assert.Contains(t, help, "用法:")
	assert.Contains(t, help, "cjv install <toolchain> [选项]")
	assert.Contains(t, help, "选项:")
	assert.Contains(t, help, "显示 install 的帮助信息")
	assert.Contains(t, help, "需要附加安装的交叉编译目标后缀")
	assert.Contains(t, help, "全局选项:")
	assert.Contains(t, help, "输出机器可读的 JSON")

	assert.NotContains(t, help, "Usage:")
	assert.NotContains(t, help, "Flags:")
	assert.NotContains(t, help, "help for install")
	assert.NotContains(t, help, "Cross-compilation target")
}

func TestAllCommandHelpLocalized(t *testing.T) {
	t.Cleanup(func() { i18n.Init("en") })
	for _, lang := range []string{"zh-CN", "en"} {
		t.Run(lang, func(t *testing.T) {
			i18n.Init(lang)
			a := newApp("dev", "")
			checkText := func(label, text string) {
				t.Helper()
				require.NotEmpty(t, text, label)
				hasChinese := false
				for _, r := range text {
					hasChinese = hasChinese || unicode.Is(unicode.Han, r)
				}
				assert.Equal(t, lang == "zh-CN", hasChinese, "%s: %s", label, text)
			}
			var walk func(*cobra.Command)
			walk = func(cmd *cobra.Command) {
				if cmd.Hidden {
					return
				}
				checkText(cmd.CommandPath()+" short", cmd.Short)
				if cmd.Long != "" {
					checkText(cmd.CommandPath()+" long", cmd.Long)
				}
				checkFlag := func(flag *pflag.Flag) {
					if !flag.Hidden {
						checkText(cmd.CommandPath()+" --"+flag.Name, flag.Usage)
					}
				}
				cmd.LocalFlags().VisitAll(checkFlag)
				cmd.InheritedFlags().VisitAll(checkFlag)
				var out bytes.Buffer
				cmd.SetOut(&out)
				require.NoError(t, cmd.Help())
				expected := cmd.Long
				if expected == "" {
					expected = cmd.Short
				}
				assert.Contains(t, out.String(), expected)
				for _, child := range cmd.Commands() {
					walk(child)
				}
			}
			walk(a.root)
		})
	}
}

func TestCompletionUsesCommandWriter(t *testing.T) {
	i18n.Init("zh-CN")
	t.Cleanup(func() { i18n.Init("en") })
	for _, shell := range []string{"bash", "zsh", "fish", "powershell"} {
		for _, noDescriptions := range []bool{false, true} {
			a := newApp("dev", "")
			var out bytes.Buffer
			a.root.SetOut(&out)
			args := []string{"completion", shell}
			if noDescriptions {
				args = append(args, "--no-descriptions")
			}
			require.NoError(t, a.execute(args))
			assert.Contains(t, out.String(), "cjv", shell)
		}
	}
}

func TestCompletionRejectsJSONWithoutEmittingShellCode(t *testing.T) {
	for _, shell := range []string{"bash", "zsh", "fish", "powershell"} {
		out, err := executeCLI(t, "--json", "completion", shell)
		require.Error(t, err)
		assert.True(t, json.Valid([]byte(out)), out)
		assert.Contains(t, out, "UNSUPPORTED_FOR_JSON")
	}
}

func TestExtractPlusToolchainAndResolveArg(t *testing.T) {
	tc, remain := extractPlusToolchain([]string{"+nightly", "./binary", "arg"})
	assert.Equal(t, "nightly", tc)
	assert.Equal(t, []string{"./binary", "arg"}, remain)
	tc, remain = extractPlusToolchain([]string{"./binary", "arg"})
	assert.Empty(t, tc)
	assert.Equal(t, []string{"./binary", "arg"}, remain)

	_, err := resolveToolchainArg("+bad")
	require.Error(t, err)

	home := t.TempDir()
	configtest.Isolate(t, home)
	require.NoError(t, config.EnsureDirs())
	_, err = resolveToolchainArg("lts-1.0.5")
	require.Error(t, err)

	tcName := "lts-1.0.5"
	tcDir := filepath.Join(home, "toolchains", tcName)
	require.NoError(t, os.MkdirAll(tcDir, 0o755))
	settings := config.DefaultSettings()
	settings.DefaultToolchain = tcName
	require.NoError(t, config.SaveSettings(&settings, filepath.Join(home, ".cjv", "settings.toml")))
	config.ResetDefaultSettingsFileCache()

	installed, err := resolveToolchainArg("")
	require.NoError(t, err)
	assert.Equal(t, tcDir, installed.Dir)
	assert.Equal(t, tcName, installed.Identity)
	assert.Equal(t, tcName, installed.Release.String())

	a := newBaseApp("dev", "")
	assert.Empty(t, a.toolchain(""))
	a.selector = "sts"
	assert.Equal(t, "sts", a.toolchain(""))
	assert.Equal(t, "lts", a.toolchain("lts"))
	assert.NotPanics(t, checkSudoSafety)
}

type renderFixture struct {
	A int    `json:"a"`
	B string `json:"b"`
}

func (f renderFixture) Text() string { return f.B }

func TestRendererModesAndErrorEnvelopes(t *testing.T) {
	var r renderer
	r.setJSONMode(true)

	var buf bytes.Buffer
	require.NoError(t, r.renderTo(&buf, renderFixture{A: 1, B: "hello"}))
	var got renderFixture
	require.NoError(t, json.Unmarshal(bytes.TrimSpace(buf.Bytes()), &got))
	assert.Equal(t, renderFixture{A: 1, B: "hello"}, got)

	r.setJSONMode(false)
	buf.Reset()
	require.NoError(t, r.renderTo(&buf, renderFixture{B: "hello"}))
	assert.Equal(t, "hello\n", buf.String())
	buf.Reset()
	require.NoError(t, r.renderTo(&buf, renderFixture{B: ""}))
	assert.Empty(t, buf.String())

	var stderr bytes.Buffer
	r.note(&stderr, "aside")
	assert.Equal(t, "aside\n", stderr.String())

	r.setJSONMode(true)
	stderr.Reset()
	r.note(&stderr, "aside")
	assert.Empty(t, stderr.String())
	assert.Equal(t, progress.Discard, r.progress(&buf))

	r.setJSONMode(false)
	buf.Reset()
	r.progress(&buf).Report(progress.Event{Kind: progress.FetchingManifest})
	assert.NotZero(t, buf.Len())

	r.setJSONMode(true)
	failure := errors.New("partial")
	buf.Reset()
	require.ErrorIs(t, r.renderOutcome(&buf, renderFixture{A: 1, B: "done"}, failure), failure)
	assert.Empty(t, buf.String())

	r.setJSONMode(false)
	buf.Reset()
	require.ErrorIs(t, r.renderOutcome(&buf, renderFixture{B: "done"}, failure), failure)
	assert.Equal(t, "done\n", buf.String())

	r.setJSONMode(true)
	for _, tc := range []struct {
		err      error
		wantCode cjverr.ErrorCode
	}{
		{&cjverr.ToolchainNotInstalledError{Name: "lts-1.0.5"}, cjverr.ErrorCodeToolchainNotInstalled},
		{&cjverr.NoToolchainConfiguredError{}, cjverr.ErrorCodeNoToolchainConfigured},
		{&cjverr.UnknownComponentError{Name: "foo"}, cjverr.ErrorCodeUnknownComponent},
		{&cjverr.UnsupportedForJSONError{Command: "exec"}, cjverr.ErrorCodeUnsupportedForJSON},
		{&cjverr.UnsupportedChannelVersionError{Channel: "cjcj", Version: "0.0.1", MinVersion: "0.0.2"}, cjverr.ErrorCodeUnsupportedChannelVersion},
	} {
		var stdout, errBuf bytes.Buffer
		require.ErrorIs(t, r.renderErrorTo(&stdout, &errBuf, tc.err), tc.err)
		var env struct {
			Error cjverr.ErrorInfo `json:"error"`
		}
		require.NoError(t, json.Unmarshal(bytes.TrimSpace(stdout.Bytes()), &env))
		assert.Equal(t, tc.wantCode, env.Error.Code)
		assert.NotEmpty(t, env.Error.Message)
		assert.NotNil(t, env.Error.Details)
	}

	var stdout, errBuf bytes.Buffer
	exitErr := &cjverr.ExitCodeError{Code: 2}
	require.ErrorIs(t, r.renderErrorTo(&stdout, &errBuf, exitErr), exitErr)
	assert.Empty(t, stdout.String())
	assert.Empty(t, errBuf.String())
}
