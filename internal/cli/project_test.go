package cli

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/BurntSushi/toml"
	"github.com/Zxilly/cjv/internal/cjverr"
	"github.com/Zxilly/cjv/internal/component"
	"github.com/Zxilly/cjv/internal/config"
	"github.com/Zxilly/cjv/internal/config/configtest"
	"github.com/Zxilly/cjv/internal/i18n"
	"github.com/Zxilly/cjv/internal/sdktools"
	"github.com/Zxilly/cjv/internal/testutil"
	"github.com/Zxilly/cjv/internal/toolchain"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func isolateProject(t *testing.T) (string, string) {
	t.Helper()
	home, project := t.TempDir(), t.TempDir()
	configtest.Isolate(t, home)
	t.Setenv(config.EnvToolchain, "")
	t.Setenv(config.EnvFallbackSettings, filepath.Join(home, "missing-fallback.toml"))
	t.Setenv("CJV_OFFLINE", "1")
	t.Chdir(project)
	return home, project
}

func writeProjectFile(t *testing.T, path, body string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	require.NoError(t, os.WriteFile(path, []byte(body), 0o755))
}

func installedTracking(t *testing.T, home string) string {
	t.Helper()
	dir := filepath.Join(home, "toolchains", "lts")
	require.NoError(t, os.MkdirAll(dir, 0o755))
	require.NoError(t, toolchain.WriteInstallation(dir, toolchain.Installation{Release: "lts-1.0.5"}))
	for _, name := range []string{"cjc", "cjpm"} {
		path, err := sdktools.ResolveToolBinary(dir, name)
		require.NoError(t, err)
		writeProjectFile(t, path, "test SDK executable")
	}
	return dir
}

func snapshotTree(t *testing.T, root string) map[string]string {
	t.Helper()
	result := map[string]string{}
	require.NoError(t, filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		var contents []byte
		if !entry.IsDir() {
			contents, err = os.ReadFile(path)
			if err != nil {
				return err
			}
		}
		modified := int64(0)
		if !entry.IsDir() {
			modified = info.ModTime().UnixNano()
		}
		result[rel] = fmt.Sprintf("%s %d %x", info.Mode(), modified, sha256.Sum256(contents))
		return nil
	}))
	return result
}

func TestPinUsesInstalledTrackingAndPreservesProjectRequirements(t *testing.T) {
	home, project := isolateProject(t)
	installedTracking(t, home)
	path := filepath.Join(project, config.ToolchainFileName)
	writeProjectFile(t, path, "[toolchain]\nchannel = 'lts'\ncomponents = ['stdx']\ntargets = ['ohos']\n[project]\nname = 'preserved'\n")
	before := snapshotTree(t, home)
	out, err := executeCLI(t, "pin", "--json")
	require.NoError(t, err)
	var result pinResult
	require.NoError(t, json.Unmarshal([]byte(out), &result))
	assert.Equal(t, "lts-1.0.5", result.Toolchain)
	assert.False(t, result.Checked)
	assert.Equal(t, before, snapshotTree(t, home))
	file, err := config.ParseToolchainFile(path)
	require.NoError(t, err)
	assert.Equal(t, "lts-1.0.5", file.Toolchain.Channel)
	assert.Equal(t, []string{"stdx"}, file.Toolchain.Components)
	assert.Equal(t, []string{"ohos"}, file.Toolchain.Targets)
	var document map[string]any
	_, err = toml.DecodeFile(path, &document)
	require.NoError(t, err)
	assert.Equal(t, "preserved", document["project"].(map[string]any)["name"])
	beforeProject := snapshotTree(t, project)
	out, err = executeCLI(t, "pin", "--check", "--json")
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal([]byte(out), &result))
	assert.True(t, result.Checked)
	assert.Equal(t, beforeProject, snapshotTree(t, project))
	assert.Equal(t, before, snapshotTree(t, home))
}

func TestPinResolvesMissingSDKWithoutInstalling(t *testing.T) {
	home, project := isolateProject(t)
	t.Setenv("CJV_OFFLINE", "0")
	server := testutil.ValidMockServer(t)
	sf, err := config.DefaultSettingsFile()
	require.NoError(t, err)
	url := server.URL + "/sdk-versions.json"
	_, err = sf.Update(config.SettingsUpdate{ManifestURL: &url})
	require.NoError(t, err)
	_, err = executeCLI(t, "pin", "lts")
	require.NoError(t, err)
	file, err := config.ParseToolchainFile(filepath.Join(project, config.ToolchainFileName))
	require.NoError(t, err)
	assert.Equal(t, "lts-1.0.5", file.Toolchain.Channel)
	assert.NoDirExists(t, filepath.Join(home, "toolchains"))
}

func TestPinCheckRejectsUnpinnedOrInvalidWithoutWrites(t *testing.T) {
	for _, body := range []string{
		"[toolchain]\nchannel = 'lts'\n",
		"[toolchain]\nchannel = 'lts-1.0'\n",
		"[toolchain]\nchannel = 'cjcj'\n",
		"[toolchain]\nchannel = 'cjcj-0.0'\n",
		"[toolchain]\nchannel = 'cjcj-0.0.1'\n",
		"[toolchain]\nchannel = 'nightly-2026-10-22'\n",
		"[toolchain]\nchannel = 'lts-garbage'\n",
		"[toolchain]\nchannel = '1.0.5'\n",
		"[toolchain]\nchannel = 'custom-sdk'\n",
		"[toolchain]\nchannel = 'lts-1.0.5'\ncomponents = ['unknown']\n",
		"[toolchain]\nchannel = [\n",
	} {
		t.Run(body, func(t *testing.T) {
			home, project := isolateProject(t)
			writeProjectFile(t, filepath.Join(project, config.ToolchainFileName), body)
			beforeHome, beforeProject := snapshotTree(t, home), snapshotTree(t, project)
			_, err := executeCLI(t, "pin", "--check")
			require.Error(t, err)
			assert.Equal(t, beforeHome, snapshotTree(t, home))
			assert.Equal(t, beforeProject, snapshotTree(t, project))
		})
	}
}

func TestPinRejectsCustomAndPreservesInvalidFile(t *testing.T) {
	i18n.Init("en")
	t.Cleanup(func() { i18n.Init("en") })
	home, project := isolateProject(t)
	installedTracking(t, home)
	path := filepath.Join(project, config.ToolchainFileName)
	writeProjectFile(t, path, "[toolchain]\nchannel = [\n")
	before := snapshotTree(t, project)
	_, err := executeCLI(t, "pin", "lts")
	require.Error(t, err)
	assert.Equal(t, before, snapshotTree(t, project))
	writeProjectFile(t, path, "[toolchain]\npath = "+fmt.Sprintf("%q", filepath.ToSlash(home))+"\ncomponents = ['stdx']\n")
	before = snapshotTree(t, project)
	_, err = executeCLI(t, "pin")
	require.ErrorContains(t, err, "path SDK")
	assert.Equal(t, before, snapshotTree(t, project))
	_, err = executeCLI(t, "pin", "lts")
	require.NoError(t, err)
	file, err := config.ParseToolchainFile(path)
	require.NoError(t, err)
	assert.Empty(t, file.Toolchain.Path)
	assert.Equal(t, "lts-1.0.5", file.Toolchain.Channel)
	assert.Equal(t, []string{"stdx"}, file.Toolchain.Components)
}

func setupHealthyDoctor(t *testing.T) (string, string, string) {
	t.Helper()
	home, project := isolateProject(t)
	dir := installedTracking(t, home)
	writeProjectFile(t, filepath.Join(project, config.ToolchainFileName), "[toolchain]\nchannel = 'lts'\n")
	bin := filepath.Join(home, "bin")
	for _, tool := range []string{"cjv", "cjc", "cjpm"} {
		writeProjectFile(t, filepath.Join(bin, sdktools.PlatformBinaryName(tool)), "test cjv executable")
	}
	t.Setenv("PATH", bin)
	writeProjectFile(t, filepath.Join(home, "toolchains", ".cjv-stage-orphan", "sentinel"), "must not recover")
	return home, project, dir
}

func TestDoctorReadOnlyAndDiagnostics(t *testing.T) {
	home, project, _ := setupHealthyDoctor(t)
	beforeHome, beforeProject := snapshotTree(t, home), snapshotTree(t, project)
	out, err := executeCLI(t, "doctor", "--json")
	require.NoError(t, err)
	var report doctorReport
	decoder := json.NewDecoder(bytes.NewBufferString(out))
	require.NoError(t, decoder.Decode(&report))
	assert.Equal(t, 1, report.SchemaVersion)
	assert.True(t, report.OK)
	assert.ErrorIs(t, decoder.Decode(&report), io.EOF)
	assert.Equal(t, beforeHome, snapshotTree(t, home))
	assert.Equal(t, beforeProject, snapshotTree(t, project))

	i18n.Init("en")
	t.Cleanup(func() { i18n.Init("en") })
	home2, project2, dir2 := setupHealthyDoctor(t)
	writeProjectFile(t, filepath.Join(project2, config.ToolchainFileName), "[toolchain]\nchannel = 'lts'\ntargets = ['ohos']\n")
	writeProjectFile(t, filepath.Join(dir2, ".cjv", "toolchain.toml"), "release = 'sts-1.0.5'\n")
	binary, err := sdktools.ResolveToolBinary(dir2, "cjc")
	require.NoError(t, err)
	require.NoError(t, os.Remove(binary))
	shadow := t.TempDir()
	writeProjectFile(t, filepath.Join(shadow, sdktools.PlatformBinaryName("cjc")), "other compiler")
	t.Setenv("PATH", shadow+string(os.PathListSeparator)+os.Getenv("PATH"))
	writeProjectFile(t, filepath.Join(home2, "bin", sdktools.PlatformBinaryName("cjpm")), "wrong proxy")
	require.NoError(t, component.WriteManifest(dir2, component.Docs, []string{"missing.html"}))
	t.Setenv(config.EnvAutoInstall, "invalid")
	beforeHome2, beforeProject2 := snapshotTree(t, home2), snapshotTree(t, project2)
	out, err = executeCLI(t, "doctor", "--json")
	var exit *cjverr.ExitCodeError
	require.ErrorAs(t, err, &exit)
	assert.Equal(t, 1, exit.Code)
	require.NoError(t, json.Unmarshal([]byte(out), &report))
	assert.False(t, report.OK)
	errs := map[string]doctorCheck{}
	for _, check := range report.Checks {
		if check.Status == "error" {
			errs[check.ID] = check
		}
	}
	for _, id := range []string{"path.cjc", "proxy.cjpm", "installation.record", "installation.cjc", "auto_install", "component.docs", "project.targets"} {
		assert.Contains(t, errs, id)
	}
	assert.Equal(t, beforeHome2, snapshotTree(t, home2))
	assert.Equal(t, beforeProject2, snapshotTree(t, project2))
}

func TestDoctorMissingCompilerCanReinstall(t *testing.T) {
	_, _, dir := setupHealthyDoctor(t)
	t.Setenv(config.EnvNoPathSetup, "1")
	t.Setenv(config.EnvDistServer, "")
	t.Setenv("CJV_OFFLINE", "0")
	server := testutil.ValidMockServer(t)
	sf, err := config.DefaultSettingsFile()
	require.NoError(t, err)
	manifest := server.URL + "/sdk-versions.json"
	_, err = sf.Update(config.SettingsUpdate{ManifestURL: &manifest})
	require.NoError(t, err)
	binary, err := sdktools.ResolveToolBinary(dir, "cjc")
	require.NoError(t, err)
	require.NoError(t, os.Remove(binary))
	out, err := executeCLI(t, "doctor", "--json")
	var exit *cjverr.ExitCodeError
	require.ErrorAs(t, err, &exit)
	var report doctorReport
	require.NoError(t, json.Unmarshal([]byte(out), &report))

	_, err = executeCLI(t, "install", "lts", "--reinstall", "--quiet")
	require.NoError(t, err)
	require.NoError(t, checkExecutable(binary))
	out, err = executeCLI(t, "doctor", "--json")
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal([]byte(out), &report))
	assert.True(t, report.OK)
}
