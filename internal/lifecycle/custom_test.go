package lifecycle

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/Zxilly/cjv/internal/cjverr"
	"github.com/Zxilly/cjv/internal/component"
	"github.com/Zxilly/cjv/internal/sdktools"
	"github.com/Zxilly/cjv/internal/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func buildMockStdxZip(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	for _, entry := range []string{"stdx-root/dynamic/libstdx.so", "stdx-root/static/libstdx.a"} {
		f, err := w.Create(entry)
		require.NoError(t, err)
		_, err = f.Write([]byte("stdx-payload"))
		require.NoError(t, err)
	}
	require.NoError(t, w.Close())
	return buf.Bytes()
}

func buildMockCIBundleZip(t *testing.T, sdkZip, stdxZip []byte) ([]byte, string) {
	t.Helper()
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	fSDK, err := w.Create("cangjie-sdk-ci.zip")
	require.NoError(t, err)
	_, err = fSDK.Write(sdkZip)
	require.NoError(t, err)
	if len(stdxZip) > 0 {
		fStdx, err := w.Create("cangjie-stdx-ci.zip")
		require.NoError(t, err)
		_, err = fStdx.Write(stdxZip)
		require.NoError(t, err)
	}
	require.NoError(t, w.Close())
	sum := sha256.Sum256(buf.Bytes())
	return buf.Bytes(), hex.EncodeToString(sum[:])
}

func TestInstallToolchainFromZip_BareAndCIBundle(t *testing.T) {
	home := setupHome(t)
	sdkZip, sdkSHA := testutil.MockSDKZip()
	stdxZip := buildMockStdxZip(t)

	// 1. Bare SDK zip
	barePath := filepath.Join(t.TempDir(), "bare-sdk.zip")
	require.NoError(t, os.WriteFile(barePath, sdkZip, 0o644))
	require.NoError(t, InstallToolchainFromZip(t.Context(), "my-bare", barePath, sdkSHA, false, false, Options{}))
	assert.FileExists(t, barePath, "user archive must not be moved or deleted")
	assert.DirExists(t, filepath.Join(home, "toolchains", "my-bare"))

	// Duplicate without force fails with ToolchainAlreadyInstalledError
	var alreadyErr *cjverr.ToolchainAlreadyInstalledError
	require.ErrorAs(t, InstallToolchainFromZip(t.Context(), "my-bare", barePath, sdkSHA, false, false, Options{}), &alreadyErr)

	// 2. CI outer bundle with bundled stdx
	bundleZip, bundleSHA := buildMockCIBundleZip(t, sdkZip, stdxZip)
	bundlePath := filepath.Join(t.TempDir(), "ci-bundle.zip")
	require.NoError(t, os.WriteFile(bundlePath, bundleZip, 0o644))
	require.NoError(t, InstallToolchainFromZip(t.Context(), "my-ci", bundlePath, bundleSHA, false, false, Options{}))
	assert.True(t, component.IsInstalled(filepath.Join(home, "toolchains", "my-ci"), component.Stdx))
	assert.DirExists(t, filepath.Join(home, "stdx", "my-ci", "dynamic"))
	assert.DirExists(t, filepath.Join(home, "stdx", "my-ci", "static"))

	// Force reinstall preserves component metadata even with noStdx=true
	require.NoError(t, InstallToolchainFromZip(t.Context(), "my-ci", bundlePath, bundleSHA, true, true, Options{}))
	assert.True(t, component.IsInstalled(filepath.Join(home, "toolchains", "my-ci"), component.Stdx))
}

func TestInstallToolchainFromURL(t *testing.T) {
	home := setupHome(t)
	sdkZip, sdkSHA := testutil.MockSDKZip()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(sdkZip)
	}))
	t.Cleanup(srv.Close)

	require.NoError(t, InstallToolchainFromURL(t.Context(), "url-sdk", srv.URL+"/sdk.zip", sdkSHA, false, false, Options{}))
	assert.DirExists(t, filepath.Join(home, "toolchains", "url-sdk"))
	assert.Empty(t, readSettingsChoices(t).DefaultToolchain, "custom URL install must not change default toolchain")
}

func TestLinkToolchainDir(t *testing.T) {
	home := setupHome(t)
	userSDK := t.TempDir()
	cjcPath := filepath.Join(userSDK, "bin", sdktools.PlatformBinaryName("cjc"))
	require.NoError(t, os.MkdirAll(filepath.Dir(cjcPath), 0o755))
	require.NoError(t, os.WriteFile(cjcPath, []byte("stub"), 0o755))

	// Invalid directory without cjc fails
	require.Error(t, LinkToolchainDir(t.Context(), "bad-link", t.TempDir()))

	// Valid SDK directory links cleanly
	require.NoError(t, LinkToolchainDir(t.Context(), "linked-sdk", userSDK))
	info, err := os.Lstat(filepath.Join(home, "toolchains", "linked-sdk"))
	require.NoError(t, err)
	assert.NotZero(t, info.Mode()&os.ModeSymlink)

	// Duplicate link rejected
	var alreadyErr *cjverr.ToolchainAlreadyInstalledError
	require.ErrorAs(t, LinkToolchainDir(t.Context(), "linked-sdk", userSDK), &alreadyErr)
}

func TestBinaryFormatChecks(t *testing.T) {
	assert.Equal(t, "ELF", formatFromMagic([]byte{0x7f, 'E', 'L', 'F'}))
	assert.Equal(t, "PE", formatFromMagic([]byte{'M', 'Z', 0, 0}))
	assert.Equal(t, "Mach-O", formatFromMagic([]byte{0xCF, 0xFA, 0xED, 0xFE}))
	assert.Empty(t, formatFromMagic([]byte("#!/b")))

	assert.True(t, binaryFormatCompatible("", runtime.GOOS))
	assert.True(t, binaryFormatCompatible("ELF", "linux"))
	assert.True(t, binaryFormatCompatible("ELF", "openharmony"))
	assert.True(t, binaryFormatCompatible("PE", "windows"))
	assert.True(t, binaryFormatCompatible("Mach-O", "darwin"))
	assert.False(t, binaryFormatCompatible("PE", "linux"))
	assert.False(t, binaryFormatCompatible("ELF", "windows"))
}
