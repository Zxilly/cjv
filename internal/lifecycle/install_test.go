package lifecycle

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Zxilly/cjv/internal/config"
	"github.com/Zxilly/cjv/internal/config/configtest"
	"github.com/Zxilly/cjv/internal/dist"
	"github.com/Zxilly/cjv/internal/progress"
	"github.com/Zxilly/cjv/internal/sdktools"
	sdktarget "github.com/Zxilly/cjv/internal/target"
	"github.com/Zxilly/cjv/internal/testutil"
	"github.com/Zxilly/cjv/internal/toolchain"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func setupHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	configtest.Isolate(t, home)
	t.Setenv(config.EnvDistServer, "")
	require.NoError(t, config.EnsureDirs())
	return home
}

func setupManifestHome(t *testing.T, manifestURL string) string {
	t.Helper()
	home := setupHome(t)
	settings := config.DefaultSettings()
	settings.ManifestURL = manifestURL
	require.NoError(t, config.SaveSettings(&settings, filepath.Join(home, ".cjv", "settings.toml")))
	return home
}

func setupDistServerHome(t *testing.T, root string) string {
	t.Helper()
	home := setupHome(t)
	settings := config.DefaultSettings()
	settings.DistServer = root
	require.NoError(t, config.SaveSettings(&settings, filepath.Join(home, ".cjv", "settings.toml")))
	return home
}

type dynamicReleaseServer struct {
	server *httptest.Server
	state  atomic.Value
}

func newDynamicReleaseServer(t *testing.T) *dynamicReleaseServer {
	t.Helper()
	d := &dynamicReleaseServer{}
	mux := http.NewServeMux()
	d.server = httptest.NewServer(mux)
	t.Cleanup(d.server.Close)

	mux.HandleFunc("/sdk-versions.json", func(w http.ResponseWriter, _ *http.Request) {
		manifest, _ := d.state.Load().(dist.Manifest)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(manifest)
	})
	mux.HandleFunc("/download/", func(w http.ResponseWriter, r *http.Request) {
		sdk, _ := testutil.MockSDKZip()
		w.Header().Set("Content-Type", "application/zip")
		_, _ = w.Write(sdk)
	})

	sf, err := config.DefaultSettingsFile()
	require.NoError(t, err)
	manifestURL := d.server.URL + "/sdk-versions.json"
	_, err = sf.Update(config.SettingsUpdate{ManifestURL: &manifestURL})
	require.NoError(t, err)
	return d
}

func (d *dynamicReleaseServer) selectRelease(t *testing.T, version string, targets ...string) {
	t.Helper()
	_, sha := testutil.MockSDKZip()
	hostTuple, err := sdktarget.CurrentHostTuple("")
	require.NoError(t, err)
	platforms := map[string]dist.DownloadInfo{
		hostTuple: {
			Name:   "cangjie-sdk-" + version + ".zip",
			SHA256: sha,
			URL:    d.server.URL + "/download/cangjie-sdk-" + version + ".zip",
		},
	}
	for _, env := range targets {
		tuple, err := sdktarget.CurrentTargetTuple("", env)
		require.NoError(t, err)
		name := "cangjie-sdk-" + tuple + "-" + version + ".zip"
		platforms[tuple] = dist.DownloadInfo{
			Name:   name,
			SHA256: sha,
			URL:    d.server.URL + "/download/" + name,
		}
	}
	var manifest dist.Manifest
	manifest.Channels.LTS = dist.ChannelInfo{
		Latest: "1.0.5",
		Versions: map[string]map[string]dist.DownloadInfo{
			"1.0.5": {hostTuple: {Name: "lts.zip", SHA256: sha, URL: d.server.URL + "/download/lts.zip"}},
		},
	}
	manifest.Channels.STS = dist.ChannelInfo{
		Latest:   version,
		Versions: map[string]map[string]dist.DownloadInfo{version: platforms},
	}
	d.state.Store(manifest)
}

func readReleaseRecord(t *testing.T, home, name string) toolchain.Installation {
	t.Helper()
	record, err := toolchain.ReadInstallation(filepath.Join(home, "toolchains", name))
	require.NoError(t, err)
	return record
}

func readSettingsChoices(t *testing.T) *config.Settings {
	t.Helper()
	sf, err := config.DefaultSettingsFile()
	require.NoError(t, err)
	s, err := sf.Load()
	require.NoError(t, err)
	return s
}

func TestInstall_ResolvesChannelsAndVersions(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  string
	}{
		{"lts channel", "lts", "lts"},
		{"sts channel", "sts", "sts"},
		{"specific version", "lts-1.0.5", "lts-1.0.5"},
		{"bare version lts", "1.0.5", "lts-1.0.5"},
		{"bare version sts", "2.0.0", "sts-2.0.0"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setupManifestHome(t, testutil.ValidMockServer(t).URL+"/sdk-versions.json")
			require.NoError(t, Install(t.Context(), InstallRequest{Toolchain: tt.input}, Options{}))
			installed, err := toolchain.ListInstalled()
			require.NoError(t, err)
			assert.Contains(t, installed, tt.want)
		})
	}
}

func TestInstall_RejectsUnknownVersionAndInvalidNames(t *testing.T) {
	setupManifestHome(t, testutil.ValidMockServer(t).URL+"/sdk-versions.json")

	assert.Error(t, Install(t.Context(), InstallRequest{Toolchain: "99.99.99"}, Options{}))
	assert.Error(t, Install(t.Context(), InstallRequest{Toolchain: "+invalid"}, Options{}))
	assert.Error(t, Install(t.Context(), InstallRequest{Toolchain: "cjcj-0.0.1"}, Options{}))
	assert.Error(t, Install(t.Context(), InstallRequest{Toolchain: "lts", NoUpdate: true, Force: true}, Options{}))

	err := Install(t.Context(), InstallRequest{Toolchain: "local-sdk"}, Options{})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "cjv toolchain link")

	err = Install(t.Context(), InstallRequest{Toolchain: "lts-1.0.5-linux-x64-ohos", Targets: []string{"android"}}, Options{})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "cannot combine target variant")
}

func TestInstall_NightlySplitAndDistServer(t *testing.T) {
	t.Run("dist_server with docs component", func(t *testing.T) {
		home := setupDistServerHome(t, testutil.SplitNightlyMockServer(t).URL+"/corp/cjv")
		require.NoError(t, Install(t.Context(), InstallRequest{Toolchain: "nightly", Components: []string{"docs"}}, Options{}))
		assert.FileExists(t, filepath.Join(home, "docs", "nightly", "main", "index.html"))
	})

	t.Run("sibling nightly.json beside versions.json", func(t *testing.T) {
		setupManifestHome(t, testutil.SplitNightlyMockServer(t).URL+"/corp/cjv/versions.json")
		require.NoError(t, Install(t.Context(), InstallRequest{Toolchain: "nightly"}, Options{}))
		installed, err := toolchain.ListInstalled()
		require.NoError(t, err)
		assert.Contains(t, installed, "nightly")
	})
}

func TestInstall_FirstInstallSetsDefaultAndAlreadyUpToDate(t *testing.T) {
	home := setupManifestHome(t, testutil.ValidMockServer(t).URL+"/sdk-versions.json")
	managedBinary := filepath.Join(home, "bin", sdktools.CjvBinaryName())
	require.NoFileExists(t, managedBinary)

	require.NoError(t, Install(t.Context(), InstallRequest{Toolchain: "lts"}, Options{}))

	reloaded := readSettingsChoices(t)
	assert.Equal(t, "lts", reloaded.DefaultToolchain)
	assert.FileExists(t, managedBinary)

	recorder := &testutil.ProgressRecorder{}
	require.NoError(t, Install(t.Context(), InstallRequest{Toolchain: "lts"}, Options{Progress: recorder}))
	assert.Equal(t, []progress.Kind{progress.FetchingManifest, progress.AlreadyUpToDate}, recorder.Kinds)
}

func TestInstall_DefaultToolchainBareVersionIsolatesCJCJ(t *testing.T) {
	home := setupHome(t)
	hostTuple, err := sdktarget.CurrentHostTuple("")
	require.NoError(t, err)
	tcRoot := filepath.Join(home, "toolchains")
	cjcjDir := filepath.Join(tcRoot, "cjcj-0.0.2")
	require.NoError(t, os.MkdirAll(cjcjDir, 0o755))
	require.NoError(t, toolchain.WriteInstallation(cjcjDir, toolchain.Installation{
		Release: "cjcj-0.0.2",
		Tuple:   hostTuple,
	}))

	assert.False(t, defaultToolchainExistsAt(tcRoot, "0.0.2", hostTuple), "bare version must never match cjcj")
	assert.False(t, defaultToolchainExistsAt(tcRoot, "0.0", hostTuple), "bare minor selector must never match cjcj")
	assert.True(t, defaultToolchainExistsAt(tcRoot, "cjcj-0.0.2", hostTuple))
	assert.True(t, defaultToolchainExistsAt(tcRoot, "cjcj-0.0", hostTuple))
}

func TestInstall_FailsWhenCompilerMissing(t *testing.T) {
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	f, err := w.Create("cangjie/tools/bin/" + sdktools.PlatformBinaryName("cjpm"))
	require.NoError(t, err)
	_, err = f.Write([]byte("stub"))
	require.NoError(t, err)
	require.NoError(t, w.Close())
	sum := sha256.Sum256(buf.Bytes())

	home := setupManifestHome(t, testutil.MockServerWithSDK(t, buf.Bytes(), hex.EncodeToString(sum[:])).URL+"/sdk-versions.json")
	err = Install(t.Context(), InstallRequest{Toolchain: "lts"}, Options{})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "installation validation failed")
	entries, err := os.ReadDir(filepath.Join(home, "toolchains"))
	require.NoError(t, err)
	assert.Empty(t, entries)
}

func TestInstall_HostTargetsAndProxyTargetInstall(t *testing.T) {
	home := setupHome(t)
	dyn := newDynamicReleaseServer(t)
	dyn.selectRelease(t, "1.0.0", "ohos")

	require.NoError(t, Install(t.Context(), InstallRequest{Toolchain: "sts"}, Options{}))
	// Advance remote channel head to 2.0.0 while keeping 1.0.0 ohos available:
	// InstallTargetsForToolchain must install ohos for the installed 1.0.0 host without upgrading it.
	_, sha := testutil.MockSDKZip()
	hostTuple, err := sdktarget.CurrentHostTuple("")
	require.NoError(t, err)
	ohosTuple, err := sdktarget.CurrentTargetTuple("", "ohos")
	require.NoError(t, err)
	var manifest dist.Manifest
	manifest.Channels.LTS = dist.ChannelInfo{
		Latest:   "1.0.5",
		Versions: map[string]map[string]dist.DownloadInfo{"1.0.5": {hostTuple: {Name: "lts.zip", SHA256: sha, URL: dyn.server.URL + "/download/lts.zip"}}},
	}
	manifest.Channels.STS = dist.ChannelInfo{
		Latest: "2.0.0",
		Versions: map[string]map[string]dist.DownloadInfo{
			"1.0.0": {
				hostTuple: {Name: "sts-1.0.0.zip", SHA256: sha, URL: dyn.server.URL + "/download/sts-1.0.0.zip"},
				ohosTuple: {Name: "sts-ohos-1.0.0.zip", SHA256: sha, URL: dyn.server.URL + "/download/sts-ohos-1.0.0.zip"},
			},
			"2.0.0": {
				hostTuple: {Name: "sts-2.0.0.zip", SHA256: sha, URL: dyn.server.URL + "/download/sts-2.0.0.zip"},
			},
		},
	}
	dyn.state.Store(manifest)

	require.NoError(t, InstallTargetsForToolchain(t.Context(), "sts", []string{"ohos"}, Options{}))
	assert.Equal(t, "sts-1.0.0", readReleaseRecord(t, home, "sts").Release)
	assert.Equal(t, "sts-1.0.0-"+ohosTuple, readReleaseRecord(t, home, "sts-"+ohosTuple).Release)
}

func TestInstall_ReinstallAndHardlinkDedup(t *testing.T) {
	home := setupManifestHome(t, testutil.ValidMockServer(t).URL+"/sdk-versions.json")
	sf, err := config.DefaultSettingsFile()
	require.NoError(t, err)
	hardlink := "hardlink"
	_, err = sf.Update(config.SettingsUpdate{LinkMode: &hardlink})
	require.NoError(t, err)

	require.NoError(t, Install(t.Context(), InstallRequest{Toolchain: "lts"}, Options{}))
	require.NoError(t, Install(t.Context(), InstallRequest{Toolchain: "lts-1.0.5"}, Options{}))

	// Corrupt a file in lts and verify Reinstall restores it.
	envFile := filepath.Join(home, "toolchains", "lts", "envsetup.sh")
	require.NoError(t, os.WriteFile(envFile, []byte("corrupted"), 0o644))
	require.NoError(t, Install(t.Context(), InstallRequest{Toolchain: "lts", Reinstall: true}, Options{}))
	data, err := os.ReadFile(envFile)
	require.NoError(t, err)
	assert.NotEqual(t, "corrupted", string(data))
}

func TestInstallationDistributionWaitHonorsCancellation(t *testing.T) {
	setupHome(t)
	lock, err := toolchain.LockHome(t.Context())
	require.NoError(t, err)
	defer lock.Close() //nolint:errcheck

	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()

	err = Install(ctx, InstallRequest{Toolchain: "sts"}, Options{})
	require.ErrorIs(t, err, context.DeadlineExceeded)
}
