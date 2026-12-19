package fsops

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMoveTreeMovesNestedTreeAndRecordsFiles(t *testing.T) {
	src := t.TempDir()
	dst := filepath.Join(t.TempDir(), "sdk")
	deep := filepath.Join(src, "lib", "cangjie", "runtime")
	require.NoError(t, os.MkdirAll(deep, 0o755))
	require.NoError(t, os.MkdirAll(filepath.Join(src, "bin"), 0o755))
	require.NoError(t, os.MkdirAll(filepath.Join(src, "empty"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(src, "bin", "cjc"), []byte("binary"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(deep, "leaf.so"), []byte("deep"), 0o644))

	paths, err := MoveTree(src, dst)
	require.NoError(t, err)

	assert.ElementsMatch(t, []string{"bin/cjc", "lib/cangjie/runtime/leaf.so"}, paths)
	assertFileContent(t, filepath.Join(dst, "bin", "cjc"), "binary")
	assertFileContent(t, filepath.Join(dst, "lib", "cangjie", "runtime", "leaf.so"), "deep")
	assert.DirExists(t, filepath.Join(dst, "empty"))
	assert.NoFileExists(t, filepath.Join(src, "bin", "cjc"))
	if runtime.GOOS != "windows" {
		info, err := os.Stat(filepath.Join(dst, "bin", "cjc"))
		require.NoError(t, err)
		assert.Equal(t, os.FileMode(0o755), info.Mode().Perm())
	}
}

func TestMoveTreeOverwritesAndValidates(t *testing.T) {
	src := t.TempDir()
	dst := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(src, "bin"), 0o755))
	require.NoError(t, os.MkdirAll(filepath.Join(dst, "bin"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(src, "bin", "cjc"), []byte("fresh"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dst, "bin", "cjc"), []byte("stale"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dst, "bin", "keep"), []byte("untouched"), 0o644))

	paths, err := MoveTree(src, dst)
	require.NoError(t, err)
	assert.Equal(t, []string{"bin/cjc"}, paths)
	assertFileContent(t, filepath.Join(dst, "bin", "cjc"), "fresh")
	assertFileContent(t, filepath.Join(dst, "bin", "keep"), "untouched")

	_, err = MoveTree(filepath.Join(t.TempDir(), "missing"), t.TempDir())
	require.Error(t, err)
}

func TestMoveTreeSymlinkValidation(t *testing.T) {
	src := t.TempDir()
	deepDir := filepath.Join(src, "third_party", "llvm", "lib")
	runtimeDir := filepath.Join(src, "runtime", "lib")
	require.NoError(t, os.MkdirAll(deepDir, 0o755))
	require.NoError(t, os.MkdirAll(runtimeDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(runtimeDir, "libfoo.so"), []byte("x"), 0o644))
	relTarget := filepath.Join("..", "..", "..", "runtime", "lib", "libfoo.so")
	if err := os.Symlink(relTarget, filepath.Join(deepDir, "libfoo.so")); err != nil {
		t.Skipf("symlink creation requires privileges on this platform: %v", err)
	}

	dst := filepath.Join(t.TempDir(), "sdk")
	paths, err := MoveTree(src, dst)
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"runtime/lib/libfoo.so", "third_party/llvm/lib/libfoo.so"}, paths)

	badSrc := t.TempDir()
	badDst := filepath.Join(t.TempDir(), "untouched-dst")
	require.NoError(t, os.WriteFile(filepath.Join(badSrc, "a_first.txt"), []byte("stay"), 0o644))
	require.NoError(t, os.Symlink(filepath.Join(badSrc, "target.txt"), filepath.Join(badSrc, "z_bad_link")))
	_, err = MoveTree(badSrc, badDst)
	require.Error(t, err)
	assert.NoDirExists(t, badDst, "pre-validation must fail before touching destination")
	assertFileContent(t, filepath.Join(badSrc, "a_first.txt"), "stay")

	escapeSrc := t.TempDir()
	existingDst := t.TempDir()
	existingPath := filepath.Join(existingDst, "lib")
	require.NoError(t, os.WriteFile(existingPath, []byte("old"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(escapeSrc, "a_before.txt"), []byte("before"), 0o644))
	require.NoError(t, os.Symlink(filepath.Join("..", "..", "outside"), filepath.Join(escapeSrc, "z_escape")))
	_, err = MoveTree(escapeSrc, existingDst)
	require.Error(t, err)
	assertFileContent(t, existingPath, "old")
	assert.NoFileExists(t, filepath.Join(existingDst, "a_before.txt"))
	assertFileContent(t, filepath.Join(escapeSrc, "a_before.txt"), "before")
}

func TestMoveTreeCopiesAcrossFilesystems(t *testing.T) {
	other := crossDeviceDir(t)
	src := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(src, "bin"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(src, "bin", "cjc"), []byte("binary"), 0o755))
	if err := os.Symlink("cjc", filepath.Join(src, "bin", "cjc-link")); err != nil {
		t.Skipf("symlink creation requires privileges on this platform: %v", err)
	}

	dst := filepath.Join(other, "sdk")
	paths, err := MoveTree(src, dst)
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"bin/cjc", "bin/cjc-link"}, paths)
	assertFileContent(t, filepath.Join(dst, "bin", "cjc"), "binary")
}

func TestCopyTree(t *testing.T) {
	src := t.TempDir()
	dst := filepath.Join(t.TempDir(), "dst")
	require.NoError(t, os.MkdirAll(filepath.Join(src, "nested", "deeper"), 0o755))
	require.NoError(t, os.MkdirAll(filepath.Join(src, "empty"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(src, "nested", "file.txt"), []byte("tree"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(src, "nested", "deeper", "tool"), []byte("bin"), 0o755))

	require.NoError(t, CopyTree(src, dst))
	assertFileContent(t, filepath.Join(dst, "nested", "file.txt"), "tree")
	assertFileContent(t, filepath.Join(dst, "nested", "deeper", "tool"), "bin")
	assert.DirExists(t, filepath.Join(dst, "empty"))

	require.Error(t, CopyTree(filepath.Join(t.TempDir(), "missing"), filepath.Join(t.TempDir(), "copy")))
}

func assertFileContent(t *testing.T, path, expected string) {
	t.Helper()
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, expected, string(data))
}
