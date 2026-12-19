package selfupdate

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Zxilly/cjv/internal/config"
	"github.com/Zxilly/cjv/internal/config/configtest"
	"github.com/Zxilly/cjv/internal/sdktools"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestManagedUpdateLockExcludesCleanupAndReplacement(t *testing.T) {
	configtest.Isolate(t, t.TempDir())
	first, err := LockManaged(t.Context())
	require.NoError(t, err)
	defer first.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 80*time.Millisecond)
	defer cancel()
	_, err = LockManaged(ctx)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.NoError(t, first.Close())
	next, err := LockManaged(t.Context())
	require.NoError(t, err)
	require.NoError(t, next.Close())
}

func TestManagedExecutablePathUsesManagedBinDir(t *testing.T) {
	home := t.TempDir()
	t.Setenv(config.EnvHome, home)

	_, err := ManagedExecutablePath()
	require.Error(t, err)

	binDir := filepath.Join(home, "bin")
	require.NoError(t, os.MkdirAll(binDir, 0o755))
	_, err = ManagedExecutablePath()
	require.Error(t, err)

	managed := filepath.Join(binDir, sdktools.CjvBinaryName())
	require.NoError(t, os.WriteFile(managed, []byte("stub"), 0o755))

	got, err := ManagedExecutablePath()
	require.NoError(t, err)
	assert.Equal(t, managed, got)
}

func TestForceUpdateManagedExecutable(t *testing.T) {
	home := t.TempDir()
	t.Setenv(config.EnvHome, home)

	got, err := ForceUpdateManagedExecutable()
	require.NoError(t, err)

	expected := filepath.Join(home, "bin", sdktools.CjvBinaryName())
	assert.Equal(t, expected, got)

	info, err := os.Stat(got)
	require.NoError(t, err)
	originalSize := info.Size()

	require.NoError(t, os.WriteFile(got, []byte("old"), 0o755))

	got2, err := ForceUpdateManagedExecutable()
	require.NoError(t, err)
	assert.Equal(t, expected, got2)

	info2, err := os.Stat(got2)
	require.NoError(t, err)
	assert.Equal(t, originalSize, info2.Size())
	assert.NotEqual(t, int64(3), info2.Size())
}

func TestForceUpdateManagedExecutablePreservesExistingEntryOnReplaceFailure(t *testing.T) {
	home := t.TempDir()
	t.Setenv(config.EnvHome, home)

	managed := filepath.Join(home, "bin", sdktools.CjvBinaryName())
	require.NoError(t, os.MkdirAll(managed, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(managed, "keep"), []byte("old-binary"), 0o644))

	_, err := ForceUpdateManagedExecutable()

	require.Error(t, err)
	data, err := os.ReadFile(filepath.Join(managed, "keep"))
	require.NoError(t, err)
	assert.Equal(t, []byte("old-binary"), data)

	entries, err := os.ReadDir(filepath.Dir(managed))
	require.NoError(t, err)
	assert.Len(t, entries, 1)
}

func TestEnsureManagedExecutableCopiesCurrentBinary(t *testing.T) {
	home := t.TempDir()
	t.Setenv(config.EnvHome, home)

	got, err := EnsureManagedExecutable()
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(home, "bin", sdktools.CjvBinaryName()), got)
	assert.FileExists(t, got)

	gotAgain, err := EnsureManagedExecutable()
	require.NoError(t, err)
	assert.Equal(t, got, gotAgain)
}

func TestCleanupOldBinariesRemovesDotOldAndGcFiles(t *testing.T) {
	home := t.TempDir()
	t.Setenv(config.EnvHome, home)

	binDir := filepath.Join(home, "bin")
	require.NoError(t, os.MkdirAll(binDir, 0o755))
	managed := filepath.Join(binDir, sdktools.CjvBinaryName())
	require.NoError(t, os.WriteFile(managed, []byte("current"), 0o755))

	dotOld := filepath.Join(binDir, "."+sdktools.CjvBinaryName()+".old")
	gcFile := filepath.Join(binDir, gcTestName(sdktools.CjvBinaryName()))
	require.NoError(t, os.WriteFile(dotOld, []byte("old"), 0o755))
	require.NoError(t, os.WriteFile(gcFile, []byte("gc"), 0o755))

	CleanupOldBinaries()

	assert.FileExists(t, managed)
	assert.NoFileExists(t, dotOld)
	assert.NoFileExists(t, gcFile)
}

func TestCleanupOldBinariesRecoversInterruptedSwap(t *testing.T) {
	home := t.TempDir()
	t.Setenv(config.EnvHome, home)
	bin := filepath.Join(home, "bin")
	require.NoError(t, os.MkdirAll(bin, 0o755))
	managed := filepath.Join(bin, sdktools.CjvBinaryName())
	old := filepath.Join(bin, "."+sdktools.CjvBinaryName()+".old")
	staged := filepath.Join(bin, "."+sdktools.CjvBinaryName()+".new")
	require.NoError(t, os.WriteFile(old, []byte("previous executable"), 0o755))
	require.NoError(t, os.WriteFile(staged, []byte("unfinished replacement"), 0o755))
	CleanupOldBinaries()
	data, err := os.ReadFile(managed)
	require.NoError(t, err)
	assert.Equal(t, "previous executable", string(data))
	assert.NoFileExists(t, old)
	assert.NoFileExists(t, staged)
}

func gcTestName(base string) string {
	ext := filepath.Ext(base)
	stem := base[:len(base)-len(ext)]
	return stem + "-gc-deadbeef" + ext
}
