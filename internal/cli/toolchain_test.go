package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/Zxilly/cjv/internal/cjverr"
	"github.com/Zxilly/cjv/internal/config"
	"github.com/Zxilly/cjv/internal/config/configtest"
	"github.com/Zxilly/cjv/internal/i18n"
	"github.com/Zxilly/cjv/internal/lifecycle"
	"github.com/Zxilly/cjv/internal/resolve"
	"github.com/Zxilly/cjv/internal/sdktools"
	"github.com/Zxilly/cjv/internal/target"
	"github.com/Zxilly/cjv/internal/testutil"
	"github.com/Zxilly/cjv/internal/toolchain"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func sdkDirForLink(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	cjcPath := filepath.Join(dir, "bin", sdktools.PlatformBinaryName("cjc"))
	require.NoError(t, os.MkdirAll(filepath.Dir(cjcPath), 0o755))
	require.NoError(t, os.WriteFile(cjcPath, []byte("stub"), 0o755))
	return dir
}

func newTestLink() *cobra.Command {
	return (&linkCmd{app: newBaseApp("dev", "")}).command()
}

func runLink(t *testing.T, cmd *cobra.Command, name, targetPath string) error {
	t.Helper()
	return cmd.RunE(cmd, []string{name, targetPath})
}

func TestToolchainLinkCommandCreatesCustomLinkAndProxyLinks(t *testing.T) {
	cmd := newTestLink()
	home := t.TempDir()
	targetDir := sdkDirForLink(t)
	configtest.Isolate(t, home)

	require.NoError(t, runLink(t, cmd, "my-sdk", targetDir))
	assert.FileExists(t, filepath.Join(home, "bin", sdktools.CjvBinaryName()))
	assert.FileExists(t, filepath.Join(home, "bin", sdktools.PlatformBinaryName("cjc")))
	_, statErr := os.Lstat(filepath.Join(home, "toolchains", "my-sdk"))
	assert.NoError(t, statErr)

	require.Error(t, runLink(t, cmd, "my-sdk", targetDir))
}

func TestToolchainLinkCommandRejectsInvalidInputs(t *testing.T) {
	cmd := newTestLink()
	home := t.TempDir()
	configtest.Isolate(t, home)

	require.Error(t, runLink(t, cmd, "lts", t.TempDir()))
	require.Error(t, runLink(t, cmd, "cjcj", t.TempDir()))
	require.Error(t, runLink(t, cmd, "bad/path", t.TempDir()))
	require.Error(t, runLink(t, cmd, "my-sdk", filepath.Join(t.TempDir(), "missing")))
	require.Error(t, runLink(t, cmd, "lts", "https://example.invalid/sdk.zip"))
	assert.NoDirExists(t, filepath.Join(home, "toolchains", "lts"))
}

func TestToolchainLinkCommandRejectsArchiveFlagsOnDirectory(t *testing.T) {
	cmd := newTestLink()
	home := t.TempDir()
	configtest.Isolate(t, home)

	require.NoError(t, cmd.Flags().Set("no-stdx", "true"))
	require.Error(t, runLink(t, cmd, "local-sdk", sdkDirForLink(t)))
	assert.NoDirExists(t, filepath.Join(home, "toolchains", "local-sdk"))
}

func TestToolchainLinkCommandRendersArchiveResultAsJSON(t *testing.T) {
	home := t.TempDir()
	configtest.Isolate(t, home)
	sdkData, _ := testutil.MockSDKZip()
	src := filepath.Join(t.TempDir(), "sdk.zip")
	require.NoError(t, os.WriteFile(src, sdkData, 0o644))

	stdout, err := executeCLI(t, "--json", "toolchain", "link", "my-sdk", src)
	require.NoError(t, err)
	var result toolchainLinkResult
	require.NoError(t, json.Unmarshal([]byte(stdout), &result), stdout)
	assert.Equal(t, "my-sdk", result.Name)
	assert.Equal(t, filepath.Join(home, "toolchains", "my-sdk"), result.Path)
	assert.FileExists(t, src)
}

func TestToolchainLinkCommandNormalizesNameInResult(t *testing.T) {
	home := t.TempDir()
	configtest.Isolate(t, home)
	stdout, err := executeCLI(t, "--json", "toolchain", "link", " my-sdk/ ", sdkDirForLink(t))
	require.NoError(t, err)
	var result toolchainLinkResult
	require.NoError(t, json.Unmarshal([]byte(stdout), &result))
	assert.Equal(t, "my-sdk", result.Name)
	assert.FileExists(t, filepath.Join(home, "toolchains", "my-sdk", "bin", sdktools.PlatformBinaryName("cjc")))
}

func TestToolchainImportOwnsArchiveAndRequiresExplicitReplace(t *testing.T) {
	home := t.TempDir()
	configtest.Isolate(t, home)
	sdkData, _ := testutil.MockSDKZip()
	src := filepath.Join(t.TempDir(), "sdk.zip")
	require.NoError(t, os.WriteFile(src, sdkData, 0o644))
	out, err := executeCLI(t, "toolchain", "import", "imported-sdk", src, "--json")
	require.NoError(t, err, out)
	var result toolchainLinkResult
	require.NoError(t, json.Unmarshal([]byte(out), &result))
	require.Equal(t, filepath.Join(home, "toolchains", "imported-sdk"), result.Path)
	marker := filepath.Join(result.Path, "old-installation.txt")
	require.NoError(t, os.WriteFile(marker, []byte("old installation"), 0o644))
	_, err = executeCLI(t, "toolchain", "import", "imported-sdk", src, "--json")
	require.Error(t, err)
	require.FileExists(t, marker)
	_, err = executeCLI(t, "toolchain", "import", "imported-sdk", src, "--replace", "--json")
	require.NoError(t, err)
	require.NoFileExists(t, marker)
	require.FileExists(t, src)
}

func TestToolchainImportRejectsDirectoryBeforeCreatingInstallation(t *testing.T) {
	home := t.TempDir()
	configtest.Isolate(t, home)
	_, err := executeCLI(t, "toolchain", "import", "imported-sdk", sdkDirForLink(t), "--json")
	require.Error(t, err)
	require.NoDirExists(t, filepath.Join(home, "toolchains", "imported-sdk"))
}

func TestHistoryReportsDamagedSnapshotsInTextAndJSON(t *testing.T) {
	i18n.Init("en")
	t.Cleanup(func() { i18n.Init("en") })
	home := t.TempDir()
	configtest.Isolate(t, home)
	const id = "20261026T000000.000000000Z-aabbccddeeff"
	dir := filepath.Join(home, "history", "sts", id)
	require.NoError(t, os.MkdirAll(dir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "snapshot.json"), []byte("{"), 0o644))
	stdout, err := executeCLI(t, "--json", "toolchain", "history", "sts")
	require.NoError(t, err)
	var result struct {
		SchemaVersion int `json:"schema_version"`
		lifecycle.HistoryReport
	}
	require.NoError(t, json.Unmarshal([]byte(stdout), &result))
	require.Equal(t, 1, result.SchemaVersion)
	require.Empty(t, result.Snapshots)
	require.Len(t, result.Invalid, 1)
	require.Equal(t, id, result.Invalid[0].ID)
	require.Contains(t, result.Invalid[0].Error, "unexpected EOF")
	stdout, err = executeCLI(t, "toolchain", "history", "sts")
	require.NoError(t, err)
	require.Contains(t, stdout, id+"  [invalid]")
	require.Contains(t, stdout, "history prune --keep 0")
	stdout, err = executeCLI(t, "--json", "toolchain", "history", "prune", "sts", "--keep", "0")
	require.NoError(t, err)
	var pruned historyPruneResult
	require.NoError(t, json.Unmarshal([]byte(stdout), &pruned))
	require.Equal(t, 1, pruned.Removed)
	require.NoDirExists(t, dir)
}

func TestHistoryJSONEmptyAndValidation(t *testing.T) {
	home := filepath.Join(t.TempDir(), "absent")
	configtest.Isolate(t, home)
	for _, args := range [][]string{{"--json", "toolchain", "history"}, {"--json", "toolchain", "history", "list", "sts"}} {
		stdout, err := executeCLI(t, args...)
		require.NoError(t, err)
		var value struct {
			SchemaVersion int               `json:"schema_version"`
			Snapshots     []json.RawMessage `json:"snapshots"`
		}
		require.NoError(t, json.Unmarshal([]byte(stdout), &value), stdout)
		require.Equal(t, 1, value.SchemaVersion)
		require.NotNil(t, value.Snapshots)
		require.Empty(t, value.Snapshots)
		require.NoDirExists(t, home)
	}
	_, err := executeCLI(t, "toolchain", "history", "prune", "--keep", "-1")
	require.ErrorContains(t, err, "nonnegative")
	_, err = executeCLI(t, "toolchain", "rollback", "sts-1.0.0")
	require.ErrorContains(t, err, "tracking host")
	require.NoDirExists(t, home)
}

func TestUpdateDryRunJSONLeavesEmptyHomeAbsent(t *testing.T) {
	home := filepath.Join(t.TempDir(), "absent")
	configtest.Isolate(t, home)
	stdout, err := executeCLI(t, "--json", "update", "--dry-run")
	require.NoError(t, err)
	var value struct {
		SchemaVersion int               `json:"schema_version"`
		DryRun        bool              `json:"dry_run"`
		Toolchains    []json.RawMessage `json:"toolchains"`
	}
	require.NoError(t, json.Unmarshal([]byte(stdout), &value), stdout)
	require.Equal(t, 1, value.SchemaVersion)
	require.True(t, value.DryRun)
	require.NotNil(t, value.Toolchains)
	require.Empty(t, value.Toolchains)
	require.NoDirExists(t, home)
}

func TestHistorySelectorLimitsInspectionAndPruning(t *testing.T) {
	home := t.TempDir()
	configtest.Isolate(t, home)
	const id = "20261026T000000.000000000Z-aabbccddeeff"
	for _, name := range []string{"lts", "sts"} {
		dir := filepath.Join(home, "history", name, id)
		require.NoError(t, os.MkdirAll(dir, 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "snapshot.json"), []byte("{"), 0o644))
	}
	for _, tail := range [][]string{nil, {"list"}} {
		args := append([]string{"+sts", "--json", "toolchain", "history"}, tail...)
		out, err := executeCLI(t, args...)
		require.NoError(t, err)
		var result lifecycle.HistoryReport
		require.NoError(t, json.Unmarshal([]byte(out), &result))
		require.Len(t, result.Invalid, 1)
		require.Equal(t, "sts", result.Invalid[0].Toolchain)
	}
	_, err := executeCLI(t, "+sts", "--json", "toolchain", "history", "prune", "--keep", "0")
	require.NoError(t, err)
	require.NoDirExists(t, filepath.Join(home, "history", "sts", id))
	require.DirExists(t, filepath.Join(home, "history", "lts", id))
}

func TestCrossSDKAssociationAcrossCommands(t *testing.T) {
	for _, test := range []struct {
		name     string
		pinned   bool
		alias    bool
		other    bool
		legacy   bool
		mismatch bool
	}{
		{name: "tracking"},
		{name: "pinned", pinned: true},
		{name: "explicit alias", alias: true},
		{name: "different host", other: true},
		{name: "legacy tuple fallback", pinned: true, legacy: true},
		{name: "stale target", mismatch: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			home := t.TempDir()
			configtest.Isolate(t, home)
			t.Setenv(config.EnvToolchain, "")
			require.NoError(t, toolchain.RecoverHome())
			current, err := target.CurrentHostTuple("")
			require.NoError(t, err)
			other := "linux-x64"
			if current == other {
				other = "win32-x64"
			}
			hostTuple, decoyTuple := current, other
			hostName := "sts"
			if test.pinned {
				hostName += "-2.0.0"
			}
			if test.other {
				hostTuple, decoyTuple = other, current
				hostName += "-" + other
			}
			selector := hostName
			if test.alias {
				selector += "-" + hostTuple
			}
			hostRelease := "sts-2.0.0"
			if test.other {
				hostRelease += "-" + other
			}
			hostDir := filepath.Join(home, "toolchains", hostName)
			require.NoError(t, os.MkdirAll(hostDir, 0o755))
			if !test.legacy {
				require.NoError(t, toolchain.WriteInstallation(hostDir, toolchain.Installation{Release: hostRelease, Tuple: hostTuple}))
			}
			prefix := "sts"
			if test.pinned {
				prefix += "-2.0.0"
			}
			targetName := prefix + "-" + hostTuple + "-ohos"
			targetDir := filepath.Join(home, "toolchains", targetName)
			version := "2.0.0"
			if test.mismatch {
				version = "1.0.0"
			}
			require.NoError(t, toolchain.WriteInstallation(targetDir, toolchain.Installation{Release: "sts-" + version + "-" + hostTuple + "-ohos", Tuple: hostTuple + "-ohos"}))
			decoyDir := filepath.Join(home, "toolchains", prefix+"-"+decoyTuple+"-ohos")
			require.NoError(t, toolchain.WriteInstallation(decoyDir, toolchain.Installation{Release: "sts-2.0.0-" + decoyTuple + "-ohos", Tuple: decoyTuple + "-ohos"}))
			peerPrefix := "sts-2.0.0"
			if test.pinned {
				peerPrefix = "sts"
			}
			peerDir := filepath.Join(home, "toolchains", peerPrefix+"-"+hostTuple+"-ohos")
			require.NoError(t, toolchain.WriteInstallation(peerDir, toolchain.Installation{Release: "sts-2.0.0-" + hostTuple + "-ohos", Tuple: decoyTuple[:0] + hostTuple + "-ohos"}))

			text, err := executeCLI(t, "target", "list", "--toolchain", selector, "--installed", "--json")
			require.NoError(t, err)
			var listed targetListResult
			require.NoError(t, json.Unmarshal([]byte(text), &listed))
			if test.mismatch {
				require.Empty(t, listed.Targets)
			} else {
				require.Equal(t, []targetEntry{{Name: "ohos", Installed: true}}, listed.Targets)
			}
			text, componentErr := executeCLI(t, "component", "list", "--toolchain", selector, "--target", "ohos", "--installed", "--json")
			active, activeErr := resolve.ActiveTarget(t.Context(), selector, "ohos")
			if test.mismatch {
				var missing *cjverr.ToolchainNotInstalledError
				require.ErrorAs(t, componentErr, &missing)
				require.Equal(t, targetName, missing.Name)
				require.ErrorAs(t, activeErr, &missing)
			} else {
				require.NoError(t, componentErr)
				var components struct{ Toolchain string }
				require.NoError(t, json.Unmarshal([]byte(text), &components))
				require.Equal(t, targetName, components.Toolchain)
				require.NoError(t, activeErr)
				require.Equal(t, targetDir, active.Dir)
			}
			_, err = executeCLI(t, "target", "remove", "ohos", "--toolchain", selector, "--json")
			require.NoError(t, err)
			require.NoDirExists(t, targetDir)
			require.DirExists(t, hostDir)
			require.DirExists(t, decoyDir)
			require.DirExists(t, peerDir)
		})
	}
}

func TestTargetManagementPinsHostAndReturnsJSON(t *testing.T) {
	home := useManifest(t, testutil.MockServerWithTargetSDKs(t, toolchain.STS, "1.0.0", "ohos").URL)
	require.NoError(t, lifecycle.Install(t.Context(), lifecycle.InstallRequest{Toolchain: "sts-1.0.0"}, lifecycle.Options{}))
	text, err := executeCLI(t, "+1.0.0", "target", "add", "ohos", "--json")
	require.NoError(t, err)
	var installed installResult
	require.NoError(t, json.Unmarshal([]byte(text), &installed))
	require.Equal(t, []string{"ohos"}, installed.Targets)
	text, err = executeCLI(t, "target", "list", "--toolchain", "sts-1.0", "--installed", "--json")
	require.NoError(t, err)
	var targets targetListResult
	require.NoError(t, json.Unmarshal([]byte(text), &targets))
	require.Equal(t, []targetEntry{{Name: "ohos", Installed: true}}, targets.Targets)
	text, err = executeCLI(t, "+sts-1.0.0", "target", "remove", "ohos", "--json")
	require.NoError(t, err)
	require.True(t, json.Valid([]byte(text)))
	tuple, err := target.CurrentTargetTuple("", "ohos")
	require.NoError(t, err)
	require.NoDirExists(t, filepath.Join(home, "toolchains", "sts-1.0.0-"+tuple))
}
