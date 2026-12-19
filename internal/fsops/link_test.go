package fsops

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func hardlinksAvailable(t *testing.T, dir string) bool {
	t.Helper()
	src, dst := filepath.Join(dir, "hardlink-probe"), filepath.Join(dir, "hardlink-probe-link")
	require.NoError(t, os.WriteFile(src, nil, 0o600))
	defer os.Remove(src)
	defer os.Remove(dst)
	err := os.Link(src, dst)
	if errors.Is(err, os.ErrPermission) {
		return false
	}
	require.NoError(t, err)
	return true
}

func requireProxyEntries(t *testing.T, dir string, want ...string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	names := make([]string, len(entries))
	for i, entry := range entries {
		names[i] = entry.Name()
	}
	assert.ElementsMatch(t, want, names)
}

func TestCreateLink(t *testing.T) {
	tmp := t.TempDir()
	src := filepath.Join(tmp, "source")
	require.NoError(t, os.WriteFile(src, []byte("binary"), 0o755))

	dst := filepath.Join(tmp, "link")
	require.NoError(t, CreateLink(src, dst))
	assert.FileExists(t, dst)
}

func TestCreateLinkRemovesExistingDestinationBeforeLinkAttempts(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "source")
	dst := filepath.Join(dir, "tool.exe")
	require.NoError(t, os.WriteFile(src, []byte("new"), 0o755))
	require.NoError(t, os.WriteFile(dst, []byte("old"), 0o755))

	var order []string
	failing := func(msg string) linkStrategy {
		return func(from, to string) error {
			assert.Equal(t, src, from)
			assert.Equal(t, dst, to)
			_, err := os.Lstat(to)
			require.ErrorIs(t, err, os.ErrNotExist)
			order = append(order, msg)
			return errors.New(msg)
		}
	}

	err := createLinkWith([]linkStrategy{failing("symlink disabled"), failing("hard link disabled")}, src, dst)
	require.EqualError(t, err, "hard link disabled")
	assert.Equal(t, []string{"symlink disabled", "hard link disabled"}, order)
	_, err = os.Lstat(dst)
	require.ErrorIs(t, err, os.ErrNotExist)
	requireProxyEntries(t, dir, "source")
}

func TestCreateLinkFallsBackToHardLink(t *testing.T) {
	tmp := t.TempDir()
	if !hardlinksAvailable(t, tmp) {
		t.Skip("filesystem policy denies hard links")
	}
	src := filepath.Join(tmp, "source")
	dst := filepath.Join(tmp, "link")
	require.NoError(t, os.WriteFile(src, []byte("binary"), 0o755))

	var order []string
	record := func(name string, next linkStrategy) linkStrategy {
		return func(src, dst string) error {
			order = append(order, name)
			return next(src, dst)
		}
	}
	failing := func(string, string) error { return errors.New("unavailable") }

	require.NoError(t, createLinkWith([]linkStrategy{
		record("symlink", failing),
		record("hardlink", hardLinkStrategy),
		record("never", failing),
	}, src, dst))

	assert.Equal(t, []string{"symlink", "hardlink"}, order)
	sourceInfo, err := os.Stat(src)
	require.NoError(t, err)
	destinationInfo, err := os.Lstat(dst)
	require.NoError(t, err)
	assert.True(t, os.SameFile(sourceInfo, destinationInfo))
	requireProxyEntries(t, tmp, "source", "link")
}

func TestCreateLinkSkipsSameSource(t *testing.T) {
	for _, kind := range []string{"same-path", "path-alias", "hardlink", "symlink", "source-symlink"} {
		t.Run(kind, func(t *testing.T) {
			dir := t.TempDir()
			src := filepath.Join(dir, "source")
			dst := filepath.Join(dir, "proxy")
			require.NoError(t, os.WriteFile(src, []byte("binary"), 0o755))
			switch kind {
			case "same-path":
				dst = src
			case "path-alias":
				dst = dir + string(filepath.Separator) + "." + string(filepath.Separator) + "source"
			case "hardlink":
				if !hardlinksAvailable(t, dir) {
					t.Skip("filesystem policy denies hard links")
				}
				require.NoError(t, os.Link(src, dst))
			case "symlink", "source-symlink":
				if err := os.Symlink(src, dst); err != nil {
					t.Skipf("symlinks unavailable: %v", err)
				}
				if kind == "source-symlink" {
					src, dst = dst, src
				}
			}
			before, err := os.Lstat(dst)
			require.NoError(t, err)
			require.NoError(t, createLinkWith([]linkStrategy{func(string, string) error {
				t.Fatal("an existing same-source entry must not be removed or recreated")
				return nil
			}}, src, dst))
			after, err := os.Lstat(dst)
			require.NoError(t, err)
			assert.True(t, os.SameFile(before, after))
		})
	}
}

func TestCreateLinkReplacesOldEntryAndRejectsDirectoryOrMissingSource(t *testing.T) {
	dir := t.TempDir()
	src, dst := filepath.Join(dir, "cjv"), filepath.Join(dir, "cjc")
	require.NoError(t, os.WriteFile(src, []byte("new"), 0o755))
	require.NoError(t, os.WriteFile(dst, []byte("old"), 0o755))
	require.NoError(t, CreateLink(src, dst))
	data, err := os.ReadFile(dst)
	require.NoError(t, err)
	assert.Equal(t, []byte("new"), data)

	dirDst := filepath.Join(dir, "dir-proxy")
	require.NoError(t, os.Mkdir(dirDst, 0o755))
	require.Error(t, CreateLink(src, dirDst))
	assert.DirExists(t, dirDst)

	require.ErrorIs(t, CreateLink(filepath.Join(dir, "missing"), dst), os.ErrNotExist)
}

func TestCopyFile(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "original.bin")
	dst := filepath.Join(dir, "copy.bin")
	data := make([]byte, 1<<16)
	for i := range data {
		data[i] = byte(i % 251)
	}
	require.NoError(t, os.WriteFile(src, data, 0o644))
	require.NoError(t, CopyFile(src, dst, 0o755))
	got, err := os.ReadFile(dst)
	require.NoError(t, err)
	assert.Equal(t, data, got)

	assert.Error(t, CopyFile(filepath.Join(dir, "nonexistent"), filepath.Join(dir, "dst"), 0o644))
}

func TestDeduplicationLinksOnlyIdenticalPayloadAndCopiesMetadata(t *testing.T) {
	base := t.TempDir()
	canLink := hardlinksAvailable(t, base)
	source, dest := filepath.Join(base, "source"), filepath.Join(base, "dest")
	for _, root := range []string{source, dest} {
		require.NoError(t, os.MkdirAll(filepath.Join(root, ".cjv"), 0o755))
		for _, name := range []string{"compiler", "different", ".cjv/record"} {
			require.NoError(t, os.WriteFile(filepath.Join(root, name), []byte("same"), 0o644))
		}
	}
	require.NoError(t, os.WriteFile(filepath.Join(source, "different"), []byte("edit"), 0o644))
	require.NoError(t, HardlinkIdenticalTree(source, dest))
	for _, name := range []string{"compiler", "different", ".cjv/record"} {
		a, err := os.Stat(filepath.Join(source, name))
		require.NoError(t, err)
		b, err := os.Stat(filepath.Join(dest, name))
		require.NoError(t, err)
		assert.Equal(t, canLink && name == "compiler", os.SameFile(a, b), name)
	}
	require.NoError(t, WriteFileAtomic(filepath.Join(dest, "compiler"), []byte("new"), 0o644))
	require.NoError(t, os.RemoveAll(dest))
	data, err := os.ReadFile(filepath.Join(source, "compiler"))
	require.NoError(t, err)
	assert.Equal(t, "same", string(data))
}

func TestDeduplicationSkipsModifiedSourceDirectoryLinksAndUnsupportedLinks(t *testing.T) {
	base := t.TempDir()
	source, staged, outside := filepath.Join(base, "source"), filepath.Join(base, "staged"), filepath.Join(base, "outside")
	for _, dir := range []string{source, staged, outside} {
		require.NoError(t, os.Mkdir(dir, 0o755))
	}
	require.NoError(t, os.Mkdir(filepath.Join(staged, "lib"), 0o755))
	stagedFile, outsideFile := filepath.Join(staged, "lib", "payload"), filepath.Join(outside, "payload")
	require.NoError(t, os.WriteFile(stagedFile, []byte("original"), 0o644))
	require.NoError(t, os.WriteFile(outsideFile, []byte("edited"), 0o644))
	if err := SymlinkOrJunction(outside, filepath.Join(source, "lib")); err == nil {
		require.NoError(t, HardlinkIdenticalTree(source, staged))
		data, err := os.ReadFile(stagedFile)
		require.NoError(t, err)
		assert.Equal(t, "original", string(data))
	}

	root := t.TempDir()
	s2, d2 := filepath.Join(root, "source"), filepath.Join(root, "dest")
	for _, dir := range []string{s2, d2} {
		require.NoError(t, os.Mkdir(dir, 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "sdk"), []byte("payload"), 0o644))
	}
	require.NoError(t, hardlinkIdenticalTree(s2, d2, func(string, string) error { return errors.New("cross-device link") }))
	a, err := os.Stat(filepath.Join(s2, "sdk"))
	require.NoError(t, err)
	b, err := os.Stat(filepath.Join(d2, "sdk"))
	require.NoError(t, err)
	assert.False(t, os.SameFile(a, b))
}
