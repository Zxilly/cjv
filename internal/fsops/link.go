package fsops

import (
	"bytes"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// IsPathUnder reports whether candidate resolves to a path inside base. Both
// arguments are made absolute before comparison so callers may pass relative
// paths. Returns false if the relation cannot be computed (e.g. different
// Windows volumes).
func IsPathUnder(base, candidate string) bool {
	absBase, err := filepath.Abs(base)
	if err != nil {
		return false
	}
	absCandidate, err := filepath.Abs(candidate)
	if err != nil {
		return false
	}
	rel, err := filepath.Rel(absBase, absCandidate)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

type linkStrategy func(src, dst string) error

func symlinkStrategy(src, dst string) error {
	target := src
	if filepath.Dir(src) == filepath.Dir(dst) {
		target = filepath.Base(src)
	}
	return os.Symlink(target, dst)
}

func hardLinkStrategy(src, dst string) error {
	return os.Link(src, dst)
}

// CreateLink installs a proxy by removing the old entry, trying a symlink, then
// falling back to a hard link. An entry already pointing to src is left alone.
func CreateLink(src, dst string) error {
	return createLinkWith([]linkStrategy{symlinkStrategy, hardLinkStrategy}, src, dst)
}

func createLinkWith(strategies []linkStrategy, src, dst string) error {
	sourceInfo, err := os.Stat(src)
	if err != nil {
		return err
	}
	if destinationInfo, err := os.Stat(dst); err == nil {
		if os.SameFile(sourceInfo, destinationInfo) {
			return nil
		}
	}
	if info, err := os.Lstat(dst); err == nil {
		if info.IsDir() {
			return &os.PathError{Op: "remove", Path: dst, Err: errors.New("proxy destination is a directory")}
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	if err := Retry(func() error { return os.Remove(dst) }); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}

	err = errors.New("fsops: no link strategy")
	for _, create := range strategies {
		if err = create(src, dst); err == nil {
			return nil
		}
	}
	return err
}

// CopyFile copies a single file from src to dst with the given permissions.
func CopyFile(src, dst string, mode os.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close() //nolint:errcheck // read-only

	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return err
	}

	_, err = io.Copy(out, in)
	if err != nil {
		return errors.Join(err, out.Close(), os.Remove(dst))
	}
	if err := out.Close(); err != nil {
		return errors.Join(err, os.Remove(dst))
	}
	return nil
}

// HardlinkIdenticalTree replaces identical regular payload files in a private
// staging tree with hardlinks. Metadata (.cjv) is always independent. Symlinks
// are never followed; unsupported links keep independent copies.
func HardlinkIdenticalTree(source, staged string) error {
	return hardlinkIdenticalTree(source, staged, os.Link)
}

func hardlinkIdenticalTree(source, staged string, linkFile func(string, string) error) error {
	root, err := os.OpenRoot(source)
	if err != nil {
		return err
	}
	defer root.Close() //nolint:errcheck
	lbuf, rbuf := make([]byte, 64*1024), make([]byte, 64*1024)
	return filepath.WalkDir(staged, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(staged, path)
		if err != nil {
			return err
		}
		if rel == ".cjv" && entry.IsDir() {
			return filepath.SkipDir
		}
		info, err := root.Lstat(rel)
		if errors.Is(err, os.ErrNotExist) {
			if entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if !info.IsDir() || IsLink(info) {
				return filepath.SkipDir
			}
			return nil
		}
		if !entry.Type().IsRegular() || !info.Mode().IsRegular() {
			return nil
		}
		stageInfo, err := entry.Info()
		if err != nil {
			return err
		}
		if info.Size() != stageInfo.Size() || info.Mode().Perm() != stageInfo.Mode().Perm() {
			return nil
		}
		candidate := filepath.Join(source, rel)
		equal, err := equalFiles(candidate, path, lbuf, rbuf)
		if err != nil || !equal {
			return err
		}
		tmp, err := os.CreateTemp(filepath.Dir(path), ".cjv-link-*")
		if err != nil {
			return err
		}
		link := tmp.Name()
		if err := errors.Join(tmp.Close(), os.Remove(link)); err != nil {
			return err
		}
		if err := linkFile(candidate, link); err != nil {
			return nil
		}
		if err := RenameRetry(link, path); err != nil {
			if err := os.Remove(path); err != nil {
				_ = os.Remove(link) //nolint:errcheck
				return err
			}
			if err := RenameRetry(link, path); err != nil {
				return err
			}
		}
		return nil
	})
}

func equalFiles(a, b string, lbuf, rbuf []byte) (bool, error) {
	left, err := os.Open(a)
	if err != nil {
		return false, err
	}
	defer left.Close() //nolint:errcheck
	right, err := os.Open(b)
	if err != nil {
		return false, err
	}
	defer right.Close() //nolint:errcheck
	for {
		n, le := io.ReadFull(left, lbuf)
		m, re := io.ReadFull(right, rbuf)
		if le != nil && !errors.Is(le, io.EOF) && !errors.Is(le, io.ErrUnexpectedEOF) {
			return false, le
		}
		if re != nil && !errors.Is(re, io.EOF) && !errors.Is(re, io.ErrUnexpectedEOF) {
			return false, re
		}
		if n != m || !bytes.Equal(lbuf[:n], rbuf[:m]) {
			return false, nil
		}
		if le != nil || re != nil {
			return errors.Is(le, re), nil
		}
	}
}
