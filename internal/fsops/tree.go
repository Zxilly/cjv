package fsops

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

var osSymlink = os.Symlink

// MoveTree merges every entry under srcDir into destDir and returns the
// relative forward-slash paths of the files and symlinks it placed
// (directories are not recorded). Symlinks must be relative and resolve inside
// srcDir; validation runs before anything at the destination is touched.
func MoveTree(srcDir, destDir string) ([]string, error) {
	info, err := os.Lstat(srcDir)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("move tree: %s is not a directory", srcDir)
	}
	op := &treeOp{root: srcDir, move: true}
	if err := op.validateDir(srcDir); err != nil {
		return nil, err
	}
	if err := op.placeDir(srcDir, destDir, ""); err != nil {
		return nil, err
	}
	return op.paths, nil
}

// CopyTree copies src (file, symlink, or directory) to dst, reproducing
// symlinks verbatim and preserving directory/file modes.
func CopyTree(src, dst string) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	op := &treeOp{move: false}
	return op.place(src, dst, "")
}

// RemoveOwnedTree removes a disposable tree beneath root, including read-only
// directories copied from an SDK, without following intermediate directory
// links or links inside the tree.
func RemoveOwnedTree(root *os.Root, name string) error {
	if !filepath.IsLocal(name) || filepath.Clean(name) == "." {
		return fmt.Errorf("remove owned tree: invalid relative path %q", name)
	}
	clean := filepath.Clean(name)
	parts := strings.Split(clean, string(filepath.Separator))
	var prefix string
	for _, part := range parts[:len(parts)-1] {
		prefix = filepath.Join(prefix, part)
		info, err := root.Lstat(prefix)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if !info.IsDir() || IsLink(info) {
			return fmt.Errorf("remove owned tree: %s must be a real directory", prefix)
		}
	}
	if _, err := root.Lstat(clean); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	return RemoveAllRetry(filepath.Join(root.Name(), clean))
}

type treeOp struct {
	root  string
	move  bool
	paths []string
}

func (op *treeOp) validateDir(dir string) error {
	return filepath.WalkDir(dir, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if !IsLinkMode(entry.Type()) {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		return op.validateSymlink(path, info)
	})
}

func (op *treeOp) place(src, dst, rel string) error {
	info, err := os.Lstat(src)
	if err != nil {
		return err
	}
	if info.IsDir() && !IsLink(info) {
		return op.placeDir(src, dst, rel)
	}
	if err := op.validateSymlink(src, info); err != nil {
		return err
	}
	if _, err := os.Lstat(dst); err == nil {
		if err := RemoveAllRetry(dst); err != nil {
			return fmt.Errorf("failed to overwrite %s: %w", dst, err)
		}
	}
	recordedSubtree, err := op.placeLeaf(src, dst, rel, info)
	if err != nil {
		return err
	}
	if !recordedSubtree && rel != "" {
		op.paths = append(op.paths, filepath.ToSlash(rel))
	}
	return nil
}

func (op *treeOp) placeDir(src, dst, rel string) error {
	if err := os.MkdirAll(dst, 0o755); err != nil {
		return err
	}
	entries, err := os.ReadDir(src)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if err := op.place(filepath.Join(src, entry.Name()), filepath.Join(dst, entry.Name()), filepath.Join(rel, entry.Name())); err != nil {
			return err
		}
	}
	if op.move {
		return nil
	}
	info, err := os.Stat(src)
	if err != nil {
		return err
	}
	if perm := info.Mode().Perm(); perm != 0o755 {
		return os.Chmod(dst, perm)
	}
	return nil
}

func (op *treeOp) placeLeaf(src, dst, rel string, info os.FileInfo) (bool, error) {
	if op.move {
		// On Windows, do not rename a directory junction whose target is relative or
		// points inside the staging root; materialize or re-create it cleanly.
		canRename := true
		if runtime.GOOS == "windows" && IsLink(info) && isSymlinkDir(info) {
			if target, err := os.Readlink(src); err == nil && (op.root != "" && IsPathUnder(op.root, target)) {
				canRename = false
			}
		}
		if canRename {
			if err := RenameRetry(src, dst); err == nil {
				return false, nil
			}
		}
	}
	if IsLink(info) {
		return op.placeSymlink(src, dst, rel, info)
	}
	return false, CopyFile(src, dst, info.Mode())
}

func (op *treeOp) placeSymlink(src, dst, rel string, info os.FileInfo) (bool, error) {
	target, err := os.Readlink(src)
	if err != nil {
		return false, err
	}
	if runtime.GOOS != "windows" {
		return false, osSymlink(target, dst)
	}
	resolved, statErr := os.Stat(src)
	isDir := (statErr == nil && resolved.IsDir()) || isSymlinkDir(info)
	if statErr == nil {
		if err := osSymlink(target, dst); err == nil {
			return false, nil
		}
	}
	if isDir {
		if filepath.IsAbs(target) {
			return false, SymlinkOrJunction(target, dst)
		}
		if statErr != nil {
			return false, statErr
		}
		// Copy internal relative directory symlinks instead of creating junctions
		// that bake temporary .staging absolute paths into NTFS reparse points.
		sub := &treeOp{root: op.root, move: false}
		if err := sub.placeDir(filepath.Join(filepath.Dir(src), target), dst, rel); err != nil {
			return false, err
		}
		op.paths = append(op.paths, sub.paths...)
		return true, nil
	}
	linkErr := osSymlink(target, dst)
	if linkErr == nil || statErr != nil {
		return false, linkErr
	}
	return false, CopyFile(src, dst, resolved.Mode().Perm())
}

func (op *treeOp) validateSymlink(src string, info os.FileInfo) error {
	if op.root == "" || !IsLink(info) {
		return nil
	}
	target, err := os.Readlink(src)
	if err != nil {
		return err
	}
	if filepath.IsAbs(target) {
		return fmt.Errorf("refusing to create symlink with absolute target: %s -> %s", src, target)
	}
	resolved := filepath.Join(filepath.Dir(src), target)
	if !IsPathUnder(op.root, resolved) {
		return fmt.Errorf("refusing to create symlink whose target escapes the install root: %s -> %s", src, target)
	}
	return nil
}
