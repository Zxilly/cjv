//go:build !windows

package fsops

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCreateLinkUsesRelativeSymlinkOnUnix(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "cjv")
	dst := filepath.Join(dir, "cjc")
	require.NoError(t, os.WriteFile(src, []byte("binary"), 0o755))
	probe := filepath.Join(dir, "symlink-probe")
	if err := os.Symlink("cjv", probe); err != nil {
		t.Skipf("symlinks unavailable on this filesystem: %v", err)
	}
	require.NoError(t, os.Remove(probe))
	require.NoError(t, CreateLink(src, dst))
	info, err := os.Lstat(dst)
	require.NoError(t, err)
	assert.NotZero(t, info.Mode()&os.ModeSymlink)
	target, err := os.Readlink(dst)
	require.NoError(t, err)
	assert.Equal(t, "cjv", target)
}

func TestRemoveOwnedTreeAndRemoveAllRetryReadOnlyDirs(t *testing.T) {
	base := t.TempDir()
	outside := filepath.Join(t.TempDir(), "outside")
	sibling := filepath.Join(base, "keep")
	owned := filepath.Join(base, "owned")
	for _, dir := range []string{outside, sibling, owned} {
		require.NoError(t, os.Mkdir(dir, 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "data"), []byte("keep"), 0o444))
	}
	t.Cleanup(func() {
		for _, dir := range []string{outside, sibling, owned} {
			_ = os.Chmod(dir, 0o700)
		}
	})
	if hardlinksAvailable(t, base) {
		require.NoError(t, os.Link(filepath.Join(outside, "data"), filepath.Join(owned, "hardlink")))
	}
	require.NoError(t, os.Symlink(outside, filepath.Join(owned, "external")))
	require.NoError(t, os.Symlink("../keep", filepath.Join(owned, "internal")))
	for _, dir := range []string{outside, sibling, owned} {
		require.NoError(t, os.Chmod(dir, 0o555))
	}
	root, err := os.OpenRoot(base)
	require.NoError(t, err)
	t.Cleanup(func() { _ = root.Close() })
	require.NoError(t, RemoveOwnedTree(root, "owned"))
	require.NoDirExists(t, owned)
	for _, dir := range []string{outside, sibling} {
		info, err := os.Stat(dir)
		require.NoError(t, err)
		require.Equal(t, os.FileMode(0o555), info.Mode().Perm())
		info, err = os.Stat(filepath.Join(dir, "data"))
		require.NoError(t, err)
		require.Equal(t, os.FileMode(0o444), info.Mode().Perm())
	}

	require.NoError(t, os.Symlink("keep", filepath.Join(base, "alias")))
	for _, path := range []string{"alias/child", ".", "", "..", "../keep", base} {
		require.Error(t, RemoveOwnedTree(root, path), path)
	}
	require.NoError(t, RemoveOwnedTree(root, "alias"))
	require.DirExists(t, sibling)
	require.NoError(t, RemoveOwnedTree(root, "missing/child"))
}
