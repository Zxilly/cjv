package dist

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Zxilly/cjv/internal/cjverr"
	"github.com/Zxilly/cjv/internal/config"
	"github.com/Zxilly/cjv/internal/config/configtest"
	"github.com/Zxilly/cjv/internal/toolchain"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const sourceTestSHA256 = "0000000000000000000000000000000000000000000000000000000000000000"

func sourceTestManifest(sdkURL string) string {
	return fmt.Sprintf(`{
  "channels": {
    "lts": {
      "latest": "1.0.0",
      "versions": {
        "1.0.0": {
          "linux-x64": {
            "name": "cangjie-sdk-linux-x64-1.0.0.tar.gz",
            "sha256": %q,
            "url": %q
          }
        }
      }
    },
    "sts": {
      "latest": "1.1.0",
      "versions": {
        "1.1.0": {
          "linux-x64": {
            "name": "cangjie-sdk-linux-x64-1.1.0.tar.gz",
            "sha256": %q,
            "url": "sdk/cangjie-sdk-linux-x64-1.1.0.tar.gz"
          }
        }
      }
    }
  }
}`, sourceTestSHA256, sdkURL, sourceTestSHA256)
}

func sourceTestManifestWithNightly(nightlySHA string) string {
	return fmt.Sprintf(`{
  "channels": {
    "lts": {"latest":"1.0.0","versions":{"1.0.0":{"linux-x64":{"name":"lts.tar.gz","sha256":%q,"url":"sdk/lts.tar.gz"}}}},
    "sts": {"latest":"1.1.0","versions":{"1.1.0":{"linux-x64":{"name":"sts.tar.gz","sha256":%q,"url":"sdk/sts.tar.gz"}}}},
    "nightly": {
      "latest":"1.2.0-alpha.20260822010101",
      "versions": {
        "1.2.0-alpha.20260822010101": {
          "linux-x64": {
            "name":"nightly.tar.gz",
            "sha256":%q,
            "url":"nightly/nightly.tar.gz"
          }
        }
      },
      "components": {
        "1.2.0-alpha.20260822010101": {
          "docs": {
            "name":"docs.tar.gz",
            "sha256":%q,
            "url":"nightly/docs.tar.gz"
          }
        }
      }
    }
  }
}`, sourceTestSHA256, sourceTestSHA256, nightlySHA, sourceTestSHA256)
}

func sourceTestNightlyChannel(nightlySHA string) string {
	return fmt.Sprintf(`{
  "latest":"1.2.0-alpha.20260822010101",
  "versions": {
    "1.2.0-alpha.20260822010101": {
      "linux-x64": {
        "name":"nightly.tar.gz",
        "sha256":%q,
        "url":"nightly/nightly.tar.gz"
      }
    }
  },
  "components": {
    "1.2.0-alpha.20260822010101": {
      "docs": {
        "name":"docs.tar.gz",
        "sha256":%q,
        "url":"nightly/docs.tar.gz"
      }
    }
  }
}`, nightlySHA, sourceTestSHA256)
}

func TestSourceDistServerResolvesManifestAndArtifactURLs(t *testing.T) {
	var requestedPath string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requestedPath = r.URL.Path
		_, _ = w.Write([]byte(sourceTestManifest("sdk/cangjie-sdk-linux-x64-1.0.0.tar.gz")))
	}))
	defer server.Close()

	settings := config.DefaultSettings()
	settings.DistServer = server.URL + "/corp/cjv/"
	source, err := NewSource(&settings)
	require.NoError(t, err)
	manifest, err := source.Manifest(context.Background())
	require.NoError(t, err)
	assert.Equal(t, "/corp/cjv/versions.json", requestedPath)

	info, err := manifest.GetDownloadInfo(toolchain.LTS, "1.0.0", "linux-x64")
	require.NoError(t, err)
	assert.Equal(t, server.URL+"/corp/cjv/sdk/cangjie-sdk-linux-x64-1.0.0.tar.gz", info.URL)
}

func TestSourcePreservesAbsoluteArtifactURL(t *testing.T) {
	const artifactURL = "https://downloads.example.com/cangjie-sdk.tar.gz"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(sourceTestManifest(artifactURL)))
	}))
	defer server.Close()

	settings := config.DefaultSettings()
	settings.DistServer = server.URL + "/corp/cjv"
	source, err := NewSource(&settings)
	require.NoError(t, err)
	manifest, err := source.Manifest(context.Background())
	require.NoError(t, err)
	info, err := manifest.GetDownloadInfo(toolchain.LTS, "1.0.0", "linux-x64")
	require.NoError(t, err)
	assert.Equal(t, artifactURL, info.URL)
}

func TestSourceUsesConfiguredManifestURL(t *testing.T) {
	settings := config.DefaultSettings()
	settings.ManifestURL = "https://manifest.example.com/custom.json"
	source, err := NewSource(&settings)
	require.NoError(t, err)
	assert.Equal(t, settings.ManifestURL, source.manifestURL)
}

func TestSourceResolvesNightlyFromManifest(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(sourceTestManifestWithNightly(sourceTestSHA256)))
	}))
	defer server.Close()

	settings := config.DefaultSettings()
	settings.DistServer = server.URL + "/corp/cjv"
	source, err := NewSource(&settings)
	require.NoError(t, err)

	release, err := source.ResolveToolchain(context.Background(), toolchain.Nightly, "", "linux-x64")
	require.NoError(t, err)
	assert.Equal(t, "1.2.0-alpha.20260822010101", release.Version)
	assert.Equal(t, server.URL+"/corp/cjv/nightly/nightly.tar.gz", release.Download.URL)
}

func TestSourceResolvesNightlyFromSeparateManifest(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/corp/cjv/versions.json":
			_, _ = w.Write([]byte(sourceTestManifest("sdk/lts.tar.gz")))
		case "/corp/cjv/nightly.json":
			_, _ = w.Write([]byte(sourceTestNightlyChannel(sourceTestSHA256)))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	settings := config.DefaultSettings()
	settings.DistServer = server.URL + "/corp/cjv"
	source, err := NewSource(&settings)
	require.NoError(t, err)

	release, err := source.ResolveToolchain(context.Background(), toolchain.Nightly, "", "linux-x64")
	require.NoError(t, err)
	assert.Equal(t, "1.2.0-alpha.20260822010101", release.Version)
	assert.Equal(t, server.URL+"/corp/cjv/nightly/nightly.tar.gz", release.Download.URL)
}

func TestSourceLTSResolutionSkipsSplitManifests(t *testing.T) {
	var stableRequests, splitRequests int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/corp/cjv/versions.json":
			stableRequests++
			_, _ = w.Write([]byte(sourceTestManifest("sdk/lts.tar.gz")))
		case "/corp/cjv/nightly.json", "/corp/cjv/cjcj.json":
			splitRequests++
			http.Error(w, "split manifest should stay lazy", http.StatusInternalServerError)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	settings := config.DefaultSettings()
	settings.DistServer = server.URL + "/corp/cjv"
	source, err := NewSource(&settings)
	require.NoError(t, err)

	_, err = source.ResolveToolchain(context.Background(), toolchain.LTS, "", "linux-x64")
	require.NoError(t, err)
	assert.Equal(t, 1, stableRequests)
	assert.Zero(t, splitRequests)
}

func TestSourceNightlyFallsBackToAggregatedManifestDuringMigration(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/corp/cjv/versions.json":
			_, _ = w.Write([]byte(sourceTestManifestWithNightly(sourceTestSHA256)))
		case "/corp/cjv/nightly.json":
			http.NotFound(w, r)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	settings := config.DefaultSettings()
	settings.DistServer = server.URL + "/corp/cjv"
	source, err := NewSource(&settings)
	require.NoError(t, err)

	release, err := source.ResolveToolchain(context.Background(), toolchain.Nightly, "", "linux-x64")
	require.NoError(t, err)
	assert.Equal(t, "1.2.0-alpha.20260822010101", release.Version)
}

func TestSourceResolvesNightlyChecksumSidecar(t *testing.T) {
	var sidecarRequests []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/versions.json":
			_, _ = w.Write([]byte(sourceTestManifestWithNightly("")))
		case "/nightly/nightly.tar.gz.sha256":
			sidecarRequests = append(sidecarRequests, r.URL.Path)
			_, _ = w.Write([]byte(sourceTestSHA256 + "\n"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	settings := config.DefaultSettings()
	settings.ManifestURL = server.URL + "/versions.json"
	source, err := NewSource(&settings)
	require.NoError(t, err)

	release, err := source.ResolveToolchain(context.Background(), toolchain.Nightly, "", "linux-x64")
	require.NoError(t, err)
	assert.Equal(t, []string{"/nightly/nightly.tar.gz.sha256"}, sidecarRequests)
	assert.Equal(t, sourceTestSHA256, release.Download.SHA256)
}

func TestSourceMissingNightlyReturnsManifestError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(sourceTestManifest("sdk/lts.tar.gz")))
	}))
	defer server.Close()

	settings := config.DefaultSettings()
	settings.DistServer = server.URL + "/corp/cjv"
	source, err := NewSource(&settings)
	require.NoError(t, err)

	_, err = source.ResolveToolchain(context.Background(), toolchain.Nightly, "", "linux-x64")
	require.Error(t, err)
	assert.True(t, errors.Is(err, ErrManifestChannelMissing), err)
}

func TestSourceResolvesNightlyComponentFromManifest(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(sourceTestManifestWithNightly(sourceTestSHA256)))
	}))
	defer server.Close()

	settings := config.DefaultSettings()
	settings.DistServer = server.URL + "/corp/cjv"
	source, err := NewSource(&settings)
	require.NoError(t, err)

	component, err := source.ResolveComponent(
		context.Background(),
		toolchain.Nightly,
		"1.2.0-alpha.20260822010101",
		"docs",
		"",
	)
	require.NoError(t, err)
	assert.Equal(t, "docs.tar.gz", component.Name)
	assert.Equal(t, sourceTestSHA256, component.SHA256)
	assert.Equal(t, server.URL+"/corp/cjv/nightly/docs.tar.gz", component.URL)
}

func TestSourceSelectorsUsePublishedSplitManifests(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		info := func(versions ...string) ChannelInfo {
			channel := ChannelInfo{Latest: versions[0], Versions: map[string]map[string]DownloadInfo{}}
			for _, version := range versions {
				channel.Versions[version] = map[string]DownloadInfo{"linux-x64": {Name: "sdk.zip", URL: "http://" + r.Host + "/sdk.zip", SHA256: strings.Repeat("a", 64)}}
			}
			return channel
		}
		if r.URL.Path == "/nightly.json" {
			_ = json.NewEncoder(w).Encode(info("1.3.0-alpha.20261005000000", "1.3.0-alpha.20261004001050"))
			return
		}
		var manifest Manifest
		manifest.Channels.STS = info("1.2.10", "1.2.1")
		manifest.Channels.LTS = info("1.0.0")
		_ = json.NewEncoder(w).Encode(manifest)
	}))
	defer server.Close()
	settings := config.DefaultSettings()
	settings.ManifestURL = server.URL + "/versions.json"
	source, err := NewSource(&settings)
	require.NoError(t, err)
	for _, test := range []struct {
		channel           toolchain.Channel
		selector, version string
	}{
		{toolchain.STS, "1.2", "1.2.10"},
		{toolchain.UnknownChannel, "1.2", "1.2.10"},
		{toolchain.Nightly, "2026-10-04", "1.3.0-alpha.20261004001050"},
		{toolchain.UnknownChannel, "2026-10-04", "1.3.0-alpha.20261004001050"},
		{toolchain.UnknownChannel, "1.3.0-alpha.20261004001050", "1.3.0-alpha.20261004001050"},
	} {
		resolved, err := source.ResolveToolchain(t.Context(), test.channel, test.selector, "linux-x64")
		require.NoError(t, err)
		require.Equal(t, test.version, resolved.Version)
	}
}

func TestParseSHA256(t *testing.T) {
	digest := strings.Repeat("ab", 32)
	assert.Equal(t, digest, parseSHA256(digest+"\n"))
	assert.Equal(t, digest, parseSHA256(strings.ToUpper(digest)))
	assert.Empty(t, parseSHA256("abc"))
	assert.Empty(t, parseSHA256(digest+" cangjie-sdk.zip"))
	assert.Empty(t, parseSHA256(strings.Repeat("z", 64)))
}

func TestFetchNightlySHA256(t *testing.T) {
	digest := strings.Repeat("ab", 32)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/sdk.zip.sha256":
			_, _ = w.Write([]byte(strings.ToUpper(digest) + "\n"))
		case "/missing.zip.sha256":
			http.NotFound(w, r)
		case "/invalid.zip.sha256":
			_, _ = w.Write([]byte("not-a-digest"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	got, err := FetchNightlySHA256(context.Background(), server.URL+"/sdk.zip")
	require.NoError(t, err)
	assert.Equal(t, digest, got)

	got, err = FetchNightlySHA256(context.Background(), server.URL+"/sdk.zip?rev=1&token=abc")
	require.NoError(t, err)
	assert.Equal(t, digest, got)

	got, err = FetchNightlySHA256(context.Background(), server.URL+"/missing.zip")
	require.NoError(t, err)
	assert.Empty(t, got)

	_, err = FetchNightlySHA256(context.Background(), server.URL+"/invalid.zip")
	assert.Error(t, err)

	server.Close()
	_, err = FetchNightlySHA256(context.Background(), server.URL+"/network-failure.zip")
	assert.Error(t, err)
}

func TestNightlyChecksumCacheTracksPresence(t *testing.T) {
	configtest.Isolate(t, t.TempDir())
	t.Setenv("CJV_OFFLINE", "")
	digest := strings.Repeat("ab", 32)
	var present atomic.Bool
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if !present.Load() {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(strings.ToUpper(digest) + "\n"))
	}))
	defer server.Close()
	assetURL := server.URL + "/sdk.zip"
	for _, exists := range []bool{false, true, false} {
		present.Store(exists)
		expected := ""
		if exists {
			expected = digest
		}
		actual, err := FetchNightlySHA256(t.Context(), assetURL)
		require.NoError(t, err)
		require.Equal(t, expected, actual)
		before := requests.Load()
		actual, err = FetchNightlySHA256(WithOffline(t.Context(), true), assetURL)
		require.NoError(t, err)
		require.Equal(t, expected, actual)
		require.Equal(t, before, requests.Load(), "offline reads must not contact the source")
	}

	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		t.Error("offline lookup contacted another source")
		_, _ = w.Write([]byte(digest))
	}))
	defer other.Close()
	_, err := FetchNightlySHA256(WithOffline(t.Context(), true), other.URL+"/sdk.zip")
	require.ErrorIs(t, err, os.ErrNotExist)
}

func TestNightlyChecksumFailuresPreserveCachedState(t *testing.T) {
	for _, initiallyPresent := range []bool{false, true} {
		name := "missing"
		if initiallyPresent {
			name = "present"
		}
		t.Run(name, func(t *testing.T) {
			configtest.Isolate(t, t.TempDir())
			t.Setenv("CJV_OFFLINE", "")
			t.Setenv(config.EnvMaxRetries, "0")
			type response struct {
				status int
				body   string
			}
			expected := ""
			initial := response{status: http.StatusNotFound}
			if initiallyPresent {
				expected = strings.Repeat("ab", 32)
				initial = response{status: http.StatusOK, body: expected}
			}
			var current atomic.Value
			current.Store(initial)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				result := current.Load().(response)
				w.WriteHeader(result.status)
				_, _ = w.Write([]byte(result.body))
			}))
			defer server.Close()
			assetURL := server.URL + "/sdk.zip"
			_, err := FetchNightlySHA256(t.Context(), assetURL)
			require.NoError(t, err)
			for _, invalid := range []response{
				{status: http.StatusServiceUnavailable},
				{status: http.StatusForbidden},
				{status: http.StatusOK},
				{status: http.StatusOK, body: "not-a-digest"},
				{status: http.StatusOK, body: `{"status_code":404}`},
			} {
				current.Store(invalid)
				_, err := FetchNightlySHA256(t.Context(), assetURL)
				require.Error(t, err)
				actual, err := FetchNightlySHA256(WithOffline(t.Context(), true), assetURL)
				require.NoError(t, err)
				require.Equal(t, expected, actual)
			}
			server.Close()
			_, err = FetchNightlySHA256(t.Context(), assetURL)
			require.Error(t, err)
			actual, err := FetchNightlySHA256(WithOffline(t.Context(), true), assetURL)
			require.NoError(t, err)
			require.Equal(t, expected, actual)
		})
	}
}

func TestReadOnlyNightlyChecksumDoesNotPublishMissingState(t *testing.T) {
	configtest.Isolate(t, t.TempDir())
	t.Setenv("CJV_OFFLINE", "")
	var missing atomic.Bool
	missing.Store(true)
	digest := strings.Repeat("ab", 32)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if missing.Load() {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(digest))
	}))
	defer server.Close()
	assetURL := server.URL + "/sdk.zip"
	actual, err := FetchNightlySHA256(WithCacheReadOnly(t.Context()), assetURL)
	require.NoError(t, err)
	require.Empty(t, actual)
	directory, err := CacheDirectory()
	require.NoError(t, err)
	require.NoDirExists(t, directory)
	_, err = FetchNightlySHA256(WithOffline(t.Context(), true), assetURL)
	require.ErrorIs(t, err, os.ErrNotExist)

	missing.Store(false)
	_, err = FetchNightlySHA256(t.Context(), assetURL)
	require.NoError(t, err)
	missing.Store(true)
	actual, err = FetchNightlySHA256(WithCacheReadOnly(t.Context()), assetURL)
	require.NoError(t, err)
	require.Empty(t, actual)
	actual, err = FetchNightlySHA256(WithOffline(t.Context(), true), assetURL)
	require.NoError(t, err)
	require.Equal(t, digest, actual)
}

func TestSourceCJCJSplitFallbackSelectorAndBareIsolation(t *testing.T) {
	cjcjJSON := fmt.Sprintf(`{
  "latest": "0.0.1",
  "versions": {
    "0.0.1": {"linux-x64": {"name": "cjcj-0.0.1.tar.gz", "sha256": %q, "url": "cjcj/0.0.1.tar.gz"}},
    "0.0.2": {
      "linux-x64": {"name": "cjcj-0.0.2.tar.gz", "sha256": %q, "url": "cjcj/0.0.2.tar.gz"},
      "linux-x64-wasm": {"name": "cjcj-0.0.2-wasm.tar.gz", "sha256": %q, "url": "cjcj/0.0.2-wasm.tar.gz"}
    },
    "0.0.3": {"linux-x64": {"name": "cjcj-0.0.3.tar.gz", "sha256": %q, "url": "cjcj/0.0.3.tar.gz"}}
  },
  "components": {
    "0.0.2": {
      "stdx": {
        "linux-x64": {"name": "stdx-linux.zip", "sha256": %q, "url": "cjcj/stdx-linux.zip"},
        "wasm32-wasi": {"name": "stdx-wasm.zip", "sha256": %q, "url": "cjcj/stdx-wasm.zip"}
      }
    }
  }
}`, sourceTestSHA256, sourceTestSHA256, sourceTestSHA256, sourceTestSHA256, sourceTestSHA256, sourceTestSHA256)

	t.Run("split cjcj.json", func(t *testing.T) {
		var versionsRequests int
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/corp/cjv/cjcj.json":
				_, _ = w.Write([]byte(cjcjJSON))
			case "/corp/cjv/versions.json":
				versionsRequests++
				_, _ = w.Write([]byte(sourceTestManifest("sdk/lts.tar.gz")))
			default:
				http.NotFound(w, r)
			}
		}))
		defer server.Close()

		settings := config.DefaultSettings()
		settings.DistServer = server.URL + "/corp/cjv"
		source, err := NewSource(&settings)
		require.NoError(t, err)

		// Channel-only resolves latest surviving >= 0.0.2 without fetching versions.json.
		latestRel, err := source.ResolveToolchain(t.Context(), toolchain.CJCJ, "", "linux-x64")
		require.NoError(t, err)
		assert.Equal(t, toolchain.CJCJ, latestRel.Channel)
		assert.Equal(t, "0.0.3", latestRel.Version)
		assert.Equal(t, server.URL+"/corp/cjv/cjcj/0.0.3.tar.gz", latestRel.Download.URL)
		assert.Zero(t, versionsRequests)

		// Minor selector cjcj-0.0 resolves latest 0.0.x >= 0.0.2.
		minorRel, err := source.ResolveToolchain(t.Context(), toolchain.CJCJ, "0.0", "linux-x64")
		require.NoError(t, err)
		assert.Equal(t, "0.0.3", minorRel.Version)

		// AvailableTargets reports cross targets for concrete cjcj version.
		targets, err := source.AvailableTargets(t.Context(), toolchain.CJCJ, "0.0.2", "linux-x64")
		require.NoError(t, err)
		assert.Equal(t, []string{"wasm"}, targets)

		// Component stdx resolves for both host and wasm32-wasi.
		wasmStdx, err := source.ResolveComponent(t.Context(), toolchain.CJCJ, "0.0.2", "stdx", "wasm32-wasi")
		require.NoError(t, err)
		assert.Equal(t, server.URL+"/corp/cjv/cjcj/stdx-wasm.zip", wasmStdx.URL)

		// Reject < 0.0.2 with UnsupportedChannelVersionError.
		_, err = source.ResolveToolchain(t.Context(), toolchain.CJCJ, "0.0.1", "linux-x64")
		var unsupported *cjverr.UnsupportedChannelVersionError
		require.ErrorAs(t, err, &unsupported)
		assert.Equal(t, cjverr.ErrorCodeUnsupportedChannelVersion, unsupported.Code())

		// Strict bare-version and bare-selector isolation: 0.0.2 and 0.0 must NOT resolve cjcj.
		_, err = source.ResolveToolchain(t.Context(), toolchain.UnknownChannel, "0.0.2", "linux-x64")
		var notFound *cjverr.VersionNotFoundError
		require.ErrorAs(t, err, &notFound)

		_, err = source.ResolveToolchain(t.Context(), toolchain.UnknownChannel, "0.0", "linux-x64")
		require.ErrorAs(t, err, &notFound)
	})

	t.Run("aggregated versions.json fallback", func(t *testing.T) {
		aggregated := fmt.Sprintf(`{
  "channels": {
    "lts": {"latest":"1.0.0","versions":{"1.0.0":{"linux-x64":{"name":"lts.tar.gz","sha256":%q,"url":"sdk/lts.tar.gz"}}}},
    "sts": {"latest":"1.1.0","versions":{"1.1.0":{"linux-x64":{"name":"sts.tar.gz","sha256":%q,"url":"sdk/sts.tar.gz"}}}},
    "cjcj": %s
  }
}`, sourceTestSHA256, sourceTestSHA256, cjcjJSON)

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/corp/cjv/versions.json" {
				_, _ = w.Write([]byte(aggregated))
				return
			}
			http.NotFound(w, r)
		}))
		defer server.Close()

		settings := config.DefaultSettings()
		settings.DistServer = server.URL + "/corp/cjv"
		source, err := NewSource(&settings)
		require.NoError(t, err)

		rel, err := source.ResolveToolchain(t.Context(), toolchain.CJCJ, "0.0.2", "linux-x64")
		require.NoError(t, err)
		assert.Equal(t, "0.0.2", rel.Version)
		assert.Equal(t, server.URL+"/corp/cjv/cjcj/0.0.2.tar.gz", rel.Download.URL)
	})

	t.Run("declared latest wins over newer prerelease and below-floor split falls back", func(t *testing.T) {
		cjcjWithPre := fmt.Sprintf(`{
  "latest": "0.0.2",
  "versions": {
    "0.0.2": {
      "linux-x64": {"name": "cjcj-0.0.2.tar.gz", "sha256": %q, "url": "cjcj/0.0.2.tar.gz"}
    },
    "0.0.3-alpha.1": {
      "linux-x64": {"name": "cjcj-0.0.3-alpha.1.tar.gz", "sha256": %q, "url": "cjcj/0.0.3-alpha.1.tar.gz"},
      "darwin-arm64": {"name": "cjcj-0.0.3-alpha.1-mac.tar.gz", "sha256": %q, "url": "cjcj/0.0.3-alpha.1-mac.tar.gz"}
    },
    "0.0.2-patch": {}
  }
}`, sourceTestSHA256, sourceTestSHA256, sourceTestSHA256)
		// Replace empty 0.0.2-patch with a valid older stable darwin-arm64 entry to test platform gap stable preference.
		cjcjWithGap := strings.Replace(cjcjWithPre, `"0.0.2-patch": {}`, fmt.Sprintf(`"0.0.2-rc.1": {"darwin-arm64": {"name": "rc.tar.gz", "sha256": %q, "url": "cjcj/rc.tar.gz"}}`, sourceTestSHA256), 1)

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/corp/cjv/cjcj.json":
				_, _ = w.Write([]byte(cjcjWithGap))
			case "/corp/cjv/versions.json":
				_, _ = w.Write([]byte(sourceTestManifest("sdk/lts.tar.gz")))
			default:
				http.NotFound(w, r)
			}
		}))
		defer server.Close()

		settings := config.DefaultSettings()
		settings.DistServer = server.URL + "/corp/cjv"
		source, err := NewSource(&settings)
		require.NoError(t, err)

		rel, err := source.ResolveToolchain(t.Context(), toolchain.CJCJ, "", "linux-x64")
		require.NoError(t, err)
		assert.Equal(t, "0.0.2", rel.Version)

		// Below-floor split cjcj.json falls back to versions.json and reports ErrManifestChannelMissing when absent there too.
		belowFloorServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/corp/cjv/cjcj.json":
				_, _ = fmt.Fprintf(w, `{"latest":"0.0.1","versions":{"0.0.1":{"linux-x64":{"name":"old.tar.gz","sha256":%q,"url":"cjcj/old.tar.gz"}}}}`, sourceTestSHA256)
			case "/corp/cjv/versions.json":
				_, _ = w.Write([]byte(sourceTestManifest("sdk/lts.tar.gz")))
			default:
				http.NotFound(w, r)
			}
		}))
		defer belowFloorServer.Close()

		settings2 := config.DefaultSettings()
		settings2.DistServer = belowFloorServer.URL + "/corp/cjv"
		source2, err := NewSource(&settings2)
		require.NoError(t, err)
		_, _, err = source2.ChannelVersions(t.Context(), toolchain.CJCJ, "linux-x64")
		require.ErrorIs(t, err, ErrManifestChannelMissing)
	})
}
