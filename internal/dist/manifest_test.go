package dist

import (
	"os"
	"strings"
	"testing"

	"github.com/Zxilly/cjv/internal/cjverr"
	"github.com/Zxilly/cjv/internal/toolchain"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseManifest(t *testing.T) {
	data, err := os.ReadFile("testdata/sdk-versions.json")
	require.NoError(t, err)

	m, err := ParseManifest(data)
	require.NoError(t, err)

	assert.NotEmpty(t, m.Channels.LTS.Latest)
	assert.NotEmpty(t, m.Channels.LTS.Versions)
	assert.NotEmpty(t, m.Channels.STS.Latest)
	assert.NotEmpty(t, m.Channels.STS.Versions)
	assert.False(t, m.HasChannel(toolchain.Nightly))

	v, ok := m.Channels.LTS.Versions[m.Channels.LTS.Latest]
	require.True(t, ok)
	assert.NotEmpty(t, v)
}

func TestParseManifestWithNightlyChannel(t *testing.T) {
	validHash := strings.Repeat("ab", 32)
	const nightlyVersion = "1.2.0-alpha.20260822010101"
	json := `{
  "channels": {
    "lts": {"latest":"1.0.0","versions":{"1.0.0":{"linux-x64":{"name":"lts.tar.gz","sha256":"` + validHash + `","url":"sdk/lts.tar.gz"}}}},
    "sts": {"latest":"1.1.0","versions":{"1.1.0":{"linux-x64":{"name":"sts.tar.gz","sha256":"` + validHash + `","url":"sdk/sts.tar.gz"}}}},
    "nightly": {
      "latest": "` + nightlyVersion + `",
      "versions": {
        "` + nightlyVersion + `": {
          "linux-x64": {
            "name": "nightly.tar.gz",
            "sha256": "` + validHash + `",
            "url": "nightly/nightly.tar.gz"
          }
        }
      },
      "components": {
        "` + nightlyVersion + `": {
          "docs": {
            "name": "docs.tar.gz",
            "url": "nightly/docs.tar.gz",
            "sha256": "` + validHash + `"
          }
        }
      }
    }
  }
}`

	m, err := ParseManifest([]byte(json))
	require.NoError(t, err)
	assert.True(t, m.HasChannel(toolchain.Nightly))
	latest, err := m.GetLatestVersion(toolchain.Nightly)
	require.NoError(t, err)
	assert.Equal(t, nightlyVersion, latest)
	info, err := m.GetDownloadInfo(toolchain.Nightly, nightlyVersion, "linux-x64")
	require.NoError(t, err)
	assert.Equal(t, "nightly/nightly.tar.gz", info.URL)
	docs, err := m.ComponentDownload(toolchain.Nightly, nightlyVersion, "docs", "")
	require.NoError(t, err)
	assert.Equal(t, validHash, docs.SHA256)
}

func TestParseManifestAllowsNightlySDKWithoutPublishedChecksum(t *testing.T) {
	validHash := strings.Repeat("ab", 32)
	json := `{
  "channels": {
    "lts": {"latest":"1.0.0","versions":{"1.0.0":{"linux-x64":{"name":"lts.tar.gz","sha256":"` + validHash + `","url":"https://example/lts"}}}},
    "sts": {"latest":"1.1.0","versions":{"1.1.0":{"linux-x64":{"name":"sts.tar.gz","sha256":"` + validHash + `","url":"https://example/sts"}}}},
    "nightly": {"latest":"1.2.0-alpha.1","versions":{"1.2.0-alpha.1":{"linux-x64":{"name":"nightly.tar.gz","sha256":"","url":"https://example/nightly"}}}}
  }
}`

	manifest, err := ParseManifest([]byte(json))
	require.NoError(t, err)
	info, err := manifest.GetDownloadInfo(toolchain.Nightly, "1.2.0-alpha.1", "linux-x64")
	require.NoError(t, err)
	assert.Empty(t, info.SHA256)
}

func TestFilterMinVersion(t *testing.T) {
	validHash := strings.Repeat("ab", 32)
	dl := map[string]DownloadInfo{"linux-x64": {Name: "sdk.tar.gz", SHA256: validHash, URL: "https://example/sdk.tar.gz"}}

	info := ChannelInfo{
		Latest: "0.0.1",
		Versions: map[string]map[string]DownloadInfo{
			"0.0.1":         dl,
			"0.0.2-alpha.1": dl,
			"0.0.2":         dl,
			"0.0.3":         dl,
		},
		Components: map[string]ComponentSet{
			"0.0.1": {Stdx: map[string]ComponentInfo{"linux-x64": {Name: "stdx", URL: "https://example/stdx-0.0.1"}}},
			"0.0.2": {Stdx: map[string]ComponentInfo{"linux-x64": {Name: "stdx", URL: "https://example/stdx-0.0.2"}}},
		},
	}

	filterMinVersion(&info, "0.0.2")

	assert.Equal(t, "0.0.3", info.Latest)
	assert.NotContains(t, info.Versions, "0.0.1")
	assert.NotContains(t, info.Versions, "0.0.2-alpha.1")
	assert.Contains(t, info.Versions, "0.0.2")
	assert.Contains(t, info.Versions, "0.0.3")
	assert.NotContains(t, info.Components, "0.0.1")
	assert.Contains(t, info.Components, "0.0.2")

	onlyOld := ChannelInfo{
		Latest:   "0.0.1",
		Versions: map[string]map[string]DownloadInfo{"0.0.1": dl},
	}
	filterMinVersion(&onlyOld, "0.0.2")
	assert.Empty(t, onlyOld.Latest)
	assert.Empty(t, onlyOld.Versions)
	assert.Error(t, validateChannel(toolchain.STS, onlyOld))

	prereleaseMix := ChannelInfo{
		Latest: "0.0.1",
		Versions: map[string]map[string]DownloadInfo{
			"0.0.1":         dl,
			"0.0.2":         dl,
			"0.0.3-alpha.1": dl,
		},
	}
	filterMinVersion(&prereleaseMix, "0.0.2")
	assert.Equal(t, "0.0.2", prereleaseMix.Latest)

	missingDeclaredLatest := ChannelInfo{
		Latest:   "0.0.9",
		Versions: map[string]map[string]DownloadInfo{"0.0.2": dl},
	}
	filterMinVersion(&missingDeclaredLatest, "0.0.2")
	assert.Equal(t, "0.0.9", missingDeclaredLatest.Latest)
	assert.ErrorContains(t, validateChannel(toolchain.CJCJ, missingDeclaredLatest), "missing from versions")
}

func TestSortVersionsDescDeterministicBuildMetadataTieBreak(t *testing.T) {
	versions := []string{"1.0.0+build1", "1.0.0+build3", "1.0.0+build2"}
	sortVersionsDesc(versions)
	assert.Equal(t, []string{"1.0.0+build3", "1.0.0+build2", "1.0.0+build1"}, versions)
}

func TestManifestGetDownloadInfo(t *testing.T) {
	m := loadFixtureManifest(t)
	info, err := m.GetDownloadInfo(toolchain.LTS, m.Channels.LTS.Latest, "win32-x64")
	require.NoError(t, err)
	assert.NotEmpty(t, info.URL)
	assert.NotEmpty(t, info.SHA256)
	assert.NotEmpty(t, info.Name)

	_, err = m.GetDownloadInfo(toolchain.LTS, "99.99.99", "win32-x64")
	assert.Error(t, err)

	_, err = m.GetDownloadInfo(toolchain.LTS, m.Channels.LTS.Latest, "unsupported-platform")
	assert.Error(t, err)
}

func TestManifestFindVersionChannel(t *testing.T) {
	m := loadFixtureManifest(t)

	ch, err := m.FindVersionChannel(m.Channels.LTS.Latest)
	require.NoError(t, err)
	assert.Equal(t, toolchain.LTS, ch)

	ch, err = m.FindVersionChannel("1.1.0-beta.23")
	require.NoError(t, err)
	assert.Equal(t, toolchain.STS, ch)

	_, err = m.FindVersionChannel("99.99.99")
	assert.Error(t, err)
}

func TestGetLatestVersion(t *testing.T) {
	m := loadFixtureManifest(t)

	ltsLatest, err := m.GetLatestVersion(toolchain.LTS)
	require.NoError(t, err)
	assert.Equal(t, "1.0.5", ltsLatest)

	stsLatest, err := m.GetLatestVersion(toolchain.STS)
	require.NoError(t, err)
	assert.Equal(t, "1.1.0-beta.23", stsLatest)

	_, err = m.GetLatestVersion(toolchain.Nightly)
	assert.Error(t, err)
}

func TestParseManifestInvalidCases(t *testing.T) {
	_, err := ParseManifest([]byte("not json"))
	assert.Error(t, err)

	validHash := strings.Repeat("ab", 32)
	_, err = ParseManifest([]byte(`{
		"channels": {
			"lts": {"latest": "9.9.9", "versions": {"1.0.0": {"win32-x64": {"name": "sdk.zip", "sha256": "` + validHash + `", "url": "https://example.com/sdk.zip"}}}},
			"sts": {"latest": "2.0.0", "versions": {"2.0.0": {"win32-x64": {"name": "sdk.zip", "sha256": "` + validHash + `", "url": "https://example.com/sdk.zip"}}}}
		}
	}`))
	require.Error(t, err)
	assert.ErrorContains(t, err, "latest version")

	_, err = ParseManifest([]byte(`{
		"channels": {
			"lts": {"latest": "1.0.0", "versions": {"1.0.0": {}}},
			"sts": {"latest": "2.0.0", "versions": {"2.0.0": {"win32-x64": {"name": "sdk.zip", "sha256": "` + validHash + `", "url": "https://example.com/sdk.zip"}}}}
		}
	}`))
	require.Error(t, err)

	_, err = ParseManifest([]byte(`{
		"channels": {
			"lts": {"latest": "1.0.5", "versions": {"1.0.5": {"win32-x64": {"name": "", "sha256": "bad", "url": ""}}}},
			"sts": {"latest": "1.1.0-beta.23", "versions": {"1.1.0-beta.23": {"win32-x64": {"name": "sdk.zip", "sha256": "` + validHash + `", "url": "https://example.com/sdk.zip"}}}}
		}
	}`))
	require.Error(t, err)
}

func TestValidateDownloadInfo(t *testing.T) {
	assert.Error(t, validateDownloadInfo("lts", "1.0.5", "win32-x64", DownloadInfo{
		Name:   "sdk.zip",
		URL:    "https://example.com/sdk.zip",
		SHA256: strings.Repeat("a", 63),
	}))
	assert.Error(t, validateDownloadInfo("lts", "1.0.5", "win32-x64", DownloadInfo{
		Name:   "sdk.zip",
		URL:    "https://example.com/sdk.zip",
		SHA256: strings.Repeat("g", 64),
	}))
	assert.NoError(t, validateDownloadInfo("lts", "1.0.5", "win32-x64", DownloadInfo{
		Name:   "sdk.zip",
		URL:    "https://example.com/sdk.zip",
		SHA256: strings.Repeat("ab", 32),
	}))
}

func loadFixtureManifest(t *testing.T) *Manifest {
	t.Helper()
	data, err := os.ReadFile("testdata/sdk-versions.json")
	require.NoError(t, err)
	m, err := ParseManifest(data)
	require.NoError(t, err)
	return m
}

func TestManifestListVersions(t *testing.T) {
	m := loadFixtureManifest(t)
	versions, err := m.ListVersions(toolchain.LTS, "")
	require.NoError(t, err)
	assert.Equal(t, []string{"1.0.5", "1.0.0"}, versions)

	versions, err = m.ListVersions(toolchain.LTS, "win32-x64")
	require.NoError(t, err)
	assert.Equal(t, []string{"1.0.5", "1.0.0"}, versions)

	versions, err = m.ListVersions(toolchain.LTS, "freebsd-amd64")
	require.NoError(t, err)
	assert.Empty(t, versions)

	_, err = m.ListVersions(toolchain.Nightly, "")
	require.Error(t, err)
}

func TestManifestListVersions_PartialPlatformMatchAndSemverOrder(t *testing.T) {
	validHash := strings.Repeat("ab", 32)
	json := `{
  "channels": {
    "lts": {
      "latest": "1.10.0",
      "versions": {
        "1.10.0": {"linux-x64": {"name":"a","sha256":"` + validHash + `","url":"http://x"}},
        "1.2.0": {
          "linux-x64": {"name":"a","sha256":"` + validHash + `","url":"http://x"},
          "linux-x64-ohos": {"name":"b","sha256":"` + validHash + `","url":"http://y"}
        },
        "1.2.0-beta.1": {"linux-x64": {"name":"a","sha256":"` + validHash + `","url":"http://x"}}
      }
    },
    "sts": {"latest":"2.0.0","versions":{"2.0.0":{"linux-x64":{"name":"a","sha256":"` + validHash + `","url":"http://x"}}}}
  }
}`
	m, err := ParseManifest([]byte(json))
	require.NoError(t, err)

	hostOnly, err := m.ListVersions(toolchain.LTS, "linux-x64")
	require.NoError(t, err)
	assert.Equal(t, []string{"1.10.0", "1.2.0", "1.2.0-beta.1"}, hostOnly)

	withTarget, err := m.ListVersions(toolchain.LTS, "linux-x64-ohos")
	require.NoError(t, err)
	assert.Equal(t, []string{"1.2.0"}, withTarget)
}

func TestManifestVersionsByTuple(t *testing.T) {
	m := loadFixtureManifest(t)
	got, err := m.VersionsByTuple(toolchain.LTS)
	require.NoError(t, err)

	expected := map[string][]string{
		"win32-x64":    {"1.0.5", "1.0.0"},
		"darwin-arm64": {"1.0.5", "1.0.0"},
		"linux-x64":    {"1.0.5", "1.0.0"},
	}
	assert.Equal(t, expected, got)

	_, err = m.VersionsByTuple(toolchain.Nightly)
	require.Error(t, err)
}

func TestComponentDownloadAndMacDarwinFallback(t *testing.T) {
	var m Manifest
	m.Channels.STS = ChannelInfo{
		Latest:   "1.1.0-beta.25",
		Versions: map[string]map[string]DownloadInfo{"1.1.0-beta.25": {"linux-x64": {Name: "sdk", SHA256: "x", URL: "u"}}},
		Components: map[string]ComponentSet{
			"1.1.0-beta.25": {
				Docs:     &ComponentInfo{Name: "docs", URL: "https://example/docs"},
				StdxDocs: &ComponentInfo{Name: "stdx-docs", URL: "https://example/stdx-docs"},
				Stdx: map[string]ComponentInfo{
					"linux-x64":    {Name: "stdx-linux", URL: "https://example/stdx/linux-x64"},
					"darwin-arm64": {Name: "stdx-darwin-arm64", URL: "https://example/stdx/darwin-arm64"},
					"mac-x64":      {Name: "stdx-mac-x64", URL: "https://example/stdx/mac-x64"},
				},
			},
		},
	}

	stdx, err := m.ComponentDownload(toolchain.STS, "1.1.0-beta.25", "stdx", "linux-x64")
	require.NoError(t, err)
	assert.Equal(t, "https://example/stdx/linux-x64", stdx.URL)

	// mac-aarch64 falls back to darwin-arm64 when published under darwin-*
	macArm, err := m.ComponentDownload(toolchain.STS, "1.1.0-beta.25", "stdx", "mac-aarch64")
	require.NoError(t, err)
	assert.Equal(t, "https://example/stdx/darwin-arm64", macArm.URL)

	// darwin-x64 falls back to mac-x64 when published under mac-*
	macX64, err := m.ComponentDownload(toolchain.STS, "1.1.0-beta.25", "stdx", "darwin-x64")
	require.NoError(t, err)
	assert.Equal(t, "https://example/stdx/mac-x64", macX64.URL)

	docs, err := m.ComponentDownload(toolchain.STS, "1.1.0-beta.25", "docs", "")
	require.NoError(t, err)
	assert.Equal(t, "https://example/docs", docs.URL)

	stdxDocs, err := m.ComponentDownload(toolchain.STS, "1.1.0-beta.25", "stdx-docs", "")
	require.NoError(t, err)
	assert.Equal(t, "https://example/stdx-docs", stdxDocs.URL)

	// Missing stdx platform preserves requested target token in error.
	_, err = m.ComponentDownload(toolchain.STS, "1.1.0-beta.25", "stdx", "mac-aarch64-missing")
	var notPub *cjverr.ComponentNotPublishedError
	require.ErrorAs(t, err, &notPub)
	assert.Equal(t, "mac-aarch64-missing", notPub.Target)

	m.Channels.STS.Components["1.1.0-beta.25"] = ComponentSet{Stdx: map[string]ComponentInfo{}}
	_, err = m.ComponentDownload(toolchain.STS, "1.1.0-beta.25", "stdx", "mac-aarch64")
	require.ErrorAs(t, err, &notPub)
	assert.Equal(t, "mac-aarch64", notPub.Target)

	_, err = m.ComponentDownload(toolchain.STS, "9.9.9", "docs", "")
	require.ErrorAs(t, err, &notPub)
}

func TestParseManifestWithComponents(t *testing.T) {
	validHash := strings.Repeat("a", 64)
	json := `{
  "channels": {
    "lts": {"latest": "1.0.0", "versions": {"1.0.0": {"win32-x64": {"name": "s", "sha256": "` + validHash + `", "url": "u"}}}},
    "sts": {
      "latest": "1.1.0",
      "versions": {"1.1.0": {"win32-x64": {"name": "s", "sha256": "` + validHash + `", "url": "u"}}},
      "components": {"1.1.0": {"docs": {"name": "d", "url": "https://example/d"}, "stdx": {"linux-x64": {"name": "x", "url": "https://example/x"}}}}
    }
  }
}`
	m, err := ParseManifest([]byte(json))
	require.NoError(t, err)
	info, err := m.ComponentDownload(toolchain.STS, "1.1.0", "stdx", "linux-x64")
	require.NoError(t, err)
	assert.Equal(t, "https://example/x", info.URL)
	assert.True(t, m.HasComponents(toolchain.STS, "1.1.0"))
	assert.False(t, m.HasComponents(toolchain.LTS, "1.0.0"))
}

func TestParseCJCJManifestFiltersBelowMinVersionAndIsolatesBareLookup(t *testing.T) {
	validHash := strings.Repeat("cd", 32)
	cjcjDoc := `{
  "latest": "0.0.1",
  "versions": {
    "0.0.1": {"linux-x64": {"name": "cjcj-0.0.1.tar.gz", "sha256": "` + validHash + `", "url": "cjcj/0.0.1.tar.gz"}},
    "0.0.2": {
      "linux-x64": {"name": "cjcj-0.0.2.tar.gz", "sha256": "` + validHash + `", "url": "cjcj/0.0.2.tar.gz"},
      "linux-x64-wasm": {"name": "cjcj-0.0.2-wasm.tar.gz", "sha256": "` + validHash + `", "url": "cjcj/0.0.2-wasm.tar.gz"}
    },
    "0.0.3": {"linux-x64": {"name": "cjcj-0.0.3.tar.gz", "sha256": "` + validHash + `", "url": "cjcj/0.0.3.tar.gz"}}
  },
  "components": {
    "0.0.1": {"stdx": {"linux-x64": {"name": "stdx-0.0.1.zip", "url": "cjcj/stdx-0.0.1.zip"}}},
    "0.0.2": {"stdx": {"linux-x64": {"name": "stdx-0.0.2.zip", "url": "cjcj/stdx-0.0.2.zip"}, "wasm32-wasi": {"name": "stdx-wasm.zip", "url": "cjcj/stdx-wasm.zip"}}}
  }
}`
	info, err := ParseChannelManifest([]byte(cjcjDoc), toolchain.CJCJ)
	require.NoError(t, err)
	assert.Equal(t, "0.0.3", info.Latest)
	assert.NotContains(t, info.Versions, "0.0.1")
	assert.NotContains(t, info.Components, "0.0.1")
	assert.Contains(t, info.Versions, "0.0.2")
	assert.Contains(t, info.Versions, "0.0.3")

	aggregated := `{
  "channels": {
    "lts": {"latest": "1.0.0", "versions": {"1.0.0": {"linux-x64": {"name": "lts.tar.gz", "sha256": "` + validHash + `", "url": "sdk/lts.tar.gz"}}}},
    "sts": {"latest": "1.1.0", "versions": {"1.1.0": {"linux-x64": {"name": "sts.tar.gz", "sha256": "` + validHash + `", "url": "sdk/sts.tar.gz"}}}},
    "cjcj": ` + cjcjDoc + `
  }
}`
	m, err := ParseManifest([]byte(aggregated))
	require.NoError(t, err)
	assert.True(t, m.HasChannel(toolchain.CJCJ))

	latest, err := m.GetLatestVersion(toolchain.CJCJ)
	require.NoError(t, err)
	assert.Equal(t, "0.0.3", latest)

	dl, err := m.GetDownloadInfo(toolchain.CJCJ, "0.0.2", "linux-x64-wasm")
	require.NoError(t, err)
	assert.Equal(t, "cjcj/0.0.2-wasm.tar.gz", dl.URL)

	_, err = m.GetDownloadInfo(toolchain.CJCJ, "0.0.1", "linux-x64")
	var unsupported *cjverr.UnsupportedChannelVersionError
	require.ErrorAs(t, err, &unsupported)
	assert.Equal(t, cjverr.ErrorCodeUnsupportedChannelVersion, unsupported.Code())
	assert.Equal(t, "cjcj", unsupported.Channel)
	assert.Equal(t, "0.0.1", unsupported.Version)
	assert.Equal(t, "0.0.2", unsupported.MinVersion)

	// ComponentDownload enforces channel.SupportsVersion and expanded stdxPlatformFallback aliases.
	_, err = m.ComponentDownload(toolchain.CJCJ, "0.0.1", "stdx", "linux-x64")
	require.ErrorAs(t, err, &unsupported)

	wasmAlias, err := m.ComponentDownload(toolchain.CJCJ, "0.0.2", "stdx", "wasm")
	require.NoError(t, err)
	assert.Equal(t, "cjcj/stdx-wasm.zip", wasmAlias.URL)

	// Below-floor-only optional cjcj drops cleanly from versions.json and returns ErrManifestChannelMissing in ParseChannelManifest.
	onlyOldCJCJ := `{
  "latest": "0.0.1",
  "versions": {
    "0.0.1": {"linux-x64": {"name": "cjcj-0.0.1.tar.gz", "sha256": "` + validHash + `", "url": "cjcj/0.0.1.tar.gz"}}
  }
}`
	_, err = ParseChannelManifest([]byte(onlyOldCJCJ), toolchain.CJCJ)
	require.ErrorIs(t, err, ErrManifestChannelMissing)

	aggOnlyOld := `{
  "channels": {
    "lts": {"latest": "1.0.0", "versions": {"1.0.0": {"linux-x64": {"name": "lts.tar.gz", "sha256": "` + validHash + `", "url": "sdk/lts.tar.gz"}}}},
    "sts": {"latest": "1.1.0", "versions": {"1.1.0": {"linux-x64": {"name": "sts.tar.gz", "sha256": "` + validHash + `", "url": "sdk/sts.tar.gz"}}}},
    "cjcj": ` + onlyOldCJCJ + `
  }
}`
	mOld, err := ParseManifest([]byte(aggOnlyOld))
	require.NoError(t, err)
	assert.False(t, mOld.HasChannel(toolchain.CJCJ))
	_, err = mOld.GetLatestVersion(toolchain.CJCJ)
	require.ErrorIs(t, err, ErrManifestChannelMissing)

	// Bare version lookup must never resolve against cjcj.
	_, err = m.FindVersionChannel("0.0.2")
	var notFound *cjverr.VersionNotFoundError
	require.ErrorAs(t, err, &notFound)
}

func TestStdxPlatformFallbackAliases(t *testing.T) {
	assert.Equal(t, "linux-arm64", stdxPlatformFallback("linux-aarch64"))
	assert.Equal(t, "linux-aarch64", stdxPlatformFallback("linux-arm64"))
	assert.Equal(t, "win32-x64", stdxPlatformFallback("windows-x64"))
	assert.Equal(t, "windows-x64", stdxPlatformFallback("win32-x64"))
	assert.Equal(t, "wasm", stdxPlatformFallback("wasm32-wasi"))
	assert.Equal(t, "wasm32-wasi", stdxPlatformFallback("wasm"))
}
