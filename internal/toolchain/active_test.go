package toolchain

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Zxilly/cjv/internal/cjverr"
	"github.com/Zxilly/cjv/internal/config"
	"github.com/Zxilly/cjv/internal/config/configtest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPrepareActiveRevalidatesInstallerResult(t *testing.T) {
	for _, installed := range []bool{false, true} {
		t.Run(map[bool]string{false: "empty-success", true: "published-host"}[installed], func(t *testing.T) {
			home := t.TempDir()
			configtest.Isolate(t, home)
			calls := 0
			dir, name, err := PrepareActive(t.Context(), "cjcj-0.0.2", func(ctx context.Context) error {
				calls++
				if installed {
					return os.MkdirAll(filepath.Join(home, "toolchains", "cjcj-0.0.2"), 0o755)
				}
				return nil
			})
			require.Equal(t, 1, calls)
			require.Equal(t, "cjcj-0.0.2", name)
			if installed {
				require.NoError(t, err)
				require.Equal(t, filepath.Join(home, "toolchains", name), dir)
			} else {
				var missing *cjverr.ToolchainNotInstalledError
				require.ErrorAs(t, err, &missing)
				require.Empty(t, dir)
			}
		})
	}
}

func TestPrepareActiveLockFreeFastPathWhileWriterHoldsLock(t *testing.T) {
	home := t.TempDir()
	configtest.Isolate(t, home)
	tcDir := filepath.Join(home, "toolchains", "cjcj")
	require.NoError(t, os.MkdirAll(tcDir, 0o755))
	require.NoError(t, WriteInstallation(tcDir, Installation{Release: "cjcj-0.0.2"}))
	require.NoError(t, RecoverHome())

	// Acquire the home writer lock and verify PrepareActive does NOT block on a steady-state hit!
	lock, err := LockHome(t.Context())
	require.NoError(t, err)
	t.Cleanup(func() { _ = lock.Close() })

	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	dir, display, err := PrepareActive(ctx, "cjcj", nil)
	require.NoError(t, err)
	assert.Equal(t, tcDir, dir)
	assert.Equal(t, "cjcj", display)
}

func TestPrepareActivePreservesErrorsAndRejectsInvalidHosts(t *testing.T) {
	home := t.TempDir()
	configtest.Isolate(t, home)
	expected := errors.New("download failed")
	_, _, err := PrepareActive(t.Context(), "lts-1.0.5", func(context.Context) error { return expected })
	require.ErrorIs(t, err, expected)

	missingPath := filepath.Join(home, "missing-absolute-sdk")
	_, _, err = PrepareActive(t.Context(), missingPath, func(context.Context) error {
		t.Fatal("missing custom path must not auto-install")
		return nil
	})
	require.ErrorIs(t, err, os.ErrNotExist)

	for _, tc := range []struct {
		name, record string
		file         bool
	}{
		{name: "sts"},
		{name: "sts", record: "broken = ["},
		{name: "sts", record: "release = 'lts-1.0.0'"},
		{name: "sts-1.0.0", record: "release = 'sts-2.0.0'"},
		{name: "custom-sdk", file: true},
	} {
		t.Run(tc.name+tc.record, func(t *testing.T) {
			h := t.TempDir()
			configtest.Isolate(t, h)
			require.NoError(t, RecoverHome())
			dir := filepath.Join(h, "toolchains", tc.name)
			require.NoError(t, os.MkdirAll(filepath.Dir(dir), 0o755))
			if tc.file {
				require.NoError(t, os.WriteFile(dir, []byte("not a dir"), 0o644))
			} else {
				require.NoError(t, os.MkdirAll(filepath.Join(dir, ".cjv"), 0o755))
				if tc.record != "" {
					require.NoError(t, os.WriteFile(filepath.Join(dir, installationFile), []byte(tc.record), 0o644))
				}
			}
			_, _, err := PrepareActive(t.Context(), tc.name, func(context.Context) error {
				t.Fatal("invalid installation must not trigger auto-install")
				return nil
			})
			require.Error(t, err)
			var missing *cjverr.ToolchainNotInstalledError
			require.NotErrorAs(t, err, &missing)
		})
	}
}

func TestSelectAndResolveActiveToolchain(t *testing.T) {
	home := t.TempDir()
	cwd := t.TempDir()
	configtest.Isolate(t, home)
	t.Chdir(cwd)

	require.NoError(t, os.MkdirAll(filepath.Join(home, "toolchains", "lts-1.0.5"), 0o755))
	require.NoError(t, os.MkdirAll(filepath.Join(home, "toolchains", "cjcj-0.0.2"), 0o755))

	settings := config.DefaultSettings()
	settings.DefaultToolchain = "lts-1.0.5"
	require.NoError(t, config.SaveSettings(&settings, filepath.Join(home, ".cjv", "settings.toml")))

	t.Setenv(config.EnvToolchain, "")
	dir, name, source, err := ResolveActiveToolchain()
	require.NoError(t, err)
	assert.Contains(t, dir, "lts-1.0.5")
	assert.Equal(t, "lts-1.0.5", name)
	assert.Equal(t, config.SourceDefault, source)

	t.Setenv(config.EnvToolchain, "cjcj-0.0.2")
	_, name, source, err = ResolveActiveToolchain()
	require.NoError(t, err)
	assert.Equal(t, "cjcj-0.0.2", name)
	assert.Equal(t, config.SourceEnv, source)

	// Target variant rejected
	t.Setenv(config.EnvToolchain, "sts-2.0.0-win32-x64-ohos")
	_, _, _, err = ResolveActiveToolchain()
	require.ErrorContains(t, err, "target variant")
}

func TestPrepareActiveWaitsOnPendingTxWithoutFuzzySelectorDowngrade(t *testing.T) {
	home := t.TempDir()
	configtest.Isolate(t, home)

	older := filepath.Join(home, "toolchains", "lts-1.0.0")
	newer := filepath.Join(home, "toolchains", "lts-1.0.5")
	require.NoError(t, os.MkdirAll(older, 0o755))
	require.NoError(t, os.MkdirAll(newer, 0o755))
	require.NoError(t, WriteInstallation(older, Installation{Release: "lts-1.0.0"}))
	require.NoError(t, WriteInstallation(newer, Installation{Release: "lts-1.0.5"}))
	require.NoError(t, RecoverHome())

	// Simulate an in-flight swap where lts-1.0.5 is momentarily at .old while HomeLock is held.
	lock, err := LockHome(t.Context())
	require.NoError(t, err)
	tx, err := BeginHomeTx([]string{newer}, nil)
	require.NoError(t, err)
	require.NoError(t, os.Rename(newer, config.BackupDir(newer)))

	type lookupRes struct {
		dir, name string
		err       error
	}
	ch := make(chan lookupRes, 1)
	go func() {
		d, n, e := PrepareActive(t.Context(), "lts-1.0", nil)
		ch <- lookupRes{d, n, e}
	}()

	select {
	case got := <-ch:
		t.Fatalf("PrepareActive returned early during in-flight swap: %+v", got)
	case <-time.After(60 * time.Millisecond):
	}

	require.NoError(t, os.Rename(config.BackupDir(newer), newer))
	require.NoError(t, tx.Commit())
	require.NoError(t, tx.Clear())
	require.NoError(t, lock.Close())

	got := <-ch
	require.NoError(t, got.err)
	assert.Equal(t, newer, got.dir)
	assert.Equal(t, "lts-1.0.5", got.name)
}
