//go:build windows

package fsops

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestWindowsRetryClassificationAndRemoveAll(t *testing.T) {
	assert.True(t, IsRetryableError(os.ErrPermission))
	assert.True(t, IsRetryableError(syscall.Errno(32)))
	assert.True(t, IsRetryableError(syscall.Errno(145)))
	assert.True(t, IsRetryableError(fmt.Errorf("remove failed: %w", syscall.Errno(32))))
	assert.False(t, IsRetryableError(errors.New("file not found")))

	dir := filepath.Join(t.TempDir(), "sdk")
	require.NoError(t, os.MkdirAll(dir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "bin"), []byte("x"), 0o644))
	require.NoError(t, RemoveAllRetry(dir))
	assert.NoDirExists(t, dir)
	assert.NoError(t, RemoveAllRetry(filepath.Join(t.TempDir(), "nonexistent")))
}

func TestSymlinkOrJunction(t *testing.T) {
	root := t.TempDir()
	target := filepath.Join(root, "target")
	link := filepath.Join(root, "link")
	require.NoError(t, os.MkdirAll(target, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(target, "file.txt"), []byte("content"), 0o644))

	require.NoError(t, SymlinkOrJunction(target, link))
	got, err := os.ReadFile(filepath.Join(link, "file.txt"))
	require.NoError(t, err)
	assert.Equal(t, "content", string(got))

	relLink := filepath.Join(root, "rel-link")
	require.NoError(t, createJunction("target", relLink))
	got, err = os.ReadFile(filepath.Join(relLink, "file.txt"))
	require.NoError(t, err)
	assert.Equal(t, "content", string(got))

	require.Error(t, createJunction(target, string([]byte{'b', 'a', 'd', 0, 'p', 'a', 't', 'h'})))
}

func TestWindowsDanglingJunctionCopyAndStagingRelativeDirLink(t *testing.T) {
	origSymlink := osSymlink
	osSymlink = func(string, string) error { return syscall.Errno(1314) } // ERROR_PRIVILEGE_NOT_HELD
	t.Cleanup(func() { osSymlink = origSymlink })

	// 1. Dangling external junction can be copied by CopyTree even when unprivileged.
	root := t.TempDir()
	external := filepath.Join(root, "external-stdx", "dynamic")
	require.NoError(t, os.MkdirAll(external, 0o755))
	srcTree := filepath.Join(root, "src")
	require.NoError(t, os.MkdirAll(srcTree, 0o755))
	require.NoError(t, createJunction(external, filepath.Join(srcTree, "dynamic")))
	require.NoError(t, os.RemoveAll(filepath.Dir(external)))

	dstTree := filepath.Join(root, "dst")
	require.NoError(t, CopyTree(srcTree, dstTree))
	copiedInfo, err := os.Lstat(filepath.Join(dstTree, "dynamic"))
	require.NoError(t, err)
	assert.True(t, IsLink(copiedInfo))

	// 2. Relative internal directory symlink inside a .staging tree is copied as a real
	// directory instead of baking the .staging absolute path into a junction.
	stageSrc := filepath.Join(root, "extract.staging")
	require.NoError(t, os.MkdirAll(filepath.Join(stageSrc, "real_dir"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(stageSrc, "real_dir", "hdr.h"), []byte("header"), 0o644))
	if err := origSymlink("real_dir", filepath.Join(stageSrc, "alias_dir")); err != nil {
		return
	}

	stagedDst := filepath.Join(root, "sdk.staging")
	require.NoError(t, CopyTree(stageSrc, stagedDst))
	aliasInfo, err := os.Lstat(filepath.Join(stagedDst, "alias_dir"))
	require.NoError(t, err)
	assert.True(t, aliasInfo.IsDir())
	assert.False(t, IsLink(aliasInfo), "must copy directory instead of baking .staging junction")

	liveDst := filepath.Join(root, "sdk")
	require.NoError(t, os.RemoveAll(stageSrc))
	require.NoError(t, os.Rename(stagedDst, liveDst))
	got, err := os.ReadFile(filepath.Join(liveDst, "alias_dir", "hdr.h"))
	require.NoError(t, err)
	assert.Equal(t, "header", string(got))
}
