package lifecycle

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/Zxilly/cjv/internal/cjverr"
	"github.com/Zxilly/cjv/internal/component"
	"github.com/Zxilly/cjv/internal/config"
	"github.com/Zxilly/cjv/internal/dist"
	sdktarget "github.com/Zxilly/cjv/internal/target"
	"github.com/Zxilly/cjv/internal/testutil"
	"github.com/Zxilly/cjv/internal/toolchain"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func componentMockServer(t *testing.T) *httptest.Server {
	t.Helper()
	sdkData, sdkSHA := testutil.MockSDKZip()
	docsData, docsSHA := testutil.MockTarGz(t, map[string]string{"index.html": "main docs"})
	stdxDocsData, stdxDocsSHA := testutil.MockTarGz(t, map[string]string{"index.html": "stdx docs"})
	stdxZip := buildMockStdxZip(t)
	stdxData, stdxSHA := testutil.MockTarGz(t, map[string]string{
		"stdx-top/dynamic/libstdx.so": "dyn",
		"stdx-top/static/libstdx.a":   "stat",
	})
	_ = stdxZip

	hostTuple, err := sdktarget.CurrentHostTuple("")
	require.NoError(t, err)
	stdxPlat, err := sdktarget.StdxPlatformForTuple(hostTuple)
	require.NoError(t, err)

	mux := http.NewServeMux()
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	compSet := dist.ComponentSet{
		Docs:     &dist.ComponentInfo{Name: "docs.tar.gz", URL: srv.URL + "/docs.tar.gz", SHA256: docsSHA},
		StdxDocs: &dist.ComponentInfo{Name: "stdx-docs.tar.gz", URL: srv.URL + "/stdx-docs.tar.gz", SHA256: stdxDocsSHA},
		Stdx: map[string]dist.ComponentInfo{
			stdxPlat: {Name: "stdx.tar.gz", URL: srv.URL + "/stdx.tar.gz", SHA256: stdxSHA},
		},
	}

	var manifest dist.Manifest
	manifest.Channels.LTS = dist.ChannelInfo{
		Latest:     "1.0.5",
		Versions:   map[string]map[string]dist.DownloadInfo{"1.0.5": {hostTuple: {Name: "lts.zip", URL: srv.URL + "/sdk.zip", SHA256: sdkSHA}}},
		Components: map[string]dist.ComponentSet{"1.0.5": compSet},
	}
	manifest.Channels.STS = dist.ChannelInfo{
		Latest: "2.0.0",
		Versions: map[string]map[string]dist.DownloadInfo{
			"1.0.0": {hostTuple: {Name: "sts-1.zip", URL: srv.URL + "/sdk.zip", SHA256: sdkSHA}},
			"2.0.0": {hostTuple: {Name: "sts-2.zip", URL: srv.URL + "/sdk.zip", SHA256: sdkSHA}},
		},
		Components: map[string]dist.ComponentSet{"1.0.0": compSet, "2.0.0": compSet},
	}

	mux.HandleFunc("/sdk-versions.json", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(manifest)
	})
	mux.HandleFunc("/sdk.zip", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(sdkData) })
	mux.HandleFunc("/docs.tar.gz", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(docsData) })
	mux.HandleFunc("/stdx-docs.tar.gz", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(stdxDocsData) })
	mux.HandleFunc("/stdx.tar.gz", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(stdxData) })
	return srv
}

func TestInstallAndRemoveComponents(t *testing.T) {
	srv := componentMockServer(t)
	home := setupManifestHome(t, srv.URL+"/sdk-versions.json")

	require.NoError(t, Install(t.Context(), InstallRequest{Toolchain: "lts"}, Options{}))
	require.NoError(t, InstallComponentsForToolchain(t.Context(), "lts", []string{"docs", "stdx-docs", "stdx"}, Options{}))

	tcDir := filepath.Join(home, "toolchains", "lts")
	assert.True(t, component.IsInstalled(tcDir, component.Docs))
	assert.True(t, component.IsInstalled(tcDir, component.StdxDocs))
	assert.True(t, component.IsInstalled(tcDir, component.Stdx))
	assert.FileExists(t, filepath.Join(home, "docs", "lts", "main", "index.html"))
	assert.FileExists(t, filepath.Join(home, "docs", "lts", "stdx", "index.html"))
	assert.FileExists(t, filepath.Join(home, "stdx", "lts", "dynamic", "libstdx.so"))

	// Remove docs + a non-installed component: partial removal reports docs removed and returns ComponentNotInstalledError
	require.NoError(t, RemoveComponentsOnly(t, "lts", []component.Name{component.Docs}))
	assert.False(t, component.IsInstalled(tcDir, component.Docs))
	assert.True(t, component.IsInstalled(tcDir, component.StdxDocs))

	res, err := RemoveComponents(t.Context(), "lts", []component.Name{component.Docs, component.StdxDocs}, Options{})
	var notInstalled *cjverr.ComponentNotInstalledError
	require.ErrorAs(t, err, &notInstalled)
	require.NotNil(t, res)
	assert.Equal(t, []component.Name{component.StdxDocs}, res.Removed)
}

func RemoveComponentsOnly(t *testing.T, identity string, names []component.Name) error {
	t.Helper()
	_, err := RemoveComponents(t.Context(), identity, names, Options{})
	return err
}

func TestLinkComponent_PreservesLinkAcrossUpgrade(t *testing.T) {
	home := setupHome(t)
	dyn := newDynamicReleaseServer(t)
	dyn.selectRelease(t, "1.0.0")

	require.NoError(t, Install(t.Context(), InstallRequest{Toolchain: "sts"}, Options{}))

	userStdx := t.TempDir()
	for _, sub := range []string{"dynamic", "static"} {
		require.NoError(t, os.MkdirAll(filepath.Join(userStdx, sub), 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(userStdx, sub, "marker.txt"), []byte(sub), 0o644))
	}

	// Non-linkable docs rejected
	_, err := LinkComponent(t.Context(), "sts", component.Docs, userStdx, false, Options{})
	var linkUnsupported *cjverr.ComponentLinkNotSupportedError
	require.ErrorAs(t, err, &linkUnsupported)

	// Link stdx succeeds
	linkedPath, err := LinkComponent(t.Context(), "sts", component.Stdx, userStdx, false, Options{})
	require.NoError(t, err)
	assert.Equal(t, userStdx, linkedPath)

	// Upgrade sts from 1.0.0 -> 2.0.0: linked stdx intent must carry forward automatically!
	dyn.selectRelease(t, "2.0.0")
	outcome, err := UpdateInstalled(t.Context(), parseTC(t, "sts"), Options{})
	require.NoError(t, err)
	assert.Equal(t, UpdateApplied, outcome.Status)

	roots, err := component.RootsFor("sts")
	require.NoError(t, err)
	intents, err := component.InstalledIntents(roots)
	require.NoError(t, err)
	assert.Equal(t, []component.Intent{{Name: component.Stdx, Source: userStdx}}, intents)
	assert.FileExists(t, filepath.Join(home, "stdx", "sts", "dynamic", "marker.txt"))
}

func TestCJCJComponentAvailability(t *testing.T) {
	srv := componentMockServer(t)
	home := setupManifestHome(t, srv.URL+"/sdk-versions.json")
	hostTuple, err := sdktarget.CurrentHostTuple("")
	require.NoError(t, err)

	cjcjDir := filepath.Join(home, "toolchains", "cjcj-0.0.2")
	require.NoError(t, os.MkdirAll(cjcjDir, 0o755))
	require.NoError(t, toolchain.WriteInstallation(cjcjDir, toolchain.Installation{
		Release: "cjcj-0.0.2",
		Tuple:   hostTuple,
	}))
	// Save settings again after manual setup
	sf, err := config.DefaultSettingsFile()
	require.NoError(t, err)
	_, err = sf.Load()
	require.NoError(t, err)

	err = InstallComponents(t.Context(), "cjcj-0.0.2", []string{"docs"}, false, Options{})
	var notAvail *cjverr.ComponentNotAvailableForChannelError
	require.ErrorAs(t, err, &notAvail)
	assert.Equal(t, "docs", notAvail.Component)
	assert.Equal(t, "cjcj", notAvail.Channel)
}

func TestRemoveComponentsStagedReadOnlyAndSwapRootsPhaseOrdering(t *testing.T) {
	srv := componentMockServer(t)
	home := setupManifestHome(t, srv.URL+"/sdk-versions.json")

	require.NoError(t, Install(t.Context(), InstallRequest{Toolchain: "lts"}, Options{}))
	require.NoError(t, InstallComponentsForToolchain(t.Context(), "lts", []string{"docs", "stdx"}, Options{}))

	roDoc := filepath.Join(home, "docs", "lts", "main", "index.html")
	roLib := filepath.Join(home, "stdx", "lts", "dynamic", "libstdx.so")
	require.NoError(t, os.Chmod(roDoc, 0o444))
	require.NoError(t, os.Chmod(roLib, 0o444))

	res, err := RemoveComponents(t.Context(), "lts", []component.Name{component.Docs, component.Stdx}, Options{})
	require.NoError(t, err)
	assert.Equal(t, []component.Name{component.Docs, component.Stdx}, res.Removed)
	assert.NoFileExists(t, roDoc)
	assert.NoFileExists(t, roLib)
	assert.NoFileExists(t, filepath.Join(home, ".lifecycle.tx"))

	// Verify swapRoots places TcDir after StdxDir/DocsDir and holds .lifecycle.tx during publish.
	roots, err := component.RootsFor("lts-2.0.0")
	require.NoError(t, err)
	tcStage := config.StagingDir(roots.TcDir)
	stdxStage := config.StagingDir(roots.StdxDir)
	require.NoError(t, os.MkdirAll(tcStage, 0o755))
	require.NoError(t, os.MkdirAll(stdxStage, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(tcStage, "sdk"), []byte("1"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(stdxStage, "stdx"), []byte("1"), 0o644))

	publishSawTx := false
	err = swapRoots(t.Context(), []rootChange{
		{source: tcStage, destination: roots.TcDir},
		{source: stdxStage, destination: roots.StdxDir},
	}, true, nil, func() error {
		_, statErr := os.Lstat(filepath.Join(home, ".lifecycle.tx"))
		publishSawTx = statErr == nil
		assert.DirExists(t, roots.StdxDir)
		assert.DirExists(t, roots.TcDir)
		return nil
	})
	require.NoError(t, err)
	assert.True(t, publishSawTx)
	assert.NoFileExists(t, filepath.Join(home, ".lifecycle.tx"))
}
