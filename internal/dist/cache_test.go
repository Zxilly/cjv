package dist

import (
	"context"
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Zxilly/cjv/internal/config"
	"github.com/Zxilly/cjv/internal/config/configtest"
	"github.com/Zxilly/cjv/internal/toolchain"
	"github.com/stretchr/testify/require"
)

func TestMetadataRetriesTransientFailureAndStopsOnNotFound(t *testing.T) {
	t.Setenv(config.EnvMaxRetries, "2")
	for _, status := range []int{503, 404} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			var requests atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if requests.Add(1) == 1 {
					w.WriteHeader(status)
					return
				}
				_, _ = w.Write([]byte("valid metadata"))
			}))
			defer server.Close()
			data, err := FetchMetadata(t.Context(), server.URL)
			if status == 404 {
				require.Error(t, err)
				require.EqualValues(t, 1, requests.Load())
				var fetchErr *ManifestFetchError
				require.ErrorAs(t, err, &fetchErr)
			} else {
				require.NoError(t, err)
				require.Equal(t, "valid metadata", string(data))
				require.EqualValues(t, 2, requests.Load())
			}
		})
	}
}

func TestReleaseRedirectRetriesAndHonorsOffline(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodHead {
			t.Errorf("expected HEAD, got %s", r.Method)
		}
		if requests.Add(1) == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Location", "/releases/tag/v1.0.0")
		w.WriteHeader(http.StatusFound)
	}))
	defer server.Close()
	location, err := FetchRedirectLocation(t.Context(), server.URL)
	require.NoError(t, err)
	require.Equal(t, "/releases/tag/v1.0.0", location)
	_, err = FetchRedirectLocation(WithOffline(t.Context(), true), server.URL)
	require.ErrorContains(t, err, "offline mode")
	require.EqualValues(t, 2, requests.Load())
}

func TestMalformedManifestPreservesUsableOfflineCopy(t *testing.T) {
	for _, broken := range []string{"broken manifest", sourceTestManifest("%"), sourceTestManifest("file:///sdk.zip")} {
		t.Run(broken[:8], func(t *testing.T) {
			configtest.Isolate(t, t.TempDir())
			var malformed atomic.Bool
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if malformed.Load() {
					_, _ = w.Write([]byte(broken))
					return
				}
				_, _ = w.Write([]byte(sourceTestManifest("sdk.tar.gz")))
			}))
			defer server.Close()
			ctx := withMetadataCache(t.Context())
			_, err := FetchManifest(ctx, server.URL)
			require.NoError(t, err)
			malformed.Store(true)
			_, err = FetchManifest(ctx, server.URL)
			require.Error(t, err)
			manifest, err := FetchManifest(WithOffline(ctx, true), server.URL)
			require.NoError(t, err)
			require.Equal(t, "1.0.0", manifest.Channels.LTS.Latest)
		})
	}
}

func TestLegacyNightlyAndChecksumRemainAvailableOffline(t *testing.T) {
	configtest.Isolate(t, t.TempDir())
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		switch r.URL.Path {
		case "/versions.json":
			_, _ = w.Write([]byte(sourceTestManifestWithNightly("")))
		case "/nightly/nightly.tar.gz.sha256":
			_, _ = w.Write([]byte(sourceTestSHA256))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	settings := config.DefaultSettings()
	settings.DistServer = server.URL
	source, err := NewSource(&settings)
	require.NoError(t, err)
	_, err = source.ResolveToolchain(t.Context(), toolchain.Nightly, "", "linux-x64")
	require.NoError(t, err)
	onlineRequests := requests.Load()
	source, err = NewSource(&settings)
	require.NoError(t, err)
	release, err := source.ResolveToolchain(WithOffline(t.Context(), true), toolchain.Nightly, "", "linux-x64")
	require.NoError(t, err)
	require.Equal(t, sourceTestSHA256, release.Download.SHA256)
	require.Equal(t, onlineRequests, requests.Load())
}

func TestReadOnlyMetadataAndCachePrune(t *testing.T) {
	configtest.Isolate(t, t.TempDir())
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("metadata")) }))
	defer server.Close()
	directory, err := CacheDirectory()
	require.NoError(t, err)
	ctx := withMetadataCache(t.Context())
	_, err = FetchMetadata(WithCacheReadOnly(ctx), server.URL)
	require.NoError(t, err)
	require.NoDirExists(t, directory)
	_, err = FetchMetadata(ctx, server.URL)
	require.NoError(t, err)
	entries, err := ListCache(directory)
	require.NoError(t, err)
	require.Len(t, entries, 1)
	removed, err := PruneCache(t.Context(), directory, time.Now().Add(-time.Hour))
	require.NoError(t, err)
	require.Zero(t, removed)
	removed, err = PruneCache(t.Context(), directory, time.Now().Add(time.Hour))
	require.NoError(t, err)
	require.Equal(t, 1, removed)
	entries, err = ListCache(directory)
	require.NoError(t, err)
	require.Empty(t, entries)
	require.FileExists(t, directory+".lock")
}

func TestOfflineMetadataUsesSourceSpecificCache(t *testing.T) {
	configtest.Isolate(t, t.TempDir())
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		_, _ = w.Write([]byte("metadata"))
	}))
	defer server.Close()
	ctx := withMetadataCache(t.Context())
	_, err := FetchMetadata(ctx, server.URL+"/a")
	require.NoError(t, err)
	data, err := FetchMetadata(WithOffline(ctx, true), server.URL+"/a")
	require.NoError(t, err)
	require.Equal(t, "metadata", string(data))
	_, err = FetchMetadata(WithOffline(ctx, true), server.URL+"/b")
	require.ErrorContains(t, err, "not cached")
	_, err = FetchMetadata(WithOffline(t.Context(), true), server.URL)
	require.ErrorContains(t, err, "offline mode")
	require.EqualValues(t, 1, requests.Load())
}

func TestPersistentArtifactSurvivesSuccessAndRejectsCorruptionOffline(t *testing.T) {
	home := t.TempDir()
	payload := []byte("verified archive")
	digest := strings.ToUpper(fmt.Sprintf("%x", sha256.Sum256(payload)))
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { requests.Add(1); _, _ = w.Write(payload) }))
	defer server.Close()
	downloads := filepath.Join(home, "downloads")
	p, err := BeginPreparation(t.Context(), downloads)
	require.NoError(t, err)
	archive, err := p.Download(t.Context(), server.URL, digest, "sdk.zip", nil)
	require.NoError(t, err)
	p.Complete()
	require.NoError(t, p.Close())
	require.NoFileExists(t, archive)
	p, err = BeginPreparation(t.Context(), downloads)
	require.NoError(t, err)
	_, err = p.Download(WithOffline(t.Context(), true), server.URL, digest, "sdk.zip", nil)
	require.NoError(t, err)
	p.Complete()
	require.NoError(t, p.Close())
	cachePath := filepath.Join(home, "cache", cacheID("artifact", server.URL, digest)+".data")
	require.NoError(t, os.WriteFile(cachePath, []byte("corrupted"), 0o600))
	p, err = BeginPreparation(t.Context(), downloads)
	require.NoError(t, err)
	defer p.Close()
	_, err = p.Download(WithOffline(t.Context(), true), server.URL, digest, "sdk.zip", nil)
	require.Error(t, err)
	require.EqualValues(t, 1, requests.Load())
}

func TestCacheListsAndCleansDamagedAndOrphanedEntries(t *testing.T) {
	directory := t.TempDir()
	payload := []byte("valid artifact")
	digest := fmt.Sprintf("%x", sha256.Sum256(payload))
	key := cacheID("artifact", "https://example.invalid/sdk.zip", digest)
	require.NoError(t, os.WriteFile(filepath.Join(directory, key+".data"), payload, 0o600))
	require.NoError(t, writeCacheRecord(t.Context(), directory, CacheEntry{Key: key, Kind: "artifact", URL: "https://example.invalid/sdk.zip", SHA256: digest, Size: int64(len(payload)), Updated: time.Now()}))
	damaged := cacheID("metadata", "https://example.invalid/broken", "")
	orphan := cacheID("metadata", "https://example.invalid/orphan", "")
	for name, content := range map[string]string{
		damaged + ".json":                  "{",
		damaged + ".data":                  "broken",
		orphan + ".data":                   "orphan",
		"." + key + ".data.partial-123456": "unfinished",
		".artifact-123456":                 "legacy temporary",
		"notes.txt":                        "user data",
		".artifact-user":                   "unrelated file",
	} {
		require.NoError(t, os.WriteFile(filepath.Join(directory, name), []byte(content), 0o600))
	}
	ownedLookingDirectory := filepath.Join(directory, strings.Repeat("f", 64)+".data")
	require.NoError(t, os.Mkdir(ownedLookingDirectory, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(ownedLookingDirectory, "keep"), []byte("keep"), 0o600))
	entries, err := ListCache(directory)
	require.NoError(t, err)
	require.Len(t, entries, 5)
	byKey := make(map[string]CacheEntry)
	for _, entry := range entries {
		byKey[entry.Key] = entry
	}
	require.Empty(t, byKey[key].Problem)
	require.Equal(t, "invalid", byKey[damaged].Kind)
	require.Contains(t, byKey[damaged].Problem, "invalid cache metadata")
	require.Equal(t, "orphan", byKey[orphan].Kind)
	removed, err := PruneCache(t.Context(), directory, time.Time{})
	require.NoError(t, err)
	require.Equal(t, 5, removed)
	entries, err = ListCache(directory)
	require.NoError(t, err)
	require.Empty(t, entries)
	require.FileExists(t, filepath.Join(directory, "notes.txt"))
	require.FileExists(t, filepath.Join(directory, ".artifact-user"))
	require.FileExists(t, filepath.Join(ownedLookingDirectory, "keep"))
}

func TestCachePruneAgesOrphansAndDoesNotFollowSymlinks(t *testing.T) {
	directory := t.TempDir()
	old := time.Now().Add(-48 * time.Hour)
	cutoff := time.Now().Add(-24 * time.Hour)
	oldKey := cacheID("metadata", "https://example.invalid/old", "")
	recentKey := cacheID("metadata", "https://example.invalid/recent", "")
	for _, name := range []string{oldKey + ".data", recentKey + ".data", "." + oldKey + ".json.partial-123456"} {
		path := filepath.Join(directory, name)
		require.NoError(t, os.WriteFile(path, []byte("incomplete"), 0o600))
		if !strings.HasPrefix(name, recentKey) {
			require.NoError(t, os.Chtimes(path, old, old))
		}
	}
	removed, err := PruneCache(t.Context(), directory, cutoff)
	require.NoError(t, err)
	require.Equal(t, 2, removed)
	require.FileExists(t, filepath.Join(directory, recentKey+".data"))
	require.NoFileExists(t, filepath.Join(directory, oldKey+".data"))

	symDir := t.TempDir()
	external := filepath.Join(t.TempDir(), "keep")
	require.NoError(t, os.WriteFile(external, []byte("external contents"), 0o600))
	linkKey := cacheID("metadata", "https://example.invalid/link", "")
	if err := os.Symlink(external, filepath.Join(symDir, linkKey+".json")); err == nil {
		require.NoError(t, os.Symlink(external, filepath.Join(symDir, linkKey+".data")))
		entries, err := ListCache(symDir)
		require.NoError(t, err)
		require.Len(t, entries, 1)
		require.Contains(t, entries[0].Problem, "not a regular file")
		removed, err := PruneCache(t.Context(), symDir, time.Time{})
		require.NoError(t, err)
		require.Equal(t, 1, removed)
		data, err := os.ReadFile(external)
		require.NoError(t, err)
		require.Equal(t, "external contents", string(data))
	}
}

func TestCacheConcurrencyAndPublicationResilience(t *testing.T) {
	home := t.TempDir()
	configtest.Isolate(t, home)
	started, release := make(chan struct{}), make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	var requests atomic.Int32
	payload := []byte("one verified transfer")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/metadata" {
			_, _ = w.Write([]byte("metadata"))
			return
		}
		if requests.Add(1) == 1 {
			close(started)
		}
		<-release
		_, _ = w.Write(payload)
	}))
	t.Cleanup(func() { unblock(); server.Close() })
	digest := fmt.Sprintf("%x", sha256.Sum256(payload))
	done := make(chan error, 2)
	download := func(staging string) {
		_, err := downloadPersistent(t.Context(), filepath.Join(home, "cache"), filepath.Join(home, staging), server.URL+"/artifact", digest, "sdk", nil)
		done <- err
	}
	go download("first")
	<-started
	go download("second")

	// Independent metadata read does not block behind artifact download
	ctx, cancel := context.WithTimeout(withMetadataCache(t.Context()), 5*time.Second)
	defer cancel()
	data, err := FetchMetadata(ctx, server.URL+"/metadata")
	require.NoError(t, err)
	require.Equal(t, "metadata", string(data))

	unblock()
	require.NoError(t, <-done)
	require.NoError(t, <-done)
	require.EqualValues(t, 1, requests.Load())

	// Metadata read survives cache publication failure
	badHome := t.TempDir()
	configtest.Isolate(t, badHome)
	require.NoError(t, os.WriteFile(filepath.Join(badHome, "cache"), []byte("not a directory"), 0o600))
	got, err := cachedMetadata(t.Context(), "https://example.invalid/versions.json", func() ([]byte, error) {
		return []byte("validated metadata"), nil
	})
	require.NoError(t, err)
	require.Equal(t, "validated metadata", string(got))
}
