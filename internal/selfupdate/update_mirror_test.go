//go:build mirror

package selfupdate

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestUpdateGitCodeReturnsFetchError(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	_, err := Update(ctx, "https://gitcode.com/Zxilly/cjv/releases", "1.0.0", nil)

	require.Error(t, err)
}

func TestCheckFetchesMetadataWithoutInstallingMirror(t *testing.T) {
	releaseURL := serveUpdateRelease(t, "v2.0.0", nil, "")
	result, err := Check(t.Context(), releaseURL, "1.0.0")
	require.NoError(t, err)
	assert.Equal(t, StatusAvailable, result.Status)
	assert.Equal(t, "2.0.0", result.Version)
}

func updateTestBinaryName() string { return mirrorBinaryName }

func serveUpdateRelease(t *testing.T, tag string, archive []byte, digest string) string {
	t.Helper()
	assetName := releaseAssetName(updateTestBinaryName(), runtime.GOOS, runtime.GOARCH)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/owner/repo/releases/latest":
			http.Redirect(w, r, "/owner/repo/releases/tag/"+tag, http.StatusFound)
		case "/owner/repo/releases/download/" + tag + "/" + assetName:
			_, _ = w.Write(archive)
		case "/owner/repo/releases/download/" + tag + "/checksums.txt":
			_, _ = fmt.Fprintf(w, "%s  %s\n", digest, assetName)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	return server.URL + "/owner/repo/releases"
}

func TestMirrorAssetName(t *testing.T) {
	assert.Equal(t, "cjv-mirror_linux_amd64.tar.gz", mirrorAssetName("linux", "amd64"))
	assert.Equal(t, "cjv-mirror_darwin_arm64.tar.gz", mirrorAssetName("darwin", "arm64"))
	assert.Equal(t, "cjv-mirror_windows_amd64.zip", mirrorAssetName("windows", "amd64"))
}

func TestGitCodeReleasesBase(t *testing.T) {
	base, err := gitCodeReleasesBase("https://gitcode.com/Zxilly/cjv/releases")
	require.NoError(t, err)
	assert.Equal(t, "https://gitcode.com/Zxilly/cjv/releases", base)

	base, err = gitCodeReleasesBase("https://gitcode.com/Zxilly/cjv")
	require.NoError(t, err)
	assert.Equal(t, "https://gitcode.com/Zxilly/cjv/releases", base)

	_, err = gitCodeReleasesBase("https://gitcode.com/owner-only")
	require.Error(t, err)
}

func TestTagFromReleaseURL(t *testing.T) {
	assert.Equal(t, "v1.2.3", tagFromReleaseURL("https://gitcode.com/Zxilly/cjv/releases/tag/v1.2.3"))
	assert.Equal(t, "v1.2.3", tagFromReleaseURL("https://gitcode.com/Zxilly/cjv/releases/tag/v1.2.3/"))
	assert.Equal(t, "v0.1.0-rc1", tagFromReleaseURL("/Zxilly/cjv/releases/tag/v0.1.0-rc1?foo=bar"))
	assert.Equal(t, "", tagFromReleaseURL("https://gitcode.com/Zxilly/cjv/releases/latest"))
	assert.Equal(t, "", tagFromReleaseURL("not a url://"))
}

func TestFetchGitCodeLatestTagFollowsRedirect(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/releases/latest") {
			http.Redirect(w, r, "/Zxilly/cjv/releases/tag/v9.8.7", http.StatusFound)
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	tag, err := fetchGitCodeLatestTag(context.Background(), srv.URL+"/Zxilly/cjv/releases/latest")
	require.NoError(t, err)
	assert.Equal(t, "v9.8.7", tag)
}

func TestFetchGitCodeLatestTagErrorsWithoutRedirect(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	_, err := fetchGitCodeLatestTag(context.Background(), srv.URL+"/x/cjv/releases/latest")
	require.Error(t, err)
}
