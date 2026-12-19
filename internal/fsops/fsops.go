// Package fsops is the filesystem layer every package that touches CJV_HOME
// goes through: removes and renames that survive transient Windows locks and
// read-only SDK directories, atomic file writes, process locks, directory
// links that fall back to junctions where symlinks need privileges, and tree
// operations (MoveTree, CopyTree, HardlinkIdenticalTree).
package fsops

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math/rand/v2"
	"os"
	"path/filepath"
	"runtime"
	"time"
)

// maxAttempts is how often a filesystem operation is retried on a transient error.
const maxAttempts = 10

// IsRetryableError returns true for transient filesystem errors
// (commonly caused by virus scanners or indexers on Windows).
// On Unix, permission errors are not transient and should not be retried.
func IsRetryableError(err error) bool {
	if runtime.GOOS != "windows" {
		return false
	}
	return errors.Is(err, os.ErrPermission) ||
		isWindowsDirNotEmpty(err) ||
		isWindowsSharingViolation(err)
}

// Retry runs fn up to maxAttempts times with Fibonacci backoff while it fails
// with a transient filesystem error (IsRetryableError).
func Retry(fn func() error) error {
	return retryDo(maxAttempts, IsRetryableError, fn)
}

func retryDo(attempts int, shouldRetry func(error) bool, fn func() error) error {
	var err error
	for i := range attempts {
		err = fn()
		if err == nil || !shouldRetry(err) {
			return err
		}
		if i < attempts-1 {
			time.Sleep(backoffDelay(i))
		}
	}
	return err
}

func backoffDelay(attempt int) time.Duration {
	a, b := 10*time.Millisecond, 10*time.Millisecond
	for range attempt {
		a, b = b, a+b
		if b > time.Second {
			b = time.Second
		}
	}
	return a + time.Duration(rand.Int64N(int64(a/2)+1))
}

// RemoveAllRetry removes a path with retry for transient errors, granting owner
// permissions to real directories first if removal hits a read-only SDK directory.
// Neither symlinks nor regular files are chmodded so external targets and shared
// hardlink inodes remain untouched.
func RemoveAllRetry(path string) error {
	return Retry(func() error {
		err := os.RemoveAll(path)
		if err != nil && errors.Is(err, os.ErrPermission) {
			makeDirsWritable(path)
			err = os.RemoveAll(path)
		}
		return err
	})
}

func makeDirsWritable(root string) {
	info, err := os.Lstat(root)
	if err != nil || !info.IsDir() || IsLink(info) {
		return
	}
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil || !d.IsDir() || IsLinkMode(d.Type()) {
			return nil
		}
		if di, infoErr := d.Info(); infoErr == nil && di.Mode().Perm()&0o700 != 0o700 {
			_ = os.Chmod(p, di.Mode()|0o700) //nolint:errcheck // best-effort before RemoveAll retry
		}
		return nil
	})
}

// RenameRetry renames oldpath to newpath with retry for transient errors.
func RenameRetry(oldpath, newpath string) error {
	return Retry(func() error {
		return os.Rename(oldpath, newpath)
	})
}

// LockFile acquires an exclusive interprocess lock. Closing the returned file
// releases it, including when the process exits without running its defers.
// The lock file must stay in place: unlinking it could let another process
// lock a different inode while an existing holder is still working.
func LockFile(ctx context.Context, path string) (*os.File, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	for {
		if err := ctx.Err(); err != nil {
			_ = file.Close() //nolint:errcheck // preserve the cancellation error
			return nil, err
		}
		locked, err := tryLockFile(file)
		if err != nil {
			_ = file.Close() //nolint:errcheck // preserve the locking error
			return nil, fmt.Errorf("lock %s: %w", path, err)
		}
		if locked {
			return file, nil
		}
		timer := time.NewTimer(25 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
		case <-timer.C:
		}
	}
}

// CopyContext checks for cancellation between reads, including when src or dst
// has an optimized copy implementation.
func CopyContext(ctx context.Context, dst io.Writer, src io.Reader) (int64, error) {
	n, err := io.Copy(dst, contextReader{ctx: ctx, reader: src})
	if err != nil {
		return n, err
	}
	return n, ctx.Err()
}

type contextReader struct {
	ctx    context.Context
	reader io.Reader
}

func (r contextReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.reader.Read(p)
}

// CopyFileAtomicContext copies to a sibling temporary file and publishes only
// after a complete, uncanceled copy. Existing dst contents survive failure.
func CopyFileAtomicContext(ctx context.Context, src, dst string, mode os.FileMode) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close() //nolint:errcheck // read-only
	return writeFileAtomicContext(ctx, dst, mode, in)
}

// WriteFileAtomicContext publishes bytes atomically using write-to-temp, sync,
// and rename with retry while honoring context cancellation.
func WriteFileAtomicContext(ctx context.Context, dst string, data []byte, mode os.FileMode) error {
	return writeFileAtomicContext(ctx, dst, mode, bytes.NewReader(data))
}

// WriteFileAtomic writes data to path atomically using write-to-temp + rename.
func WriteFileAtomic(path string, data []byte, perm os.FileMode) error {
	return WriteFileAtomicContext(context.Background(), path, data, perm)
}

func writeFileAtomicContext(ctx context.Context, dst string, mode os.FileMode, src io.Reader) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(dst), "."+filepath.Base(dst)+".partial-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath) //nolint:errcheck // also runs after successful rename
	_, err = CopyContext(ctx, tmp, src)
	if err == nil {
		err = tmp.Chmod(mode)
	}
	if err == nil {
		err = tmp.Sync()
	}
	if err = errors.Join(err, tmp.Close()); err != nil {
		return err
	}
	return Retry(func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		return os.Rename(tmpPath, dst)
	})
}
