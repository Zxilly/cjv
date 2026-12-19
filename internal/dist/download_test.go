package dist

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Zxilly/cjv/internal/progress"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type sinkFunc func(progress.Event)

func (f sinkFunc) Report(e progress.Event) { f(e) }

func TestHTTPClientReportsAppVersionInUserAgent(t *testing.T) {
	old := AppVersion
	AppVersion = "1.2.3-test"
	t.Cleanup(func() { AppVersion = old })

	var got string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.UserAgent()
	}))
	defer server.Close()

	resp, err := newHTTPClient().Get(server.URL)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	assert.Equal(t, "cjv/1.2.3-test", got)
}

func TestDownloadFile(t *testing.T) {
	content := []byte("fake sdk archive content")
	hash := fmt.Sprintf("%x", sha256.Sum256(content))

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(content)
	}))
	defer server.Close()

	dest := filepath.Join(t.TempDir(), "archive.zip")
	require.NoError(t, DownloadFile(context.Background(), server.URL+"/test.zip", dest, hash, nil))

	data, err := os.ReadFile(dest)
	require.NoError(t, err)
	assert.Equal(t, content, data)
}

func TestDownloadFileBadChecksumPreservesExisting(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("bad content"))
	}))
	defer server.Close()

	dest := filepath.Join(t.TempDir(), "archive.zip")
	require.NoError(t, os.WriteFile(dest, []byte("verified cache"), 0o644))

	var events []progress.Event
	err := DownloadFile(context.Background(), server.URL+"/test.zip", dest, strings.Repeat("0", 64), sinkFunc(func(e progress.Event) {
		events = append(events, e)
	}))
	require.Error(t, err)
	require.NotEmpty(t, events)
	last := events[len(events)-1]
	assert.Equal(t, progress.DownloadFinished, last.Kind)
	assert.Error(t, last.Err, "checksum mismatch must report non-nil Err on DownloadFinished")

	data, readErr := os.ReadFile(dest)
	require.NoError(t, readErr)
	assert.Equal(t, []byte("verified cache"), data)
}

func TestDownloadFileSkipChecksumAndReplacesExisting(t *testing.T) {
	content := []byte("fresh nightly archive")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(content)
	}))
	defer server.Close()

	dest := filepath.Join(t.TempDir(), "archive.tar.gz")
	require.NoError(t, os.WriteFile(dest, []byte("stale"), 0o644))
	require.NoError(t, DownloadFile(context.Background(), server.URL+"/test.tar.gz", dest, "", nil))

	data, err := os.ReadFile(dest)
	require.NoError(t, err)
	assert.Equal(t, content, data)
}

func TestDownloadFileRetriesTooManyRequestsAndStopsOn404(t *testing.T) {
	content := []byte("recovered content")
	hash := fmt.Sprintf("%x", sha256.Sum256(content))
	var attempts atomic.Int32

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/missing.zip" {
			attempts.Add(1)
			http.Error(w, "missing", http.StatusNotFound)
			return
		}
		if attempts.Add(1) == 1 {
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte("slow down"))
			return
		}
		_, _ = w.Write(content)
	}))
	defer server.Close()

	dest := filepath.Join(t.TempDir(), "archive.zip")
	require.NoError(t, DownloadFile(context.Background(), server.URL+"/test.zip", dest, hash, nil))
	assert.GreaterOrEqual(t, attempts.Load(), int32(2))

	attempts.Store(0)
	t.Setenv("CJV_MAX_RETRIES", "5")
	err := DownloadFile(context.Background(), server.URL+"/missing.zip", filepath.Join(t.TempDir(), "missing.zip"), "", nil)
	require.Error(t, err)
	assert.Equal(t, int32(1), attempts.Load())
}

func TestDownloadFileInvalidRequestURL(t *testing.T) {
	err := DownloadFile(context.Background(), "http://[::1", filepath.Join(t.TempDir(), "archive.zip"), "", nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "create request")
}

func TestDownloadCachedHitMissAndMismatch(t *testing.T) {
	content := []byte("fresh download content")
	h := sha256.Sum256(content)
	sha256Hex := hex.EncodeToString(h[:])

	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		_, _ = w.Write(content)
	}))
	defer server.Close()

	cacheDir := t.TempDir()
	cachedPath := filepath.Join(cacheDir, sha256Hex)

	// Miss
	got, err := DownloadCached(context.Background(), server.URL+"/test.tar.gz", sha256Hex, cacheDir, "", nil)
	require.NoError(t, err)
	assert.Equal(t, cachedPath, got)
	assert.Equal(t, int32(1), requests.Load())

	// Hit
	got, err = DownloadCached(context.Background(), "https://example.com/nonexistent", sha256Hex, cacheDir, "", nil)
	require.NoError(t, err)
	assert.Equal(t, cachedPath, got)
	assert.Equal(t, int32(1), requests.Load())

	// Corrupt staged -> redownload
	require.NoError(t, os.WriteFile(cachedPath, []byte("corrupt cache"), 0o644))
	got, err = DownloadCached(context.Background(), server.URL+"/test.tar.gz", sha256Hex, cacheDir, "", nil)
	require.NoError(t, err)
	data, err := os.ReadFile(got)
	require.NoError(t, err)
	assert.Equal(t, content, data)
	assert.Equal(t, int32(2), requests.Load())
}

func TestDownloadCachedNoChecksumAndValidation(t *testing.T) {
	content := []byte{0x50, 0x4B, 0x03, 0x04, 0x00}
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/invalid" {
			_, _ = w.Write([]byte("<html>not an archive</html>"))
			return
		}
		requests.Add(1)
		assert.Empty(t, r.Header.Get("Range"))
		_, _ = w.Write(content)
	}))
	defer server.Close()

	cacheDir := t.TempDir()
	url := server.URL + "/nightly.zip"
	key := cacheKey(url, "")
	require.NoError(t, os.MkdirAll(cacheDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(cacheDir, key+".partial"), []byte("stale partial"), 0o644))

	got, err := DownloadCached(context.Background(), url, "", cacheDir, "", nil)
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(cacheDir, key), got)
	assert.NoFileExists(t, filepath.Join(cacheDir, key+".partial"))
	assert.Equal(t, int32(1), requests.Load())

	// Invalid staged file triggers redownload
	require.NoError(t, os.WriteFile(got, []byte("bad cache"), 0o644))
	got, err = DownloadCached(context.Background(), url, "", cacheDir, "", nil)
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(cacheDir, key), got)
	assert.Equal(t, int32(2), requests.Load())

	// Non-archive response is rejected
	_, err = DownloadCached(context.Background(), server.URL+"/invalid", "", cacheDir, "", nil)
	require.Error(t, err)
}

func TestUnverifiedDownloadRetryDoesNotCombineDifferentArtifacts(t *testing.T) {
	archive := func(value string) []byte {
		var data bytes.Buffer
		w := zip.NewWriter(&data)
		f, err := w.CreateHeader(&zip.FileHeader{Name: "sdk.txt", Method: zip.Store})
		require.NoError(t, err)
		_, err = f.Write([]byte(strings.Repeat(value, 100)))
		require.NoError(t, err)
		require.NoError(t, w.Close())
		return data.Bytes()
	}
	old, current := archive("old"), archive("new")
	require.Equal(t, len(old), len(current))
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if requests.Add(1) == 1 {
			w.Header().Set("Content-Length", strconv.Itoa(len(old)))
			_, _ = w.Write(old[:len(old)/2])
			return
		}
		if value := r.Header.Get("Range"); value != "" {
			var start int
			_, err := fmt.Sscanf(value, "bytes=%d-", &start)
			if err != nil || start < 0 || start >= len(current) {
				http.Error(w, "invalid range", http.StatusBadRequest)
				return
			}
			w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, len(current)-1, len(current)))
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write(current[start:])
			return
		}
		_, _ = w.Write(current)
	}))
	defer server.Close()
	t.Setenv("CJV_MAX_RETRIES", "1")
	path, err := DownloadCached(t.Context(), server.URL+"/nightly.zip", "", t.TempDir(), "", nil)
	require.NoError(t, err)
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, current, data)
	require.Equal(t, int32(2), requests.Load())
}

func TestCachedDownloadResumesAcrossInvocations(t *testing.T) {
	t.Setenv("CJV_MAX_RETRIES", "0")
	content := []byte("0123456789")
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if requests.Add(1) == 1 {
			require.Empty(t, r.Header.Get("Range"))
			w.Header().Set("Content-Length", "10")
			_, _ = w.Write(content[:5])
			return
		}
		require.Equal(t, "bytes=5-", r.Header.Get("Range"))
		w.Header().Set("Content-Range", fmt.Sprintf("bytes 5-9/%d", len(content)))
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(content[5:])
	}))
	defer server.Close()
	cache := t.TempDir()
	checksum := fmt.Sprintf("%x", sha256.Sum256(content))
	_, err := DownloadCached(t.Context(), server.URL, checksum, cache, "", nil)
	require.Error(t, err)
	require.FileExists(t, filepath.Join(cache, checksum+".partial"))
	_, err = DownloadCached(WithOffline(t.Context(), true), server.URL, checksum, cache, "", nil)
	require.ErrorContains(t, err, "offline mode")
	partial, err := os.ReadFile(filepath.Join(cache, checksum+".partial"))
	require.NoError(t, err)
	require.Equal(t, content[:5], partial)
	require.EqualValues(t, 1, requests.Load())
	path, err := DownloadCached(t.Context(), server.URL, checksum, cache, "", nil)
	require.NoError(t, err)
	actual, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, content, actual)
	require.EqualValues(t, 2, requests.Load())
	require.NoFileExists(t, filepath.Join(cache, checksum+".partial"))
}

func TestDownloadRangeValidationAndProgress(t *testing.T) {
	t.Setenv("CJV_MAX_RETRIES", "0")
	unsolicited := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Range", "bytes 5-9/10")
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write([]byte("56789"))
	}))
	defer unsolicited.Close()
	dest := filepath.Join(t.TempDir(), "archive")
	require.Error(t, DownloadFile(t.Context(), unsolicited.URL, dest, "", nil))
	require.NoFileExists(t, dest)

	for _, header := range []string{"bytes 5-invalid/10", "bytes 5-4/10", "bytes 5-9/9", "bytes 5-9/invalid", "bytes 5-9/10", "bytes 5-5/10", "bytes 0-5/6"} {
		t.Run(header, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Range", header)
				w.WriteHeader(http.StatusPartialContent)
				_, _ = w.Write([]byte("56"))
			}))
			defer server.Close()
			partial := filepath.Join(t.TempDir(), "partial")
			require.NoError(t, os.WriteFile(partial, []byte("01234"), 0o644))
			require.Error(t, downloadOnce(t.Context(), server.URL, partial, "", "", progress.Discard))
		})
	}

	// Limited range chunks continue across retries
	partial := filepath.Join(t.TempDir(), "partial")
	require.NoError(t, os.WriteFile(partial, []byte("012"), 0o644))
	t.Setenv("CJV_MAX_RETRIES", "3")
	requests := 0
	chunked := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		start, end := 3, 5
		if requests == 2 {
			start, end = 6, 9
		}
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/10", start, end))
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write([]byte("0123456789")[start : end+1])
	}))
	defer chunked.Close()
	require.NoError(t, retryTransfer(t.Context(), func() error {
		return downloadOnce(t.Context(), chunked.URL, partial, "", "", progress.Discard)
	}))
	data, err := os.ReadFile(partial)
	require.NoError(t, err)
	require.Equal(t, "0123456789", string(data))
	require.Equal(t, 2, requests)
}

func TestDownloadOnceResumeProgressAndFallbacks(t *testing.T) {
	full := []byte("AAAAABBBBB")
	first := full[:5]
	hash := fmt.Sprintf("%x", sha256.Sum256(full))

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/no-range":
			_, _ = w.Write(full)
			return
		case "/416":
			w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
			return
		}
		var start int64
		fmt.Sscanf(r.Header.Get("Range"), "bytes=%d-", &start)
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, len(full)-1, len(full)))
		w.Header().Set("Content-Length", strconv.Itoa(len(full)-int(start)))
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(full[start:])
	}))
	defer server.Close()

	partialPath := filepath.Join(t.TempDir(), "test.partial")
	require.NoError(t, os.WriteFile(partialPath, first, 0o644))

	var events []progress.Event
	require.NoError(t, downloadOnce(context.Background(), server.URL+"/test.zip", partialPath, "test.zip", hash, sinkFunc(func(e progress.Event) { events = append(events, e) })))
	require.NotEmpty(t, events)
	assert.Equal(t, progress.Event{Kind: progress.DownloadStarted, Subject: "test.zip", Bytes: int64(len(first)), Total: int64(len(full))}, events[0])
	assert.Equal(t, progress.Event{Kind: progress.DownloadFinished}, events[len(events)-1])

	// Server returning 200 overwrites stale partial
	require.NoError(t, os.WriteFile(partialPath, []byte("old"), 0o644))
	require.NoError(t, downloadOnce(context.Background(), server.URL+"/no-range", partialPath, "test.zip", hash, progress.Discard))
	data, err := os.ReadFile(partialPath)
	require.NoError(t, err)
	assert.Equal(t, full, data)

	// 416 drops partial
	require.Error(t, downloadOnce(context.Background(), server.URL+"/416", partialPath, "test.zip", "", progress.Discard))
	assert.NoFileExists(t, partialPath)
}

func TestDownloadDisplayNameAndVerifyArchive(t *testing.T) {
	assert.Equal(t, "cangjie-sdk-2.0.0.zip", downloadDisplayName("https://example.invalid/download/by-id", "cangjie-sdk-2.0.0.zip"))
	assert.Equal(t, "cangjie-stdx-docs-html-1.1.0.1.tar.gz", downloadDisplayName("https://example.invalid/releases/cangjie-stdx-docs-html-1.1.0.1.tar.gz?token=abc", ""))
	assert.Equal(t, "download", downloadDisplayName("https://example.invalid/", ""))
	longName := strings.Repeat("a", maxProgressNameWidth+20) + ".zip"
	assert.LessOrEqual(t, len([]rune(fitProgressLabel(longName))), maxProgressNameWidth)

	dir := t.TempDir()
	zipPath := filepath.Join(dir, "archive.zip")
	gzipPath := filepath.Join(dir, "archive.tar.gz")
	badPath := filepath.Join(dir, "archive.bin")
	emptyPath := filepath.Join(dir, "empty.zip")
	require.NoError(t, os.WriteFile(zipPath, []byte{0x50, 0x4B, 0x03, 0x04}, 0o644))
	require.NoError(t, os.WriteFile(gzipPath, []byte{0x1f, 0x8b, 0x08}, 0o644))
	require.NoError(t, os.WriteFile(badPath, []byte("not an archive"), 0o644))
	require.NoError(t, os.WriteFile(emptyPath, nil, 0o644))

	require.NoError(t, VerifyArchiveContext(t.Context(), zipPath, ""))
	require.NoError(t, VerifyArchiveContext(t.Context(), gzipPath, ""))
	require.Error(t, VerifyArchiveContext(t.Context(), badPath, ""))
	require.Error(t, VerifyArchiveContext(t.Context(), emptyPath, ""))
	require.Error(t, VerifyArchiveContext(t.Context(), filepath.Join(dir, "missing.zip"), ""))
	require.Error(t, VerifyArchiveContext(t.Context(), zipPath, strings.Repeat("0", 64)))

	require.NoError(t, CleanupDownload(zipPath))
	assert.NoFileExists(t, zipPath)
	require.NoError(t, CleanupDownload(zipPath))
}

func TestRetryPolicyAndCancellation(t *testing.T) {
	t.Setenv("CJV_MAX_RETRIES", strconv.Itoa(math.MaxInt))
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		_, _ = w.Write([]byte("downloaded"))
	}))
	defer server.Close()
	dest := filepath.Join(t.TempDir(), "artifact")
	require.NoError(t, DownloadFile(t.Context(), server.URL, dest, "", nil))
	require.EqualValues(t, 1, requests.Load())

	for _, code := range []int{400, 401, 403, 404, 405, 410} {
		assert.True(t, isNonRetriableHTTPStatus(code))
	}
	for _, code := range []int{200, 301, 304, 408, 429, 500, 502, 503, 504} {
		assert.False(t, isNonRetriableHTTPStatus(code))
	}

	for _, operation := range []string{"sidecar", "download", "cached"} {
		t.Run(operation, func(t *testing.T) {
			t.Setenv("CJV_MAX_RETRIES", "12")
			var attempts atomic.Int32
			failServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				attempts.Add(1)
				w.WriteHeader(http.StatusInternalServerError)
			}))
			defer failServer.Close()
			root := t.TempDir()
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			start := time.Now()
			var err error
			switch operation {
			case "sidecar":
				_, err = FetchNightlySHA256(ctx, failServer.URL+"/sdk.zip")
			case "download":
				err = DownloadFile(ctx, failServer.URL, filepath.Join(root, "unused", "sdk.zip"), "", nil)
			case "cached":
				_, err = DownloadCached(ctx, failServer.URL, strings.Repeat("ab", 32), filepath.Join(root, "unused"), "", nil)
			}
			require.ErrorIs(t, err, context.Canceled)
			require.Less(t, time.Since(start), time.Second)
			require.Zero(t, attempts.Load())
		})
	}
}

func TestCachedDownloadCancellationPreservesResume(t *testing.T) {
	t.Setenv("CJV_MAX_RETRIES", "3")
	content := []byte("0123456789")
	checksum := fmt.Sprintf("%x", sha256.Sum256(content))
	var attempts atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if attempts.Add(1) == 1 {
			w.Header().Set("Content-Length", "10")
			_, _ = w.Write(content[:5])
			w.(http.Flusher).Flush()
			<-r.Context().Done()
			return
		}
		w.Header().Set("Content-Range", "bytes 5-9/10")
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(content[5:])
	}))
	defer server.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	cache := t.TempDir()
	sink := sinkFunc(func(event progress.Event) {
		if event.Kind == progress.DownloadAdvanced {
			cancel()
		}
	})
	_, err := DownloadCached(ctx, server.URL, checksum, cache, "", sink)
	require.ErrorIs(t, err, context.Canceled)
	require.EqualValues(t, 1, attempts.Load())
	path, err := DownloadCached(t.Context(), server.URL, checksum, cache, "", nil)
	require.NoError(t, err)
	actual, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, content, actual)
	require.EqualValues(t, 2, attempts.Load())
}

func TestPreparationLifecycle(t *testing.T) {
	payload := []byte("verified archive payload")
	digest := sha256.Sum256(payload)
	checksum := hex.EncodeToString(digest[:])
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		_, _ = w.Write(payload)
	}))
	defer server.Close()
	downloads := filepath.Join(t.TempDir(), "downloads")
	preparation, err := BeginPreparation(t.Context(), downloads)
	require.NoError(t, err)
	defer preparation.Close()
	archive, err := preparation.Download(t.Context(), server.URL, checksum, "sdk.zip", nil)
	require.NoError(t, err)
	scratch, err := preparation.TempDir(".cjv-stage-*")
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(scratch, "unpublished"), payload, 0o644))

	// Canceled wait while held preserves live scratch
	canceledCtx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err = BeginPreparation(canceledCtx, downloads)
	require.ErrorIs(t, err, context.Canceled)
	assert.DirExists(t, scratch)

	// Closing without Complete retains verified archive and removes scratch
	require.NoError(t, preparation.Close())
	assert.FileExists(t, archive)
	assert.NoDirExists(t, scratch)

	retry, err := BeginPreparation(t.Context(), downloads)
	require.NoError(t, err)
	defer retry.Close()
	_, err = retry.Download(t.Context(), server.URL, checksum, "sdk.zip", nil)
	require.NoError(t, err)
	assert.EqualValues(t, 1, requests.Load())
	retry.Complete()
	require.NoError(t, retry.Close())
	assert.NoFileExists(t, archive)
}

func TestPreparationRejectArchivePreservesUnownedAndVerifiedInputs(t *testing.T) {
	for _, scenario := range []string{"local", "verified", "canceled", "rejected"} {
		t.Run(scenario, func(t *testing.T) {
			payload := []byte{'P', 'K', 3, 4, 1, 2, 3, 4}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write(payload)
			}))
			defer server.Close()
			preparation, err := BeginPreparation(t.Context(), filepath.Join(t.TempDir(), "downloads"))
			require.NoError(t, err)
			defer preparation.Close()
			var archive string
			if scenario == "local" {
				archive = filepath.Join(t.TempDir(), "user.zip")
				require.NoError(t, os.WriteFile(archive, payload, 0o644))
			} else {
				checksum := ""
				if scenario == "verified" {
					digest := sha256.Sum256(payload)
					checksum = hex.EncodeToString(digest[:])
				}
				archive, err = preparation.Download(t.Context(), server.URL, checksum, "sdk.zip", nil)
				require.NoError(t, err)
			}
			cause := errors.New("invalid SDK archive")
			if scenario == "canceled" {
				cause = context.Canceled
			}
			require.ErrorIs(t, preparation.RejectArchive(archive, cause), cause)
			require.NoError(t, preparation.Close())
			if scenario == "rejected" {
				require.NoFileExists(t, archive)
			} else {
				data, err := os.ReadFile(archive)
				require.NoError(t, err)
				require.Equal(t, payload, data)
			}
		})
	}
}
