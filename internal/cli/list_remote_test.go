package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/Zxilly/cjv/internal/config"
	"github.com/Zxilly/cjv/internal/config/configtest"
	"github.com/Zxilly/cjv/internal/dist"
	sdktarget "github.com/Zxilly/cjv/internal/target"
	"github.com/Zxilly/cjv/internal/testutil"
	"github.com/Zxilly/cjv/internal/toolchain"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func listRemoteMockServer(t *testing.T) *httptest.Server {
	t.Helper()

	const sha = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	mkInfo := func(name string) dist.DownloadInfo {
		return dist.DownloadInfo{Name: name + ".zip", SHA256: sha, URL: "https://example.invalid/" + name + ".zip"}
	}
	hostKey, err := sdktarget.CurrentHostTuple("")
	require.NoError(t, err)
	hostOhos, err := sdktarget.CurrentTargetTuple("", "ohos")
	require.NoError(t, err)

	platformsForVersion := func(includeOhos bool) map[string]dist.DownloadInfo {
		m := map[string]dist.DownloadInfo{
			hostKey:        mkInfo(hostKey + "-x"),
			"darwin-arm64": mkInfo("darwin-arm64-x"),
			"win32-x64":    mkInfo("win32-x64-x"),
		}
		if includeOhos {
			m[hostOhos] = mkInfo(hostOhos + "-x")
		}
		return m
	}

	var manifest dist.Manifest
	manifest.Channels.LTS = dist.ChannelInfo{
		Latest: "1.0.5",
		Versions: map[string]map[string]dist.DownloadInfo{
			"1.0.5": platformsForVersion(true),
			"1.0.4": platformsForVersion(false),
			"1.0.0": {hostKey: mkInfo(hostKey + "-1.0.0")},
		},
	}
	manifest.Channels.STS = dist.ChannelInfo{
		Latest: "1.1.0-beta.23",
		Versions: map[string]map[string]dist.DownloadInfo{
			"1.1.0-beta.23": {
				hostKey:     mkInfo(hostKey + "-beta"),
				"win32-x64": mkInfo("win32-x64-beta"),
			},
			"1.0.0": {hostKey: mkInfo(hostKey + "-1.0.0")},
		},
	}
	nightly := dist.ChannelInfo{
		Latest: "1.2.0-alpha.2",
		Versions: map[string]map[string]dist.DownloadInfo{
			"1.2.0-alpha.2": platformsForVersion(true),
			"1.2.0-alpha.1": platformsForVersion(false),
		},
	}
	mux := http.NewServeMux()
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	mux.HandleFunc("/sdk-versions.json", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(manifest)
	})
	mux.HandleFunc("/nightly.json", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(nightly)
	})
	return server
}

func setupListRemote(t *testing.T) {
	t.Helper()
	home := t.TempDir()
	configtest.Isolate(t, home)
	require.NoError(t, config.EnsureDirs())
	server := listRemoteMockServer(t)
	settings := config.DefaultSettings()
	settings.ManifestURL = server.URL + "/sdk-versions.json"
	require.NoError(t, config.SaveSettings(&settings, filepath.Join(home, ".cjv", "settings.toml")))
}

func newTestListRemote() *listRemoteCmd {
	c := &listRemoteCmd{app: newBaseApp("dev", "")}
	c.command()
	return c
}

func newListRemoteCmd() (*cobra.Command, *bytes.Buffer) {
	cmd := &cobra.Command{}
	cmd.SetContext(context.Background())
	buf := &bytes.Buffer{}
	cmd.SetOut(buf)
	return cmd, buf
}

func TestListRemoteDefaultCurrentHost(t *testing.T) {
	c := newTestListRemote()
	setupListRemote(t)

	c.channel = "lts"
	cmd, buf := newListRemoteCmd()
	c.app.output.setJSONMode(true)
	require.NoError(t, c.run(cmd, nil))

	hostKey, err := sdktarget.CurrentHostTuple("")
	require.NoError(t, err)

	var got toolchainListRemoteResult
	require.NoError(t, json.Unmarshal(buf.Bytes(), &got))
	assert.Equal(t, hostKey, got.Target)
	require.Len(t, got.Channels, 1)
	assert.Equal(t, "lts", got.Channels[0].Channel)
	assert.Equal(t, "1.0.5", got.Channels[0].Latest)
	assert.Equal(t, []string{"1.0.5", "1.0.4", "1.0.0"}, got.Channels[0].Versions)
}

func TestListRemoteTargetComposesPlatformKey(t *testing.T) {
	c := newTestListRemote()
	setupListRemote(t)

	c.channel = "lts"
	c.target = "ohos"
	cmd, buf := newListRemoteCmd()
	c.app.output.setJSONMode(true)
	require.NoError(t, c.run(cmd, nil))

	expected, err := sdktarget.CurrentTargetTuple("", "ohos")
	require.NoError(t, err)

	var got toolchainListRemoteResult
	require.NoError(t, json.Unmarshal(buf.Bytes(), &got))
	assert.Equal(t, expected, got.Target)
	require.Len(t, got.Channels, 1)
	assert.Equal(t, []string{"1.0.5"}, got.Channels[0].Versions)
}

func TestListRemoteTargetWithChannelAllOmitsAbsentOptionalCJCJ(t *testing.T) {
	c := newTestListRemote()
	setupListRemote(t)

	c.target = "ohos"
	cmd, buf := newListRemoteCmd()
	c.app.output.setJSONMode(true)
	require.NoError(t, c.run(cmd, nil))

	var got toolchainListRemoteResult
	require.NoError(t, json.Unmarshal(buf.Bytes(), &got))
	require.Len(t, got.Channels, 3)
	assert.Equal(t, []string{"1.0.5"}, got.Channels[0].Versions)
	assert.Empty(t, got.Channels[1].Versions)
	assert.Empty(t, got.Channels[1].Error)
	assert.Equal(t, "nightly", got.Channels[2].Channel)
	assert.Equal(t, []string{"1.2.0-alpha.2"}, got.Channels[2].Versions)
}

func TestListRemoteNightlyChannelFiltersByTarget(t *testing.T) {
	c := newTestListRemote()
	setupListRemote(t)

	c.channel = "nightly"
	c.target = "ohos"
	cmd, buf := newListRemoteCmd()
	c.app.output.setJSONMode(true)
	require.NoError(t, c.run(cmd, nil))

	var got toolchainListRemoteResult
	require.NoError(t, json.Unmarshal(buf.Bytes(), &got))
	require.Len(t, got.Channels, 1)
	assert.Equal(t, []string{"1.2.0-alpha.2"}, got.Channels[0].Versions)
}

func TestListRemoteTargetAsHostKey_Rejected(t *testing.T) {
	c := newTestListRemote()
	setupListRemote(t)
	c.target = "linux-x64"
	cmd, _ := newListRemoteCmd()
	require.Error(t, c.run(cmd, nil))
}

func TestListRemoteLimitTruncates(t *testing.T) {
	c := newTestListRemote()
	setupListRemote(t)

	c.channel = "lts"
	c.limit = 2
	cmd, buf := newListRemoteCmd()
	c.app.output.setJSONMode(true)
	require.NoError(t, c.run(cmd, nil))

	var got toolchainListRemoteResult
	require.NoError(t, json.Unmarshal(buf.Bytes(), &got))
	require.Len(t, got.Channels, 1)
	assert.Equal(t, []string{"1.0.5", "1.0.4"}, got.Channels[0].Versions)
}

func TestListRemoteUnknownChannelFlag(t *testing.T) {
	c := newTestListRemote()
	setupListRemote(t)
	c.channel = "weekly"
	cmd, _ := newListRemoteCmd()
	err := c.run(cmd, nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "weekly")
}

func TestListRemoteNightlyUsesDistServerManifest(t *testing.T) {
	c := newTestListRemote()
	home := t.TempDir()
	configtest.Isolate(t, home)
	require.NoError(t, config.EnsureDirs())

	server := testutil.SplitNightlyMockServer(t)
	settings := config.DefaultSettings()
	settings.DistServer = server.URL + "/corp/cjv"
	require.NoError(t, config.SaveSettings(&settings, filepath.Join(home, ".cjv", "settings.toml")))

	c.channel = "nightly"
	cmd, buf := newListRemoteCmd()
	c.app.output.setJSONMode(true)
	require.NoError(t, c.run(cmd, nil))
	var got toolchainListRemoteResult
	require.NoError(t, json.Unmarshal(buf.Bytes(), &got))
	require.Len(t, got.Channels, 1)
	assert.Equal(t, "1.2.0-alpha.20260822010101", got.Channels[0].Latest)
	assert.Equal(t, []string{"1.2.0-alpha.20260822010101"}, got.Channels[0].Versions)

	c.app.output.setJSONMode(false)
	textCmd, textBuf := newListRemoteCmd()
	require.NoError(t, c.run(textCmd, nil))
	host, err := sdktarget.CurrentHostTuple("")
	require.NoError(t, err)
	assert.Contains(t, textBuf.String(), host)
}

func TestListRemoteAllPlatformsAndLimit(t *testing.T) {
	c := newTestListRemote()
	setupListRemote(t)

	c.allPlatforms = true
	c.channel = "lts"
	cmd, buf := newListRemoteCmd()
	c.app.output.setJSONMode(true)
	require.NoError(t, c.run(cmd, nil))

	var got toolchainListRemoteAllPlatformsResult
	require.NoError(t, json.Unmarshal(buf.Bytes(), &got))
	assert.True(t, got.AllPlatforms)
	require.Len(t, got.Channels, 1)
	lts := got.Channels[0]
	assert.Equal(t, "lts", lts.Channel)
	assert.Equal(t, "1.0.5", lts.Latest)

	hostTuple, err := sdktarget.CurrentHostTuple("")
	require.NoError(t, err)
	hostOhos, err := sdktarget.CurrentTargetTuple("", "ohos")
	require.NoError(t, err)

	tuples := make([]string, 0, len(lts.Platforms))
	for _, p := range lts.Platforms {
		tuples = append(tuples, p.Target)
	}
	assert.Contains(t, tuples, hostTuple)
	assert.Contains(t, tuples, hostOhos)
	assert.True(t, sort.StringsAreSorted(tuples))

	c.limit = 1
	cmd2, buf2 := newListRemoteCmd()
	require.NoError(t, c.run(cmd2, nil))
	var limited toolchainListRemoteAllPlatformsResult
	require.NoError(t, json.Unmarshal(buf2.Bytes(), &limited))
	for _, p := range limited.Channels[0].Platforms {
		assert.Len(t, p.Versions, 1)
	}
}

func TestListRemoteTextRendering(t *testing.T) {
	setupListRemote(t)
	hostKey, err := sdktarget.CurrentHostTuple("")
	require.NoError(t, err)
	hostOhos, err := sdktarget.CurrentTargetTuple("", "ohos")
	require.NoError(t, err)

	c := newTestListRemote()
	c.channel = "lts"
	cmd, buf := newListRemoteCmd()
	require.NoError(t, c.run(cmd, nil))
	assert.Contains(t, buf.String(), "lts")
	assert.Contains(t, buf.String(), "1.0.5")
	assert.Contains(t, buf.String(), hostKey)

	c.allPlatforms = true
	cmd2, buf2 := newListRemoteCmd()
	require.NoError(t, c.run(cmd2, nil))
	assert.Contains(t, buf2.String(), hostOhos)
	assert.Contains(t, buf2.String(), "1.0.4")
}

func TestParseListRemoteChannel(t *testing.T) {
	cases := []struct {
		in          string
		wantChan    toolchain.Channel
		wantAll     bool
		wantErr     bool
		errContains string
	}{
		{"all", toolchain.UnknownChannel, true, false, ""},
		{"  ALL  ", toolchain.UnknownChannel, true, false, ""},
		{"lts", toolchain.LTS, false, false, ""},
		{"sts", toolchain.STS, false, false, ""},
		{"nightly", toolchain.Nightly, false, false, ""},
		{"cjcj", toolchain.CJCJ, false, false, ""},
		{"CJCJ", toolchain.CJCJ, false, false, ""},
		{"weekly", toolchain.UnknownChannel, false, true, "weekly"},
		{"", toolchain.UnknownChannel, false, true, ""},
	}
	for _, tc := range cases {
		t.Run(tc.in, func(t *testing.T) {
			ch, all, err := parseListRemoteChannel(tc.in)
			if tc.wantErr {
				require.Error(t, err)
				if tc.errContains != "" {
					assert.Contains(t, err.Error(), tc.errContains)
				}
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.wantChan, ch)
			assert.Equal(t, tc.wantAll, all)
		})
	}
}

func TestListRemoteTargetMutuallyExclusiveWithAllPlatforms(t *testing.T) {
	configtest.Isolate(t, t.TempDir())
	require.NoError(t, config.EnsureDirs())

	_, err := executeCLI(t, "toolchain", "list-remote", "--all-platforms", "--target", "ohos")
	require.Error(t, err)
	assert.True(t, strings.Contains(err.Error(), "none of the others") || strings.Contains(err.Error(), "mutually exclusive"))
}

func TestListRemoteDoesNotTouchLocalInstallationsOrWaitForHomeLock(t *testing.T) {
	setupListRemote(t)
	lock, err := toolchain.LockHome(t.Context())
	require.NoError(t, err)
	defer lock.Close() //nolint:errcheck

	home, err := config.Home()
	require.NoError(t, err)
	staging := filepath.Join(home, "toolchains", "sts.staging")
	require.NoError(t, os.MkdirAll(staging, 0o755))

	c := newTestListRemote()
	c.channel = "lts"
	cmd, output := newListRemoteCmd()
	result := make(chan error, 1)
	go func() { result <- c.run(cmd, nil) }()
	select {
	case err := <-result:
		require.NoError(t, err)
		require.Contains(t, output.String(), "1.0.5")
	case <-time.After(5 * time.Second):
		_ = lock.Close()
		<-result
		t.Fatal("remote catalog waited for local publication")
	}
	require.DirExists(t, staging)

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	cmd2, output2 := newListRemoteCmd()
	cmd2.SetContext(ctx)
	require.ErrorIs(t, c.run(cmd2, nil), context.Canceled)
	require.Empty(t, output2.String())
}
