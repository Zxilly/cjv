package lifecycle

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/Zxilly/cjv/internal/cjverr"
	"github.com/Zxilly/cjv/internal/component"
	"github.com/Zxilly/cjv/internal/config"
	"github.com/Zxilly/cjv/internal/fsops"
	sdktarget "github.com/Zxilly/cjv/internal/target"
	"github.com/Zxilly/cjv/internal/toolchain"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRemoveToolchain_UpdatesOverridesAndSelectsNewDefault(t *testing.T) {
	t.Run("clears matching overrides and selects healthy host default", func(t *testing.T) {
		home := setupHome(t)
		require.NoError(t, toolchain.RecoverHome())

		for _, name := range []string{"lts-1.0.5", "sts-2.0.0", "lts-1.0.5-linux-x64-ohos", "lts"} {
			require.NoError(t, os.MkdirAll(filepath.Join(home, "toolchains", name), 0o755))
		}
		// Write valid installation records for versioned SDKs, leaving "lts" damaged (no toolchain.toml).
		for _, name := range []string{"lts-1.0.5", "sts-2.0.0"} {
			require.NoError(t, toolchain.WriteInstallation(filepath.Join(home, "toolchains", name), toolchain.Installation{Release: name}))
		}

		settings := config.DefaultSettings()
		settings.DefaultToolchain = "lts-1.0.5"
		settings.Overrides["C:\\proj-a"] = "lts-1.0.5"
		settings.Overrides["C:\\proj-b"] = "sts-2.0.0"
		require.NoError(t, config.SaveSettings(&settings, filepath.Join(home, ".cjv", "settings.toml")))

		require.NoError(t, RemoveToolchain("lts-1.0.5"))

		reloaded := readSettingsChoices(t)
		assert.Equal(t, "sts-2.0.0", reloaded.DefaultToolchain, "must skip damaged tracking root 'lts' and target variant")
		assert.NotContains(t, reloaded.Overrides, "C:\\proj-a")
		assert.Equal(t, "sts-2.0.0", reloaded.Overrides["C:\\proj-b"])
	})

	t.Run("clears default when only target variants or damaged roots remain", func(t *testing.T) {
		home := setupHome(t)
		require.NoError(t, toolchain.RecoverHome())

		require.NoError(t, os.MkdirAll(filepath.Join(home, "toolchains", "lts-1.0.5"), 0o755))
		require.NoError(t, toolchain.WriteInstallation(filepath.Join(home, "toolchains", "lts-1.0.5"), toolchain.Installation{Release: "lts-1.0.5"}))
		require.NoError(t, os.MkdirAll(filepath.Join(home, "toolchains", "lts-1.0.5-linux-x64-ohos"), 0o755))

		settings := config.DefaultSettings()
		settings.DefaultToolchain = "lts-1.0.5"
		require.NoError(t, config.SaveSettings(&settings, filepath.Join(home, ".cjv", "settings.toml")))

		require.NoError(t, RemoveToolchain("lts-1.0.5"))
		assert.Empty(t, readSettingsChoices(t).DefaultToolchain)
	})

	t.Run("missing toolchain returns ToolchainNotInstalledError", func(t *testing.T) {
		setupHome(t)
		var notInstalled *cjverr.ToolchainNotInstalledError
		require.ErrorAs(t, RemoveToolchain("lts-9.9.9"), &notInstalled)
	})
}

func TestRemoveToolchain_HostRemovesOnlyOwnedTargets(t *testing.T) {
	home := setupHome(t)
	dyn := newDynamicReleaseServer(t)
	dyn.selectRelease(t, "1.0.0", "ohos")

	require.NoError(t, Install(t.Context(), InstallRequest{Toolchain: "sts", Targets: []string{"ohos"}}, Options{}))
	tuple, err := sdktarget.CurrentTargetTuple("", "ohos")
	require.NoError(t, err)
	owned := "sts-" + tuple
	roots, err := component.RootsFor(owned)
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(roots.DocsDir, 0o755))
	require.NoError(t, os.MkdirAll(roots.StdxDir, 0o755))

	// Unrelated target variant must be retained.
	unrelated := filepath.Join(home, "toolchains", "lts-1.0.5-"+tuple)
	require.NoError(t, os.MkdirAll(unrelated, 0o755))
	require.NoError(t, toolchain.WriteInstallation(unrelated, toolchain.Installation{Release: "lts-1.0.5-" + tuple, Tuple: tuple}))

	// Damage owned target's toolchain.toml to verify damaged owned targets are still retired with their host.
	require.NoError(t, os.WriteFile(filepath.Join(roots.TcDir, ".cjv", "toolchain.toml"), []byte("broken = ["), 0o644))

	require.NoError(t, RemoveToolchain("sts"))
	assert.NoDirExists(t, filepath.Join(home, "toolchains", "sts"))
	assert.NoDirExists(t, roots.TcDir)
	assert.NoDirExists(t, roots.DocsDir)
	assert.NoDirExists(t, roots.StdxDir)
	assert.DirExists(t, unrelated)
}

func TestHostGroupRemovalRestoresHostWhenLaterTargetIsBusy(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows directory handle blocks target retirement")
	}
	home := setupHome(t)
	dyn := newDynamicReleaseServer(t)
	dyn.selectRelease(t, "1.0.0", "ohos")
	require.NoError(t, Install(t.Context(), InstallRequest{Toolchain: "sts", Targets: []string{"ohos"}}, Options{}))

	tuple, err := sdktarget.CurrentTargetTuple("", "ohos")
	require.NoError(t, err)
	before := readSettingsChoices(t)

	t.Chdir(filepath.Join(home, "toolchains", "sts-"+tuple))
	err = RemoveToolchain("sts")
	require.Error(t, err)

	assert.Equal(t, "sts-1.0.0", readReleaseRecord(t, home, "sts").Release)
	assert.Equal(t, "sts-1.0.0-"+tuple, readReleaseRecord(t, home, "sts-"+tuple).Release)
	assert.Equal(t, before, readSettingsChoices(t))

	require.NoError(t, os.Chdir(home))
	require.NoError(t, RemoveToolchain("sts"))
	assert.NoDirExists(t, filepath.Join(home, "toolchains", "sts"))
	assert.NoDirExists(t, filepath.Join(home, "toolchains", "sts-"+tuple))
}

func TestRemoveToolchain_UnlinksSymlinkOrJunctionPreservingUserSource(t *testing.T) {
	home := setupHome(t)
	userSource := t.TempDir()
	marker := filepath.Join(userSource, "user-content.txt")
	require.NoError(t, os.WriteFile(marker, []byte("keep-me"), 0o644))

	roots, err := component.RootsFor("user-sdk")
	require.NoError(t, err)
	require.NoError(t, fsops.SymlinkOrJunction(userSource, roots.TcDir))

	sf, err := config.DefaultSettingsFile()
	require.NoError(t, err)
	name := "user-sdk"
	_, err = sf.Update(config.SettingsUpdate{
		DefaultToolchain: &name,
		Overrides:        map[string]string{filepath.Join(home, "proj"): name},
	})
	require.NoError(t, err)

	// Side component root blocks unlinking without altering link or settings.
	require.NoError(t, os.MkdirAll(roots.DocsDir, 0o755))
	require.ErrorContains(t, RemoveToolchain("user-sdk"), "component root")
	require.NoError(t, os.RemoveAll(roots.DocsDir))
	assert.Equal(t, "user-sdk", readSettingsChoices(t).DefaultToolchain)

	// Unlinking removes link, preserves userSource, and clears settings references.
	require.NoError(t, RemoveToolchain("user-sdk"))
	_, err = os.Lstat(roots.TcDir)
	require.ErrorIs(t, err, os.ErrNotExist)
	assert.FileExists(t, marker)
	data, err := os.ReadFile(marker)
	require.NoError(t, err)
	assert.Equal(t, "keep-me", string(data))

	after := readSettingsChoices(t)
	assert.Empty(t, after.DefaultToolchain)
	assert.NotContains(t, after.Overrides, filepath.Join(home, "proj"))

	// RecoverHome must not resurrect an unlinked SDK.
	require.NoError(t, toolchain.RecoverHome())
	_, err = os.Lstat(roots.TcDir)
	require.ErrorIs(t, err, os.ErrNotExist)
}

func TestRemoveToolchain_RollsBackWhenSettingsWriteFails(t *testing.T) {
	t.Run("managed SDK and components roll back when settings.toml fails", func(t *testing.T) {
		home := setupHome(t)
		require.NoError(t, toolchain.RecoverHome())

		roots, err := component.RootsFor("lts-1.0.5")
		require.NoError(t, err)
		for _, dir := range []string{roots.TcDir, roots.DocsDir, roots.StdxDir} {
			require.NoError(t, os.MkdirAll(dir, 0o755))
			require.NoError(t, os.WriteFile(filepath.Join(dir, "payload.txt"), []byte("keep"), 0o644))
		}
		require.NoError(t, toolchain.WriteInstallation(roots.TcDir, toolchain.Installation{Release: "lts-1.0.5"}))

		settingsPath := filepath.Join(home, ".cjv", "settings.toml")
		settings := config.DefaultSettings()
		settings.DefaultToolchain = "lts-1.0.5"
		require.NoError(t, config.SaveSettings(&settings, settingsPath))

		// Corrupt settings.toml on disk so sf.MutateContext fails during publish.
		require.NoError(t, os.WriteFile(settingsPath, []byte("[[[corrupt"), 0o644))
		sf, err := config.DefaultSettingsFile()
		require.NoError(t, err)
		sf.Invalidate()

		require.Error(t, RemoveToolchain("lts-1.0.5"))
		for _, dir := range []string{roots.TcDir, roots.DocsDir, roots.StdxDir} {
			assert.FileExists(t, filepath.Join(dir, "payload.txt"))
			assert.NoDirExists(t, config.BackupDir(dir))
		}
		assert.NoFileExists(t, filepath.Join(home, ".lifecycle.tx"))
	})

	t.Run("custom linked SDK rolls back link when settings.toml fails", func(t *testing.T) {
		home := setupHome(t)
		userSource := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(userSource, "cjc"), []byte("bin"), 0o755))

		roots, err := component.RootsFor("user-sdk")
		require.NoError(t, err)
		require.NoError(t, fsops.SymlinkOrJunction(userSource, roots.TcDir))

		settingsPath := filepath.Join(home, ".cjv", "settings.toml")
		require.NoError(t, os.MkdirAll(filepath.Dir(settingsPath), 0o755))
		require.NoError(t, os.WriteFile(settingsPath, []byte("[[[corrupt"), 0o644))
		sf, err := config.DefaultSettingsFile()
		require.NoError(t, err)
		sf.Invalidate()

		require.Error(t, RemoveToolchain("user-sdk"))
		info, err := os.Lstat(roots.TcDir)
		require.NoError(t, err)
		assert.True(t, fsops.IsLink(info))
		assert.NoDirExists(t, config.BackupDir(roots.TcDir))
		assert.FileExists(t, filepath.Join(userSource, "cjc"))
	})
}

func TestRemoveToolchain_LegacyCJCJCustomNamesAndBareCJCJSymlink(t *testing.T) {
	t.Run("removes legacy cjcj-local custom directory and clears settings", func(t *testing.T) {
		home := setupHome(t)
		require.NoError(t, toolchain.RecoverHome())

		legacyDir := filepath.Join(home, "toolchains", "cjcj-local")
		require.NoError(t, os.MkdirAll(legacyDir, 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(legacyDir, "marker.txt"), []byte("legacy"), 0o644))

		settings := config.DefaultSettings()
		settings.DefaultToolchain = "cjcj-local"
		settings.Overrides[filepath.Join(home, "proj")] = "cjcj-local"
		require.NoError(t, config.SaveSettings(&settings, filepath.Join(home, ".cjv", "settings.toml")))

		require.NoError(t, PrepareToolchainRemoval("cjcj-local"))
		require.NoError(t, RemoveToolchain("cjcj-local"))
		assert.NoDirExists(t, legacyDir)

		after := readSettingsChoices(t)
		assert.Empty(t, after.DefaultToolchain)
		assert.Empty(t, after.Overrides)
	})

	t.Run("removes bare cjcj symlink including dangling target without toolchain.toml", func(t *testing.T) {
		home := setupHome(t)
		require.NoError(t, toolchain.RecoverHome())

		userSource := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(userSource, "keep.txt"), []byte("user"), 0o644))
		cjcjLink := filepath.Join(home, "toolchains", "cjcj")
		require.NoError(t, fsops.SymlinkOrJunction(userSource, cjcjLink))

		require.NoError(t, PrepareToolchainRemoval("cjcj"))
		require.NoError(t, RemoveToolchain("cjcj"))
		_, err := os.Lstat(cjcjLink)
		require.ErrorIs(t, err, os.ErrNotExist)
		assert.FileExists(t, filepath.Join(userSource, "keep.txt"))

		// Also verify a dangling bare "cjcj" link can be uninstalled cleanly.
		danglingTarget := filepath.Join(t.TempDir(), "will-be-deleted")
		require.NoError(t, os.MkdirAll(danglingTarget, 0o755))
		require.NoError(t, fsops.SymlinkOrJunction(danglingTarget, cjcjLink))
		require.NoError(t, os.RemoveAll(danglingTarget))

		require.NoError(t, PrepareToolchainRemoval("cjcj"))
		require.NoError(t, RemoveToolchain("cjcj"))
		_, err = os.Lstat(cjcjLink)
		require.ErrorIs(t, err, os.ErrNotExist)
	})

	t.Run("nonexistent cjcj-local or cjcj-0.0.1 still returns UnsupportedChannelVersionError", func(t *testing.T) {
		setupHome(t)
		for _, bad := range []string{"cjcj-local", "cjcj-0.0.1"} {
			var unsupported *cjverr.UnsupportedChannelVersionError
			require.ErrorAs(t, PrepareToolchainRemoval(bad), &unsupported, bad)
			require.ErrorAs(t, RemoveToolchain(bad), &unsupported, bad)
		}
	})
}

func TestRemoveToolchainContext_HonorsCanceledContext(t *testing.T) {
	home := setupHome(t)
	tcDir := filepath.Join(home, "toolchains", "lts-1.0.5")
	require.NoError(t, os.MkdirAll(tcDir, 0o755))
	require.NoError(t, toolchain.WriteInstallation(tcDir, toolchain.Installation{Release: "lts-1.0.5"}))

	held, err := toolchain.LockHome(t.Context())
	require.NoError(t, err)
	t.Cleanup(func() { _ = held.Close() })

	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Millisecond)
	defer cancel()
	require.ErrorIs(t, RemoveToolchainContext(ctx, "lts-1.0.5"), context.DeadlineExceeded)
	assert.DirExists(t, tcDir)
}
