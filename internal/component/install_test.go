package component

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/Zxilly/cjv/internal/cjverr"
	"github.com/Zxilly/cjv/internal/config"
	"github.com/Zxilly/cjv/internal/dist"
	"github.com/Zxilly/cjv/internal/fsops"
	"github.com/Zxilly/cjv/internal/progress"
	"github.com/Zxilly/cjv/internal/toolchain"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func buildTarGz(t *testing.T, dir, name string, files map[string]string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	f, err := os.Create(path)
	require.NoError(t, err)
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	for n, content := range files {
		hdr := &tar.Header{Name: n, Mode: 0o644, Size: int64(len(content))}
		require.NoError(t, tw.WriteHeader(hdr))
		_, err := tw.Write([]byte(content))
		require.NoError(t, err)
	}
	require.NoError(t, tw.Close())
	require.NoError(t, gz.Close())
	require.NoError(t, f.Close())
	return path
}

func buildZip(t *testing.T, dir, name string, files map[string]string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	f, err := os.Create(path)
	require.NoError(t, err)
	w := zip.NewWriter(f)
	for n, content := range files {
		fw, err := w.Create(n)
		require.NoError(t, err)
		_, err = fw.Write([]byte(content))
		require.NoError(t, err)
	}
	require.NoError(t, w.Close())
	require.NoError(t, f.Close())
	return path
}

func makeStdxSource(t *testing.T, lib string) string {
	t.Helper()
	src := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(src, "dynamic"), 0o755))
	require.NoError(t, os.MkdirAll(filepath.Join(src, "static"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(src, "dynamic", lib), []byte("dynamic-bytes"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(src, "static", lib), []byte("static-bytes"), 0o644))
	return src
}

func linkRoots(t *testing.T) Roots {
	t.Helper()
	return Roots{TcDir: t.TempDir(), DocsDir: t.TempDir(), StdxDir: t.TempDir()}
}

func assertSymlinkTo(t *testing.T, linkPath, expectedTarget string) {
	t.Helper()
	info, err := os.Lstat(linkPath)
	require.NoError(t, err)
	assert.NotZero(t, info.Mode()&os.ModeSymlink|os.ModeIrregular)
	target, err := os.Readlink(linkPath)
	require.NoError(t, err)
	expClean, gotClean := filepath.Clean(expectedTarget), filepath.Clean(target)
	assert.True(t, gotClean == expClean || filepath.Base(gotClean) == filepath.Base(expClean))
}

func sourceWithComponents(t *testing.T, channel toolchain.Channel, version string, set dist.ComponentSet) *dist.Source {
	t.Helper()
	t.Setenv(config.EnvHome, t.TempDir())
	const sha = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	placeholder := func(v string) dist.ChannelInfo {
		return dist.ChannelInfo{Latest: v, Versions: map[string]map[string]dist.DownloadInfo{
			v: {"linux-x64": {Name: "sdk.zip", URL: "https://example.invalid/sdk.zip", SHA256: sha}},
		}}
	}
	var m dist.Manifest
	m.Channels.LTS = placeholder("0.0.1")
	m.Channels.STS = placeholder("0.0.2")
	ci := placeholder(version)
	ci.Components = map[string]dist.ComponentSet{version: set}
	var nightly *dist.ChannelInfo
	switch channel {
	case toolchain.LTS:
		m.Channels.LTS = ci
	case toolchain.STS:
		m.Channels.STS = ci
	case toolchain.Nightly:
		nightly = &ci
	}
	mux := http.NewServeMux()
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	mux.HandleFunc("/versions.json", func(w http.ResponseWriter, _ *http.Request) {
		assert.NoError(t, json.NewEncoder(w).Encode(m))
	})
	if nightly != nil {
		mux.HandleFunc("/nightly.json", func(w http.ResponseWriter, _ *http.Request) {
			assert.NoError(t, json.NewEncoder(w).Encode(nightly))
		})
	}
	settings := config.DefaultSettings()
	settings.ManifestURL = server.URL + "/versions.json"
	source, err := dist.NewSource(&settings)
	require.NoError(t, err)
	return source
}

type stageRecorder struct{ stages *[]progress.Kind }

func (r stageRecorder) Report(e progress.Event) {
	switch e.Kind {
	case progress.DownloadStarted, progress.DownloadAdvanced, progress.DownloadFinished:
	default:
		*r.stages = append(*r.stages, e.Kind)
	}
}

func TestInstallFromSourceAndChannelSupport(t *testing.T) {
	zipPath := buildZip(t, t.TempDir(), "stdx.zip", map[string]string{
		"top/dynamic/libfoo.so": "dynamic",
		"top/static/libfoo.a":   "static",
	})
	tarPath := buildTarGz(t, t.TempDir(), "docs.tar.gz", map[string]string{
		"index.html": "docs",
	})
	var mu sync.Mutex
	var requested []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		requested = append(requested, r.URL.Path)
		mu.Unlock()
		if filepath.Ext(r.URL.Path) == ".gz" {
			http.ServeFile(w, r, tarPath)
			return
		}
		http.ServeFile(w, r, zipPath)
	}))
	defer server.Close()

	mf := sourceWithComponents(t, toolchain.STS, "1.1.0", dist.ComponentSet{
		Stdx: map[string]dist.ComponentInfo{
			"linux-aarch64": {URL: server.URL + "/stdx/linux-aarch64.zip"},
			"ohos-aarch64":  {URL: server.URL + "/stdx/ohos-aarch64.zip"},
		},
		Docs: &dist.ComponentInfo{URL: server.URL + "/docs.tar.gz"},
	})
	tc := toolchain.ToolchainName{Channel: toolchain.STS, Version: "1.1.0"}

	roots := linkRoots(t)
	var stages []progress.Kind
	require.NoError(t, InstallFromSource(context.Background(), roots, tc, Stdx, "linux-arm64", t.TempDir(), false, mf, stageRecorder{&stages}))
	assert.Equal(t, []progress.Kind{progress.FetchingComponent, progress.InstallingComponent}, stages)
	assert.FileExists(t, filepath.Join(roots.StdxDir, "dynamic", "libfoo.so"))

	// Duplicate without force fails
	err := InstallFromSource(context.Background(), roots, tc, Stdx, "linux-arm64", t.TempDir(), false, mf, nil)
	var already *cjverr.ComponentAlreadyInstalledError
	require.ErrorAs(t, err, &already)

	// Missing platform reports ComponentNotPublishedError
	err = InstallFromSource(context.Background(), linkRoots(t), tc, Stdx, "win32-x64", t.TempDir(), false, mf, nil)
	var notPub *cjverr.ComponentNotPublishedError
	require.ErrorAs(t, err, &notPub)
	assert.Equal(t, "windows-x64", notPub.Target)

	// CJCJ rejects docs and stdx-docs with ComponentNotAvailableForChannelError
	cjcjTC := toolchain.ToolchainName{Channel: toolchain.CJCJ, Version: "0.0.2"}
	for _, docComp := range []Name{Docs, StdxDocs} {
		err = InstallFromSource(context.Background(), linkRoots(t), cjcjTC, docComp, "", t.TempDir(), false, mf, nil)
		var unavail *cjverr.ComponentNotAvailableForChannelError
		require.ErrorAs(t, err, &unavail)
		assert.Equal(t, "cjcj", unavail.Channel)
	}

	// Below-floor channel version (< 0.0.2 for CJCJ) rejected in PrepareFromSource
	belowFloor := toolchain.ToolchainName{Channel: toolchain.CJCJ, Version: "0.0.1"}
	err = InstallFromSource(context.Background(), linkRoots(t), belowFloor, Stdx, "linux-x64", t.TempDir(), false, mf, nil)
	var unsupportedVer *cjverr.UnsupportedChannelVersionError
	require.ErrorAs(t, err, &unsupportedVer)
	assert.Equal(t, "cjcj", unsupportedVer.Channel)
	assert.Equal(t, "0.0.2", unsupportedVer.MinVersion)
}

func TestLinkAndRemovePreservesUserData(t *testing.T) {
	src := makeStdxSource(t, "libfoo")
	roots := linkRoots(t)

	_, err := Link(roots, Docs, src, false)
	var notSupported *cjverr.ComponentLinkNotSupportedError
	require.ErrorAs(t, err, &notSupported)

	_, err = Link(roots, Stdx, filepath.Join(t.TempDir(), "missing"), false)
	var invalid *cjverr.ComponentLinkInvalidPathError
	require.ErrorAs(t, err, &invalid)

	_, err = Link(roots, Stdx, src, false)
	require.NoError(t, err)
	assert.True(t, IsInstalled(roots.TcDir, Stdx))
	assertSymlinkTo(t, filepath.Join(roots.StdxDir, "dynamic"), filepath.Join(src, "dynamic"))

	intents, err := InstalledIntents(roots)
	require.NoError(t, err)
	require.Equal(t, []Intent{{Name: Stdx, Source: filepath.Clean(src)}}, intents)

	// Force link replaces previous link
	src2 := makeStdxSource(t, "libbar")
	_, err = Link(roots, Stdx, src2, true)
	require.NoError(t, err)
	assertSymlinkTo(t, filepath.Join(roots.StdxDir, "dynamic"), filepath.Join(src2, "dynamic"))

	// Remove deletes link without touching user source
	require.NoError(t, Remove(roots, Stdx))
	assert.False(t, IsInstalled(roots.TcDir, Stdx))
	assert.FileExists(t, filepath.Join(src2, "dynamic", "libbar"))
}

func TestSiblingStagingPreservesLiveComponentOnFailure(t *testing.T) {
	// 1. Obstruction inside archive merge leaves live files untouched
	roots := linkRoots(t)
	docsRoot := filepath.Join(roots.DocsDir, "main")
	require.NoError(t, os.MkdirAll(docsRoot, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(docsRoot, "a.txt"), []byte("original untracked"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(docsRoot, "z"), []byte("obstruction"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(docsRoot, "old.txt"), []byte("old docs"), 0o644))
	require.NoError(t, WriteManifest(roots.TcDir, Docs, []string{"old.txt"}))

	archive := buildZip(t, t.TempDir(), "docs.zip", map[string]string{
		"a.txt":      "new docs",
		"z/page.txt": "new docs",
	})
	require.Error(t, InstallFromArchive(context.Background(), roots, Docs, archive, true))

	data, err := os.ReadFile(filepath.Join(docsRoot, "a.txt"))
	require.NoError(t, err)
	assert.Equal(t, "original untracked", string(data))
	data, err = os.ReadFile(filepath.Join(docsRoot, "old.txt"))
	require.NoError(t, err)
	assert.Equal(t, "old docs", string(data))

	// 2. Broken components index fails in staging before touching live links
	stdxRoots := linkRoots(t)
	oldSrc := makeStdxSource(t, "old-lib")
	newSrc := makeStdxSource(t, "new-lib")
	_, err = Link(stdxRoots, Stdx, oldSrc, false)
	require.NoError(t, err)

	index := metaPath(stdxRoots.TcDir, componentsFile)
	require.NoError(t, os.Remove(index))
	require.NoError(t, os.Mkdir(index, 0o755))

	_, err = Link(stdxRoots, Stdx, newSrc, true)
	require.Error(t, err)
	assertSymlinkTo(t, filepath.Join(stdxRoots.StdxDir, "dynamic"), filepath.Join(oldSrc, "dynamic"))

	// 3. Untracked symlink inside component root is rejected before mutation
	untrackedRoots := linkRoots(t)
	user := makeStdxSource(t, "user-owned")
	require.NoError(t, fsops.SymlinkOrJunction(filepath.Join(user, "dynamic"), filepath.Join(untrackedRoots.StdxDir, "dynamic")))
	stdxZip := buildZip(t, t.TempDir(), "stdx.zip", map[string]string{"stdx/dynamic/new": "new"})
	err = InstallFromArchive(context.Background(), untrackedRoots, Stdx, stdxZip, false)
	require.ErrorContains(t, err, "would traverse untracked symlink")
	assert.NoFileExists(t, filepath.Join(user, "dynamic", "new"))
}

func TestDanglingLinkedStdxReplacementAndReadOnlyFileRemoval(t *testing.T) {
	roots := linkRoots(t)
	oldSrc := makeStdxSource(t, "old-lib")
	_, err := Link(roots, Stdx, oldSrc, false)
	require.NoError(t, err)

	// Delete the external linked source, leaving dangling junctions/symlinks.
	require.NoError(t, os.RemoveAll(oldSrc))

	// Force re-linking to a new source must succeed cleanly.
	newSrc := makeStdxSource(t, "new-lib")
	_, err = Link(roots, Stdx, newSrc, true)
	require.NoError(t, err)
	assertSymlinkTo(t, filepath.Join(roots.StdxDir, "dynamic"), filepath.Join(newSrc, "dynamic"))

	// Delete newSrc too and replace dangling links with an extracted archive containing read-only files.
	require.NoError(t, os.RemoveAll(newSrc))
	stdxZip := buildZip(t, t.TempDir(), "stdx.zip", map[string]string{
		"stdx/dynamic/libstdx.so": "dyn",
		"stdx/static/libstdx.a":   "stat",
	})
	require.NoError(t, InstallFromArchive(context.Background(), roots, Stdx, stdxZip, true))

	roFile := filepath.Join(roots.StdxDir, "dynamic", "libstdx.so")
	require.NoError(t, os.Chmod(roFile, 0o444))
	require.NoError(t, Remove(roots, Stdx))
	assert.False(t, IsInstalled(roots.TcDir, Stdx))
	assert.NoFileExists(t, roFile)
}
