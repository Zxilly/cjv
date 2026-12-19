package cli

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/Zxilly/cjv/internal/cjverr"
	"github.com/Zxilly/cjv/internal/config"
	"github.com/Zxilly/cjv/internal/config/configtest"
	"github.com/Zxilly/cjv/internal/dist"
	"github.com/Zxilly/cjv/internal/sdktools"
	"github.com/Zxilly/cjv/internal/selfupdate"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newTestSelfCommand(version, updateURL string, jsonMode bool) (*app, *cobra.Command) {
	a := newBaseApp(version, updateURL)
	a.output.setJSONMode(jsonMode)
	return a, a.newSelfCommand()
}

func findSubcommand(cmd *cobra.Command, name string) *cobra.Command {
	for _, child := range cmd.Commands() {
		if child.Name() == name {
			return child
		}
	}
	return nil
}

func TestSelfUpdateJSONReportsSkippedBuildWithoutLeakingText(t *testing.T) {
	for _, tc := range []struct {
		name, version, updateURL, status string
	}{
		{"unconfigured", "1.0.0", "", "skipped"},
		{"development", "dev", "https://example.invalid/owner/repo/releases", "dev"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			configtest.Isolate(t, t.TempDir())
			t.Setenv(config.EnvNoPathSetup, "1")

			leaked, err := os.CreateTemp(t.TempDir(), "stdout-*")
			require.NoError(t, err)
			previousStdout := os.Stdout
			os.Stdout = leaked
			t.Cleanup(func() {
				os.Stdout = previousStdout
				_ = leaked.Close()
			})
			var stdout bytes.Buffer
			_, cmd := newTestSelfCommand(tc.version, tc.updateURL, true)
			cmd.SetOut(&stdout)
			cmd.SetArgs([]string{"update"})
			require.NoError(t, cmd.Execute())
			data, err := os.ReadFile(leaked.Name())
			require.NoError(t, err)
			assert.Empty(t, string(data))
			var result selfupdate.Result
			require.NoError(t, json.Unmarshal(stdout.Bytes(), &result))
			assert.Equal(t, tc.version, result.Version)
			assert.False(t, result.Updated)
			assert.Equal(t, selfupdate.Status(tc.status), result.Status)
		})
	}
}

func TestSelfCommandWiresSubcommandsAndUninstallGuards(t *testing.T) {
	home := t.TempDir()
	configtest.Isolate(t, home)

	_, cmd := newTestSelfCommand("dev", "", false)
	assert.NotNil(t, findSubcommand(cmd, "update"))
	assert.NotNil(t, findSubcommand(cmd, "uninstall"))

	update := findSubcommand(cmd, "update")
	require.NoError(t, update.RunE(update, nil))
	assert.FileExists(t, filepath.Join(home, "bin", sdktools.CjvBinaryName()))
	assert.FileExists(t, filepath.Join(home, "bin", sdktools.PlatformBinaryName("cjc")))

	// CRITICAL safety check: if CJV_HOME points at an unmanaged directory without <home>/bin/cjv(.exe),
	// self uninstall --yes MUST reject it with SelfNotHome without creating bin/cjv or deleting user files.
	unmanagedDir := t.TempDir()
	preciousFile := filepath.Join(unmanagedDir, "precious.txt")
	require.NoError(t, os.WriteFile(preciousFile, []byte("do not delete"), 0o644))
	configtest.Isolate(t, unmanagedDir)
	_, guardCmd := newTestSelfCommand("dev", "", false)
	guardCmd.SetOut(io.Discard)
	guardCmd.SetErr(io.Discard)
	guardCmd.SilenceErrors = true
	guardCmd.SilenceUsage = true
	guardCmd.SetArgs([]string{"uninstall", "--yes"})
	require.Error(t, guardCmd.Execute())
	assert.FileExists(t, preciousFile)
	assert.NoFileExists(t, filepath.Join(unmanagedDir, "bin", sdktools.CjvBinaryName()))

	configtest.Isolate(t, home)
	oldUninstall := uninstallSelfHome
	oldCleanup := cleanupSelfPathEntries
	uninstallSelfHome = func(string) (bool, error) {
		return false, errors.New("remove failed")
	}
	cleanupCalled := false
	cleanupSelfPathEntries = func() {
		cleanupCalled = true
	}
	t.Cleanup(func() {
		uninstallSelfHome = oldUninstall
		cleanupSelfPathEntries = oldCleanup
	})

	_, failCmd := newTestSelfCommand("dev", "", false)
	failCmd.SetOut(io.Discard)
	failCmd.SetErr(io.Discard)
	failCmd.SilenceErrors = true
	failCmd.SilenceUsage = true
	failCmd.SetArgs([]string{"uninstall", "--yes"})
	require.Error(t, failCmd.Execute())
	assert.False(t, cleanupCalled)

	stopBeforeRemoval := errors.New("stop before removal")
	uninstallSelfHome = func(string) (bool, error) { return false, stopBeforeRemoval }
	_, first := newTestSelfCommand("dev", "", true)
	_, second := newTestSelfCommand("dev", "", true)
	for _, c := range []*cobra.Command{first, second} {
		c.SetOut(io.Discard)
		c.SetErr(io.Discard)
		c.SilenceErrors = true
		c.SilenceUsage = true
	}
	first.SetArgs([]string{"uninstall", "--yes"})
	require.ErrorIs(t, first.Execute(), stopBeforeRemoval)
	second.SetArgs([]string{"uninstall"})
	var unsupported *cjverr.UnsupportedForJSONError
	require.ErrorAs(t, second.Execute(), &unsupported)

	if !stdinIsTerminal() {
		uninstallSelfHome = func(string) (bool, error) {
			t.Fatal("unconfirmed noninteractive uninstall must not delete home")
			return false, nil
		}
		_, nonInteractive := newTestSelfCommand("dev", "", false)
		nonInteractive.SetOut(io.Discard)
		nonInteractive.SetErr(io.Discard)
		nonInteractive.SilenceErrors = true
		nonInteractive.SilenceUsage = true
		nonInteractive.SetArgs([]string{"uninstall"})
		require.ErrorContains(t, nonInteractive.Execute(), "--yes")
	}
}

func TestSelfUpdateReportsAppliedVersionAfterProxyRefresh(t *testing.T) {
	for _, blocked := range []bool{false, true} {
		t.Run(fmt.Sprintf("proxy-blocked=%t", blocked), func(t *testing.T) {
			home := t.TempDir()
			configtest.Isolate(t, home)
			t.Setenv(config.EnvMaxRetries, "0")
			binDir := filepath.Join(home, "bin")
			require.NoError(t, os.MkdirAll(binDir, 0o755))
			managed := filepath.Join(binDir, sdktools.CjvBinaryName())
			require.NoError(t, os.WriteFile(managed, []byte("old executable"), 0o755))
			if blocked {
				obstruction := filepath.Join(binDir, sdktools.PlatformBinaryName("cjc"))
				require.NoError(t, os.Mkdir(obstruction, 0o755))
				require.NoError(t, os.WriteFile(filepath.Join(obstruction, "keep"), []byte("obstruction"), 0o644))
			}
			updateURL := serveManagedUpdate(t)
			a, cmd := newTestSelfCommand("1.0.0", updateURL, true)
			var stdout, stderr bytes.Buffer
			cmd.SetOut(&stdout)
			cmd.SetErr(&stderr)
			cmd.SilenceErrors = true
			cmd.SilenceUsage = true
			cmd.SetArgs([]string{"update"})

			leaked, err := os.CreateTemp(t.TempDir(), "stdout-*")
			require.NoError(t, err)
			originalStdout := os.Stdout
			os.Stdout = leaked
			t.Cleanup(func() {
				os.Stdout = originalStdout
				_ = leaked.Close()
			})
			err = cmd.Execute()
			installed, readErr := os.ReadFile(managed)
			require.NoError(t, readErr)
			assert.Equal(t, "new executable", string(installed))
			if blocked {
				require.Error(t, err)
				assert.Contains(t, err.Error(), "1.1.0")
				require.ErrorIs(t, a.output.renderErrorTo(&stdout, &stderr, err), err)
				var envelope struct {
					Error struct {
						Code    string `json:"code"`
						Details struct {
							Version string `json:"version"`
							Updated bool   `json:"updated"`
							Status  string `json:"status"`
							Phase   string `json:"phase"`
						} `json:"details"`
					} `json:"error"`
				}
				require.NoError(t, json.Unmarshal(stdout.Bytes(), &envelope))
				assert.Equal(t, "SELF_UPDATE_FINALIZATION_FAILED", envelope.Error.Code)
				assert.Equal(t, "1.1.0", envelope.Error.Details.Version)
				assert.True(t, envelope.Error.Details.Updated)
				assert.Equal(t, "updated", envelope.Error.Details.Status)
				assert.Equal(t, "proxy-refresh", envelope.Error.Details.Phase)
			} else {
				require.NoError(t, err)
				var result selfupdate.Result
				require.NoError(t, json.Unmarshal(stdout.Bytes(), &result))
				assert.Equal(t, "1.1.0", result.Version)
				assert.True(t, result.Updated)
				for _, tool := range sdktools.AllProxyTools() {
					data, readErr := os.ReadFile(filepath.Join(binDir, sdktools.PlatformBinaryName(tool)))
					require.NoError(t, readErr)
					assert.Equal(t, "new executable", string(data))
				}
			}
			data, readErr := os.ReadFile(leaked.Name())
			require.NoError(t, readErr)
			assert.Empty(t, string(data))
			assert.Empty(t, stderr.String())
		})
	}
}

type managedUpdateTransport func(*http.Request) (*http.Response, error)

func (f managedUpdateTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func serveManagedUpdate(t *testing.T) string {
	t.Helper()
	var archive bytes.Buffer
	w := zip.NewWriter(&archive)
	for _, binary := range []string{"cjv", "cjv-mirror"} {
		f, err := w.Create(sdktools.PlatformBinaryName(binary))
		require.NoError(t, err)
		_, err = f.Write([]byte("new executable"))
		require.NoError(t, err)
	}
	require.NoError(t, w.Close())
	digest := fmt.Sprintf("%x", sha256.Sum256(archive.Bytes()))
	ext := ".tar.gz"
	if runtime.GOOS == "windows" {
		ext = ".zip"
	}
	assetNames := []string{
		fmt.Sprintf("cjv_%s_%s%s", runtime.GOOS, runtime.GOARCH, ext),
		fmt.Sprintf("cjv-mirror_%s_%s%s", runtime.GOOS, runtime.GOARCH, ext),
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/owner/repo/releases/latest":
			assets := []map[string]string{{"name": "checksums.txt", "browser_download_url": "http://" + r.Host + "/checksums.txt"}}
			for _, name := range assetNames {
				assets = append(assets, map[string]string{"name": name, "browser_download_url": "http://" + r.Host + "/" + name})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"tag_name": "v1.1.0", "assets": assets})
		case "/owner/repo/releases/latest":
			http.Redirect(w, r, "/owner/repo/releases/tag/v1.1.0", http.StatusFound)
		default:
			switch path.Base(r.URL.Path) {
			case "checksums.txt":
				for _, name := range assetNames {
					_, _ = fmt.Fprintf(w, "%s  %s\n", digest, name)
				}
			case assetNames[0], assetNames[1]:
				_, _ = w.Write(archive.Bytes())
			default:
				http.NotFound(w, r)
			}
		}
	}))
	t.Cleanup(server.Close)
	target, err := url.Parse(server.URL)
	require.NoError(t, err)
	client := dist.HTTPClient()
	previousTransport := client.Transport
	client.Transport = managedUpdateTransport(func(req *http.Request) (*http.Response, error) {
		clone := req.Clone(req.Context())
		if clone.URL.Host == "api.github.com" {
			clone.URL.Scheme, clone.URL.Host = target.Scheme, target.Host
		}
		if clone.URL.Host != target.Host {
			return nil, fmt.Errorf("unexpected non-local update URL: %s", clone.URL)
		}
		return http.DefaultTransport.RoundTrip(clone)
	})
	t.Cleanup(func() { client.Transport = previousTransport })
	return server.URL + "/owner/repo/releases"
}
