//go:build integration

package integration

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Zxilly/cjv/internal/cjverr"
	"github.com/Zxilly/cjv/internal/config"
	"github.com/Zxilly/cjv/internal/dist"
	"github.com/Zxilly/cjv/internal/sdktools"
	sdktarget "github.com/Zxilly/cjv/internal/target"
	"github.com/Zxilly/cjv/internal/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func createExecutableCJCJSDKZip(t *testing.T, stubBinaryPath string) ([]byte, string) {
	t.Helper()
	stubData, err := os.ReadFile(stubBinaryPath)
	require.NoError(t, err)

	buf := new(bytes.Buffer)
	w := zip.NewWriter(buf)

	writeEntry := func(name string, data []byte, mode os.FileMode) {
		hdr := &zip.FileHeader{
			Name:   name,
			Method: zip.Deflate,
		}
		hdr.SetMode(mode)
		f, err := w.CreateHeader(hdr)
		require.NoError(t, err)
		_, err = f.Write(data)
		require.NoError(t, err)
	}

	writeEntry("cangjie/bin/"+sdktools.PlatformBinaryName("cjc"), stubData, 0o755)
	writeEntry("cangjie/tools/bin/"+sdktools.PlatformBinaryName("cjpm"), stubData, 0o755)
	writeEntry("cangjie/tools/bin/"+sdktools.PlatformBinaryName("cjcompat"), stubData, 0o755)
	writeEntry("cangjie/tools/bin/"+sdktools.PlatformBinaryName("cjhead"), stubData, 0o755)
	writeEntry("cangjie/envsetup.sh", []byte("export CANGJIE_HOME=\"$PWD\"\n"), 0o644)
	writeEntry("cangjie/envsetup.ps1", []byte("$env:CANGJIE_HOME = $PWD.Path\n"), 0o644)

	require.NoError(t, w.Close())
	data := buf.Bytes()
	sum := sha256.Sum256(data)
	return data, hex.EncodeToString(sum[:])
}

func newCJCJSplitDistServer(t *testing.T, sdkArchive []byte, sdkHash string) *httptest.Server {
	t.Helper()

	hostTuple, err := sdktarget.CurrentHostTuple("")
	require.NoError(t, err)
	wasmTuple, err := sdktarget.CurrentTargetTuple("", "wasm")
	require.NoError(t, err)
	hostID, err := sdktarget.ParseIdentity(hostTuple)
	require.NoError(t, err)
	hostStdxPlatform, err := hostID.StdxPlatform()
	require.NoError(t, err)

	stdxArchive, stdxHash := testutil.MockTarGz(t, map[string]string{
		"stdx/dynamic/stdx/libstdx.so": "cjcj stdx dynamic",
		"stdx/static/stdx/libstdx.a":   "cjcj stdx static",
	})

	dl := dist.DownloadInfo{Name: "cjcj-sdk.zip", URL: "sdk/cjcj-sdk.zip", SHA256: sdkHash}
	stdxDL := dist.ComponentInfo{Name: "cjcj-stdx.tar.gz", URL: "sdk/cjcj-stdx.tar.gz", SHA256: stdxHash}

	var versionsDoc dist.Manifest
	versionsDoc.Channels.LTS = dist.ChannelInfo{
		Latest:   "1.0.5",
		Versions: map[string]map[string]dist.DownloadInfo{"1.0.5": {hostTuple: dl}},
	}
	versionsDoc.Channels.STS = dist.ChannelInfo{
		Latest:   "1.1.0",
		Versions: map[string]map[string]dist.DownloadInfo{"1.1.0": {hostTuple: dl}},
	}
	nightlyDoc := dist.ChannelInfo{
		Latest:   "1.2.0-alpha.20260901010101",
		Versions: map[string]map[string]dist.DownloadInfo{"1.2.0-alpha.20260901010101": {hostTuple: dl}},
	}
	cjcjDoc := dist.ChannelInfo{
		Latest: "0.0.1",
		Versions: map[string]map[string]dist.DownloadInfo{
			"0.0.1": {hostTuple: dl},
			"0.0.2": {
				hostTuple: dl,
				wasmTuple: dl,
			},
		},
		Components: map[string]dist.ComponentSet{
			"0.0.2": {
				Stdx: map[string]dist.ComponentInfo{
					hostStdxPlatform: stdxDL,
					"wasm32-wasi":    stdxDL,
				},
			},
		},
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/corp/cjv/versions.json", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(versionsDoc)
	})
	mux.HandleFunc("/corp/cjv/nightly.json", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(nightlyDoc)
	})
	mux.HandleFunc("/corp/cjv/cjcj.json", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(cjcjDoc)
	})
	mux.HandleFunc("/corp/cjv/sdk/cjcj-sdk.zip", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/zip")
		_, _ = w.Write(sdkArchive)
	})
	mux.HandleFunc("/corp/cjv/sdk/cjcj-stdx.tar.gz", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/gzip")
		_, _ = w.Write(stdxArchive)
	})

	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return server
}

func TestIntegrationCJCJEndToEnd(t *testing.T) {
	binary := buildCJV(t)
	stubBinary := buildStubExecutable(t)
	sdkArchive, sdkHash := createExecutableCJCJSDKZip(t, stubBinary)
	server := newCJCJSplitDistServer(t, sdkArchive, sdkHash)

	cjvHome := t.TempDir()
	settingsDir := filepath.Join(cjvHome, ".cjv")
	require.NoError(t, os.MkdirAll(settingsDir, 0o755))
	settingsContent := fmt.Sprintf("dist_server = %q\nauto_install = false\nauto_self_update = \"disable\"\n", server.URL+"/corp/cjv")
	require.NoError(t, os.WriteFile(filepath.Join(settingsDir, "settings.toml"), []byte(settingsContent), 0o644))

	binDir := filepath.Join(cjvHome, "bin")
	require.NoError(t, os.MkdirAll(binDir, 0o755))
	copyBinary(t, binary, filepath.Join(binDir, sdktools.CjvBinaryName()))

	// 1. list-remote --channel cjcj filters out 0.0.1 and surfaces 0.0.2; --channel all shows all 4 channels.
	stdout, stderr, err := runCJV(t, binary, cjvHome, "--json", "toolchain", "list-remote", "--channel", "cjcj")
	require.NoError(t, err, "stderr=%s", stderr)
	assert.Contains(t, stdout, `"channel":"cjcj"`)
	assert.Contains(t, stdout, `"0.0.2"`)
	assert.NotContains(t, stdout, `"0.0.1"`)

	stdout, stderr, err = runCJV(t, binary, cjvHome, "--json", "toolchain", "list-remote", "--channel", "all")
	require.NoError(t, err, "stderr=%s", stderr)
	for _, ch := range []string{`"lts"`, `"sts"`, `"nightly"`, `"cjcj"`} {
		assert.Contains(t, stdout, ch)
	}

	// 2. Reject < 0.0.2 concrete cjcj version and keep bare versions strictly isolated from cjcj.
	var errEnvelope struct {
		Error cjverr.ErrorInfo `json:"error"`
	}
	stdout, _, err = runCJV(t, binary, cjvHome, "--json", "install", "cjcj-0.0.1")
	require.Error(t, err)
	require.NoError(t, json.Unmarshal([]byte(stdout), &errEnvelope), stdout)
	assert.Equal(t, cjverr.ErrorCodeUnsupportedChannelVersion, errEnvelope.Error.Code)

	stdout, _, err = runCJV(t, binary, cjvHome, "--json", "install", "0.0.2")
	require.Error(t, err)
	require.NoError(t, json.Unmarshal([]byte(stdout), &errEnvelope), stdout)
	assert.Equal(t, cjverr.ErrorCodeVersionNotFound, errEnvelope.Error.Code)

	// 3. Install tracking cjcj and pinned cjcj-0.0.2 with stdx + wasm cross target.
	stdout, stderr, err = runCJV(t, binary, cjvHome, "install", "cjcj")
	require.NoError(t, err, "stdout=%s stderr=%s", stdout, stderr)

	stdout, stderr, err = runCJV(t, binary, cjvHome, "install", "cjcj-0.0.2", "-c", "stdx", "-t", "wasm")
	require.NoError(t, err, "stdout=%s stderr=%s", stdout, stderr)

	wasmTuple, err := sdktarget.CurrentTargetTuple("", "wasm")
	require.NoError(t, err)
	assert.DirExists(t, filepath.Join(cjvHome, "toolchains", "cjcj-0.0.2-"+wasmTuple))
	assert.DirExists(t, filepath.Join(cjvHome, "stdx", "cjcj-0.0.2-"+wasmTuple, "dynamic"))

	// 4. Execute proxy binaries directly for cjc, cjpm, cjcompat, and cjhead!
	stdout, stderr, err = runCJV(t, binary, cjvHome, "default", "cjcj")
	require.NoError(t, err, "stdout=%s stderr=%s", stdout, stderr)

	for _, tool := range []string{"cjc", "cjpm", "cjcompat", "cjhead"} {
		proxyBin := filepath.Join(binDir, sdktools.PlatformBinaryName(tool))
		require.FileExists(t, proxyBin)
		cmd := exec.Command(proxyBin)
		cmd.Env = append(os.Environ(),
			"CJV_HOME="+cjvHome,
			"HOME="+cjvHome,
			"USERPROFILE="+cjvHome,
			"CJV_CONFIG_FILE=",
			"CJV_FALLBACK_SETTINGS="+filepath.Join(cjvHome, "missing-fallback.toml"),
			"CJV_NO_PATH_SETUP=1",
		)
		out, runErr := cmd.CombinedOutput()
		require.NoError(t, runErr, "%s output: %s", tool, string(out))
		assert.Equal(t, tool+" stub", strings.TrimSpace(string(out)))
	}

	// 5. Pin cjcj in a project directory and verify pin --check.
	projectDir := t.TempDir()
	runInProject := func(args ...string) (string, string, error) {
		cmd := exec.Command(binary, args...)
		cmd.Dir = projectDir
		cmd.Env = append(os.Environ(),
			"CJV_HOME="+cjvHome,
			"HOME="+cjvHome,
			"USERPROFILE="+cjvHome,
			"CJV_CONFIG_FILE=",
			"CJV_FALLBACK_SETTINGS="+filepath.Join(cjvHome, "missing-fallback.toml"),
			"CJV_LANG=en",
			"CJV_NO_PATH_SETUP=1",
		)
		var outBuf, errBuf strings.Builder
		cmd.Stdout = &outBuf
		cmd.Stderr = &errBuf
		runErr := cmd.Run()
		return outBuf.String(), errBuf.String(), runErr
	}

	stdout, stderr, err = runInProject("pin", "cjcj")
	require.NoError(t, err, "stdout=%s stderr=%s", stdout, stderr)
	pinnedFile, err := config.ParseToolchainFile(filepath.Join(projectDir, config.ToolchainFileName))
	require.NoError(t, err)
	assert.Equal(t, "cjcj-0.0.2", pinnedFile.Toolchain.Channel)

	stdout, stderr, err = runInProject("pin", "--check")
	require.NoError(t, err, "stdout=%s stderr=%s", stdout, stderr)
}
