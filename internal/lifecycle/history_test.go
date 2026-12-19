package lifecycle

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/Zxilly/cjv/internal/component"
	"github.com/Zxilly/cjv/internal/config"
	"github.com/Zxilly/cjv/internal/config/configtest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestHistory_RetainsTwoAndRollsBackWholeGroupOffline(t *testing.T) {
	home := setupHome(t)
	dyn := newDynamicReleaseServer(t)
	dyn.selectRelease(t, "1.0.0", "ohos")

	require.NoError(t, Install(t.Context(), InstallRequest{Toolchain: "sts", Targets: []string{"ohos"}}, Options{}))
	require.NoError(t, Install(t.Context(), InstallRequest{Toolchain: "sts-1.0.0"}, Options{}))
	initial := readSettingsChoices(t)

	for _, version := range []string{"2.0.0", "3.0.0", "4.0.0"} {
		dyn.selectRelease(t, version, "ohos")
		_, err := UpdateInstalled(t.Context(), parseTC(t, "sts"), Options{})
		require.NoError(t, err)
	}

	entries, err := ListHistory(t.Context(), "sts")
	require.NoError(t, err)
	require.Len(t, entries, 2)
	assert.Equal(t, "sts-3.0.0", entries[0].Members[0].Release)
	assert.Equal(t, "sts-2.0.0", entries[1].Members[0].Release)
	assert.Len(t, entries[0].Members, 2)

	// Point manifest at an unreachable address to prove rollback is 100% offline.
	sf, err := config.DefaultSettingsFile()
	require.NoError(t, err)
	unreachable := "http://127.0.0.1:1/versions.json"
	_, err = sf.Update(config.SettingsUpdate{ManifestURL: &unreachable})
	require.NoError(t, err)

	result, err := RollbackHistory(t.Context(), "sts", "", Options{})
	require.NoError(t, err)
	assert.Equal(t, entries[0].ID, result.Snapshot)
	assert.Len(t, result.Members, 2)
	for _, member := range entries[0].Members {
		assert.Equal(t, member.Release, readReleaseRecord(t, home, member.Name).Release)
	}
	assert.Equal(t, "sts-1.0.0", readReleaseRecord(t, home, "sts-1.0.0").Release)

	settings := readSettingsChoices(t)
	assert.Equal(t, initial.DefaultToolchain, settings.DefaultToolchain)

	after, err := ListHistory(t.Context(), "sts")
	require.NoError(t, err)
	require.Len(t, after, 2)
	assert.Equal(t, "sts-4.0.0", after[0].Members[0].Release)

	removed, err := PruneHistory(t.Context(), "sts", 0)
	require.NoError(t, err)
	assert.Equal(t, 2, removed)
	assert.Equal(t, "sts-3.0.0", readReleaseRecord(t, home, "sts").Release)
}

func TestHistory_TamperDetectionAndInvalidMetadata(t *testing.T) {
	home := setupHome(t)
	dyn := newDynamicReleaseServer(t)
	dyn.selectRelease(t, "1.0.0")
	require.NoError(t, Install(t.Context(), InstallRequest{Toolchain: "sts"}, Options{}))

	dyn.selectRelease(t, "2.0.0")
	_, err := UpdateInstalled(t.Context(), parseTC(t, "sts"), Options{})
	require.NoError(t, err)

	entries, err := ListHistory(t.Context(), "sts")
	require.NoError(t, err)
	require.Len(t, entries, 1)

	// Tamper with stored snapshot payload -> checksum mismatch on rollback
	snapRoot := filepath.Join(home, config.HistorySubdir, "sts", entries[0].ID)
	require.NoError(t, os.WriteFile(filepath.Join(snapRoot, "sdk", "sts", "tampered"), []byte("bad"), 0o644))
	_, err = RollbackHistory(t.Context(), "sts", entries[0].ID, Options{})
	require.ErrorContains(t, err, "checksum mismatch")
	assert.Equal(t, "sts-2.0.0", readReleaseRecord(t, home, "sts").Release)

	// Path traversal snapshot ID rejected
	_, err = RollbackHistory(t.Context(), "sts", "../../toolchains/sts", Options{})
	require.ErrorContains(t, err, "invalid history snapshot")

	// Corrupt snapshot.json on a newer ID -> InspectHistory reports it in Invalid and blocks implicit rollback
	badID := "20990101T000000.000000000Z-deadbeefcafe"
	badDir := filepath.Join(home, config.HistorySubdir, "sts", badID)
	require.NoError(t, os.MkdirAll(badDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(badDir, "snapshot.json"), []byte("{bad"), 0o644))

	report, err := InspectHistory(t.Context(), "sts")
	require.NoError(t, err)
	require.Len(t, report.Invalid, 1)
	assert.Equal(t, badID, report.Invalid[0].ID)

	_, err = RollbackHistory(t.Context(), "sts", "", Options{})
	require.ErrorContains(t, err, "latest history snapshot")
}

func TestHistory_ReadOnlyEmptyHomeMaterializedLinkAndAddedTargetRollback(t *testing.T) {
	t.Run("read-only empty home and validation", func(t *testing.T) {
		absent := filepath.Join(t.TempDir(), "absent")
		configtest.Isolate(t, absent)
		entries, err := ListHistory(t.Context(), "")
		require.NoError(t, err)
		assert.Empty(t, entries)
		assert.NoDirExists(t, absent)

		_, err = ListHistory(t.Context(), "sts-1.0.0")
		require.Error(t, err)
		_, err = PruneHistory(t.Context(), "", -1)
		require.Error(t, err)
		assert.NoDirExists(t, absent)
	})

	t.Run("materializes linked stdx and rolls back later-added target", func(t *testing.T) {
		home := setupHome(t)
		dyn := newDynamicReleaseServer(t)
		dyn.selectRelease(t, "1.0.0")
		require.NoError(t, Install(t.Context(), InstallRequest{Toolchain: "sts"}, Options{}))

		// Link stdx to sts 1.0.0, then upgrade to 2.0.0 + ohos target.
		userStdx := t.TempDir()
		for _, sub := range []string{"dynamic", "static"} {
			require.NoError(t, os.MkdirAll(filepath.Join(userStdx, sub), 0o755))
			require.NoError(t, os.WriteFile(filepath.Join(userStdx, sub, "lib.a"), []byte("v1"), 0o644))
		}
		_, err := LinkComponent(t.Context(), "sts", component.Stdx, userStdx, false, Options{})
		require.NoError(t, err)

		// Also plant an abandoned .staging history dir to confirm RecoverHome cleans it.
		abandonedStage := filepath.Join(home, config.HistorySubdir, "sts", "20250101T000000.000000000Z-001122334455.staging")
		require.NoError(t, os.MkdirAll(abandonedStage, 0o755))

		dyn.selectRelease(t, "2.0.0", "ohos")
		require.NoError(t, Install(t.Context(), InstallRequest{Toolchain: "sts", Targets: []string{"ohos"}}, Options{}))
		assert.NoDirExists(t, abandonedStage)

		// Modify userStdx after snapshot: rollback must restore the materialized v1 snapshot copy!
		require.NoError(t, os.WriteFile(filepath.Join(userStdx, "dynamic", "lib.a"), []byte("v2-mutated"), 0o644))

		hostTuple := readReleaseRecord(t, home, "sts").Tuple
		targetName := "sts-" + hostTuple + "-ohos"
		assert.DirExists(t, filepath.Join(home, "toolchains", targetName))

		entries, err := ListHistory(t.Context(), "sts")
		require.NoError(t, err)
		require.Len(t, entries, 1)

		res, err := RollbackHistory(t.Context(), "sts", entries[0].ID, Options{})
		require.NoError(t, err)
		assert.NotEmpty(t, res.PreviousSnapshot)
		assert.Equal(t, "sts-1.0.0", readReleaseRecord(t, home, "sts").Release)
		assert.NoDirExists(t, filepath.Join(home, "toolchains", targetName), "later-added target must be removed on rollback")

		restoredBytes, err := os.ReadFile(filepath.Join(home, "stdx", "sts", "dynamic", "lib.a"))
		require.NoError(t, err)
		assert.Equal(t, "v1", string(restoredBytes))

		// Roll back again to restore 2.0.0 + ohos target!
		_, err = RollbackHistory(t.Context(), "sts", "", Options{})
		require.NoError(t, err)
		assert.Equal(t, "sts-2.0.0", readReleaseRecord(t, home, "sts").Release)
		assert.DirExists(t, filepath.Join(home, "toolchains", targetName))
	})
}

func TestCopyHistoryTreeWindowsUnprivilegedSymlinkFallback(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows-specific unprivileged os.Symlink fallback")
	}
	src := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(src, "real_dir"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(src, "real_dir", "file.txt"), []byte("dir-content"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(src, "real_file.txt"), []byte("file-content"), 0o644))

	if err := os.Symlink("real_dir", filepath.Join(src, "dir_link")); err != nil {
		t.Skipf("symlinks unavailable for test fixture setup: %v", err)
	}
	require.NoError(t, os.Symlink("real_file.txt", filepath.Join(src, "file_link.txt")))

	origSymlink := osSymlink
	osSymlink = func(string, string) error { return errors.New("privilege not held") }
	t.Cleanup(func() { osSymlink = origSymlink })

	dst := filepath.Join(t.TempDir(), "snapshot")
	require.NoError(t, copyHistoryTree(t.Context(), src, dst, nil))

	gotDir, err := os.ReadFile(filepath.Join(dst, "dir_link", "file.txt"))
	require.NoError(t, err)
	assert.Equal(t, "dir-content", string(gotDir))

	gotFile, err := os.ReadFile(filepath.Join(dst, "file_link.txt"))
	require.NoError(t, err)
	assert.Equal(t, "file-content", string(gotFile))
}
