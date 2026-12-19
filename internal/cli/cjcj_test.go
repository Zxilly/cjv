package cli

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Zxilly/cjv/internal/cjverr"
	"github.com/Zxilly/cjv/internal/config"
	"github.com/Zxilly/cjv/internal/config/configtest"
	"github.com/Zxilly/cjv/internal/dist"
	"github.com/Zxilly/cjv/internal/sdktools"
	sdktarget "github.com/Zxilly/cjv/internal/target"
	"github.com/Zxilly/cjv/internal/testutil"
	"github.com/Zxilly/cjv/internal/toolchain"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func setupCJCJDistServer(t *testing.T, withCJCJ bool) (string, *httptest.Server) {
	t.Helper()
	home := t.TempDir()
	configtest.Isolate(t, home)
	t.Setenv(config.EnvNoPathSetup, "1")
	t.Setenv(config.EnvDistServer, "")
	t.Setenv(config.EnvFallbackSettings, filepath.Join(home, "missing-fallback.toml"))

	hostTuple, err := sdktarget.CurrentHostTuple("")
	require.NoError(t, err)
	wasmTuple, err := sdktarget.CurrentTargetTuple("", "wasm")
	require.NoError(t, err)
	hostID, err := sdktarget.ParseIdentity(hostTuple)
	require.NoError(t, err)
	hostStdxPlatform, err := hostID.StdxPlatform()
	require.NoError(t, err)

	sdkArchive, sdkHash := testutil.MockTarGz(t, map[string]string{
		"cangjie/bin/" + sdktools.PlatformBinaryName("cjc"):            "cjcj compiler",
		"cangjie/tools/bin/" + sdktools.PlatformBinaryName("cjpm"):     "cjcj pm",
		"cangjie/tools/bin/" + sdktools.PlatformBinaryName("cjcompat"): "cjcj compat",
		"cangjie/tools/bin/" + sdktools.PlatformBinaryName("cjhead"):   "cjcj head",
	})
	stdxArchive, stdxHash := testutil.MockTarGz(t, map[string]string{
		"stdx/dynamic/stdx/libstdx.so": "cjcj stdx dynamic",
		"stdx/static/stdx/libstdx.a":   "cjcj stdx static",
	})

	dl := dist.DownloadInfo{Name: "sdk.tar.gz", URL: "sdk.tar.gz", SHA256: sdkHash}
	stdxDL := dist.ComponentInfo{Name: "stdx.tar.gz", URL: "stdx.tar.gz", SHA256: stdxHash}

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
		// Include 0.0.1 to verify manifest filtering promotes >= 0.0.2 and drops 0.0.1.
		Latest: "0.0.1",
		Versions: map[string]map[string]dist.DownloadInfo{
			"0.0.1": {hostTuple: dl},
			"0.0.2": {
				hostTuple: dl,
				wasmTuple: dl,
			},
			"0.0.3": {hostTuple: dl},
		},
		Components: map[string]dist.ComponentSet{
			"0.0.2": {
				Stdx: map[string]dist.ComponentInfo{
					hostStdxPlatform: stdxDL,
					"wasm32-wasi":    stdxDL,
				},
			},
			"0.0.3": {
				Stdx: map[string]dist.ComponentInfo{
					hostStdxPlatform: stdxDL,
				},
			},
		},
	}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/corp/cjv/versions.json":
			_ = json.NewEncoder(w).Encode(versionsDoc)
		case "/corp/cjv/nightly.json":
			_ = json.NewEncoder(w).Encode(nightlyDoc)
		case "/corp/cjv/cjcj.json":
			if !withCJCJ {
				http.NotFound(w, r)
				return
			}
			_ = json.NewEncoder(w).Encode(cjcjDoc)
		case "/corp/cjv/sdk.tar.gz":
			_, _ = w.Write(sdkArchive)
		case "/corp/cjv/stdx.tar.gz":
			_, _ = w.Write(stdxArchive)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)

	settings := config.DefaultSettings()
	settings.DistServer = server.URL + "/corp/cjv"
	require.NoError(t, config.SaveSettings(&settings, filepath.Join(home, ".cjv", "settings.toml")))
	config.ResetDefaultSettingsFileCache()
	t.Cleanup(config.ResetDefaultSettingsFileCache)
	return home, server
}

func TestCJCJInstallWithStdxAndWasmTarget(t *testing.T) {
	home, _ := setupCJCJDistServer(t, true)
	t.Chdir(t.TempDir())

	// 1. Install tracking cjcj (resolves 0.0.3 after filtering 0.0.1).
	out, err := executeCLI(t, "--json", "install", "cjcj")
	require.NoError(t, err, out)
	record, err := toolchain.ReadInstallation(filepath.Join(home, "toolchains", "cjcj"))
	require.NoError(t, err)
	assert.Equal(t, "cjcj-0.0.3", record.Release)

	// Verify cjcompat and cjhead resolve via `cjv which`.
	for _, tool := range []string{"cjc", "cjpm", "cjcompat", "cjhead"} {
		whichOut, whichErr := executeCLI(t, "+cjcj", "which", tool)
		require.NoError(t, whichErr, tool)
		assert.Contains(t, strings.TrimSpace(whichOut), sdktools.PlatformBinaryName(tool))
	}

	// 2. Install pinned cjcj-0.0.2 with stdx and wasm cross target.
	out, err = executeCLI(t, "--json", "install", "cjcj-0.0.2", "-c", "stdx", "-t", "wasm")
	require.NoError(t, err, out)

	wasmTuple, err := sdktarget.CurrentTargetTuple("", "wasm")
	require.NoError(t, err)
	wasmName := "cjcj-0.0.2-" + wasmTuple
	assert.DirExists(t, filepath.Join(home, "toolchains", "cjcj-0.0.2"))
	assert.DirExists(t, filepath.Join(home, "toolchains", wasmName))
	assert.DirExists(t, filepath.Join(home, "stdx", wasmName, "dynamic"))

	// Component list on cjcj reports only stdx (no docs or stdx-docs).
	compOut, err := executeCLI(t, "component", "list", "--toolchain", "cjcj-0.0.2", "--names-only")
	require.NoError(t, err)
	assert.Equal(t, []string{"stdx"}, strings.Fields(compOut))

	// Target list on cjcj-0.0.2 reports wasm as installed.
	targetOut, err := executeCLI(t, "--json", "target", "list", "--toolchain", "cjcj-0.0.2")
	require.NoError(t, err)
	var targets targetListResult
	require.NoError(t, json.Unmarshal([]byte(targetOut), &targets))
	assert.Equal(t, []targetEntry{{Name: "wasm", Installed: true}}, targets.Targets)
}

func TestCJCJVersionFloorAndBareVersionIsolation(t *testing.T) {
	setupCJCJDistServer(t, true)
	t.Chdir(t.TempDir())

	// Reject cjcj-0.0.1 with structured UNSUPPORTED_CHANNEL_VERSION JSON error.
	out, err := executeCLI(t, "--json", "install", "cjcj-0.0.1")
	require.Error(t, err)
	var envelope struct {
		Error cjverr.ErrorInfo `json:"error"`
	}
	require.NoError(t, json.Unmarshal([]byte(out), &envelope), out)
	assert.Equal(t, cjverr.ErrorCodeUnsupportedChannelVersion, envelope.Error.Code)
	assert.Equal(t, "cjcj", envelope.Error.Details["channel"])
	assert.Equal(t, "0.0.1", envelope.Error.Details["version"])
	assert.Equal(t, "0.0.2", envelope.Error.Details["min_version"])

	// Bare version 0.0.2 and bare minor selector 0.0 must NEVER resolve cjcj.
	for _, bare := range []string{"0.0.2", "0.0"} {
		bareOut, bareErr := executeCLI(t, "--json", "install", bare)
		require.Error(t, bareErr, bare)
		require.NoError(t, json.Unmarshal([]byte(bareOut), &envelope), bareOut)
		assert.Equal(t, cjverr.ErrorCodeVersionNotFound, envelope.Error.Code, bare)
	}
}

func TestCJCJListRemoteAndPin(t *testing.T) {
	t.Run("with cjcj.json present", func(t *testing.T) {
		setupCJCJDistServer(t, true)
		projectDir := t.TempDir()
		t.Chdir(projectDir)

		// --channel cjcj lists surviving >= 0.0.2 versions only.
		out, err := executeCLI(t, "--json", "toolchain", "list-remote", "--channel", "cjcj")
		require.NoError(t, err, out)
		var single toolchainListRemoteResult
		require.NoError(t, json.Unmarshal([]byte(out), &single))
		require.Len(t, single.Channels, 1)
		assert.Equal(t, "cjcj", single.Channels[0].Channel)
		assert.Equal(t, "0.0.3", single.Channels[0].Latest)
		assert.Equal(t, []string{"0.0.3", "0.0.2"}, single.Channels[0].Versions)

		// --channel all includes all 4 channels (lts, sts, nightly, cjcj).
		out, err = executeCLI(t, "--json", "toolchain", "list-remote", "--channel", "all")
		require.NoError(t, err, out)
		var all toolchainListRemoteResult
		require.NoError(t, json.Unmarshal([]byte(out), &all))
		require.Len(t, all.Channels, 4)
		assert.Equal(t, "cjcj", all.Channels[3].Channel)

		// pin cjcj writes concrete cjcj-0.0.3 and passes pin --check.
		pinOut, err := executeCLI(t, "--json", "pin", "cjcj")
		require.NoError(t, err, pinOut)
		var pinned pinResult
		require.NoError(t, json.Unmarshal([]byte(pinOut), &pinned))
		assert.Equal(t, "cjcj-0.0.3", pinned.Toolchain)

		file, err := config.ParseToolchainFile(filepath.Join(projectDir, config.ToolchainFileName))
		require.NoError(t, err)
		assert.Equal(t, "cjcj-0.0.3", file.Toolchain.Channel)

		checkOut, err := executeCLI(t, "--json", "pin", "--check")
		require.NoError(t, err, checkOut)

		// pin cjcj-0.0 resolves minor selector to cjcj-0.0.3.
		require.NoError(t, os.Remove(filepath.Join(projectDir, config.ToolchainFileName)))
		pinOut, err = executeCLI(t, "--json", "pin", "cjcj-0.0")
		require.NoError(t, err, pinOut)
		require.NoError(t, json.Unmarshal([]byte(pinOut), &pinned))
		assert.Equal(t, "cjcj-0.0.3", pinned.Toolchain)
	})

	t.Run("without cjcj.json on legacy 3-channel dist_server", func(t *testing.T) {
		setupCJCJDistServer(t, false)
		t.Chdir(t.TempDir())

		// --channel all omits optional cjcj cleanly without error rows.
		out, err := executeCLI(t, "--json", "toolchain", "list-remote", "--channel", "all")
		require.NoError(t, err, out)
		var all toolchainListRemoteResult
		require.NoError(t, json.Unmarshal([]byte(out), &all))
		require.Len(t, all.Channels, 3)
		for _, ch := range all.Channels {
			assert.Empty(t, ch.Error)
			assert.NotEqual(t, "cjcj", ch.Channel)
		}

		// --channel all --all-platforms also omits optional cjcj cleanly.
		allPlatOut, err := executeCLI(t, "--json", "toolchain", "list-remote", "--channel", "all", "--all-platforms")
		require.NoError(t, err, allPlatOut)
		var allPlat toolchainListRemoteAllPlatformsResult
		require.NoError(t, json.Unmarshal([]byte(allPlatOut), &allPlat))
		require.Len(t, allPlat.Channels, 3)

		// Explicit --channel cjcj returns a non-zero error when cjcj is absent.
		_, err = executeCLI(t, "toolchain", "list-remote", "--channel", "cjcj")
		require.Error(t, err)
	})
}
