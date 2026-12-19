package selfupdate

import (
	"archive/zip"
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/Zxilly/cjv/internal/cjverr"
	"github.com/Zxilly/cjv/internal/config"
	"github.com/Zxilly/cjv/internal/config/configtest"
	"github.com/Zxilly/cjv/internal/i18n"
	"github.com/Zxilly/cjv/internal/sdktools"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMain(m *testing.M) {
	config.ResetDefaultSettingsFileCache()
	os.Exit(m.Run())
}

func TestUpdateSkipsNetworkForUnsupportedOrDevBuilds(t *testing.T) {
	result, err := Update(context.Background(), "", "1.0.0", nil)
	require.NoError(t, err)
	assert.Equal(t, Result{CurrentVersion: "1.0.0", Version: "1.0.0", Status: StatusSkipped}, result)
	result, err = Update(context.Background(), "https://example.invalid/owner/repo/releases", "dev", nil)
	require.NoError(t, err)
	assert.Equal(t, Result{CurrentVersion: "dev", Version: "dev", Status: StatusDevelopment}, result)
}

func TestResultTextFormatting(t *testing.T) {
	i18n.Init("en")
	assert.Contains(t, (Result{Status: StatusSkipped}).Text(), "Auto-update is not configured")
	assert.Contains(t, (Result{CurrentVersion: "1.0.0", Version: "1.1.0", Updated: true, Status: StatusUpdated}).Text(), "1.1.0")
	assert.Contains(t, (Result{Version: "1.0.0", Status: StatusUpToDate}).Text(), "1.0.0")
}

func TestUpdateReportsInstalledRelease(t *testing.T) {
	for _, tc := range []struct {
		name, tag, version string
		status             Status
		invalidChecksum    bool
	}{
		{name: "already current", tag: "v1.0.0", version: "1.0.0", status: StatusUpToDate},
		{name: "updated", tag: "v1.1.0", version: "1.1.0", status: StatusUpdated},
		{name: "checksum mismatch", tag: "v1.1.0", invalidChecksum: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			configtest.Isolate(t, home)
			t.Setenv(config.EnvMaxRetries, "0")
			managed := filepath.Join(home, "bin", sdktools.CjvBinaryName())
			require.NoError(t, os.MkdirAll(filepath.Dir(managed), 0o755))
			require.NoError(t, os.WriteFile(managed, []byte("old executable"), 0o755))
			archive := zipExecutable(t, platformBinaryName(updateTestBinaryName(), runtime.GOOS), []byte("new executable"))
			digest := fmt.Sprintf("%x", sha256.Sum256(archive))
			if tc.invalidChecksum {
				digest = strings.Repeat("0", 64)
			}
			updateURL := serveUpdateRelease(t, tc.tag, archive, digest)
			result, err := Update(context.Background(), updateURL, "1.0.0", nil)
			if tc.invalidChecksum {
				require.Error(t, err)
				assert.NotEqual(t, StatusUpdated, result.Status)
			} else {
				require.NoError(t, err)
				assert.Equal(t, Result{
					CurrentVersion: "1.0.0",
					Version:        tc.version,
					Updated:        tc.status == StatusUpdated,
					Status:         tc.status,
				}, result)
			}
			installed, err := os.ReadFile(managed)
			require.NoError(t, err)
			if tc.status == StatusUpdated {
				assert.Equal(t, "new executable", string(installed))
			} else {
				assert.Equal(t, "old executable", string(installed))
			}
		})
	}
}

func TestUpdateManagedRegeneratesEnvScriptsAndRefreshesProxies(t *testing.T) {
	for _, blocked := range []bool{false, true} {
		t.Run(fmt.Sprintf("proxy-blocked=%t", blocked), func(t *testing.T) {
			home := t.TempDir()
			configtest.Isolate(t, home)
			t.Setenv(config.EnvMaxRetries, "0")
			t.Setenv(config.EnvNoPathSetup, "1")
			binDir := filepath.Join(home, "bin")
			require.NoError(t, os.MkdirAll(binDir, 0o755))
			managed := filepath.Join(binDir, sdktools.CjvBinaryName())
			require.NoError(t, os.WriteFile(managed, []byte("old executable"), 0o755))

			for _, name := range envScriptNames() {
				require.NoError(t, os.WriteFile(filepath.Join(home, name), []byte("outdated script"), 0o644))
			}
			if blocked {
				obstruction := filepath.Join(binDir, sdktools.PlatformBinaryName("cjc"))
				require.NoError(t, os.Mkdir(obstruction, 0o755))
				require.NoError(t, os.WriteFile(filepath.Join(obstruction, "keep"), []byte("obstruction"), 0o644))
			}

			archive := zipExecutable(t, platformBinaryName(updateTestBinaryName(), runtime.GOOS), []byte("new executable"))
			digest := fmt.Sprintf("%x", sha256.Sum256(archive))
			updateURL := serveUpdateRelease(t, "v1.1.0", archive, digest)

			result, err := UpdateManaged(context.Background(), updateURL, "1.0.0", nil)
			installed, readErr := os.ReadFile(managed)
			require.NoError(t, readErr)
			assert.Equal(t, "new executable", string(installed))

			if blocked {
				require.Error(t, err)
				assert.Equal(t, "1.1.0", result.Version)
				assert.True(t, result.Updated)
				info := cjverr.Describe(err)
				assert.Equal(t, cjverr.ErrorCodeSelfUpdateFinalizationFailed, info.Code)
				assert.Equal(t, "1.1.0", info.Details["version"])
				assert.Equal(t, true, info.Details["updated"])
				assert.Equal(t, "updated", info.Details["status"])
				assert.Equal(t, "proxy-refresh", info.Details["phase"])
				var removalErr *os.PathError
				require.ErrorAs(t, err, &removalErr)
			} else {
				require.NoError(t, err)
				assert.Equal(t, "1.1.0", result.Version)
				assert.True(t, result.Updated)
				for _, tool := range sdktools.AllProxyTools() {
					data, readErr := os.ReadFile(filepath.Join(binDir, sdktools.PlatformBinaryName(tool)))
					require.NoError(t, readErr)
					assert.Equal(t, "new executable", string(data), tool)
				}
				for _, name := range envScriptNames() {
					data, readErr := os.ReadFile(filepath.Join(home, name))
					require.NoError(t, readErr)
					assert.NotEqual(t, "outdated script", string(data))
				}
			}
		})
	}
}

func TestChecksumForAsset(t *testing.T) {
	digest := "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	data := []byte(fmt.Sprintf("%s  other.zip\n%s *cjv.zip\n", digest, digest))

	got, err := checksumForAsset(data, "cjv.zip")
	require.NoError(t, err)
	assert.Equal(t, digest, got)

	_, err = checksumForAsset(data, "missing.zip")
	require.Error(t, err)
}

func TestNewerReleaseVersion(t *testing.T) {
	latest, newer, err := newerReleaseVersion("1.2.3", "v1.3.0")
	require.NoError(t, err)
	assert.Equal(t, "1.3.0", latest)
	assert.True(t, newer)

	_, newer, err = newerReleaseVersion("1.3.0", "v1.3.0")
	require.NoError(t, err)
	assert.False(t, newer)

	_, _, err = newerReleaseVersion("1.2.3", "not-a-version")
	require.Error(t, err)
}

func TestInstallReleaseArtifact(t *testing.T) {
	const (
		assetName  = "cjv-test.zip"
		binaryName = "cjv-new"
	)
	archive := zipExecutable(t, binaryName, []byte("new executable"))
	digest := sha256.Sum256(archive)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/" + assetName:
			_, _ = w.Write(archive)
		case "/checksums.txt":
			_, _ = fmt.Fprintf(w, "%x  %s\n", digest, assetName)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	home := t.TempDir()
	t.Setenv(config.EnvHome, home)
	binDir := filepath.Join(home, "bin")
	require.NoError(t, os.MkdirAll(binDir, 0o755))
	managed := filepath.Join(binDir, sdktools.CjvBinaryName())
	require.NoError(t, os.WriteFile(managed, []byte("old executable"), 0o755))

	err := installReleaseArtifact(context.Background(), releaseArtifact{
		AssetName:   assetName,
		BinaryName:  binaryName,
		AssetURL:    srv.URL + "/" + assetName,
		ChecksumURL: srv.URL + "/checksums.txt",
	})
	require.NoError(t, err)

	got, err := os.ReadFile(managed)
	require.NoError(t, err)
	assert.Equal(t, []byte("new executable"), got)
}

func TestInstallReleaseArtifactReplacesRunningExecutable(t *testing.T) {
	home := t.TempDir()
	t.Setenv(config.EnvHome, home)
	binDir := filepath.Join(home, "bin")
	require.NoError(t, os.MkdirAll(binDir, 0o755))
	managed := filepath.Join(binDir, sdktools.CjvBinaryName())
	buildRunningExecutable(t, managed, "old")

	newBinaryName := platformBinaryName("cjv-new", runtime.GOOS)
	newBinary := filepath.Join(t.TempDir(), newBinaryName)
	buildRunningExecutable(t, newBinary, "new")
	newData, err := os.ReadFile(newBinary)
	require.NoError(t, err)
	assetName := releaseAssetName("cjv-test", runtime.GOOS, runtime.GOARCH)
	archive := zipExecutable(t, newBinaryName, newData)
	digest := sha256.Sum256(archive)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/" + assetName:
			_, _ = w.Write(archive)
		case "/checksums.txt":
			_, _ = fmt.Fprintf(w, "%x  %s\n", digest, assetName)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	running := exec.Command(managed, "hold")
	stdin, err := running.StdinPipe()
	require.NoError(t, err)
	stdout, err := running.StdoutPipe()
	require.NoError(t, err)
	running.Stderr = os.Stderr
	require.NoError(t, running.Start())
	stopped := false
	defer func() {
		if !stopped {
			_ = running.Process.Kill()
			_ = running.Wait()
		}
	}()

	scanner := bufio.NewScanner(stdout)
	require.True(t, scanner.Scan())
	assert.Equal(t, "old", scanner.Text())

	require.NoError(t, installReleaseArtifact(context.Background(), releaseArtifact{
		AssetName:   assetName,
		BinaryName:  newBinaryName,
		AssetURL:    srv.URL + "/" + assetName,
		ChecksumURL: srv.URL + "/checksums.txt",
	}))

	output, err := exec.Command(managed).CombinedOutput()
	require.NoError(t, err, string(output))
	assert.Equal(t, "new", strings.TrimSpace(string(output)))

	oldPath := filepath.Join(binDir, "."+sdktools.CjvBinaryName()+".old")
	if runtime.GOOS == "windows" {
		assert.FileExists(t, oldPath)
		assert.True(t, fileIsHidden(t, oldPath))
	} else {
		assert.NoFileExists(t, oldPath)
	}

	require.NoError(t, stdin.Close())
	require.NoError(t, running.Wait())
	stopped = true
	CleanupOldBinaries()
	assert.NoFileExists(t, oldPath)
}

func TestExecutableUpdateRestoresCurrentFileWhenPromotionFails(t *testing.T) {
	target := filepath.Join(t.TempDir(), platformBinaryName("cjv", runtime.GOOS))
	require.NoError(t, os.WriteFile(target, []byte("old executable"), 0o755))

	realRename := renameUpdateFile
	promotionErr := errors.New("injected promotion failure")
	renameCalls := 0
	renameUpdateFile = func(oldPath, newPath string) error {
		renameCalls++
		if renameCalls == 2 {
			return promotionErr
		}
		return realRename(oldPath, newPath)
	}
	t.Cleanup(func() { renameUpdateFile = realRename })

	err := applyExecutableUpdate(bytes.NewReader([]byte("new executable")), target, 0o755)
	require.ErrorIs(t, err, promotionErr)

	got, err := os.ReadFile(target)
	require.NoError(t, err)
	assert.Equal(t, []byte("old executable"), got)
	assert.FileExists(t, filepath.Join(filepath.Dir(target), "."+filepath.Base(target)+".new"))
	assert.NoFileExists(t, filepath.Join(filepath.Dir(target), "."+filepath.Base(target)+".old"))
}

func TestExecutableUpdateReportsPromotionAndRollbackFailures(t *testing.T) {
	target := filepath.Join(t.TempDir(), platformBinaryName("cjv", runtime.GOOS))
	require.NoError(t, os.WriteFile(target, []byte("old executable"), 0o755))

	realRename := renameUpdateFile
	promotionErr := errors.New("injected promotion failure")
	rollbackErr := errors.New("injected rollback failure")
	renameCalls := 0
	renameUpdateFile = func(oldPath, newPath string) error {
		renameCalls++
		switch renameCalls {
		case 2:
			return promotionErr
		case 3:
			return rollbackErr
		default:
			return realRename(oldPath, newPath)
		}
	}
	t.Cleanup(func() { renameUpdateFile = realRename })

	err := applyExecutableUpdate(bytes.NewReader([]byte("new executable")), target, 0o755)
	require.ErrorIs(t, err, promotionErr)
	require.ErrorIs(t, err, rollbackErr)

	assert.NoFileExists(t, target)
	assert.FileExists(t, filepath.Join(filepath.Dir(target), "."+filepath.Base(target)+".new"))
	assert.FileExists(t, filepath.Join(filepath.Dir(target), "."+filepath.Base(target)+".old"))
}

func buildRunningExecutable(t *testing.T, output, marker string) {
	t.Helper()
	cmd := exec.Command("go", "build", "-ldflags", "-X main.marker="+marker, "-o", output, "./testdata/running_executable")
	cmd.Dir = "."
	data, err := cmd.CombinedOutput()
	require.NoError(t, err, string(data))
}

func zipExecutable(t *testing.T, name string, data []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	header := &zip.FileHeader{Name: name, Method: zip.Deflate}
	header.SetMode(0o755)
	w, err := zw.CreateHeader(header)
	require.NoError(t, err)
	_, err = w.Write(data)
	require.NoError(t, err)
	require.NoError(t, zw.Close())
	return buf.Bytes()
}
