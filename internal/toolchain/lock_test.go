package toolchain

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/Zxilly/cjv/internal/config"
	"github.com/Zxilly/cjv/internal/config/configtest"
	"github.com/Zxilly/cjv/internal/fsops"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRecoverHomeCleansStagingAndRestoresBackups(t *testing.T) {
	home := t.TempDir()
	configtest.Isolate(t, home)

	// Empty home is not an error
	require.NoError(t, RecoverHome())

	tcDir := filepath.Join(home, "toolchains")
	staging := filepath.Join(tcDir, "lts-1.0.6.staging")
	docsStaging := filepath.Join(home, "docs", "lts.staging")
	histStaging := filepath.Join(home, "history", "lts", "20261026T000000.000000000Z-aabbccddeeff.staging")
	backup := filepath.Join(tcDir, "sts-2.0.0.old")
	dotBackup := filepath.Join(tcDir, ".local-sdk.old")
	kept := filepath.Join(tcDir, "cjcj-0.0.2")
	keptBackup := filepath.Join(tcDir, "cjcj-0.0.2.old")
	stdxCompStage := filepath.Join(home, "stdx", ".cjv-comp-stage-123.staging")
	stdxBackup := filepath.Join(home, "stdx", "cjcj-0.0.2.old")
	nestedDocsStaging := filepath.Join(home, "docs", "lts-1.0.5", "main.staging")
	nestedDocsBackup := filepath.Join(home, "docs", "lts-1.0.5", "stdx.old")
	metaStaging := filepath.Join(kept, ".cjv", "components.staging")
	metaBackup := filepath.Join(kept, ".cjv", "components.old")

	for _, dir := range []string{
		staging, docsStaging, histStaging, backup, dotBackup, kept, keptBackup,
		stdxCompStage, stdxBackup, nestedDocsStaging, nestedDocsBackup, metaStaging, metaBackup,
	} {
		require.NoError(t, os.MkdirAll(dir, 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "file"), []byte("x"), 0o644))
	}

	require.NoError(t, RecoverHome())

	assert.NoDirExists(t, staging)
	assert.NoDirExists(t, docsStaging)
	assert.NoDirExists(t, histStaging)
	assert.DirExists(t, filepath.Join(tcDir, "sts-2.0.0"))
	assert.NoDirExists(t, backup)
	assert.DirExists(t, filepath.Join(tcDir, ".local-sdk"))
	assert.NoDirExists(t, dotBackup)
	assert.DirExists(t, kept)
	assert.DirExists(t, keptBackup)
	assert.NoDirExists(t, stdxCompStage)
	assert.DirExists(t, filepath.Join(home, "stdx", "cjcj-0.0.2"))
	assert.NoDirExists(t, stdxBackup)
	assert.NoDirExists(t, nestedDocsStaging)
	assert.DirExists(t, filepath.Join(home, "docs", "lts-1.0.5", "stdx"))
	assert.NoDirExists(t, nestedDocsBackup)
	assert.NoDirExists(t, metaStaging)
	assert.DirExists(t, filepath.Join(kept, ".cjv", "components"))
	assert.NoDirExists(t, metaBackup)
}

func TestLegacyMigrationPreservesSelectorsAndRollsBackObstructions(t *testing.T) {
	home := t.TempDir()
	configtest.Isolate(t, home)
	require.NoError(t, config.EnsureDirs())

	settings := config.DefaultSettings()
	settings.DefaultToolchain = "sts-1.0.0"
	settings.Overrides["project"] = "sts"
	sf, err := config.DefaultSettingsFile()
	require.NoError(t, err)
	require.NoError(t, sf.Save(&settings))
	before, err := os.ReadFile(sf.Path())
	require.NoError(t, err)

	for _, version := range []string{"sts-1.0.0", "sts-1.10.0", "sts-1.9.0"} {
		for _, root := range []string{"toolchains", "docs", "stdx"} {
			path := filepath.Join(home, root, version)
			require.NoError(t, os.MkdirAll(path, 0o755))
			require.NoError(t, os.WriteFile(filepath.Join(path, "user.txt"), []byte(version), 0o644))
		}
	}

	// Obstruction in docs/sts rolls back toolchains/sts and omits layout-v2 marker
	obstruction := filepath.Join(home, "docs", "sts")
	require.NoError(t, os.WriteFile(obstruction, []byte("user file"), 0o644))
	require.Error(t, RecoverHome())
	assert.NoDirExists(t, filepath.Join(home, "toolchains", "sts"))
	assert.NoFileExists(t, filepath.Join(home, layoutV2Marker))

	// Removing obstruction allows migration to succeed and copy newest version independently
	require.NoError(t, os.Remove(obstruction))
	require.NoError(t, RecoverHome())

	installed, err := ReadInstallation(filepath.Join(home, "toolchains", "sts"))
	require.NoError(t, err)
	assert.Equal(t, "sts-1.10.0", installed.Release)
	for _, root := range []string{"toolchains", "docs", "stdx"} {
		oldPath := filepath.Join(home, root, "sts-1.10.0", "user.txt")
		newPath := filepath.Join(home, root, "sts", "user.txt")
		a, err := os.Stat(oldPath)
		require.NoError(t, err)
		b, err := os.Stat(newPath)
		require.NoError(t, err)
		assert.False(t, os.SameFile(a, b))
	}
	after, err := os.ReadFile(sf.Path())
	require.NoError(t, err)
	assert.Equal(t, before, after)

	// Completed migration never resurrects an uninstalled channel
	require.NoError(t, os.RemoveAll(filepath.Join(home, "toolchains", "sts")))
	require.NoError(t, RecoverHome())
	assert.NoDirExists(t, filepath.Join(home, "toolchains", "sts"))
}

func TestRecoverHomeLifecycleTxUncommittedRollbackVsCommittedCleanup(t *testing.T) {
	t.Run("uncommitted upgrade crash rolls back placed root and keeps unswapped sibling", func(t *testing.T) {
		home := t.TempDir()
		configtest.Isolate(t, home)

		tcLive := filepath.Join(home, "toolchains", "lts")
		tcOld := config.BackupDir(tcLive)
		stdxLive := filepath.Join(home, "stdx", "lts")
		stdxStage := config.StagingDir(stdxLive)

		for dir, body := range map[string]string{
			tcLive:    "v2-new-sdk",
			tcOld:     "v1-old-sdk",
			stdxLive:  "v1-old-stdx",
			stdxStage: "v2-new-stdx",
		} {
			require.NoError(t, os.MkdirAll(dir, 0o755))
			require.NoError(t, os.WriteFile(filepath.Join(dir, "version.txt"), []byte(body), 0o644))
		}

		_, err := BeginHomeTx([]string{tcLive, stdxLive}, nil)
		require.NoError(t, err)
		assert.FileExists(t, filepath.Join(home, lifecycleTxName))

		require.NoError(t, RecoverHome())

		tcBytes, err := os.ReadFile(filepath.Join(tcLive, "version.txt"))
		require.NoError(t, err)
		assert.Equal(t, "v1-old-sdk", string(tcBytes))
		stdxBytes, err := os.ReadFile(filepath.Join(stdxLive, "version.txt"))
		require.NoError(t, err)
		assert.Equal(t, "v1-old-stdx", string(stdxBytes))
		assert.NoDirExists(t, tcOld)
		assert.NoDirExists(t, stdxStage)
		assert.NoFileExists(t, filepath.Join(home, lifecycleTxName))
	})

	t.Run("uncommitted fresh install crash removes newly placed roots", func(t *testing.T) {
		home := t.TempDir()
		configtest.Isolate(t, home)

		tcLive := filepath.Join(home, "toolchains", "lts")
		tcStage := config.StagingDir(tcLive)
		stdxLive := filepath.Join(home, "stdx", "lts")

		tx, err := BeginHomeTx([]string{tcLive, stdxLive}, []string{tcLive, stdxLive})
		require.NoError(t, err)
		require.NotNil(t, tx)

		require.NoError(t, os.MkdirAll(stdxLive, 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(stdxLive, "lib.a"), []byte("new"), 0o644))
		require.NoError(t, os.MkdirAll(tcStage, 0o755))

		require.NoError(t, RecoverHome())
		assert.NoDirExists(t, tcLive)
		assert.NoDirExists(t, tcStage)
		assert.NoDirExists(t, stdxLive)
		assert.NoFileExists(t, filepath.Join(home, lifecycleTxName))
	})

	t.Run("committed removal crash cleans remaining .old backups without resurrecting", func(t *testing.T) {
		home := t.TempDir()
		configtest.Isolate(t, home)

		tcLive := filepath.Join(home, "toolchains", "lts")
		tcOld := config.BackupDir(tcLive)
		stdxLive := filepath.Join(home, "stdx", "lts")
		stdxOld := config.BackupDir(stdxLive)

		require.NoError(t, os.MkdirAll(tcOld, 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(tcOld, "half-deleted"), []byte("corpse"), 0o644))
		require.NoError(t, os.MkdirAll(stdxOld, 0o755))

		tx, err := BeginHomeTx([]string{tcLive, stdxLive}, nil)
		require.NoError(t, err)
		require.NoError(t, tx.Commit())

		require.NoError(t, RecoverHome())
		assert.NoDirExists(t, tcLive, "must NOT resurrect half-deleted .old backup")
		assert.NoDirExists(t, tcOld)
		assert.NoDirExists(t, stdxLive)
		assert.NoDirExists(t, stdxOld)
		assert.NoFileExists(t, filepath.Join(home, lifecycleTxName))
	})
}

func TestRecoverAndMigrateRejectSymlinkedManagedParents(t *testing.T) {
	home := t.TempDir()
	configtest.Isolate(t, home)

	external := t.TempDir()
	externalStaging := filepath.Join(external, "keep.staging")
	require.NoError(t, os.MkdirAll(externalStaging, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(externalStaging, "user.txt"), []byte("keep"), 0o644))

	require.NoError(t, fsops.SymlinkOrJunction(external, filepath.Join(home, "toolchains")))
	err := RecoverHome()
	require.ErrorContains(t, err, "managed parent")
	assert.FileExists(t, filepath.Join(externalStaging, "user.txt"))

	lock, err := LockHome(t.Context())
	require.NoError(t, err)
	t.Cleanup(func() { _ = lock.Close() })
	require.ErrorContains(t, lock.MigrateLegacy(), "managed parent")
}
